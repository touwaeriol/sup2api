//! Upstream Responses WebSocket dialer aligned with codex-rs rust-v0.178.0
//! (`websocket-client/src/lib.rs`, `websocket-client/src/dialer.rs`,
//! `codex-api/src/endpoint/responses_websocket.rs` `connect_websocket`).
//!
//! Every connection builds a fresh rustls `ClientConfig` (aws-lc-rs, native
//! roots plus the custom CA, no ALPN), so no session ticket links two accounts.
//! The handshake headers are rebuilt in the official insertion order and handed
//! to the same tungstenite fork, which writes the five transport headers first
//! and the rest in `HeaderMap` order (after its `swap_remove`s).

use std::collections::{BTreeMap, HashMap, HashSet, VecDeque};
use std::future::Future;
use std::io;
use std::net::{IpAddr, SocketAddr};
use std::sync::{Arc, Mutex};
use std::time::Duration;

use futures_util::stream::FuturesUnordered;
use futures_util::StreamExt;
use http::{header, HeaderMap, HeaderName, HeaderValue};
use rustls::pki_types::ServerName;
use rustls::{ClientConfig, RootCertStore};
use serde::{Deserialize, Serialize};
use tokio::io::{AsyncRead, AsyncWrite};
use tokio::net::TcpStream;
use tokio::time::{sleep_until, Instant};
use tokio_rustls::TlsConnector;
use tokio_tungstenite::tungstenite::client::IntoClientRequest;
use tokio_tungstenite::tungstenite::extensions::compression::deflate::DeflateConfig;
use tokio_tungstenite::tungstenite::extensions::ExtensionsConfig;
use tokio_tungstenite::tungstenite::protocol::WebSocketConfig;
use tokio_tungstenite::tungstenite::proxy::ProxyConfig;
use tokio_tungstenite::tungstenite::Error as WsError;
use tokio_tungstenite::{client_async_tls_with_config, Connector, MaybeTlsStream, WebSocketStream};
use url::Url;

use crate::cookies::{resolve_account_scope, ChatGptCookieStore};
use crate::http_client::{
    normalize_proxy_url, response_headers_vec, ExecError, HttpRequestSpec, HttpResponseMeta,
};
use crate::session_pool::SessionPoolConfig;
use crate::state_backend::{self, Next, SharedBackend, StateBackend, StateResult};
use crate::tls::{
    cached_custom_ca, ensure_rustls_crypto_provider, is_blocked_hostname, is_public_ip,
    validate_url_policy,
};

/// `websocket-client/src/dialer.rs` `HAPPY_EYEBALLS_DELAY`.
const HAPPY_EYEBALLS_DELAY: Duration = Duration::from_millis(250);
/// `model-provider-info` default websocket connect timeout.
pub(crate) const HANDSHAKE_TIMEOUT: Duration = Duration::from_secs(15);
pub(crate) const X_CODEX_WEBSOCKET_MAX_MESSAGE_BYTES_HEADER: &str =
    "x-codex-websocket-max-message-bytes";
pub(crate) const X_CODEX_TURN_STATE_HEADER: &str = "x-codex-turn-state";

/// Internal handshake header carrying the plugin's per-account connection cap.
pub(crate) const WS_MAX_CONNS_HEADER: &str = "x-sub2api-codex-ws-max-conns";
/// Upper bound of `ws_max_connections` (plugin setting range 1–1024).
const MAX_WS_CONNS_PER_ACCOUNT: usize = 1024;

/// Holds the per-account WebSocket cap across nodes: every open upstream
/// WebSocket of a capped account has a lease in `ws:{sha256(account)}`
/// (lease id -> expiry, unix ms), taken by compare-and-swap before the dial,
/// renewed while the relay runs and dropped when it ends. A node that dies
/// leaves leases that expire on their own; one that shuts down gives its
/// leases back ([`AccountConns::return_all`]).
pub(crate) struct AccountConns {
    backend: SharedBackend,
    lease_ttl: Duration,
    renew_every: Duration,
    /// The leases this node holds (written or being written): store key ->
    /// lease ids.
    held: Mutex<HashMap<String, HashSet<String>>>,
}

/// Leases live this long without renewal.
const WS_LEASE_TTL: Duration = Duration::from_secs(90);
const WS_LEASE_RENEW: Duration = Duration::from_secs(30);

impl Default for AccountConns {
    fn default() -> Self {
        Self::new(state_backend::memory())
    }
}

#[derive(Default, Serialize, Deserialize)]
struct LeaseTable(BTreeMap<String, u64>);

impl LeaseTable {
    fn live(raw: Option<&[u8]>, now: u64) -> Self {
        let mut t: Self = raw
            .and_then(|b| serde_json::from_slice(b).ok())
            .unwrap_or_default();
        t.0.retain(|_, exp| now < *exp);
        t
    }

    fn next(&self) -> Next {
        if self.0.is_empty() {
            Next::Delete
        } else {
            Next::Put(serde_json::to_vec(self).unwrap_or_default())
        }
    }
}

/// One open (or dialing) upstream WebSocket of an account.
pub(crate) struct AccountSlot {
    lease: Option<Lease>,
}

/// A lease id this node wrote, or is writing, into `key`. It is listed in
/// `held` until it has been given back, so shutdown also gives back a lease
/// whose release is still on its way; dropping it gives it back in the
/// background, so a lease whose swap was never confirmed (the call failed or
/// the handshake was dropped, while the store may have run it) is not left
/// to expire.
struct Lease {
    conns: Arc<AccountConns>,
    key: String,
    id: String,
    renew: Option<tokio::task::JoinHandle<()>>,
}

impl Lease {
    fn new(conns: &Arc<AccountConns>, key: String) -> Self {
        let id = format!("{:016x}", state_backend::random_u64());
        conns
            .held()
            .entry(key.clone())
            .or_default()
            .insert(id.clone());
        Self {
            conns: Arc::clone(conns),
            key,
            id,
            renew: None,
        }
    }

    /// Stops renewing: true when the lease is still to be given back (it is
    /// listed: shutdown did not take it).
    fn stop(&mut self) -> bool {
        if let Some(renew) = self.renew.take() {
            renew.abort();
        }
        self.conns.holds(&self.key, &self.id)
    }

    /// The swap did not write the lease: nothing to give back.
    fn forget(mut self) {
        self.stop();
        self.conns.unlist(&self.key, &self.id);
    }

    async fn release(mut self) {
        if self.stop() {
            give_back(&self.conns, &self.key, &self.id).await;
        }
    }
}

/// Removes lease `id` from the store, then from `held`.
async fn give_back(conns: &AccountConns, key: &str, id: &str) {
    conns.release(key, &[id]).await;
    conns.unlist(key, id);
}

impl Drop for Lease {
    fn drop(&mut self) {
        if !self.stop() {
            return;
        }
        let (conns, key, id) = (self.conns.clone(), self.key.clone(), self.id.clone());
        state_backend::spawn_background(async move {
            give_back(&conns, &key, &id).await;
        });
    }
}

impl AccountConns {
    pub(crate) fn new(backend: SharedBackend) -> Self {
        Self {
            backend,
            lease_ttl: WS_LEASE_TTL,
            renew_every: WS_LEASE_RENEW,
            held: Mutex::default(),
        }
    }

