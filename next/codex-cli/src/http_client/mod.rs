//! Pure stateless HTTP client pool aligned with `codex-rs/http-client` (`rust-v0.179.0`).
//!
//! Strictly uses static vendored OpenSSL (`TlsBackend::NativeDefault`) unless an
//! explicit custom CA bundle is configured — never falls back to `rustls` on error.
//! Contains zero standalone stateful caches (`ChatGptCookieStore`, `TurnStateStore`,
//! `ReasoningCache`, `SessionPool` live exclusively under `crate::standalone`).

mod codec;

use std::collections::HashMap;
use std::sync::{Arc, RwLock};
use std::time::Duration;

use bytes::Bytes;
use http::{header, HeaderMap, HeaderName, HeaderValue, Method};
use mini_moka::sync::Cache;
use serde::{Deserialize, Serialize};
use url::Url;

pub(crate) use codec::{compress_zstd_for_url, should_compress_zstd};
pub use codec::{
    format_reqwest_error, has_compressed_content_encoding, read_decoded_body, response_headers_vec,
};

use crate::client_metadata_shuffle::http_client_metadata_in_hashmap_order;
use crate::custom_ca::{cached_custom_ca, ensure_rustls_crypto_provider};
pub use crate::header_order::ACCOUNTS_CHECK_PATH;
pub(crate) use crate::header_order::{
    is_analytics_events_request, is_auth_request, is_foreign_client_sdk_header,
    is_internal_sub2api_header, is_models_request, is_otlp_metrics_endpoint, is_wham_request,
    order_analytics_headers, order_auth_headers, order_codex_http_headers, order_models_headers,
    order_otlp_metrics_headers, order_wham_headers, OFFICIAL_ACCEPT_ENCODING,
};
pub(crate) use crate::net_policy::normalize_proxy_url;
use crate::net_policy::{
    build_redirect_policy, effective_reqwest_proxy_url, ensure_public_resolved_host,
    extract_private_proxy_domain_host, validate_url_policy, GuardedDnsResolver,
};
use crate::scope::resolve_account_scope;
use crate::turn_anchor::is_codex_responses_endpoint;

#[cfg(test)]
mod tests;

const MAX_POOLED_CLIENTS: usize = 512;
const MAX_TURN_POOLED_CLIENTS: u64 = 512;
const GLOBAL_CLIENT_IDLE_TTL: Duration = Duration::from_secs(90);
const TURN_CLIENT_IDLE_TTL: Duration = Duration::from_secs(60);

#[derive(Clone, Copy, Debug, PartialEq, Eq, Hash)]
pub enum TlsBackend {
    NativeDefault,
    Rustls,
}

#[derive(Clone, Debug, PartialEq, Eq, Hash)]
struct PoolKey {
    scope: String,
    proxy: Option<String>,
    tls: TlsBackend,
    custom_ca_hash: u64,
    follow_redirects: bool,
    allow_private: bool,
    allow_private_proxy: bool,
}

#[derive(Debug, Clone, Default, Serialize, Deserialize)]
pub struct HttpRequestSpec {
    pub method: String,
    pub url: String,
    #[serde(default)]
    pub headers: Vec<(String, String)>,
    #[serde(default)]
    pub proxy: Option<String>,
    #[serde(default)]
    pub follow_redirects: bool,
    #[serde(default)]
    pub allow_private: bool,
    #[serde(default)]
    pub allow_private_proxy: bool,
    #[serde(default)]
    pub compress_zstd: bool,
    #[serde(default)]
    pub cookie_scope: Option<String>,
    #[serde(default)]
    pub ephemeral: bool,
    #[serde(default)]
    pub from_bridge: bool,
}

#[derive(Debug, Clone, Serialize, Deserialize)]
pub struct HttpResponseMeta {
    pub status: u16,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub version: String,
    pub headers: Vec<(String, String)>,
}

