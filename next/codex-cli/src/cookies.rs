use std::collections::{BTreeMap, BTreeSet, HashSet};
use std::sync::Mutex;
use std::time::Duration;

use http::{header, HeaderMap, HeaderValue};
use ring::digest::{digest, SHA256};
use serde::{Deserialize, Serialize};
use url::Url;

use crate::state_backend::{self, Next, SharedBackend, StateBackend, StateResult};

const MAX_COOKIES_PER_HOST: usize = 32;
const MAX_COOKIE_VALUE_BYTES: usize = 4096;

const EXACT_ALLOWED_COOKIES: &[&str] = &[
    "__cf_bm",
    "__cflb",
    "__cfruid",
    "__cfseq",
    "__cfwaitingroom",
    "__oailb",
    "_cfuvid",
    "cf_clearance",
    "cf_ob_info",
    "cf_use_ob",
];

const PREFIX_ALLOWED_COOKIE: &str = "cf_chl_";

/// Load-balancer routing affinity cookies that pin requests to a specific upstream
/// backend replica (`codex-rs/http-client/src/chatgpt_routing_affinity.rs`).
/// Must be evicted on upstream overload/failure (`529`, `5xx`, `429`) while keeping
/// Cloudflare bot-management cookies (`__cf_bm`, `cf_clearance`) warm.
const ROUTING_AFFINITY_COOKIES: &[&str] = &["__oailb", "__cflb"];

fn find_header_value<'a>(headers: &'a [(String, String)], name: &str) -> Option<&'a str> {
    headers
        .iter()
        .find(|(k, _)| k.trim().eq_ignore_ascii_case(name))
        .map(|(_, v)| v.trim())
        .filter(|v| !v.is_empty())
}