    fn held(&self) -> std::sync::MutexGuard<'_, HashMap<String, HashSet<String>>> {
        self.held.lock().unwrap_or_else(|e| e.into_inner())
    }

    fn holds(&self, key: &str, id: &str) -> bool {
        self.held().get(key).is_some_and(|ids| ids.contains(id))
    }

    /// Unlists lease `id` of `key`: true when it was listed.
    fn unlist(&self, key: &str, id: &str) -> bool {
        let mut held = self.held();
        let Some(ids) = held.get_mut(key) else {
            return false;
        };
        let was = ids.remove(id);
        if ids.is_empty() {
            held.remove(key);
        }
        was
    }

    /// Takes a slot for `key` unless `limit` leases are already held across
    /// the nodes (None: no cap, nothing shared). Fails when the leases cannot
    /// be read or written.
    #[cfg(test)]
    pub(crate) async fn acquire(
        self: &Arc<Self>,
        key: &str,
        limit: Option<usize>,
    ) -> StateResult<Option<AccountSlot>> {
        let be = self.backend.clone();
        self.acquire_via(&*be, key, limit).await
    }

    /// The shared key `acquire` reads (None: no cap, nothing shared).
    pub(crate) fn prefetch_key(key: &str, limit: Option<usize>) -> Option<String> {
        limit.map(|_| state_backend::scoped_key("ws", key))
    }

    /// `acquire` taking the lease through `be` (a request's prefetched view
    /// of the store); renewals and the release use the store itself.
    pub(crate) async fn acquire_via(
        self: &Arc<Self>,
        be: &dyn StateBackend,
        key: &str,
        limit: Option<usize>,
    ) -> StateResult<Option<AccountSlot>> {
        let Some(limit) = limit else {
            return Ok(Some(AccountSlot { lease: None }));
        };
        // Listed before the swap: an error or a dropped handshake releases
        // it (the store may have run the swap all the same).
        let mut lease = Lease::new(self, state_backend::scoped_key("ws", key));
        let ttl = self.lease_ttl;
        // Idempotent: the table may already hold our id (a replayed swap).
        let taken = state_backend::update(be, &lease.key, Some(ttl), |cur| {
            let now = state_backend::now_ms();
            let mut table = LeaseTable::live(cur, now);
            if table.0.contains_key(&lease.id) {
                return (Next::Keep, true);
            }
            if table.0.len() >= limit {
                return (Next::Keep, false);
            }
            table
                .0
                .insert(lease.id.clone(), now + ttl.as_millis() as u64);
            (table.next(), true)
        })
        .await?;
        if !taken {
            lease.forget();
            return Ok(None);
        }
        lease.renew = Some(tokio::spawn(Self::renew_loop(
            Arc::clone(self),
            lease.key.clone(),
            lease.id.clone(),
            limit,
        )));
        Ok(Some(AccountSlot { lease: Some(lease) }))
    }

    /// Renews the lease `id` every `renew_every` while this node holds it. A
    /// lease that expired meanwhile (the store was down longer than its TTL)
    /// comes back only while the account has room under `limit`: other nodes
    /// may have taken its slot, and the cap holds over this connection.
    async fn renew_loop(self: Arc<Self>, key: String, id: String, limit: usize) {
        loop {
            tokio::time::sleep(self.renew_every).await;
            let ttl = self.lease_ttl;
            // Idempotent; a lease given back meanwhile (shutdown) stays out.
            let res = state_backend::update(&*self.backend, &key, Some(ttl), |cur| {
                let now = state_backend::now_ms();
                let mut table = LeaseTable::live(cur, now);
                let own = table.0.contains_key(&id);
                if !self.holds(&key, &id) || (!own && table.0.len() >= limit) {
                    return (Next::Keep, ());
                }
                table.0.insert(id.clone(), now + ttl.as_millis() as u64);
                (table.next(), ())
            })
            .await;
            if let Err(e) = res {
                state_backend::warn_limited("websocket lease not updated", &e);
            }
        }
    }

    /// Removes leases `ids` from `key` in one swap (idempotent).
    async fn release(&self, key: &str, ids: &[&str]) {
        let res = state_backend::update(&*self.backend, key, Some(self.lease_ttl), |cur| {
            let mut table = LeaseTable::live(cur, state_backend::now_ms());
            let before = table.0.len();
            table.0.retain(|id, _| !ids.contains(&id.as_str()));
            if table.0.len() == before {
                return (Next::Keep, ());
            }
            (table.next(), ())
        })
        .await;
        if let Err(e) = res {
            state_backend::warn_limited("websocket lease not updated", &e);
        }
    }

    /// Gives back every lease this node holds, one swap per account, all at
    /// once and within `within` (shutdown: the process exits next, and
    /// leases not given back expire on their own). Relays still running
    /// keep their connection but no longer renew or release a lease.
    pub(crate) async fn return_all(&self, within: Duration) {
        let held = std::mem::take(&mut *self.held());
        let returns = held.iter().map(|(key, ids)| {
            let ids: Vec<&str> = ids.iter().map(String::as_str).collect();
            async move { self.release(key, &ids).await }
        });
        let all = futures_util::future::join_all(returns);
        if tokio::time::timeout(within, all).await.is_err() {
            eprintln!(
                "sub2api-codex-cli: warning: websocket leases not returned within {within:?}; they expire on their own"
            );
        }
    }

    #[cfg(test)]
    pub(crate) async fn open(&self, key: &str) -> usize {
        let raw = state_backend::get(&*self.backend, &state_backend::scoped_key("ws", key))
            .await
            .unwrap();
        LeaseTable::live(raw.as_deref(), state_backend::now_ms())
            .0
            .len()
    }
}

impl AccountSlot {
    /// Gives the lease back (the relay ended).
    pub(crate) async fn release(mut self) {
        if let Some(lease) = self.lease.take() {
            lease.release().await;
        }
    }
}

/// Async network I/O under the WebSocket (direct TCP, proxy tunnel or TLS to an
/// HTTPS proxy).
pub(crate) trait AsyncIo: AsyncRead + AsyncWrite + Send + Unpin {}
impl<T> AsyncIo for T where T: AsyncRead + AsyncWrite + Send + Unpin {}

pub(crate) type UpstreamSocket = WebSocketStream<MaybeTlsStream<Box<dyn AsyncIo>>>;

/// Insertion order of the official Responses WebSocket handshake headers.
///
/// Groups, as codex-rs builds them:
/// 1. provider headers (`model-provider-info/src/lib.rs:604-621`, workspace
///    routing, `with_default_stream_exclusions`);
/// 2. `build_websocket_headers` + `connect_websocket` extras
///    (`core/src/client.rs:1609-1641,1723-1760`): unknown headers keep their
///    relative order at the end of this group;
/// 3. `default_headers()` filled only when vacant
///    (`login/src/auth/default_client.rs:493-506`);
/// 4. auth (`model-provider/src/bearer_auth_provider.rs:35-50`);
/// 5. `cookie` from the cookie store (`websocket-client/src/lib.rs:221-226`).
pub(crate) const WS_HEADER_ORDER: &[&str] = &[
    // 1
    "version",
    "openai-organization",
    "openai-project",
    "x-openai-account-routing-override",
    "x-codex-exclude-stream-fields",
    // 2
    "x-codex-exclude",
    "x-codex-beta-features",
    "x-client-request-id",
    "session-id",
    "thread-id",
    "x-codex-window-id",
    "x-codex-turn-metadata",
    "x-codex-parent-thread-id",
    "x-openai-subagent",
    "x-openai-memgen-request",
    "x-codex-routing-hint",
    "x-oai-attestation",
    "openai-beta",
    "x-responsesapi-include-timing-metrics",
    "x-codex-guardian",
    "x-codex-installation-id",
    "traceparent",
    "tracestate",
    // 3
    "originator",
    "user-agent",
    "x-openai-internal-codex-residency",
    // 4
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
];
/// Unknown headers go right after this entry (end of group 2).
const WS_UNKNOWN_AFTER: &str = "tracestate";

/// Headers the WebSocket transport owns or the official handshake never sends.
fn is_dropped_ws_header(name: &str) -> bool {
    matches!(
        name,
        "host"
            | "connection"
            | "upgrade"
            | "content-length"
            | "transfer-encoding"
            | "keep-alive"
            | "te"
            | "trailer"
            | "proxy-connection"
            | "proxy-authorization"
            | "cookie"
            | X_CODEX_TURN_STATE_HEADER
    ) || name.starts_with("sec-websocket-")
        || name.starts_with("x-sub2api-")
}

/// Orders `headers` by `order`; names missing from `order` keep their relative
/// order right after `unknown_after`. Values of one name stay in input order.
pub(crate) fn order_headers(
    headers: &HeaderMap,
    order: &[&str],
    unknown_after: &str,
) -> Vec<(HeaderName, HeaderValue)> {
    let unknown_rank = order
        .iter()
        .position(|n| *n == unknown_after)
        .map_or(order.len(), |i| i + 1);
    let mut ranked: Vec<(usize, usize, HeaderName, HeaderValue)> = headers
        .iter()
        .enumerate()
        .map(|(seq, (name, value))| {
            let rank =
                order
                    .iter()
                    .position(|n| *n == name.as_str())
                    .map_or(unknown_rank * 2 + 1, |i| {
                        if i < unknown_rank {
                            i * 2
                        } else {
                            i * 2 + 2
                        }
                    });
            (rank, seq, name.clone(), value.clone())
        })
        .collect();
    ranked.sort_by_key(|(rank, seq, _, _)| (*rank, *seq));
    ranked.into_iter().map(|(_, _, n, v)| (n, v)).collect()
}

/// Builds the handshake headers in the official insertion order, cookie last.
pub(crate) fn build_handshake_headers(
    headers: &HeaderMap,
    cookie: Option<HeaderValue>,
) -> HeaderMap {
    let mut out = HeaderMap::with_capacity(headers.len() + 1);
    for (name, value) in order_headers(headers, WS_HEADER_ORDER, WS_UNKNOWN_AFTER) {
        if is_dropped_ws_header(name.as_str()) {
            continue;
        }
        out.append(name, value);
    }
    if let Some(cookie) = cookie {
        out.insert(header::COOKIE, cookie);
    }
    out
}

/// `responses_websocket.rs` `websocket_config`: defaults plus
/// `DeflateConfig::default()`.
pub(crate) fn websocket_config() -> WebSocketConfig {
    let mut extensions = ExtensionsConfig::default();
    extensions.permessage_deflate = Some(DeflateConfig::default());
    let mut config = WebSocketConfig::default();
    config.extensions = extensions;
    config
}

/// `http-client/src/custom_ca.rs` `build_rustls_client_config`: native roots
/// plus the custom CA, no client auth, every other field at its default (no
/// ALPN, SNI on, no early data). Built per connection.
pub(crate) fn build_rustls_client_config() -> Arc<ClientConfig> {
    ensure_rustls_crypto_provider();
    let mut roots = RootCertStore::empty();
    let native = rustls_native_certs::load_native_certs();
    let _ = roots.add_parsable_certificates(native.certs);
    for der in cached_custom_ca().ders.iter() {
        let _ = roots.add(der.clone());
    }
    Arc::new(
        ClientConfig::builder()
            .with_root_certificates(roots)
            .with_no_client_auth(),
    )
}

/// Pieces of a `/ws` bridge request the relay needs after the handshake.
pub(crate) struct PreparedUpstream {
    pub url: Url,
    pub scope: String,
    pub proxy: Option<String>,
    /// Plugin headers after the pool config was taken out and before pooling.
    pub logical_headers: HeaderMap,
    pub pool_cfg: SessionPoolConfig,
    /// Per-account cap on concurrent upstream WebSockets (plugin setting
    /// `ws_max_connections`, internal handshake header, never sent upstream).
    pub max_conns: Option<usize>,
    /// The account the cap counts against: the core's cookie scope when given.
    pub account_key: String,
}