fn build_outbound_headers(spec: &HttpRequestSpec) -> Result<(HeaderMap, bool), String> {
    let mut header_map = HeaderMap::new();
    let mut has_content_encoding = false;
    let mut has_accept_encoding = false;
    let mut existing_cookies: Vec<String> = Vec::new();
    for (name, value) in &spec.headers {
        if spec.from_bridge
            && (is_internal_sub2api_header(name) || is_foreign_client_sdk_header(name))
        {
            continue;
        }
        let hn = HeaderName::from_bytes(name.trim().as_bytes())
            .map_err(|e| format!("invalid header name {name:?}: {e}"))?;
        if hn == header::CONTENT_ENCODING {
            has_content_encoding = true;
        } else if hn == header::ACCEPT_ENCODING {
            has_accept_encoding = true;
        } else if hn == header::COOKIE {
            let trimmed = value.trim();
            if !trimmed.is_empty() {
                existing_cookies.push(trimmed.to_string());
            }
            continue;
        }
        let hv = HeaderValue::from_str(value)
            .map_err(|e| format!("invalid header value for {name:?}: {e}"))?;
        header_map.append(hn, hv);
    }

    if !has_accept_encoding {
        header_map.insert(
            header::ACCEPT_ENCODING,
            HeaderValue::from_static(OFFICIAL_ACCEPT_ENCODING),
        );
    }
    if !existing_cookies.is_empty() {
        let joined = existing_cookies.join("; ");
        if let Ok(cookie_hv) = HeaderValue::from_str(&joined) {
            header_map.insert(header::COOKIE, cookie_hv);
        }
    }
    Ok((header_map, has_content_encoding))
}

fn prepare_outbound_body(
    spec: &HttpRequestSpec,
    method: &Method,
    parsed_url: &Url,
    is_responses_post: bool,
    has_content_encoding: bool,
    header_map: &mut HeaderMap,
    body: Bytes,
) -> Bytes {
    let maybe_reordered = if is_responses_post && !has_content_encoding {
        http_client_metadata_in_hashmap_order(&body)
    } else {
        None
    };
    if let Some(reordered) = maybe_reordered {
        header_map.remove(header::CONTENT_LENGTH);
        if should_compress_zstd(spec, method, parsed_url, false, &reordered) {
            header_map.insert(header::CONTENT_ENCODING, HeaderValue::from_static("zstd"));
            return Bytes::from(compress_zstd_for_url(parsed_url, &reordered));
        }
        return Bytes::from(reordered);
    }
    if should_compress_zstd(spec, method, parsed_url, has_content_encoding, &body) {
        header_map.remove(header::CONTENT_LENGTH);
        header_map.insert(header::CONTENT_ENCODING, HeaderValue::from_static("zstd"));
        return Bytes::from(compress_zstd_for_url(parsed_url, body.as_ref()));
    }
    body
}

fn apply_endpoint_header_order(
    header_map: HeaderMap,
    parsed_url: &Url,
    is_responses_post: bool,
) -> HeaderMap {
    if is_responses_post {
        order_codex_http_headers(header_map)
    } else if is_wham_request(parsed_url) {
        order_wham_headers(header_map)
    } else if is_analytics_events_request(parsed_url) {
        order_analytics_headers(header_map)
    } else if is_models_request(parsed_url) {
        order_models_headers(header_map)
    } else if is_otlp_metrics_endpoint(parsed_url) {
        order_otlp_metrics_headers(header_map)
    } else if is_auth_request(parsed_url) {
        order_auth_headers(header_map)
    } else {
        header_map
    }
}