fn extract_turn_installation_id(headers: &[(String, String)]) -> Option<String> {
    if let Some(direct) = find_header_value(headers, "x-codex-installation-id") {
        return Some(direct.to_string());
    }
    find_header_value(headers, "x-codex-turn-metadata")
        .and_then(|v| serde_json::from_str::<serde_json::Value>(v).ok())
        .and_then(|val| {
            val.get("installation_id")
                .and_then(serde_json::Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(ToString::to_string)
        })
}

fn proxy_fingerprint(proxy: Option<&str>) -> String {
    let Some(raw) = proxy.map(str::trim).filter(|s| !s.is_empty()) else {
        return "direct".to_string();
    };
    let normalized = match Url::parse(raw) {
        Ok(parsed) => format!("{}{}", parsed.scheme(), &raw[parsed.scheme().len()..]),
        Err(_) => raw.to_string(),
    };
    let sum = digest(&SHA256, normalized.as_bytes());
    hex_encode(&sum.as_ref()[..8])
}

/// Derives a partition-isolated scope key combining:
/// 1. Base scope (`explicit` e.g. `"account:<id>"` or standalone fallback);
/// 2. Normalized outbound `proxy` fingerprint (`"direct"` or 16-char hex SHA-256);
/// 3. Stable upstream account identity fingerprint (`installation_id` from
///    `x-codex-turn-metadata` and/or `chatgpt-account-id`, intentionally excluding
///    `authorization` when `explicit` scope is provided so hourly `access_token`
///    refreshes on the same account & proxy preserve warm Cloudflare cookies while
///    proxy switches or re-authorized accounts get a clean jar).
pub fn resolve_account_scope(
    explicit: Option<&str>,
    proxy: Option<&str>,
    headers: &[(String, String)],
) -> String {
    let inst = extract_turn_installation_id(headers);
    let acct = find_header_value(headers, "chatgpt-account-id");

    let base = if let Some(trimmed) = explicit.map(str::trim).filter(|s| !s.is_empty()) {
        trimmed.to_string()
    } else if let Some(ref i) = inst {
        format!("inst:{i}")
    } else if let Some(auth) = find_header_value(headers, "authorization") {
        let sum = digest(&SHA256, auth.as_bytes());
        format!("auth:{}", hex_encode(&sum.as_ref()[..16]))
    } else if let Some(a) = acct {
        format!("acct:{a}")
    } else {
        "default".to_string()
    };

    let proxy_fp = proxy_fingerprint(proxy);
    let id_fp = match (inst.as_deref(), acct) {
        (None, None) => "none".to_string(),
        (i, a) => {
            let seed = format!(
                "inst={}|acct={}",
                i.unwrap_or_default(),
                a.unwrap_or_default()
            );
            let sum = digest(&SHA256, seed.as_bytes());
            hex_encode(&sum.as_ref()[..8])
        }
    };
    format!("{base}|proxy:{proxy_fp}|id:{id_fp}")
}

pub(crate) fn hex_encode(bytes: &[u8]) -> String {
    const HEX: &[u8; 16] = b"0123456789abcdef";
    let mut out = String::with_capacity(bytes.len() * 2);
    for &b in bytes {
        out.push(HEX[(b >> 4) as usize] as char);
        out.push(HEX[(b & 0x0f) as usize] as char);
    }
    out
}

/// Per-account ChatGPT Cloudflare and load-balancer affinity cookie store
/// aligned with `codex-rs/http-client/src/chatgpt_cloudflare_cookies.rs` and
/// `chatgpt_routing_affinity.rs`.
///
/// A jar (`ck:{sha256(scope)}:{host}`) is shared across nodes, last writer
/// wins as within one process. A scope without a proxy (`proxy:direct`) keeps
/// its jar in this process only: each node leaves from its own address, and a
/// Cloudflare cookie issued to one address must not show up from another.
pub struct ChatGptCookieStore {
    shared: SharedBackend,
    local: SharedBackend,
    /// Hosts whose jars an affinity eviction visits: `chatgpt.com` and every
    /// trusted host this process has seen.
    hosts: Mutex<BTreeSet<String>>,
}

const MAX_KNOWN_HOSTS: usize = 64;
const DEFAULT_HOST: &str = "chatgpt.com";

impl Default for ChatGptCookieStore {
    fn default() -> Self {
        Self::new()
    }
}

/// Longest a cookie is kept (also without `Max-Age`).
const MAX_COOKIE_TTL: Duration = Duration::from_secs(24 * 60 * 60);

#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
struct Jar(BTreeMap<String, JarCookie>);

impl Jar {
    /// The live cookies of a stored jar (a value that does not decode is an
    /// empty jar).
    fn decode(raw: Option<&[u8]>, now: u64) -> Self {
        let mut jar: Jar = raw
            .and_then(|b| serde_json::from_slice(b).ok())
            .unwrap_or_default();
        jar.0.retain(|_, c| now < c.expires_ms);
        jar
    }

    /// What to store: the jar until its last cookie expires, or nothing.
    fn encode(&self, now: u64) -> Next {
        let Some(last) = self.0.values().map(|c| c.expires_ms).max() else {
            return Next::Delete;
        };
        match serde_json::to_vec(self) {
            Ok(bytes) => Next::PutFor(
                bytes,
                Duration::from_millis(last.saturating_sub(now).max(1)),
            ),
            Err(_) => Next::Keep,
        }
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct JarCookie {
    #[serde(rename = "v")]
    value: String,
    /// Unix milliseconds.
    #[serde(rename = "e")]
    expires_ms: u64,
}

/// One allowed `Set-Cookie`: an empty value deletes the cookie.
struct CookieUpdate {
    name: String,
    value: String,
    max_age: Option<Duration>,
}

fn is_direct_scope(scope: &str) -> bool {
    scope.contains("|proxy:direct|")
}

fn jar_key(scope: &str, host: &str) -> String {
    format!("{}:{host}", state_backend::scoped_key("ck", scope))
}

fn trusted_host(url: &Url) -> Option<String> {
    ChatGptCookieStore::is_trusted_chatgpt_url(url)
        .then(|| url.host_str().map(str::to_ascii_lowercase))
        .flatten()
}

impl ChatGptCookieStore {
    fn host_of(&self, url: &Url) -> Option<String> {
        let host = trusted_host(url)?;
        let mut hosts = self.hosts.lock().unwrap_or_else(|e| e.into_inner());
        if hosts.len() < MAX_KNOWN_HOSTS {
            hosts.insert(host.clone());
        }
        Some(host)
    }
}

impl ChatGptCookieStore {
    /// Jars in this process only (standalone CLI, tests).
    pub fn new() -> Self {
        Self::with_shared(state_backend::memory())
    }

    pub fn with_shared(shared: SharedBackend) -> Self {
        Self {
            shared,
            local: state_backend::memory(),
            hosts: Mutex::new(BTreeSet::from([DEFAULT_HOST.to_string()])),
        }
    }

    fn backend(&self, scope: &str) -> &dyn StateBackend {
        self.backend_via(scope, &*self.shared)
    }

    /// The jar's store: `shared` (this store's own or a request's prefetched
    /// view of it), or this process for a scope without a proxy.
    fn backend_via<'a>(
        &'a self,
        scope: &str,
        shared: &'a dyn StateBackend,
    ) -> &'a dyn StateBackend {
        if is_direct_scope(scope) {
            &*self.local
        } else {
            shared
        }
    }

    #[cfg(test)]
    pub(crate) fn shared(&self) -> &SharedBackend {
        &self.shared
    }

    /// The shared key a request to `url` reads (None: nothing shared to read).
    pub(crate) fn prefetch_key(&self, scope: &str, url: &Url) -> Option<String> {
        if is_direct_scope(scope) {
            return None;
        }
        trusted_host(url).map(|host| jar_key(scope, &host))
    }

    pub fn is_allowed_cookie_name(name: &str) -> bool {
        EXACT_ALLOWED_COOKIES.contains(&name) || name.starts_with(PREFIX_ALLOWED_COOKIE)
    }

    pub fn is_trusted_chatgpt_url(url: &Url) -> bool {
        if url.scheme() != "https" {
            return false;
        }
        let Some(host) = url.host_str() else {
            return false;
        };
        let host = host.to_ascii_lowercase();
        host == "chatgpt.com"
            || host.ends_with(".chatgpt.com")
            || host == "chat.openai.com"
            || host.ends_with(".chat.openai.com")
    }

    async fn load_via(&self, be: &dyn StateBackend, key: &str) -> StateResult<Jar> {
        let raw = state_backend::get(be, key).await?;
        Ok(Jar::decode(raw.as_deref(), state_backend::now_ms()))
    }

    /// Reads the jar, runs `f` on its live cookies and swaps the result in
    /// (compare-and-swap, `f` reruns on the value that won a conflict): a
    /// write never rests on a stale read, so an evicted affinity cookie is
    /// not written back by a response that read the jar before, and two
    /// responses' `Set-Cookie`s both land. An empty jar is deleted, an
    /// unchanged one is not written.
    async fn modify(&self, scope: &str, key: &str, mut f: impl FnMut(&mut Jar)) -> StateResult<()> {
        let be = self.backend(scope);
        // `f` must be idempotent: the jar it reruns on may already hold its
        // own earlier write (a replayed swap).
        state_backend::update(be, key, None, |cur| {
            let now = state_backend::now_ms();
            let before = Jar::decode(cur, now);
            let mut jar = before.clone();
            f(&mut jar);
            if jar == before {
                return (Next::Keep, ());
            }
            (jar.encode(now), ())
        })
        .await
    }

    /// Stores the allowed cookies of a response (a failure is only logged:
    /// the response is already on its way).
    pub async fn record_header_map(&self, scope: &str, url: &Url, headers: &HeaderMap) {
        let values: Vec<HeaderValue> = headers
            .get_all(header::SET_COOKIE)
            .iter()
            .cloned()
            .collect();
        if let Err(e) = self.set_cookies(scope, &values, url).await {
            state_backend::warn_limited("cookies not saved", &e);
        }
    }

    /// Evicts sticky load-balancer affinity cookies (`__oailb`, `__cflb`)
    /// across the ChatGPT hosts for `scope` when an upstream worker returns
    /// an overload or non-2xx error (`529`, `5xx`, `429`), while preserving
    /// Cloudflare bot protection cookies (`__cf_bm`, `cf_clearance`,
    /// `cf_chl_*`).
    pub async fn evict_routing_affinity(&self, scope: &str) {
        if scope.is_empty() {
            return;
        }
        let hosts: Vec<String> = self
            .hosts
            .lock()
            .unwrap_or_else(|e| e.into_inner())
            .iter()
            .cloned()
            .collect();
        for host in hosts {
            if let Err(e) = self.evict_host(scope, &jar_key(scope, &host)).await {
                state_backend::warn_limited("cookies not saved", &e);
                return;
            }
        }
    }

    async fn evict_host(&self, scope: &str, key: &str) -> StateResult<()> {
        self.modify(scope, key, |jar| {
            for name in ROUTING_AFFINITY_COOKIES {
                jar.0.remove(*name);
            }
        })
        .await
    }

    pub async fn set_cookies(
        &self,
        scope: &str,
        cookie_headers: &[HeaderValue],
        url: &Url,
    ) -> StateResult<()> {
        let Some(host) = self.host_of(url) else {
            return Ok(());
        };
        let updates: Vec<CookieUpdate> = cookie_headers
            .iter()
            .filter_map(|hv| hv.to_str().ok())
            .filter_map(parse_allowed_set_cookie)
            .collect();
        if updates.is_empty() {
            return Ok(());
        }
        self.modify(scope, &jar_key(scope, &host), |jar| {
            let now = state_backend::now_ms();
            for u in &updates {
                if u.value.is_empty() {
                    jar.0.remove(&u.name);
                } else if jar.0.contains_key(&u.name) || jar.0.len() < MAX_COOKIES_PER_HOST {
                    let ttl = u.max_age.unwrap_or(MAX_COOKIE_TTL).min(MAX_COOKIE_TTL);
                    jar.0.insert(
                        u.name.clone(),
                        JarCookie {
                            value: u.value.clone(),
                            expires_ms: now.saturating_add(ttl.as_millis() as u64),
                        },
                    );
                }
            }
        })
        .await
    }

    #[cfg(test)]
    pub async fn cookie_header_for_url(&self, scope: &str, url: &Url) -> Option<HeaderValue> {
        self.merged_cookie_header_for_url(scope, url, None)
            .await
            .unwrap()
    }

    /// The `Cookie` header for a request: the caller's own cookies, then the
    /// jar's by name. Fails when the jar cannot be read (the request must not
    /// go out without the account's cookies).
    #[cfg(test)]
    pub async fn merged_cookie_header_for_url(
        &self,
        scope: &str,
        url: &Url,
        existing: Option<&str>,
    ) -> StateResult<Option<HeaderValue>> {
        self.merged_cookie_header_via(&*self.shared, scope, url, existing)
            .await
    }

    /// `merged_cookie_header_for_url` reading the shared jar through
    /// `shared` (a request's prefetched view).
    pub async fn merged_cookie_header_via(
        &self,
        shared: &dyn StateBackend,
        scope: &str,
        url: &Url,
        existing: Option<&str>,
    ) -> StateResult<Option<HeaderValue>> {
        let existing_trimmed = existing.map(str::trim).filter(|s| !s.is_empty());
        let fallback = || existing_trimmed.and_then(|s| HeaderValue::from_str(s).ok());
        let Some(host) = self.host_of(url) else {
            return Ok(fallback());
        };
        let jar = self
            .load_via(self.backend_via(scope, shared), &jar_key(scope, &host))
            .await?;
        if jar.0.is_empty() {
            return Ok(fallback());
        }

        let mut existing_names = HashSet::new();
        let mut joined = String::new();
        if let Some(ex) = existing_trimmed {
            for (k, _) in ex.split(';').filter_map(|pair| pair.split_once('=')) {
                existing_names.insert(k.trim().to_string());
            }
            joined.push_str(ex.trim_end_matches(';').trim_end());
        }

        // BTreeMap: already sorted by name.
        for (k, c) in jar
            .0
            .iter()
            .filter(|(k, _)| !existing_names.contains(k.as_str()))
        {
            if !joined.is_empty() {
                joined.push_str("; ");
            }
            joined.push_str(k);
            joined.push('=');
            joined.push_str(&c.value);
        }
        Ok(HeaderValue::from_str(&joined).ok())
    }
}

fn parse_allowed_set_cookie(raw: &str) -> Option<CookieUpdate> {
    let mut segments = raw.split(';');
    let (name, value) = segments.next()?.split_once('=')?;
    let name = name.trim();
    if name.is_empty() || !ChatGptCookieStore::is_allowed_cookie_name(name) {
        return None;
    }
    let max_age = segments
        .filter_map(|attr| attr.split_once('='))
        .find(|(k, _)| k.trim().eq_ignore_ascii_case("max-age"))
        .and_then(|(_, v)| v.trim().parse::<i64>().ok());
    if max_age.is_some_and(|secs| secs <= 0) {
        return Some(CookieUpdate {
            name: name.to_string(),
            value: String::new(),
            max_age: None,
        });
    }
    let trimmed_val = value.trim();
    if trimmed_val.len() > MAX_COOKIE_VALUE_BYTES {
        return None;
    }
    Some(CookieUpdate {
        name: name.to_string(),
        value: trimmed_val.to_string(),
        max_age: max_age.map(|s| Duration::from_secs(s as u64)),
    })
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::Arc;

    #[tokio::test]
    async fn filters_cookies_to_trusted_chatgpt_hosts_and_isolates_accounts() {
        let store = ChatGptCookieStore::new();
        let chatgpt = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();
        let api = Url::parse("https://api.openai.com/v1/responses").unwrap();

        let headers_a = [
            HeaderValue::from_static("__cf_bm=bm_acct_a; Path=/; HttpOnly"),
            HeaderValue::from_static("__oailb=lb_acct_a; Path=/"),
            HeaderValue::from_static("cf_chl_2=chl3; Path=/"),
            HeaderValue::from_static("session_secret=drop_me; Path=/"),
        ];
        let headers_b = [
            HeaderValue::from_static("__cf_bm=bm_acct_b; Path=/; HttpOnly"),
            HeaderValue::from_static("__oailb=lb_acct_b; Path=/"),
        ];
        let scope_a = resolve_account_scope(
            None,
            None,
            &[("chatgpt-account-id".to_string(), "acct-a".to_string())],
        );
        let scope_b = resolve_account_scope(
            None,
            None,
            &[("chatgpt-account-id".to_string(), "acct-b".to_string())],
        );
        let scope_c = resolve_account_scope(
            None,
            None,
            &[("Authorization".to_string(), "Bearer tok-c".to_string())],
        );

        store
            .set_cookies(&scope_a, &headers_a, &chatgpt)
            .await
            .unwrap();
        store.set_cookies(&scope_a, &headers_a, &api).await.unwrap();
        store
            .set_cookies(&scope_b, &headers_b, &chatgpt)
            .await
            .unwrap();

        assert!(store.cookie_header_for_url(&scope_a, &api).await.is_none());
        assert_eq!(
            store
                .cookie_header_for_url(&scope_a, &chatgpt)
                .await
                .unwrap()
                .to_str()
                .unwrap(),
            "__cf_bm=bm_acct_a; __oailb=lb_acct_a; cf_chl_2=chl3"
        );
        assert_eq!(
            store
                .cookie_header_for_url(&scope_b, &chatgpt)
                .await
                .unwrap()
                .to_str()
                .unwrap(),
            "__cf_bm=bm_acct_b; __oailb=lb_acct_b"
        );
        assert!(store
            .cookie_header_for_url(&scope_c, &chatgpt)
            .await
            .is_none());
    }

    #[tokio::test]
    async fn enforces_per_host_cookie_count_and_value_size_limits() {
        let store = ChatGptCookieStore::new();
        let chatgpt = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();

        let oversize = format!("__cf_bm={}; Path=/", "x".repeat(MAX_COOKIE_VALUE_BYTES + 1));
        let oversize_hv = [HeaderValue::from_str(&oversize).unwrap()];
        store
            .set_cookies("acct:1", &oversize_hv, &chatgpt)
            .await
            .unwrap();
        assert!(store
            .cookie_header_for_url("acct:1", &chatgpt)
            .await
            .is_none());

        let many: Vec<HeaderValue> = (0..40)
            .map(|i| HeaderValue::from_str(&format!("cf_chl_{i}=v{i}; Path=/")).unwrap())
            .collect();
        store.set_cookies("acct:1", &many, &chatgpt).await.unwrap();
        let hdr = store
            .cookie_header_for_url("acct:1", &chatgpt)
            .await
            .unwrap();
        assert_eq!(
            hdr.to_str().unwrap().split("; ").count(),
            MAX_COOKIES_PER_HOST
        );

        // Existing cookie key can still be updated even at capacity.
        let update_hv = [HeaderValue::from_static("cf_chl_0=updated; Path=/")];
        store
            .set_cookies("acct:1", &update_hv, &chatgpt)
            .await
            .unwrap();
        let updated = store
            .cookie_header_for_url("acct:1", &chatgpt)
            .await
            .unwrap();
        assert!(updated.to_str().unwrap().contains("cf_chl_0=updated"));
    }

    #[tokio::test]
    async fn isolates_cookies_on_proxy_or_identity_change_and_preserves_across_token_refresh() {
        let store = ChatGptCookieStore::new();
        let chatgpt = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();
        let set_cf = [
            HeaderValue::from_static("__cf_bm=bm_proxy_a_user_1; Path=/; HttpOnly"),
            HeaderValue::from_static("cf_clearance=clr_proxy_a_user_1; Path=/"),
            HeaderValue::from_static("__oailb=lb_proxy_a_user_1; Path=/"),
        ];

        let headers_tok_1 = vec![
            (
                "authorization".to_string(),
                "Bearer access-tok-hour-1".to_string(),
            ),
            ("chatgpt-account-id".to_string(), "org-team-1".to_string()),
            (
                "x-codex-turn-metadata".to_string(),
                r#"{"installation_id":"550e8400-e29b-41d4-a716-446655440001"}"#.to_string(),
            ),
        ];
        let scope_initial = resolve_account_scope(
            Some("account:42"),
            Some("socks5://127.0.0.1:1080"),
            &headers_tok_1,
        );
        store
            .set_cookies(&scope_initial, &set_cf, &chatgpt)
            .await
            .unwrap();

        // (a) Switching proxy on "account:42" MUST NOT send Proxy A's __cf_bm cookie on Proxy B.
        let scope_proxy_b = resolve_account_scope(
            Some("account:42"),
            Some("socks5://127.0.0.1:1081"),
            &headers_tok_1,
        );
        assert_ne!(scope_initial, scope_proxy_b);
        assert!(store
            .cookie_header_for_url(&scope_proxy_b, &chatgpt)
            .await
            .is_none());

        let scope_direct = resolve_account_scope(Some("account:42"), None, &headers_tok_1);
        assert_ne!(scope_initial, scope_direct);
        assert!(store
            .cookie_header_for_url(&scope_direct, &chatgpt)
            .await
            .is_none());

        // (b) Changing installation_id (or chatgpt-account-id) on "account:42" MUST NOT send old user's cookies.
        let headers_new_inst = vec![
            (
                "authorization".to_string(),
                "Bearer access-tok-hour-1".to_string(),
            ),
            ("chatgpt-account-id".to_string(), "org-team-1".to_string()),
            (
                "x-codex-turn-metadata".to_string(),
                r#"{"installation_id":"660e8400-e29b-41d4-a716-446655440002"}"#.to_string(),
            ),
        ];
        let scope_new_inst = resolve_account_scope(
            Some("account:42"),
            Some("socks5://127.0.0.1:1080"),
            &headers_new_inst,
        );
        assert_ne!(scope_initial, scope_new_inst);
        assert!(store
            .cookie_header_for_url(&scope_new_inst, &chatgpt)
            .await
            .is_none());

        let headers_new_acct = vec![
            (
                "authorization".to_string(),
                "Bearer access-tok-hour-1".to_string(),
            ),
            ("chatgpt-account-id".to_string(), "org-team-2".to_string()),
            (
                "x-codex-turn-metadata".to_string(),
                r#"{"installation_id":"550e8400-e29b-41d4-a716-446655440001"}"#.to_string(),
            ),
        ];
        let scope_new_acct = resolve_account_scope(
            Some("account:42"),
            Some("socks5://127.0.0.1:1080"),
            &headers_new_acct,
        );
        assert_ne!(scope_initial, scope_new_acct);
        assert!(store
            .cookie_header_for_url(&scope_new_acct, &chatgpt)
            .await
            .is_none());

        // (c) Rotating Authorization: Bearer <new_access_token> on SAME "account:42", SAME proxy,
        //     and SAME installation_id / chatgpt-account-id DOES preserve warm Cloudflare cookies!
        let headers_tok_2 = vec![
            (
                "authorization".to_string(),
                "Bearer access-tok-hour-2-refreshed".to_string(),
            ),
            ("chatgpt-account-id".to_string(), "org-team-1".to_string()),
            (
                "x-codex-turn-metadata".to_string(),
                r#"{"installation_id":"550e8400-e29b-41d4-a716-446655440001"}"#.to_string(),
            ),
        ];
        let scope_rotated_tok = resolve_account_scope(
            Some("account:42"),
            Some("SOCKS5://127.0.0.1:1080"),
            &headers_tok_2,
        );
        assert_eq!(scope_initial, scope_rotated_tok);
        assert_eq!(
            store
                .cookie_header_for_url(&scope_rotated_tok, &chatgpt)
                .await
                .unwrap()
                .to_str()
                .unwrap(),
            "__cf_bm=bm_proxy_a_user_1; __oailb=lb_proxy_a_user_1; cf_clearance=clr_proxy_a_user_1"
        );

        // (d) Evicting routing affinity on 529/5xx clears `__oailb` / `__cflb` while keeping `__cf_bm` & `cf_clearance`!
        let set_cflb = [HeaderValue::from_static("__cflb=cflb_worker_9; Path=/")];
        store
            .set_cookies(&scope_rotated_tok, &set_cflb, &chatgpt)
            .await
            .unwrap();
        store.evict_routing_affinity(&scope_rotated_tok).await;
        assert_eq!(
            store
                .cookie_header_for_url(&scope_rotated_tok, &chatgpt)
                .await
                .unwrap()
                .to_str()
                .unwrap(),
            "__cf_bm=bm_proxy_a_user_1; cf_clearance=clr_proxy_a_user_1"
        );
    }

    /// Two nodes on one store: node B sends the cookies node A received; an
    /// account without a proxy keeps its jar on the node that got it.
    #[tokio::test]
    async fn jars_are_shared_across_nodes_except_without_a_proxy() {
        let shared = state_backend::memory();
        let (a, b) = (
            ChatGptCookieStore::with_shared(shared.clone()),
            ChatGptCookieStore::with_shared(shared.clone()),
        );
        let chatgpt = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();
        let headers = vec![("chatgpt-account-id".to_string(), "acct".to_string())];
        let proxied = resolve_account_scope(Some("account:7"), Some("socks5h://p:1"), &headers);
        let direct = resolve_account_scope(Some("account:7"), None, &headers);
        let set = [
            HeaderValue::from_static("__cf_bm=bm1; Max-Age=1800; Path=/"),
            HeaderValue::from_static("__oailb=lb1; Path=/"),
        ];
        a.set_cookies(&proxied, &set, &chatgpt).await.unwrap();
        a.set_cookies(&direct, &set, &chatgpt).await.unwrap();
        assert_eq!(
            b.cookie_header_for_url(&proxied, &chatgpt).await.unwrap(),
            "__cf_bm=bm1; __oailb=lb1"
        );
        assert!(b.cookie_header_for_url(&direct, &chatgpt).await.is_none());
        assert_eq!(
            a.cookie_header_for_url(&direct, &chatgpt).await.unwrap(),
            "__cf_bm=bm1; __oailb=lb1"
        );
        // Node B's eviction is seen by node A; the jar key hides the scope.
        b.evict_routing_affinity(&proxied).await;
        assert_eq!(
            a.cookie_header_for_url(&proxied, &chatgpt).await.unwrap(),
            "__cf_bm=bm1"
        );
        let key = jar_key(&proxied, "chatgpt.com");
        assert!(
            key.starts_with("ck:") && key.ends_with(":chatgpt.com") && !key.contains("account")
        );
        assert!(state_backend::get(&*shared, &key).await.unwrap().is_some());
        // The store down: a request cannot read the jar.
        let down = ChatGptCookieStore::with_shared(Arc::new(state_backend::DownBackend));
        assert!(down
            .merged_cookie_header_for_url(&proxied, &chatgpt, None)
            .await
            .is_err());
    }

    /// A store that lets another node act between this node's read and its
    /// write: `between` runs right before the first write.
    struct Interleaved {
        inner: SharedBackend,
        between: Mutex<Option<futures_util::future::BoxFuture<'static, ()>>>,
    }

    impl StateBackend for Interleaved {
        fn get_many<'a>(
            &'a self,
            keys: &'a [String],
        ) -> futures_util::future::BoxFuture<'a, StateResult<Vec<Option<Vec<u8>>>>> {
            self.inner.get_many(keys)
        }
        fn set<'a>(
            &'a self,
            key: &'a str,
            value: Vec<u8>,
            ttl: Option<Duration>,
        ) -> futures_util::future::BoxFuture<'a, StateResult<()>> {
            Box::pin(async move {
                self.run_between().await;
                self.inner.set(key, value, ttl).await
            })
        }
        fn delete<'a>(
            &'a self,
            keys: &'a [String],
        ) -> futures_util::future::BoxFuture<'a, StateResult<()>> {
            self.inner.delete(keys)
        }
        fn cas<'a>(
            &'a self,
            key: &'a str,
            req: state_backend::Cas,
        ) -> futures_util::future::BoxFuture<'a, StateResult<state_backend::CasOutcome>> {
            Box::pin(async move {
                self.run_between().await;
                self.inner.cas(key, req).await
            })
        }
    }

    impl Interleaved {
        /// The other node's action, before this node's first write (a blind
        /// set would overwrite it, a compare-and-swap sees it).
        async fn run_between(&self) {
            let between = self.between.lock().unwrap().take();
            if let Some(f) = between {
                f.await;
            }
        }
    }

    /// Node B (`b_set`) writes after node A (`a_act`) changed the jar that B
    /// had already read.
    async fn race(
        a_act: impl FnOnce(
            Arc<ChatGptCookieStore>,
            String,
        ) -> futures_util::future::BoxFuture<'static, ()>,
        b_set: &[HeaderValue],
    ) -> Option<HeaderValue> {
        let shared = state_backend::memory();
        let a = Arc::new(ChatGptCookieStore::with_shared(shared.clone()));
        let chatgpt = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();
        let headers = vec![("chatgpt-account-id".to_string(), "acct".to_string())];
        let scope = resolve_account_scope(Some("account:7"), Some("socks5h://p:1"), &headers);
        let start = [
            HeaderValue::from_static("__cf_bm=bm1; Max-Age=1800"),
            HeaderValue::from_static("__oailb=lb1"),
        ];
        a.set_cookies(&scope, &start, &chatgpt).await.unwrap();
        let b = ChatGptCookieStore::with_shared(Arc::new(Interleaved {
            inner: shared,
            between: Mutex::new(Some(a_act(a.clone(), scope.clone()))),
        }));
        b.set_cookies(&scope, b_set, &chatgpt).await.unwrap();
        a.cookie_header_for_url(&scope, &chatgpt).await
    }

    /// Node A evicts the affinity cookie (a 529) while node B saves a
    /// response's `__cf_bm` from the jar it read before: `__oailb` stays gone.
    #[tokio::test]
    async fn an_evicted_affinity_cookie_is_not_written_back() {
        let got = race(
            |a, scope| Box::pin(async move { a.evict_routing_affinity(&scope).await }),
            &[HeaderValue::from_static("__cf_bm=bm2; Max-Age=1800")],
        )
        .await;
        assert_eq!(got.unwrap(), "__cf_bm=bm2");
    }

    /// Two responses on two nodes set different cookies at once: both land.
    #[tokio::test]
    async fn concurrent_set_cookies_keep_both() {
        let chatgpt = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();
        let got = race(
            move |a, scope| {
                Box::pin(async move {
                    let set = [HeaderValue::from_static("cf_clearance=cl1; Max-Age=1800")];
                    a.set_cookies(&scope, &set, &chatgpt).await.unwrap();
                })
            },
            &[HeaderValue::from_static("__cf_bm=bm2; Max-Age=1800")],
        )
        .await;
        assert_eq!(got.unwrap(), "__cf_bm=bm2; __oailb=lb1; cf_clearance=cl1");
    }

    /// Evicting the last cookie deletes the jar; an unchanged jar is not
    /// written.
    #[tokio::test]
    async fn an_empty_jar_is_deleted_and_an_unchanged_one_not_written() {
        let counting = Arc::new(state_backend::CountingBackend::new());
        let store = ChatGptCookieStore::with_shared(counting.clone());
        let chatgpt = Url::parse("https://chatgpt.com/backend-api/codex/responses").unwrap();
        let headers = vec![("chatgpt-account-id".to_string(), "acct".to_string())];
        let scope = resolve_account_scope(Some("account:7"), Some("socks5h://p:1"), &headers);
        let lb = [HeaderValue::from_static("__oailb=lb1")];
        store.set_cookies(&scope, &lb, &chatgpt).await.unwrap();
        let after_set = counting.count();
        store.evict_routing_affinity(&scope).await;
        let key = jar_key(&scope, "chatgpt.com");
        assert_eq!(state_backend::get(&*counting, &key).await.unwrap(), None);
        let before = counting.count();
        store.evict_routing_affinity(&scope).await;
        assert_eq!(counting.count() - before, 1, "only the read");
        assert!(after_set >= 2);
    }
}