pub(crate) fn prepare(spec: &HttpRequestSpec) -> Result<PreparedUpstream, String> {
    let url = Url::parse(&spec.url).map_err(|e| format!("invalid URL: {e}"))?;
    if !matches!(url.scheme(), "wss" | "ws") {
        return Err(format!("unsupported WebSocket scheme {}", url.scheme()));
    }
    if url.scheme() == "ws" && !spec.allow_private {
        return Err("plain ws:// upstreams are only allowed for private test targets".into());
    }
    validate_url_policy(&url, spec.allow_private, false)?;
    let proxy = match spec
        .proxy
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
    {
        Some(raw) => Some(normalize_proxy_url(
            raw,
            spec.allow_private,
            spec.allow_private_proxy,
        )?),
        None => None,
    };
    let scope = resolve_account_scope(
        spec.cookie_scope.as_deref(),
        proxy.as_deref(),
        &spec.headers,
    );
    let mut logical_headers = HeaderMap::with_capacity(spec.headers.len());
    for (name, value) in &spec.headers {
        let hn = HeaderName::from_bytes(name.trim().as_bytes())
            .map_err(|e| format!("invalid header name {name:?}: {e}"))?;
        let hv = HeaderValue::from_str(value)
            .map_err(|e| format!("invalid header value for {name:?}: {e}"))?;
        logical_headers.append(hn, hv);
    }
    let pool_cfg = SessionPoolConfig::take_from_headers(&mut logical_headers);
    let max_conns = logical_headers
        .remove(WS_MAX_CONNS_HEADER)
        .and_then(|v| v.to_str().ok().and_then(|s| s.trim().parse::<usize>().ok()))
        .filter(|n| *n > 0)
        .map(|n| n.min(MAX_WS_CONNS_PER_ACCOUNT));
    let account_key = spec
        .cookie_scope
        .as_deref()
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map_or_else(|| scope.clone(), str::to_string);
    Ok(PreparedUpstream {
        url,
        scope,
        proxy,
        logical_headers,
        pool_cfg,
        max_conns,
        account_key,
    })
}

/// The URL the cookie store keys on (`wss` is stored as `https`).
pub(crate) fn cookie_url(url: &Url) -> Url {
    let mut u = url.clone();
    let scheme = match url.scheme() {
        "wss" => "https",
        "ws" => "http",
        other => other,
    };
    let _ = u.set_scheme(scheme);
    u
}

pub(crate) enum ConnectOutcome {
    Connected {
        socket: Box<UpstreamSocket>,
        meta: HttpResponseMeta,
        headers: HeaderMap,
    },
    Rejected {
        meta: HttpResponseMeta,
        body: Vec<u8>,
    },
}

/// Dials the upstream with `handshake_headers` (already pooled) and stores the
/// upgrade response cookies (accepted and rejected) in the account jar.
#[cfg(test)]
pub(crate) async fn connect(
    prepared: &PreparedUpstream,
    handshake_headers: &HeaderMap,
    spec: &HttpRequestSpec,
    cookies: &Arc<ChatGptCookieStore>,
) -> Result<ConnectOutcome, ExecError> {
    let shared = cookies.shared().clone();
    connect_via(&*shared, prepared, handshake_headers, spec, cookies).await
}