async fn validate_target_and_proxy(
    spec: &HttpRequestSpec,
    parsed_url: &Url,
) -> Result<Option<String>, String> {
    if !matches!(parsed_url.scheme(), "http" | "https") {
        return Err(format!("unsupported HTTP scheme {}", parsed_url.scheme()));
    }
    let proxy = match spec
        .proxy
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
    {
        Some(raw_proxy) => Some(normalize_proxy_url(
            raw_proxy,
            spec.allow_private,
            spec.allow_private_proxy,
        )?),
        None => None,
    };
    if !spec.allow_private {
        validate_url_policy(parsed_url, false, false)?;
        if let Some(proxy_host) =
            extract_private_proxy_domain_host(proxy.as_deref(), spec.allow_private_proxy)
        {
            let target_host = parsed_url
                .host_str()
                .unwrap_or_default()
                .trim_start_matches('[')
                .trim_end_matches(']')
                .trim_end_matches('.');
            if target_host.eq_ignore_ascii_case(&proxy_host) {
                ensure_public_resolved_host(target_host).await?;
            }
        }
    } else {
        validate_url_policy(parsed_url, true, false)?;
    }
    Ok(proxy)
}

fn extract_outbound_turn_id(headers: &HeaderMap) -> Option<String> {
    if let Some(raw_tm) = headers
        .get("x-codex-turn-metadata")
        .and_then(|v| v.to_str().ok())
    {
        if let Ok(parsed) = serde_json::from_str::<serde_json::Value>(raw_tm) {
            if let Some(tid) = parsed
                .get("turn_id")
                .and_then(serde_json::Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
            {
                return Some(tid.to_string());
            }
        }
    }
    headers
        .get("turn_id")
        .or_else(|| headers.get("turn-id"))
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(ToString::to_string)
}

/// Account- and route-aware pure stateless HTTP client pool.
pub struct CodexHttpPool {
    clients: RwLock<HashMap<PoolKey, reqwest::Client>>,
    turn_clients: Cache<(PoolKey, String), reqwest::Client>,
}

impl Default for CodexHttpPool {
    fn default() -> Self {
        Self::new()
    }
}

impl CodexHttpPool {
    pub fn new() -> Self {
        Self {
            clients: RwLock::new(HashMap::new()),
            turn_clients: Cache::builder()
                .max_capacity(MAX_TURN_POOLED_CLIENTS)
                .time_to_idle(TURN_CLIENT_IDLE_TTL)
                .build(),
        }
    }

    pub fn new_bridge() -> Self {
        Self::new()
    }

    fn select_tls_backend(has_custom_ca: bool) -> TlsBackend {
        if has_custom_ca {
            TlsBackend::Rustls
        } else {
            TlsBackend::NativeDefault
        }
    }

    fn lookup_cached_client(&self, key: &PoolKey) -> Option<reqwest::Client> {
        self.clients.read().ok()?.get(key).cloned()
    }

    fn store_cached_client(&self, key: PoolKey, client: reqwest::Client) {
        let Ok(mut guard) = self.clients.write() else {
            return;
        };
        if !guard.contains_key(&key) && guard.len() >= MAX_POOLED_CLIENTS {
            if let Some(victim) = guard.keys().next().cloned() {
                guard.remove(&victim);
            }
        }
        guard.insert(key, client);
    }

    fn build_reqwest_client(
        key: &PoolKey,
        custom_certs: &[reqwest::Certificate],
        idle_timeout: Duration,
    ) -> Result<reqwest::Client, String> {
        let allowed_private_proxy_host =
            extract_private_proxy_domain_host(key.proxy.as_deref(), key.allow_private_proxy);
        let mut builder = reqwest::Client::builder()
            .redirect(build_redirect_policy(
                key.follow_redirects,
                key.allow_private,
                allowed_private_proxy_host.clone(),
            ))
            .pool_idle_timeout(idle_timeout);

        let resolver = Arc::new(GuardedDnsResolver {
            allow_private_upstream: key.allow_private,
            allowed_private_proxy_host,
        });

        builder = match &key.proxy {
            Some(proxy_url) => {
                let effective_proxy = effective_reqwest_proxy_url(proxy_url, key.allow_private);
                let proxy = reqwest::Proxy::all(&effective_proxy)
                    .map_err(|e| format!("invalid proxy URL: {e}"))?;
                builder.proxy(proxy).dns_resolver(resolver)
            }
            None => builder.no_proxy().dns_resolver(resolver),
        };

        if key.tls == TlsBackend::Rustls {
            ensure_rustls_crypto_provider();
            builder = builder.use_rustls_tls();
            for cert in custom_certs {
                builder = builder.add_root_certificate(cert.clone());
            }
        }

        builder
            .build()
            .map_err(|e| format!("build reqwest client: {e}"))
    }

    fn get_or_build_client(
        &self,
        key: PoolKey,
        custom_certs: &[reqwest::Certificate],
        cache_client: bool,
    ) -> Result<reqwest::Client, String> {
        if cache_client {
            if let Some(client) = self.lookup_cached_client(&key) {
                return Ok(client);
            }
        }

        let client = Self::build_reqwest_client(&key, custom_certs, GLOBAL_CLIENT_IDLE_TTL)?;

        if cache_client {
            self.store_cached_client(key, client.clone());
        }
        Ok(client)
    }

    fn get_or_build_turn_client(
        &self,
        key: PoolKey,
        turn_id: String,
        custom_certs: &[reqwest::Certificate],
    ) -> Result<reqwest::Client, String> {
        let cache_key = (key, turn_id);
        if let Some(client) = self.turn_clients.get(&cache_key) {
            return Ok(client);
        }
        let client = Self::build_reqwest_client(&cache_key.0, custom_certs, TURN_CLIENT_IDLE_TTL)?;
        self.turn_clients.insert(cache_key, client.clone());
        Ok(client)
    }

    pub async fn execute(
        &self,
        spec: &HttpRequestSpec,
        body: Bytes,
    ) -> Result<reqwest::Response, String> {
        let parsed_url = Url::parse(&spec.url).map_err(|e| format!("invalid URL: {e}"))?;
        let proxy = validate_target_and_proxy(spec, &parsed_url).await?;
        let method = Method::from_bytes(spec.method.trim().as_bytes())
            .map_err(|e| format!("invalid HTTP method: {e}"))?;
        let scope = resolve_account_scope(
            spec.cookie_scope.as_deref(),
            proxy.as_deref(),
            &spec.headers,
        );

        let (mut header_map, has_content_encoding) = build_outbound_headers(spec)?;
        let is_responses_post = method == Method::POST && is_codex_responses_endpoint(&parsed_url);
        let final_body = prepare_outbound_body(
            spec,
            &method,
            &parsed_url,
            is_responses_post,
            has_content_encoding,
            &mut header_map,
            body,
        );

        let custom_ca = cached_custom_ca()?;
        let tls = Self::select_tls_backend(!custom_ca.is_empty());
        let pool_key = PoolKey {
            scope,
            proxy,
            tls,
            custom_ca_hash: custom_ca.hash,
            follow_redirects: spec.follow_redirects,
            allow_private: spec.allow_private,
            allow_private_proxy: spec.allow_private_proxy,
        };
        let client = if is_responses_post {
            if !spec.ephemeral {
                if let Some(turn_id) = extract_outbound_turn_id(&header_map) {
                    self.get_or_build_turn_client(pool_key, turn_id, &custom_ca.certs)?
                } else {
                    self.get_or_build_client(pool_key, &custom_ca.certs, false)?
                }
            } else {
                self.get_or_build_client(pool_key, &custom_ca.certs, false)?
            }
        } else {
            let fresh_connection = parsed_url.path().trim_end_matches('/') == ACCOUNTS_CHECK_PATH
                || is_models_request(&parsed_url)
                || is_analytics_events_request(&parsed_url)
                || is_auth_request(&parsed_url);
            let cache_client = !spec.ephemeral && !fresh_connection;
            self.get_or_build_client(pool_key, &custom_ca.certs, cache_client)?
        };

        let ordered_headers =
            apply_endpoint_header_order(header_map, &parsed_url, is_responses_post);

        client
            .request(method, parsed_url)
            .headers(ordered_headers)
            .body(final_body)
            .send()
            .await
            .map_err(|err| format_reqwest_error(&err))
    }
}