/// `connect` reading the cookie jar through `state` (the handshake's
/// prefetched view of the store).
pub(crate) async fn connect_via(
    state: &dyn StateBackend,
    prepared: &PreparedUpstream,
    handshake_headers: &HeaderMap,
    spec: &HttpRequestSpec,
    cookies: &Arc<ChatGptCookieStore>,
) -> Result<ConnectOutcome, ExecError> {
    let jar_url = cookie_url(&prepared.url);
    let existing_cookie = handshake_headers
        .get_all(header::COOKIE)
        .iter()
        .filter_map(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .collect::<Vec<_>>()
        .join("; ");
    let existing_cookie = (!existing_cookie.is_empty()).then_some(existing_cookie);
    let cookie = if spec.ephemeral {
        existing_cookie
            .as_deref()
            .and_then(|s| HeaderValue::from_str(s).ok())
    } else {
        cookies
            .merged_cookie_header_via(state, &prepared.scope, &jar_url, existing_cookie.as_deref())
            .await?
    };
    let headers = build_handshake_headers(handshake_headers, cookie);

    let mut request = prepared
        .url
        .as_str()
        .into_client_request()
        .map_err(|e| format!("build websocket request: {e}"))?;
    request.headers_mut().extend(headers);

    let dial = dial(
        request,
        prepared.proxy.as_deref(),
        spec.allow_private,
        spec.allow_private_proxy,
    );
    let result = match tokio::time::timeout(HANDSHAKE_TIMEOUT, dial).await {
        Ok(r) => r,
        Err(_) => {
            return Err(ExecError::Other(
                "connect failed: websocket handshake timed out".to_string(),
            ))
        }
    };
    match result {
        Ok((socket, response)) => {
            if !spec.ephemeral {
                record_cookies(
                    cookies,
                    &prepared.scope,
                    &jar_url,
                    response.headers(),
                    false,
                );
            }
            let meta = HttpResponseMeta {
                status: response.status().as_u16(),
                version: format!("{:?}", response.version()),
                headers: response_headers_vec(response.headers()),
            };
            Ok(ConnectOutcome::Connected {
                socket: Box::new(socket),
                meta,
                headers: response.headers().clone(),
            })
        }
        Err(WsError::Http(response)) => {
            if !spec.ephemeral {
                let evict = rejection_evicts_routing_affinity(response.status());
                record_cookies(
                    cookies,
                    &prepared.scope,
                    &jar_url,
                    response.headers(),
                    evict,
                );
            }
            let meta = HttpResponseMeta {
                status: response.status().as_u16(),
                version: format!("{:?}", response.version()),
                headers: response_headers_vec(response.headers()),
            };
            let body = response.into_body().unwrap_or_default();
            Ok(ConnectOutcome::Rejected { meta, body })
        }
        Err(err) => Err(ExecError::Other(format_ws_error(&err))),
    }
}

/// Whether a rejected upgrade drops the routing cookies (`__oailb`, `__cflb`,
/// the sticky eviction of an overloaded replica). Not for 426: the official
/// client falls back to HTTP on it and keeps sending both cookies (golden
/// codex-0.178.0/codex-tui/http-*).
fn rejection_evicts_routing_affinity(status: http::StatusCode) -> bool {
    status != http::StatusCode::UPGRADE_REQUIRED
}

/// Stores the upgrade response's cookies off the handshake path (and, when
/// `evict`, drops the routing cookies).
fn record_cookies(
    cookies: &Arc<ChatGptCookieStore>,
    scope: &str,
    jar_url: &Url,
    headers: &HeaderMap,
    evict: bool,
) {
    let (cookies, scope, url, headers) = (
        Arc::clone(cookies),
        scope.to_string(),
        jar_url.clone(),
        headers.clone(),
    );
    state_backend::spawn_background(async move {
        cookies.record_header_map(&scope, &url, &headers).await;
        if evict {
            cookies.evict_routing_affinity(&scope).await;
        }
    });
}

/// Prefixes transport failures before the upgrade was written with
/// `"connect failed: "` (the core's pre-write classification, like HTTP).
fn format_ws_error(err: &WsError) -> String {
    match err {
        WsError::Io(_) | WsError::Tls(_) | WsError::Url(_) => format!("connect failed: {err}"),
        other => format!("websocket handshake failed: {other}"),
    }
}

/// `websocket-client/src/dialer.rs` `connect` for an explicit route: direct
/// (happy eyeballs, no TCP_NODELAY) or through an http / https / socks5(h)
/// proxy (tunnel via the fork's `connect_via_proxy`), then rustls and the
/// upgrade on the same stream.
async fn dial(
    request: http::Request<()>,
    proxy: Option<&str>,
    allow_private: bool,
    allow_private_proxy: bool,
) -> Result<
    (
        UpstreamSocket,
        tokio_tungstenite::tungstenite::handshake::client::Response,
    ),
    WsError,
> {
    let host = request
        .uri()
        .host()
        .ok_or(WsError::Url(
            tokio_tungstenite::tungstenite::error::UrlError::NoHostName,
        ))?
        .to_string();
    let port = request
        .uri()
        .port_u16()
        .or_else(|| match request.uri().scheme_str() {
            Some("ws") => Some(80),
            Some("wss") => Some(443),
            _ => None,
        })
        .ok_or(WsError::Url(
            tokio_tungstenite::tungstenite::error::UrlError::UnsupportedUrlScheme,
        ))?;
    let tls_config = build_rustls_client_config();

    let stream: Box<dyn AsyncIo> = match proxy {
        None => {
            let addrs = resolve_guarded(&host, port, allow_private).await?;
            Box::new(connect_happy_eyeballs(addrs, TcpStream::connect).await?)
        }
        Some(raw) => {
            let endpoint = ProxyEndpoint::parse(raw)?;
            let addrs = resolve_guarded(
                &endpoint.config.host,
                endpoint.config.port,
                allow_private || allow_private_proxy,
            )
            .await?;
            let tcp = connect_happy_eyeballs(addrs, TcpStream::connect).await?;
            let stream: Box<dyn AsyncIo> = if endpoint.tls {
                let server_name =
                    ServerName::try_from(endpoint.config.host.clone()).map_err(|_| {
                        WsError::Tls(
                            tokio_tungstenite::tungstenite::error::TlsError::InvalidDnsName,
                        )
                    })?;
                let tls = TlsConnector::from(Arc::clone(&tls_config))
                    .connect(server_name, tcp)
                    .await
                    .map_err(WsError::Io)?;
                Box::new(tls)
            } else {
                Box::new(tcp)
            };
            tunnel(
                stream,
                &endpoint.config,
                host.trim_start_matches('[').trim_end_matches(']'),
                port,
            )
            .await?
        }
    };

    client_async_tls_with_config(
        request,
        stream,
        Some(websocket_config()),
        Some(Connector::Rustls(tls_config)),
    )
    .await
}

/// Opens the proxy tunnel with the fork's `connect_via_proxy`, each proxy
/// message going out in a single write.
///
/// The fork writes the SOCKS5 greeting as two `write_all`s (`[05, n]`, then
/// the methods) on an unbuffered stream, i.e. two TCP segments, and proxies
/// that read the greeting once (Decodo) drop the connection ("early eof").
/// Every message the fork sends (greeting, username/password, CONNECT, the
/// HTTP CONNECT request) is complete before its `flush`, so a `BufWriter`
/// turns each into one write; the buffer is empty again when the tunnel is
/// up and the raw stream goes on to TLS and the upgrade. Only the hop to the
/// proxy changes: the upstream still sees the official TLS and frame layer.
pub(crate) async fn tunnel<S>(
    stream: S,
    config: &ProxyConfig,
    host: &str,
    port: u16,
) -> Result<S, WsError>
where
    S: AsyncRead + AsyncWrite + Unpin,
{
    let buffered = tokio_tungstenite::proxy::connect_via_proxy(
        tokio::io::BufWriter::new(stream),
        config,
        host,
        port,
    )
    .await?;
    debug_assert!(buffered.buffer().is_empty());
    Ok(buffered.into_inner())
}

/// `dialer.rs` `ProxyEndpoint`: an `https://` proxy is reached over TLS and
/// then spoken to like an `http://` one.
#[derive(Debug, PartialEq, Eq)]
pub(crate) struct ProxyEndpoint {
    pub config: ProxyConfig,
    pub tls: bool,
}

impl ProxyEndpoint {
    pub(crate) fn parse(raw: &str) -> Result<Self, WsError> {
        let invalid = || {
            WsError::Url(
                tokio_tungstenite::tungstenite::error::UrlError::InvalidProxyConfig(
                    "<redacted>".to_string(),
                ),
            )
        };
        let mut parsed = Url::parse(raw).map_err(|_| invalid())?;
        let tls = parsed.scheme() == "https";
        if tls {
            let port = parsed.port_or_known_default().ok_or_else(invalid)?;
            parsed.set_scheme("http").map_err(|_| invalid())?;
            parsed.set_port(Some(port)).map_err(|_| invalid())?;
        }
        let config = ProxyConfig::parse(parsed.as_str()).map_err(|_| invalid())?;
        Ok(Self { config, tls })
    }
}

/// Resolves `host` locally (`tokio::net::lookup_host`, like the official
/// dialer) and refuses non-public addresses unless allowed.
async fn resolve_guarded(
    host: &str,
    port: u16,
    allow_private: bool,
) -> Result<Vec<SocketAddr>, WsError> {
    let clean = host
        .trim_start_matches('[')
        .trim_end_matches(']')
        .trim_end_matches('.');
    let denied = || {
        WsError::Io(io::Error::new(
            io::ErrorKind::PermissionDenied,
            "private or non-public upstream address is not allowed",
        ))
    };
    if let Ok(ip) = clean.parse::<IpAddr>() {
        if !allow_private && !is_public_ip(ip) {
            return Err(denied());
        }
        return Ok(vec![SocketAddr::new(ip, port)]);
    }
    if !allow_private && is_blocked_hostname(&clean.to_ascii_lowercase()) {
        return Err(denied());
    }
    let addrs: Vec<SocketAddr> = tokio::net::lookup_host((clean, port))
        .await
        .map_err(WsError::Io)?
        .collect();
    if !allow_private && addrs.iter().any(|sa| !is_public_ip(sa.ip())) {
        return Err(denied());
    }
    Ok(addrs)
}

/// `dialer.rs` `connect_happy_eyeballs`: first address immediately, then the
/// next one (alternating families) every 250 ms or right after a failure.
pub(crate) async fn connect_happy_eyeballs<T, F, Fut>(
    addresses: Vec<SocketAddr>,
    mut connect: F,
) -> io::Result<T>
where
    F: FnMut(SocketAddr) -> Fut,
    Fut: Future<Output = io::Result<T>>,
{
    let mut addresses = addresses.into_iter();
    let Some(first_address) = addresses.next() else {
        return Err(io::Error::new(
            io::ErrorKind::InvalidInput,
            "could not resolve to any address",
        ));
    };

    let first_is_ipv4 = first_address.is_ipv4();
    let mut preferred = VecDeque::new();
    let mut alternate = VecDeque::new();
    for address in addresses {
        if address.is_ipv4() == first_is_ipv4 {
            preferred.push_back(address);
        } else {
            alternate.push_back(address);
        }
    }
    let mut addresses = VecDeque::new();
    while !preferred.is_empty() || !alternate.is_empty() {
        if let Some(address) = alternate.pop_front() {
            addresses.push_back(address);
        }
        if let Some(address) = preferred.pop_front() {
            addresses.push_back(address);
        }
    }

    let mut attempts = FuturesUnordered::new();
    attempts.push(connect(first_address));
    let mut next_attempt_at = Instant::now() + HAPPY_EYEBALLS_DELAY;
    let mut last_error = None;

    loop {
        if addresses.is_empty() {
            match attempts.next().await {
                Some(Ok(stream)) => return Ok(stream),
                Some(Err(error)) => {
                    if attempts.is_empty() {
                        return Err(error);
                    }
                    last_error = Some(error);
                }
                None => {
                    return Err(last_error.unwrap_or_else(|| {
                        io::Error::other("connection attempts ended without an error")
                    }));
                }
            }
            continue;
        }

        tokio::select! {
            result = attempts.next() => {
                match result {
                    Some(Ok(stream)) => return Ok(stream),
                    Some(Err(error)) => {
                        last_error = Some(error);
                        if let Some(address) = addresses.pop_front() {
                            attempts.push(connect(address));
                        }
                        next_attempt_at = Instant::now() + HAPPY_EYEBALLS_DELAY;
                    }
                    None => {
                        if let Some(address) = addresses.pop_front() {
                            attempts.push(connect(address));
                        }
                        next_attempt_at = Instant::now() + HAPPY_EYEBALLS_DELAY;
                    }
                }
            }
            _ = sleep_until(next_attempt_at) => {
                if let Some(address) = addresses.pop_front() {
                    attempts.push(connect(address));
                }
                next_attempt_at = Instant::now() + HAPPY_EYEBALLS_DELAY;
            }
        }
    }
}

/// Reads `x-codex-websocket-max-message-bytes` from the 101 response.
pub(crate) fn max_message_bytes(headers: &HeaderMap) -> Option<usize> {
    headers
        .get(X_CODEX_WEBSOCKET_MAX_MESSAGE_BYTES_HEADER)
        .and_then(|v| v.to_str().ok())
        .and_then(|v| v.trim().parse::<usize>().ok())
}

/// Reads `x-codex-turn-state` from the 101 response.
pub(crate) fn handshake_turn_state(headers: &HeaderMap) -> Option<String> {
    headers
        .get(X_CODEX_TURN_STATE_HEADER)
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_string)
}

#[cfg(test)]
mod tests {
    use super::*;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    use tokio::net::TcpListener;

    /// A typical ChatGPT CLI handshake header set, deliberately shuffled (the
    /// core hands them over in arbitrary order).
    fn typical_headers(with_cookie: bool) -> Vec<(String, String)> {
        let mut h: Vec<(&str, &str)> = vec![
            ("openai-beta", "responses_websockets=2026-02-06"),
            ("authorization", "Bearer tok"),
            ("x-codex-turn-metadata", "{\"turn_id\":\"t\"}"),
            (
                "user-agent",
                "codex_cli_rs/0.178.0 (Linux 6.1; x86_64) xterm",
            ),
            ("x-codex-installation-id", "inst-1"),
            ("x-codex-routing-hint", "model=gpt-6"),
            ("thread-id", "th"),
            ("chatgpt-account-id", "acct"),
            ("x-codex-exclude", "tools,usage.attribution"),
            ("session-id", "se"),
            ("originator", "codex_cli_rs"),
            ("x-codex-beta-features", "remote_compaction_v2"),
            ("version", "0.178.0"),
            ("x-client-request-id", "th"),
            ("x-codex-window-id", "th:0"),
            (
                "x-codex-exclude-stream-fields",
                "delta.sequence_number,reasoning.added.encrypted_content",
            ),
            // Dropped: transport-owned, internal or never sent at handshake.
            ("x-codex-turn-state", "stale"),
            ("sec-websocket-protocol", "x"),
            ("host", "evil"),
            ("x-sub2api-codex-pool-size", "0"),
            ("x-sub2api-codex-ws-max-conns", "8"),
        ];
        if with_cookie {
            h.insert(3, ("cookie", "__cf_bm=abc"));
        }
        h.into_iter()
            .map(|(k, v)| (k.to_string(), v.to_string()))
            .collect()
    }

    fn spec_for(
        url: &str,
        headers: Vec<(String, String)>,
        proxy: Option<String>,
    ) -> HttpRequestSpec {
        HttpRequestSpec {
            method: "GET".into(),
            url: url.into(),
            headers,
            proxy,
            follow_redirects: false,
            allow_private: true,
            allow_private_proxy: true,
            compress_zstd: false,
            cookie_scope: Some("account:1".into()),
            ephemeral: false,
            from_bridge: true,
        }
    }

    async fn read_head<S: AsyncRead + Unpin>(s: &mut S) -> Vec<u8> {
        let mut buf = Vec::new();
        let mut byte = [0u8; 1];
        while !buf.ends_with(b"\r\n\r\n") {
            if s.read(&mut byte).await.unwrap() == 0 {
                break;
            }
            buf.push(byte[0]);
        }
        buf
    }

    /// Serves one connection: records the upgrade request and answers 426 with
    /// a body (a rejected upgrade).
    async fn capture_server() -> (SocketAddr, tokio::task::JoinHandle<String>) {
        let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = l.local_addr().unwrap();
        let h = tokio::spawn(async move {
            let (mut s, _) = l.accept().await.unwrap();
            let head = read_head(&mut s).await;
            s.write_all(
                b"HTTP/1.1 426 Upgrade Required\r\nx-test: 1\r\nContent-Length: 4\r\n\r\nnope",
            )
            .await
            .unwrap();
            let _ = s.shutdown().await;
            String::from_utf8(head).unwrap()
        });
        (addr, h)
    }

    async fn wire_names(with_cookie: bool) -> (Vec<String>, String) {
        let (addr, server) = capture_server().await;
        let spec = spec_for(
            &format!("ws://{addr}/backend-api/codex/responses"),
            typical_headers(with_cookie),
            None,
        );
        let prepared = prepare(&spec).unwrap();
        let store = Arc::new(ChatGptCookieStore::new());
        let outcome = connect(&prepared, &prepared.logical_headers, &spec, &store)
            .await
            .unwrap();
        match outcome {
            ConnectOutcome::Rejected { meta, body } => {
                assert_eq!(meta.status, 426);
                assert_eq!(body, b"nope");
                assert!(meta.headers.iter().any(|(k, v)| k == "x-test" && v == "1"));
            }
            ConnectOutcome::Connected { .. } => panic!("expected a rejected upgrade"),
        }
        let head = server.await.unwrap();
        let mut lines = head.split("\r\n");
        let request_line = lines.next().unwrap().to_string();
        let names = lines
            .filter(|l| !l.is_empty())
            .map(|l| l.split(':').next().unwrap().to_string())
            .collect();
        (names, format!("{request_line}\n{head}"))
    }

    /// Design §2.2 "典型场景线上顺序": tungstenite writes the five transport
    /// headers first, its `swap_remove`s move the last five inserted headers
    /// (reversed) to the front, and `sec-websocket-extensions` goes last.
    #[tokio::test]
    async fn handshake_wire_order_matches_the_official_client() {
        let (names, raw) = wire_names(true).await;
        assert!(
            raw.starts_with("GET /backend-api/codex/responses HTTP/1.1\n"),
            "{raw}"
        );
        assert_eq!(
            names,
            [
                "Host",
                "Connection",
                "Upgrade",
                "Sec-WebSocket-Version",
                "Sec-WebSocket-Key",
                "cookie",
                "chatgpt-account-id",
                "authorization",
                "user-agent",
                "originator",
                "version",
                "x-codex-exclude-stream-fields",
                "x-codex-exclude",
                "x-codex-beta-features",
                "x-client-request-id",
                "session-id",
                "thread-id",
                "x-codex-window-id",
                "x-codex-turn-metadata",
                "x-codex-routing-hint",
                "openai-beta",
                "x-codex-installation-id",
                "sec-websocket-extensions",
            ]
        );
        assert!(raw.contains(
            "\r\nConnection: Upgrade\r\nUpgrade: websocket\r\nSec-WebSocket-Version: 13\r\n"
        ));
        assert!(raw.contains(
            "\r\nsec-websocket-extensions: permessage-deflate; client_max_window_bits\r\n"
        ));
        assert!(raw.contains("\r\ncookie: __cf_bm=abc\r\n"));
        assert!(!raw.contains("x-codex-turn-state") && !raw.contains("evil"));
        assert!(
            !raw.contains("x-sub2api")
                && !raw.to_ascii_lowercase().contains("sec-websocket-protocol")
        );
        assert!(!raw.to_ascii_lowercase().contains("user-agent: tungstenite"));
    }

    #[tokio::test]
    async fn handshake_wire_order_without_cookie() {
        let (names, _) = wire_names(false).await;
        assert_eq!(
            &names[5..11],
            [
                "chatgpt-account-id",
                "authorization",
                "user-agent",
                "originator",
                "x-codex-installation-id",
                "version",
            ]
        );
        assert_eq!(
            names.last().map(String::as_str),
            Some("sec-websocket-extensions")
        );
    }

    #[test]
    fn insertion_order_table_matches_design() {
        let mut map = HeaderMap::new();
        for (k, v) in typical_headers(false) {
            map.append(
                HeaderName::from_bytes(k.as_bytes()).unwrap(),
                HeaderValue::from_str(&v).unwrap(),
            );
        }
        map.append("x-unknown-a", HeaderValue::from_static("1"));
        map.append("x-openai-fedramp", HeaderValue::from_static("true"));
        map.append("x-unknown-b", HeaderValue::from_static("2"));
        let built = build_handshake_headers(&map, Some(HeaderValue::from_static("c=1")));
        let names: Vec<&str> = built.keys().map(HeaderName::as_str).collect();
        assert_eq!(
            names,
            [
                "version",
                "x-codex-exclude-stream-fields",
                "x-codex-exclude",
                "x-codex-beta-features",
                "x-client-request-id",
                "session-id",
                "thread-id",
                "x-codex-window-id",
                "x-codex-turn-metadata",
                "x-codex-routing-hint",
                "openai-beta",
                "x-codex-installation-id",
                "x-unknown-a",
                "x-unknown-b",
                "originator",
                "user-agent",
                "authorization",
                "chatgpt-account-id",
                "x-openai-fedramp",
                "cookie",
            ]
        );
    }

    #[tokio::test]
    async fn cookie_jar_is_shared_with_http_and_keyed_by_https_url() {
        let url = Url::parse("wss://chatgpt.com/backend-api/codex/responses").unwrap();
        let jar_url = cookie_url(&url);
        assert_eq!(jar_url.scheme(), "https");
        assert!(ChatGptCookieStore::is_trusted_chatgpt_url(&jar_url));
        let store = ChatGptCookieStore::new();
        let mut h = HeaderMap::new();
        h.append(
            header::SET_COOKIE,
            HeaderValue::from_static("__cf_bm=v1; Path=/; Secure"),
        );
        h.append(
            header::SET_COOKIE,
            HeaderValue::from_static("tracking=x; Path=/"),
        );
        store.record_header_map("scope-a", &jar_url, &h).await;
        // The same jar an HTTP request to chatgpt.com reads.
        let https = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();
        let got = store
            .merged_cookie_header_for_url("scope-a", &https, None)
            .await
            .unwrap()
            .unwrap();
        assert_eq!(got, "__cf_bm=v1");
        assert!(store
            .merged_cookie_header_for_url("scope-b", &https, None)
            .await
            .unwrap()
            .is_none());
    }

    /// A 426 (the official client's HTTP fallback) keeps the routing cookies
    /// for the fallback POSTs (golden codex-0.178.0/codex-tui/http-*); a 529
    /// or other rejection still drops `__oailb` and keeps `__cf_bm` warm.
    #[tokio::test]
    async fn rejected_upgrade_evicts_routing_cookies_except_on_426() {
        let url = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();
        let mut headers = HeaderMap::new();
        headers.append(
            header::SET_COOKIE,
            HeaderValue::from_static("__cf_bm=bm; Path=/"),
        );
        headers.append(
            header::SET_COOKIE,
            HeaderValue::from_static("__oailb=lb; Path=/"),
        );
        for (status, want) in [
            (426u16, "__cf_bm=bm; __oailb=lb"),
            (529, "__cf_bm=bm"),
            (403, "__cf_bm=bm"),
        ] {
            let cookies = Arc::new(ChatGptCookieStore::new());
            let scope = format!("account:{status}|proxy:direct|id:none");
            let evict =
                rejection_evicts_routing_affinity(http::StatusCode::from_u16(status).unwrap());
            record_cookies(&cookies, &scope, &url, &headers, evict);
            let deadline = Instant::now() + Duration::from_secs(5);
            loop {
                let got = cookies.cookie_header_for_url(&scope, &url).await;
                let got = got.as_ref().map(|v| v.to_str().unwrap().to_string());
                if got.as_deref() == Some(want) {
                    break;
                }
                assert!(
                    Instant::now() < deadline,
                    "status {status}: cookie header {got:?}, want {want}"
                );
                tokio::time::sleep(Duration::from_millis(10)).await;
            }
            // The eviction runs right after the store: settle, then check again.
            tokio::time::sleep(Duration::from_millis(100)).await;
            let got = cookies.cookie_header_for_url(&scope, &url).await;
            assert_eq!(
                got.as_ref().map(|v| v.to_str().unwrap()),
                Some(want),
                "status {status}"
            );
        }
    }

    #[test]
    fn proxy_endpoint_parsing_follows_the_official_dialer() {
        let p = ProxyEndpoint::parse("https://u:p@proxy.example").unwrap();
        assert!(p.tls);
        assert_eq!(p.config.port, 443);
        assert_eq!(p.config.host, "proxy.example");
        let p = ProxyEndpoint::parse("http://proxy.example:3128").unwrap();
        assert!(!p.tls);
        assert_eq!(p.config.authority(), "proxy.example:3128");
        assert!(ProxyEndpoint::parse("socks5h://127.0.0.1:1080").is_ok());
        assert!(ProxyEndpoint::parse("ftp://x").is_err());
    }

    #[tokio::test]
    async fn http_connect_proxy_sends_no_user_agent() {
        let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
        let proxy_addr = l.local_addr().unwrap();
        let server = tokio::spawn(async move {
            let (mut s, _) = l.accept().await.unwrap();
            let connect = read_head(&mut s).await;
            s.write_all(b"HTTP/1.1 200 Connection established\r\n\r\n")
                .await
                .unwrap();
            let upgrade = read_head(&mut s).await;
            s.write_all(b"HTTP/1.1 403 Forbidden\r\nContent-Length: 0\r\n\r\n")
                .await
                .unwrap();
            (
                String::from_utf8(connect).unwrap(),
                String::from_utf8(upgrade).unwrap(),
            )
        });
        let spec = spec_for(
            "ws://upstream.test:8443/backend-api/codex/responses",
            vec![("authorization".into(), "Bearer t".into())],
            Some(format!("http://user:pass@{proxy_addr}")),
        );
        let prepared = prepare(&spec).unwrap();
        let out = connect(
            &prepared,
            &prepared.logical_headers,
            &spec,
            &Arc::new(ChatGptCookieStore::new()),
        )
        .await
        .unwrap();
        assert!(matches!(out, ConnectOutcome::Rejected { ref meta, .. } if meta.status == 403));
        let (connect_req, upgrade) = server.await.unwrap();
        assert_eq!(
            connect_req,
            "CONNECT upstream.test:8443 HTTP/1.1\r\nHost: upstream.test:8443\r\nProxy-Connection: Keep-Alive\r\nProxy-Authorization: Basic dXNlcjpwYXNz\r\n\r\n"
        );
        assert!(upgrade.starts_with(
            "GET /backend-api/codex/responses HTTP/1.1\r\nHost: upstream.test:8443\r\n"
        ));
    }

    #[tokio::test]
    async fn socks5_proxy_resolves_the_target_remotely() {
        for scheme in ["socks5", "socks5h"] {
            let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
            let proxy_addr = l.local_addr().unwrap();
            let server = tokio::spawn(async move {
                let (mut s, _) = l.accept().await.unwrap();
                let mut greet = [0u8; 3];
                s.read_exact(&mut greet).await.unwrap();
                s.write_all(&[5, 0]).await.unwrap();
                let mut head = [0u8; 5];
                s.read_exact(&mut head).await.unwrap();
                let mut rest = vec![0u8; head[4] as usize + 2];
                s.read_exact(&mut rest).await.unwrap();
                s.write_all(&[5, 0, 0, 1, 0, 0, 0, 0, 0, 0]).await.unwrap();
                let upgrade = read_head(&mut s).await;
                s.write_all(b"HTTP/1.1 401 Unauthorized\r\nContent-Length: 0\r\n\r\n")
                    .await
                    .unwrap();
                (greet, head, rest, String::from_utf8(upgrade).unwrap())
            });
            let spec = spec_for(
                "ws://chatgpt.invalid/backend-api/codex/responses",
                vec![],
                Some(format!("{scheme}://{proxy_addr}")),
            );
            let prepared = prepare(&spec).unwrap();
            let out = connect(
                &prepared,
                &prepared.logical_headers,
                &spec,
                &Arc::new(ChatGptCookieStore::new()),
            )
            .await
            .unwrap();
            assert!(matches!(out, ConnectOutcome::Rejected { ref meta, .. } if meta.status == 401));
            let (greet, head, rest, upgrade) = server.await.unwrap();
            assert_eq!(greet, [5, 1, 0], "no-auth offer only");
            // CONNECT with ATYP 3 (domain): the proxy resolves chatgpt.invalid.
            assert_eq!(head, [5, 1, 0, 3, "chatgpt.invalid".len() as u8]);
            assert_eq!(&rest[..rest.len() - 2], b"chatgpt.invalid");
            assert_eq!(&rest[rest.len() - 2..], &80u16.to_be_bytes());
            assert!(upgrade.contains("Host: chatgpt.invalid\r\n"));
        }
    }

    /// What a strict proxy (Decodo) does with one received segment: it must be
    /// one complete message of the current step, or the proxy hangs up.
    #[derive(Clone, Copy, Debug, PartialEq, Eq)]
    enum ProxyStep {
        Greeting,
        Auth,
        Connect,
        Open,
    }

    type Creds = Option<(&'static str, &'static str)>;

    struct StrictProxy {
        creds: Creds,
        step: ProxyStep,
        target: Option<Vec<u8>>,
    }

    impl StrictProxy {
        fn new(creds: Creds) -> Self {
            Self {
                creds,
                step: ProxyStep::Greeting,
                target: None,
            }
        }

        /// The reply to `seg`, or `None` to close the connection. An HTTP
        /// CONNECT request is accepted as one complete head as well.
        fn on_segment(&mut self, seg: &[u8]) -> Option<Vec<u8>> {
            match self.step {
                ProxyStep::Greeting if seg.starts_with(b"CONNECT ") => {
                    if !seg.ends_with(b"\r\n\r\n") {
                        return None;
                    }
                    self.target = Some(seg.to_vec());
                    self.step = ProxyStep::Open;
                    Some(b"HTTP/1.1 200 Connection established\r\n\r\n".to_vec())
                }
                ProxyStep::Greeting => {
                    if seg.len() < 2 || seg[0] != 5 || seg.len() != 2 + seg[1] as usize {
                        return None;
                    }
                    let methods = &seg[2..];
                    if self.creds.is_some() {
                        if !methods.contains(&2) {
                            return Some(vec![5, 0xff]);
                        }
                        self.step = ProxyStep::Auth;
                        Some(vec![5, 2])
                    } else {
                        self.step = ProxyStep::Connect;
                        Some(vec![5, 0])
                    }
                }
                ProxyStep::Auth => {
                    let (user, pass) = self.creds.unwrap();
                    let ul = *seg.get(1)? as usize;
                    let pl = *seg.get(2 + ul)? as usize;
                    if seg[0] != 1 || seg.len() != 3 + ul + pl {
                        return None;
                    }
                    let ok =
                        &seg[2..2 + ul] == user.as_bytes() && &seg[3 + ul..] == pass.as_bytes();
                    self.step = ProxyStep::Connect;
                    Some(vec![1, if ok { 0 } else { 1 }])
                }
                ProxyStep::Connect => {
                    if seg.len() < 5 || seg[..3] != [5, 1, 0] {
                        return None;
                    }
                    let want = match seg[3] {
                        1 => 4 + 4 + 2,
                        4 => 4 + 16 + 2,
                        3 => 5 + seg[4] as usize + 2,
                        _ => return None,
                    };
                    if seg.len() != want {
                        return None;
                    }
                    self.target = Some(seg[3..].to_vec());
                    self.step = ProxyStep::Open;
                    Some(vec![5, 0, 0, 1, 0, 0, 0, 0, 0, 0])
                }
                ProxyStep::Open => Some(Vec::new()),
            }
        }
    }

    /// An in-memory connection to a [`StrictProxy`]: every client write is
    /// one segment, so a message split across writes reaches it in pieces.
    struct SegmentedConn {
        proxy: StrictProxy,
        inbox: Vec<u8>,
        closed: bool,
        segments: Vec<Vec<u8>>,
    }

    impl SegmentedConn {
        fn new(creds: Creds) -> Self {
            Self {
                proxy: StrictProxy::new(creds),
                inbox: Vec::new(),
                closed: false,
                segments: Vec::new(),
            }
        }
    }

    impl AsyncWrite for SegmentedConn {
        fn poll_write(
            mut self: std::pin::Pin<&mut Self>,
            _: &mut std::task::Context<'_>,
            buf: &[u8],
        ) -> std::task::Poll<io::Result<usize>> {
            let this = &mut *self;
            this.segments.push(buf.to_vec());
            if !this.closed {
                match this.proxy.on_segment(buf) {
                    Some(reply) => this.inbox.extend_from_slice(&reply),
                    None => this.closed = true,
                }
            }
            std::task::Poll::Ready(Ok(buf.len()))
        }

        fn poll_flush(
            self: std::pin::Pin<&mut Self>,
            _: &mut std::task::Context<'_>,
        ) -> std::task::Poll<io::Result<()>> {
            std::task::Poll::Ready(Ok(()))
        }

        fn poll_shutdown(
            self: std::pin::Pin<&mut Self>,
            _: &mut std::task::Context<'_>,
        ) -> std::task::Poll<io::Result<()>> {
            std::task::Poll::Ready(Ok(()))
        }
    }

    impl AsyncRead for SegmentedConn {
        /// Never pending: the client only reads after a complete message,
        /// and an empty inbox is the proxy's EOF.
        fn poll_read(
            mut self: std::pin::Pin<&mut Self>,
            _: &mut std::task::Context<'_>,
            buf: &mut tokio::io::ReadBuf<'_>,
        ) -> std::task::Poll<io::Result<()>> {
            let n = buf.remaining().min(self.inbox.len());
            buf.put_slice(&self.inbox[..n]);
            self.inbox.drain(..n);
            std::task::Poll::Ready(Ok(()))
        }
    }

    /// The Decodo case: a proxy that takes every SOCKS5 message (greeting,
    /// username/password, CONNECT) from exactly one segment.
    #[tokio::test]
    async fn every_proxy_message_is_a_single_write() {
        fn domain(host: &str) -> Vec<u8> {
            let mut v = vec![3, host.len() as u8];
            v.extend_from_slice(host.as_bytes());
            v
        }
        let ipv6 = "2001:db8::1".parse::<std::net::Ipv6Addr>().unwrap();
        let cases: [(&str, Creds, &str, Vec<u8>); 6] = [
            ("socks5://proxy.test:7000", None, "chatgpt.com", domain("chatgpt.com")),
            (
                "socks5h://user-a:p%40ss@proxy.test:7000",
                Some(("user-a", "p@ss")),
                "chatgpt.com",
                domain("chatgpt.com"),
            ),
            (
                "socks5://user-a:secret@proxy.test:7000",
                Some(("user-a", "secret")),
                "chatgpt.com",
                domain("chatgpt.com"),
            ),
            (
                "socks5://u:p@proxy.test:7000",
                Some(("u", "p")),
                "203.0.113.7",
                vec![1, 203, 0, 113, 7],
            ),
            (
                "socks5h://proxy.test:7000",
                None,
                "2001:db8::1",
                [&[4u8][..], &ipv6.octets()].concat(),
            ),
            (
                "http://u:p@proxy.test:3128",
                None,
                "chatgpt.com",
                b"CONNECT chatgpt.com:443 HTTP/1.1\r\nHost: chatgpt.com:443\r\nProxy-Connection: Keep-Alive\r\nProxy-Authorization: Basic dTpw\r\n\r\n".to_vec(),
            ),
        ];
        for (proxy, creds, host, mut want_target) in cases {
            let config = ProxyEndpoint::parse(proxy).unwrap().config;
            let conn = tunnel(SegmentedConn::new(creds), &config, host, 443)
                .await
                .unwrap_or_else(|e| panic!("{proxy} -> {host}: {e}"));
            if !proxy.starts_with("http") {
                want_target.extend_from_slice(&443u16.to_be_bytes());
            }
            assert_eq!(conn.proxy.target, Some(want_target), "{proxy} -> {host}");
            let messages = if proxy.starts_with("http") {
                1
            } else if creds.is_some() {
                3
            } else {
                2
            };
            assert_eq!(
                conn.segments.len(),
                messages,
                "{proxy}: {:?}",
                conn.segments
            );
        }
    }

    /// The same strict proxy over real TCP, through `connect`: one `read` per
    /// message, and a short read closes the connection.
    #[tokio::test]
    async fn strict_socks5_proxy_with_auth_over_tcp() {
        for scheme in ["socks5", "socks5h"] {
            let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
            let proxy_addr = l.local_addr().unwrap();
            let server = tokio::spawn(async move {
                let (mut s, _) = l.accept().await.unwrap();
                let mut proxy = StrictProxy::new(Some(("user", "pa:ss")));
                let mut buf = vec![0u8; 1024];
                while proxy.step != ProxyStep::Open {
                    let n = s.read(&mut buf).await.unwrap();
                    match proxy.on_segment(&buf[..n]) {
                        Some(reply) => s.write_all(&reply).await.unwrap(),
                        None => return None,
                    }
                }
                let upgrade = read_head(&mut s).await;
                s.write_all(b"HTTP/1.1 401 Unauthorized\r\nContent-Length: 0\r\n\r\n")
                    .await
                    .unwrap();
                Some((proxy.target.unwrap(), String::from_utf8(upgrade).unwrap()))
            });
            let spec = spec_for(
                "ws://chatgpt.invalid/backend-api/codex/responses",
                vec![],
                Some(format!("{scheme}://user:pa%3Ass@{proxy_addr}")),
            );
            let prepared = prepare(&spec).unwrap();
            let out = connect(
                &prepared,
                &prepared.logical_headers,
                &spec,
                &Arc::new(ChatGptCookieStore::new()),
            )
            .await
            .unwrap_or_else(|e| panic!("{scheme}: {e}"));
            assert!(matches!(out, ConnectOutcome::Rejected { ref meta, .. } if meta.status == 401));
            let (target, upgrade) = server.await.unwrap().expect("proxy hung up");
            let mut want = vec![3, "chatgpt.invalid".len() as u8];
            want.extend_from_slice(b"chatgpt.invalid");
            want.extend_from_slice(&80u16.to_be_bytes());
            assert_eq!(target, want);
            assert!(upgrade.contains("Host: chatgpt.invalid\r\n"));
        }
    }

    #[tokio::test]
    async fn private_targets_are_refused_without_allow_private() {
        let mut spec = spec_for(
            "wss://127.0.0.1:1/backend-api/codex/responses",
            vec![],
            None,
        );
        spec.allow_private = false;
        assert!(prepare(&spec).is_err());
        let mut spec = spec_for("ws://example.com/x", vec![], None);
        spec.allow_private = false;
        assert!(
            prepare(&spec).is_err(),
            "plain ws:// only for private test targets"
        );
        let spec = spec_for("https://example.com/x", vec![], None);
        assert!(prepare(&spec).is_err());
    }

    #[tokio::test(start_paused = true)]
    async fn happy_eyeballs_staggers_attempts_by_250ms() {
        let a: SocketAddr = "192.0.2.1:443".parse().unwrap();
        let b: SocketAddr = "[2001:db8::1]:443".parse().unwrap();
        let start = Instant::now();
        let got = connect_happy_eyeballs(vec![a, b], |addr| async move {
            if addr == a {
                tokio::time::sleep(Duration::from_secs(10)).await;
                Err(io::Error::other("slow"))
            } else {
                Ok((addr, Instant::now()))
            }
        })
        .await
        .unwrap();
        assert_eq!(got.0, b);
        assert_eq!(got.1 - start, HAPPY_EYEBALLS_DELAY);

        // A failure starts the next attempt at once.
        let start = Instant::now();
        let got = connect_happy_eyeballs(vec![a, b], |addr| async move {
            if addr == a {
                Err(io::Error::other("refused"))
            } else {
                Ok(Instant::now())
            }
        })
        .await
        .unwrap();
        assert_eq!(got - start, Duration::ZERO);
    }

    #[test]
    fn websocket_config_offers_default_deflate() {
        let c = websocket_config();
        assert_eq!(c.max_message_size, Some(64 << 20));
        assert_eq!(c.max_frame_size, Some(16 << 20));
        assert!(c.extensions.permessage_deflate.is_some());
    }

    #[test]
    fn every_connection_gets_a_fresh_aws_lc_rs_config_without_alpn() {
        let a = build_rustls_client_config();
        let b = build_rustls_client_config();
        assert!(!Arc::ptr_eq(&a, &b));
        assert!(a.alpn_protocols.is_empty());
        assert!(a.enable_sni);
        assert!(!a.enable_early_data);
        let provider = rustls::crypto::CryptoProvider::get_default().unwrap();
        let aws = rustls::crypto::aws_lc_rs::default_provider();
        assert_eq!(
            provider
                .cipher_suites
                .iter()
                .map(|s| s.suite())
                .collect::<Vec<_>>(),
            aws.cipher_suites
                .iter()
                .map(|s| s.suite())
                .collect::<Vec<_>>()
        );
        assert_eq!(
            provider
                .kx_groups
                .iter()
                .map(|g| g.name())
                .collect::<Vec<_>>(),
            aws.kx_groups.iter().map(|g| g.name()).collect::<Vec<_>>()
        );
        // prefer-post-quantum, as in the official binary.
        assert_eq!(
            provider
                .kx_groups
                .iter()
                .map(|g| g.name())
                .collect::<Vec<_>>(),
            [
                rustls::NamedGroup::X25519MLKEM768,
                rustls::NamedGroup::X25519,
                rustls::NamedGroup::secp256r1,
                rustls::NamedGroup::secp384r1,
            ]
        );
        assert!(rustls::DEFAULT_VERSIONS.contains(&&rustls::version::TLS12));
    }

    /// The crates whose versions shape bytes on the wire stay on the versions of
    /// codex-rs rust-v0.178.0's Cargo.lock (design §2, R1). Move them together with
    /// the official baseline.
    #[test]
    fn fingerprint_dependencies_match_the_official_lockfile() {
        let lock = include_str!("../Cargo.lock");
        let pins = [
            ("rustls", "0.23.46", None),
            ("aws-lc-rs", "1.18.1", None),
            ("aws-lc-sys", "0.45.0", None),
            ("tokio-rustls", "0.26.4", None),
            ("rustls-webpki", "0.103.16", None),
            ("http", "1.4.0", None),
            ("flate2", "1.1.8", None),
            ("zlib-rs", "0.5.5", None),
            ("zstd", "0.13.3", None),
            ("zstd-safe", "7.2.4", None),
            ("zstd-sys", "2.2.0+zstd.1.6.0", None),
            ("reqwest", "0.12.28", None),
            ("hyper", "1.11.1", None),
            (
                "tungstenite",
                "0.27.0",
                Some("git+https://github.com/openai-oss-forks/tungstenite-rs?rev=e19950ef7828cb311e6d51a6bedcebf0192e055c#e19950ef7828cb311e6d51a6bedcebf0192e055c"),
            ),
            (
                "tokio-tungstenite",
                "0.28.0",
                Some("git+https://github.com/openai-oss-forks/tokio-tungstenite?rev=7a920470d62138955446b64220c7609e46ad770e#7a920470d62138955446b64220c7609e46ad770e"),
            ),
        ];
        for (name, version, source) in pins {
            let entries: Vec<&str> = lock
                .split("[[package]]")
                .filter(|p| p.contains(&format!("\nname = \"{name}\"\n")))
                .collect();
            assert_eq!(
                entries.len(),
                1,
                "{name} must resolve to exactly one version"
            );
            assert!(
                entries[0].contains(&format!("\nversion = \"{version}\"\n")),
                "{name} must stay at {version}"
            );
            if let Some(src) = source {
                assert!(
                    entries[0].contains(&format!("source = \"{src}\"")),
                    "{name} fork commit"
                );
            }
        }
    }

    #[tokio::test]
    async fn per_account_connection_cap() {
        let conns = Arc::new(AccountConns::default());
        let a = conns.acquire("account:1", Some(2)).await.unwrap().unwrap();
        let b = conns.acquire("account:1", Some(2)).await.unwrap().unwrap();
        assert!(conns.acquire("account:1", Some(2)).await.unwrap().is_none());
        assert!(conns.acquire("account:2", Some(2)).await.unwrap().is_some());
        a.release().await;
        let c = conns.acquire("account:1", Some(2)).await.unwrap().unwrap();
        assert_eq!(conns.open("account:1").await, 2);
        b.release().await;
        c.release().await;
        assert_eq!(conns.open("account:1").await, 0);
        // No cap: nothing is tracked.
        let many: Vec<_> =
            futures_util::future::join_all((0..50).map(|_| conns.acquire("x", None))).await;
        assert!(many.iter().all(|s| matches!(s, Ok(Some(_)))));
        assert_eq!(conns.open("x").await, 0);
    }

    /// Two nodes share one store: together they never exceed the cap; a
    /// node's leases that are not renewed (it died) expire and free slots,
    /// while a live relay's lease is kept by its renewals.
    #[tokio::test]
    async fn connection_cap_holds_across_nodes_and_dead_leases_expire() {
        let shared = state_backend::memory();
        let node = |ttl_ms: u64, renew_ms: u64| {
            Arc::new(AccountConns {
                backend: shared.clone(),
                lease_ttl: Duration::from_millis(ttl_ms),
                renew_every: Duration::from_millis(renew_ms),
                held: Mutex::default(),
            })
        };
        let (n1, n2) = (node(300, 60_000), node(300, 100));
        let a1 = n1.acquire("account:7", Some(3)).await.unwrap().unwrap();
        let a2 = n1.acquire("account:7", Some(3)).await.unwrap().unwrap();
        let b1 = n2.acquire("account:7", Some(3)).await.unwrap().unwrap();
        assert!(n2.acquire("account:7", Some(3)).await.unwrap().is_none());
        assert!(n1.acquire("account:7", Some(3)).await.unwrap().is_none());
        assert_eq!(n1.open("account:7").await, 3);

        // Node 1 stops renewing (its renew interval is far away): after the
        // TTL its two leases are gone; node 2's renewed lease stays.
        std::mem::forget(a1);
        std::mem::forget(a2);
        tokio::time::sleep(Duration::from_millis(450)).await;
        assert_eq!(n2.open("account:7").await, 1);
        let c1 = n2.acquire("account:7", Some(3)).await.unwrap().unwrap();
        let c2 = n2.acquire("account:7", Some(3)).await.unwrap().unwrap();
        assert!(n2.acquire("account:7", Some(3)).await.unwrap().is_none());
        for s in [b1, c1, c2] {
            s.release().await;
        }
        assert_eq!(n2.open("account:7").await, 0);

        // The store down: the dial is refused, not let through.
        let down = Arc::new(AccountConns::new(Arc::new(state_backend::DownBackend)));
        assert!(down.acquire("account:7", Some(3)).await.is_err());
        assert!(matches!(down.acquire("account:7", None).await, Ok(Some(_))));
    }

    /// A lease that expired while it could not be renewed does not push the
    /// account over its cap when the renewals resume: it comes back only
    /// once there is room.
    #[tokio::test]
    async fn expired_lease_renewal_respects_the_cap() {
        let shared = state_backend::memory();
        let node = |ttl_ms: u64, renew_ms: u64| {
            Arc::new(AccountConns {
                backend: shared.clone(),
                lease_ttl: Duration::from_millis(ttl_ms),
                renew_every: Duration::from_millis(renew_ms),
                held: Mutex::default(),
            })
        };
        let (n1, n2) = (node(300, 800), node(60_000, 60_000));
        let a = n1.acquire("account:9", Some(1)).await.unwrap().unwrap();
        // a's lease lapses before its first renewal; node 2 takes the slot.
        tokio::time::sleep(Duration::from_millis(400)).await;
        let b = n2.acquire("account:9", Some(1)).await.unwrap().unwrap();
        // a's renewal (at 800 ms) finds the account full and stays out.
        tokio::time::sleep(Duration::from_millis(600)).await;
        assert_eq!(n2.open("account:9").await, 1);
        b.release().await;
        assert_eq!(n2.open("account:9").await, 0);
        // With room again a later renewal counts a again.
        let mut back = false;
        for _ in 0..100 {
            tokio::time::sleep(Duration::from_millis(20)).await;
            if n2.open("account:9").await == 1 {
                back = true;
                break;
            }
        }
        assert!(back, "a's lease did not come back");
        a.release().await;
        assert_eq!(n2.open("account:9").await, 0);
    }

    fn replaying(replay: state_backend::Replay, times: usize) -> Arc<AccountConns> {
        Arc::new(AccountConns::new(Arc::new(
            state_backend::ReplayBackend::new(replay, times),
        )))
    }

    /// Waits (up to 2 s) for `key` to have `want` open leases.
    async fn settles_at(conns: &AccountConns, key: &str, want: usize) -> bool {
        for _ in 0..100 {
            if conns.open(key).await == want {
                return true;
            }
            tokio::time::sleep(Duration::from_millis(20)).await;
        }
        false
    }

    /// The store ran the swap that took the last slot, but its answer was a
    /// replay that conflicts with our own write: the lease is ours, not a
    /// phantom nobody renews or releases (#83 B3).
    #[tokio::test]
    async fn a_replayed_swap_takes_the_lease_it_wrote() {
        let conns = replaying(state_backend::Replay::Resend, 1);
        let slot = conns.acquire("account:1", Some(1)).await.unwrap();
        let slot = slot.expect("the lease we wrote is ours");
        assert_eq!(conns.open("account:1").await, 1);
        slot.release().await;
        assert_eq!(conns.open("account:1").await, 0);
    }

    /// A lease written by a swap whose answer never came back (an error, or
    /// the handshake dropped meanwhile) is released, not left to expire.
    #[tokio::test]
    async fn an_unconfirmed_lease_is_released() {
        let lost = replaying(state_backend::Replay::Lose, 1);
        assert!(lost.acquire("account:1", Some(1)).await.is_err());
        assert!(
            settles_at(&lost, "account:1", 0).await,
            "an error leaves no lease"
        );

        let hung = replaying(state_backend::Replay::Hang, 1);
        let dial = hung.acquire("account:1", Some(1));
        assert!(tokio::time::timeout(Duration::from_millis(50), dial)
            .await
            .is_err());
        assert!(
            settles_at(&hung, "account:1", 0).await,
            "a dropped handshake leaves no lease"
        );
    }

    /// On shutdown a node gives back the leases it holds (one swap per
    /// account), leaving the other nodes' alone; its relays ending later
    /// change nothing.
    #[tokio::test]
    async fn shutdown_returns_this_nodes_leases() {
        let shared = state_backend::memory();
        let (n1, n2) = (
            Arc::new(AccountConns::new(shared.clone())),
            Arc::new(AccountConns::new(shared.clone())),
        );
        let mut held = Vec::new();
        for key in ["account:1", "account:1", "account:2"] {
            held.push(n1.acquire(key, Some(8)).await.unwrap().unwrap());
        }
        let other = n2.acquire("account:1", Some(8)).await.unwrap().unwrap();
        n1.return_all(Duration::from_secs(2)).await;
        assert_eq!(n2.open("account:1").await, 1, "node 2's lease stays");
        assert_eq!(n2.open("account:2").await, 0);
        for slot in held {
            slot.release().await;
        }
        assert_eq!(n2.open("account:1").await, 1);
        other.release().await;
        assert_eq!(n2.open("account:1").await, 0);

        // A hung store does not hold the shutdown past its bound.
        let stuck = Arc::new(AccountConns::new(Arc::new(
            state_backend::ReplayBackend::new(state_backend::Replay::Stall, 1).after(1),
        )));
        let _slot = stuck.acquire("account:3", Some(8)).await.unwrap().unwrap();
        let t0 = std::time::Instant::now();
        stuck.return_all(Duration::from_millis(100)).await;
        assert!(t0.elapsed() < Duration::from_secs(1));
    }

    /// A lease dropped just before shutdown (an aborted handshake) whose
    /// background release has not landed is still given back by return_all,
    /// so the process exiting does not cut it off.
    #[tokio::test]
    async fn shutdown_returns_a_lease_whose_release_is_pending() {
        // The first swap (the acquire) lands; the second (the background
        // release) hangs.
        let conns = Arc::new(AccountConns::new(Arc::new(
            state_backend::ReplayBackend::new(state_backend::Replay::Stall, 1).after(1),
        )));
        let slot = conns.acquire("account:1", Some(8)).await.unwrap().unwrap();
        drop(slot);
        tokio::task::yield_now().await;
        conns.return_all(Duration::from_secs(1)).await;
        assert_eq!(conns.open("account:1").await, 0);
    }

    #[test]
    fn max_conns_header_is_read_and_removed() {
        let mut spec = spec_for(
            "wss://chatgpt.com/backend-api/codex/responses",
            vec![
                ("x-sub2api-codex-ws-max-conns".into(), " 3 ".into()),
                ("authorization".into(), "Bearer t".into()),
            ],
            None,
        );
        let p = prepare(&spec).unwrap();
        assert_eq!(p.max_conns, Some(3));
        assert_eq!(p.account_key, "account:1");
        assert!(!p.logical_headers.contains_key(WS_MAX_CONNS_HEADER));
        spec.headers[0].1 = "999999".into();
        assert_eq!(prepare(&spec).unwrap().max_conns, Some(1024));
        spec.headers[0].1 = "0".into();
        assert_eq!(prepare(&spec).unwrap().max_conns, None);
        spec.headers.remove(0);
        assert_eq!(prepare(&spec).unwrap().max_conns, None);
    }
}
