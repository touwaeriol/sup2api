//! The official client's `GET /backend-api/wham/accounts/check` before it
//! talks to the Codex backend (codex-rs rust-v0.174.0
//! `backend-client/src/client.rs` `get_accounts_check`, called at app-server
//! start-up by `analytics_session.rs` and before workspace routing).
//!
//! The official TUI's long-lived background app server sends it when it
//! starts, before its first model request on either transport, so this helper
//! sends one before a new upstream WebSocket or a Responses POST at most once
//! per account and egress every 30–60 minutes (a fresh random interval each
//! time). Requests of the account and egress arriving while it is out wait
//! for it (up to its 5 s bound), so it reaches the upstream before their
//! model requests, as the official one does. It goes out on the native-tls HTTP client like the official one,
//! with the official headers (`user-agent`, `authorization`,
//! `chatgpt-account-id`, `accept: */*`, `accept-encoding: zstd,gzip`, then
//! `host`); the plugin opts in by naming the User-Agent in
//! `x-sub2api-codex-wham-ua` (the app server's own, before any client
//! initialized it: `codex_cli_rs/…` without a client suffix; golden-0.174.0
//! codex-tui/ws-direct). The answer is not used and a failure changes nothing
//! (CONTRACTS §157.10).

use std::collections::HashMap;
use std::sync::Mutex;
use std::time::{Duration, Instant};

use bytes::Bytes;
use tokio::sync::watch;
use url::Url;

use crate::cookies::resolve_account_scope;
use crate::http_client::{CodexHttpPool, HttpRequestSpec};
use crate::state_backend::{self, Next, StateBackend, StateResult};

/// Bridge-only header carrying the User-Agent of the check; never sent upstream.
pub const WHAM_UA_HEADER: &str = "x-sub2api-codex-wham-ua";
pub const ACCOUNTS_CHECK_PATH: &str = "/backend-api/wham/accounts/check";
const MIN_INTERVAL: Duration = Duration::from_secs(30 * 60);
const MAX_INTERVAL: Duration = Duration::from_secs(60 * 60);
/// The official bootstrap GET's bound (`exec_bootstrap_get`).
const CHECK_TIMEOUT: Duration = Duration::from_secs(5);
const MAX_TRACKED: usize = 4096;

/// When each account and egress is next due. The due time is shared across
/// nodes (`ac:{sha256(scope)}`, claimed by compare-and-swap, so one node
/// sends each check); `entries` keeps what this node learned of it and the
/// check it has in flight.
#[derive(Default)]
pub struct AccountsCheck {
    entries: Mutex<HashMap<String, Entry>>,
}

struct Entry {
    /// Not due before this (a lower bound of the shared due time).
    due: Instant,
    /// Last asked about: the least recently used is dropped at the cap.
    used: Instant,
    /// The check out now: closed (its sender dropped) once it is done.
    inflight: Option<watch::Receiver<()>>,
    /// A shared due time (unix ms) this node tried to write but never saw
    /// the answer for: the store may hold it, so the next claim writes the
    /// same value and takes finding it as its own.
    unconfirmed: Option<u64>,
}

/// What a request does about its account's check.
pub enum Claim {
    /// Send it; drop the sender once done to release the waiters.
    Send(watch::Sender<()>),
    /// Another request is sending it: wait for that.
    Wait(watch::Receiver<()>),
    /// Not due.
    Skip,
}

/// Removes the bridge-only header from `headers`, returning its value.
pub fn take_wham_ua(headers: &mut Vec<(String, String)>) -> Option<String> {
    let mut ua = None;
    headers.retain(|(k, v)| {
        if k.eq_ignore_ascii_case(WHAM_UA_HEADER) {
            let v = v.trim();
            if !v.is_empty() {
                ua = Some(v.to_string());
            }
            false
        } else {
            true
        }
    });
    ua
}

fn header<'a>(headers: &'a [(String, String)], name: &str) -> Option<&'a str> {
    headers
        .iter()
        .find(|(k, _)| k.eq_ignore_ascii_case(name))
        .map(|(_, v)| v.trim())
        .filter(|v| !v.is_empty())
}

/// A random interval in [30, 60) minutes.
fn random_interval() -> Duration {
    let mut b = [0u8; 8];
    let span = (MAX_INTERVAL - MIN_INTERVAL).as_millis() as u64;
    let r = match getrandom::fill(&mut b) {
        Ok(()) => u64::from_le_bytes(b) % span,
        Err(_) => span / 2,
    };
    MIN_INTERVAL + Duration::from_millis(r)
}

/// A shared due time one random interval from now (unix ms).
fn fresh_due() -> u64 {
    state_backend::now_ms().saturating_add(random_interval().as_millis() as u64)
}

/// The check's URL on the upstream's host (`wss` becomes `https`).
pub fn check_url(upstream: &str) -> Option<String> {
    let mut u = Url::parse(upstream).ok()?;
    let scheme = match u.scheme() {
        "wss" | "https" => "https",
        "ws" | "http" => "http",
        _ => return None,
    };
    u.set_scheme(scheme).ok()?;
    u.set_path(ACCOUNTS_CHECK_PATH);
    u.set_query(None);
    u.set_fragment(None);
    Some(u.to_string())
}

/// The check request for `spec` (a Codex Responses request carrying its
/// account's credentials), with the official header order; None without the
/// credentials or a usable URL.
pub fn check_spec(spec: &HttpRequestSpec, user_agent: &str) -> Option<HttpRequestSpec> {
    let url = check_url(&spec.url)?;
    let auth = header(&spec.headers, "authorization")?;
    let mut headers = vec![
        ("user-agent".to_string(), user_agent.to_string()),
        ("authorization".to_string(), auth.to_string()),
    ];
    if let Some(acct) = header(&spec.headers, "chatgpt-account-id") {
        headers.push(("chatgpt-account-id".to_string(), acct.to_string()));
    }
    // reqwest's default Accept, then the decompression layer's
    // Accept-Encoding (`from_bridge`), as the official client sends them.
    headers.push(("accept".to_string(), "*/*".to_string()));
    Some(HttpRequestSpec {
        method: "GET".to_string(),
        url,
        headers,
        proxy: spec.proxy.clone(),
        follow_redirects: false,
        allow_private: spec.allow_private,
        allow_private_proxy: spec.allow_private_proxy,
        compress_zstd: false,
        cookie_scope: spec.cookie_scope.clone(),
        // An account test's request (ephemeral) leaves the account's cookie
        // jar alone, and so does its check.
        ephemeral: spec.ephemeral,
        from_bridge: true,
    })
}

impl AccountsCheck {
    /// `claim_shared_at` with a fresh due time.
    #[cfg(test)]
    async fn claim_shared_via(be: &dyn StateBackend, key: &str) -> StateResult<(bool, Duration)> {
        Self::claim_shared_at(be, key, fresh_due()).await
    }

    /// Takes the shared due time of `key` when it has passed, writing
    /// `next_due` (unix ms): true when this node is to send the check, with
    /// the due time now in force.
    async fn claim_shared_at(
        be: &dyn StateBackend,
        key: &str,
        next_due: u64,
    ) -> StateResult<(bool, Duration)> {
        let now = state_backend::now_ms();
        let interval = Duration::from_millis(next_due.saturating_sub(now).max(1));
        let skey = state_backend::scoped_key("ac", key);
        // Idempotent: the value may be our own claim (a replayed swap).
        state_backend::update(be, &skey, Some(interval), |cur| {
            let due = cur
                .and_then(|b| std::str::from_utf8(b).ok())
                .and_then(|s| s.trim().parse::<u64>().ok());
            match due {
                Some(due) if due == next_due => (Next::Keep, (true, interval)),
                // Another node's clock may run ahead, or the value be bad:
                // never wait longer than one interval can be.
                Some(due) if now < due => (
                    Next::Keep,
                    (false, Duration::from_millis(due - now).min(MAX_INTERVAL)),
                ),
                _ => (
                    Next::Put(next_due.to_string().into_bytes()),
                    (true, interval),
                ),
            }
        })
        .await
    }

    /// Runs `f` on `key`'s entry, if any.
    fn entry<T>(&self, key: &str, f: impl FnOnce(&mut Entry) -> T) -> Option<T> {
        let mut entries = self.entries.lock().unwrap_or_else(|e| e.into_inner());
        entries.get_mut(key).map(f)
    }

    /// Claims the check for `key` when it is due: records the next due time
    /// and returns Send, so concurrent connections send it once; those
    /// arriving while it is out get Wait. At most MAX_TRACKED keys are kept:
    /// the expired ones go first, then the least recently used.
    pub fn claim(&self, key: &str, now: Instant) -> Claim {
        let mut entries = self.entries.lock().unwrap_or_else(|e| e.into_inner());
        if let Some(e) = entries.get_mut(key) {
            e.used = now;
            if let Some(rx) = &e.inflight {
                if rx.has_changed().is_ok() {
                    return Claim::Wait(rx.clone());
                }
                e.inflight = None;
            }
            if now < e.due {
                return Claim::Skip;
            }
        } else if entries.len() >= MAX_TRACKED {
            entries.retain(|_, e| now < e.due || e.inflight.is_some());
            while entries.len() >= MAX_TRACKED {
                let Some(oldest) = entries
                    .iter()
                    .min_by_key(|(_, e)| e.used)
                    .map(|(k, _)| k.clone())
                else {
                    break;
                };
                entries.remove(&oldest);
            }
        }
        let (tx, rx) = watch::channel(());
        let unconfirmed = entries.get(key).and_then(|e| e.unconfirmed);
        entries.insert(
            key.to_string(),
            Entry {
                due: now + random_interval(),
                used: now,
                inflight: Some(rx),
                unconfirmed,
            },
        );
        Claim::Send(tx)
    }

    fn done(&self, key: &str) {
        self.entry(key, |e| e.inflight = None);
    }

    /// Claims the shared due time for a request that got `Claim::Send`: its
    /// turn (kept while the check is out) and whether it is to send it.
    async fn take_turn<'a>(
        &'a self,
        be: &dyn StateBackend,
        key: &'a str,
        tx: watch::Sender<()>,
    ) -> StateResult<(SendTurn<'a>, bool)> {
        let now = state_backend::now_ms();
        let next_due = self
            .entry(key, |e| e.unconfirmed)
            .flatten()
            .filter(|due| now < *due)
            .unwrap_or_else(fresh_due);
        let mut turn = SendTurn::new(self, key, next_due, tx);
        let (send, wait) = Self::claim_shared_at(be, key, next_due).await?;
        turn.settle(Instant::now() + wait);
        Ok((turn, send))
    }

    /// When `spec`'s account and egress are due, sends the check (bounded,
    /// result ignored); while another request is sending it, waits for that
    /// within the same bound. `user_agent` is what take_wham_ua took from it.
    /// Fails (the request must not go out) when the shared due time cannot be
    /// read or claimed.
    fn check_key(spec: &HttpRequestSpec) -> String {
        resolve_account_scope(
            spec.cookie_scope.as_deref(),
            spec.proxy.as_deref(),
            &spec.headers,
        )
    }

    /// The shared key `before_upstream` will read: only when this node does
    /// not already know the check is not due (or in flight).
    pub fn prefetch_key(&self, spec: &HttpRequestSpec, user_agent: Option<&str>) -> Option<String> {
        user_agent.and_then(|ua| check_spec(spec, ua))?;
        let key = Self::check_key(spec);
        let entries = self.entries.lock().unwrap_or_else(|e| e.into_inner());
        let settled = entries.get(&key).is_some_and(|e| {
            Instant::now() < e.due
                || e.inflight
                    .as_ref()
                    .is_some_and(|rx| rx.has_changed().is_ok())
        });
        (!settled).then(|| state_backend::scoped_key("ac", &key))
    }

    /// `before_upstream` reading the shared due time through `be` (a
    /// request's prefetched view of the store).
    pub async fn before_upstream_via(
        &self,
        be: &dyn StateBackend,
        pool: &CodexHttpPool,
        spec: &HttpRequestSpec,
        user_agent: Option<&str>,
    ) -> StateResult<()> {
        let Some(check) = user_agent.and_then(|ua| check_spec(spec, ua)) else {
            return Ok(());
        };
        let key = Self::check_key(spec);
        match self.claim(&key, Instant::now()) {
            Claim::Skip => Ok(()),
            Claim::Wait(mut rx) => {
                // Returns once the sender is dropped (the check is done).
                let _ = tokio::time::timeout(CHECK_TIMEOUT, rx.changed()).await;
                Ok(())
            }
            Claim::Send(tx) => {
                let (_turn, send) = self.take_turn(be, &key, tx).await?;
                if send {
                    let run = async {
                        if let Ok(resp) = pool.execute(&check, Bytes::new()).await {
                            let _ = resp.bytes().await;
                        }
                    };
                    let _ = tokio::time::timeout(CHECK_TIMEOUT, run).await;
                }
                Ok(())
            }
        }
    }
}

/// A request's turn to send a check (`Claim::Send`). However it ends (done,
/// failed, or dropped by its request) the waiters are released; until the
/// shared due time is settled, ending makes the check due again here, so the
/// next request claims it rather than skipping an interval.
/// The claim's swap may have run all the same: its due time is kept as
/// unconfirmed, for the next claim to write again and recognize.
struct SendTurn<'a> {
    checks: &'a AccountsCheck,
    key: &'a str,
    /// The shared due time this turn writes (unix ms).
    next_due: u64,
    settled: bool,
    _tx: watch::Sender<()>,
}

impl<'a> SendTurn<'a> {
    fn new(checks: &'a AccountsCheck, key: &'a str, next_due: u64, tx: watch::Sender<()>) -> Self {
        Self {
            checks,
            key,
            next_due,
            settled: false,
            _tx: tx,
        }
    }

    /// The shared due time is known: not due here before `due`.
    fn settle(&mut self, due: Instant) {
        self.checks.entry(self.key, |e| {
            e.due = due;
            e.unconfirmed = None;
        });
        self.settled = true;
    }
}

impl Drop for SendTurn<'_> {
    fn drop(&mut self) {
        if !self.settled {
            let next_due = self.next_due;
            self.checks.entry(self.key, |e| {
                e.due = Instant::now();
                e.unconfirmed = Some(next_due);
            });
        }
        self.checks.done(self.key);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    fn spec(url: &str) -> HttpRequestSpec {
        HttpRequestSpec {
            method: "GET".into(),
            url: url.into(),
            headers: vec![
                ("chatgpt-account-id".into(), "acct-1".into()),
                ("authorization".into(), "Bearer at".into()),
                (
                    "user-agent".into(),
                    "codex-tui/0.178.0 (x) y (codex-tui; 0.178.0)".into(),
                ),
                (WHAM_UA_HEADER.into(), "codex_cli_rs/0.178.0 (x) y".into()),
            ],
            proxy: Some("socks5h://127.0.0.1:1080".into()),
            cookie_scope: Some("acct-scope".into()),
            ..Default::default()
        }
    }

    #[test]
    fn check_request_has_the_official_shape() {
        let mut s = spec("wss://chatgpt.com/backend-api/codex/responses?x=1");
        let ua = take_wham_ua(&mut s.headers).unwrap();
        assert_eq!(ua, "codex_cli_rs/0.178.0 (x) y");
        assert!(s.headers.iter().all(|(k, _)| k != WHAM_UA_HEADER));
        let c = check_spec(&s, &ua).unwrap();
        assert_eq!(c.url, "https://chatgpt.com/backend-api/wham/accounts/check");
        assert_eq!(c.method, "GET");
        let names: Vec<&str> = c.headers.iter().map(|(k, _)| k.as_str()).collect();
        assert_eq!(
            names,
            [
                "user-agent",
                "authorization",
                "chatgpt-account-id",
                "accept"
            ]
        );
        assert_eq!(c.headers[0].1, "codex_cli_rs/0.178.0 (x) y");
        assert_eq!(c.headers[3].1, "*/*");
        assert!(c.from_bridge && !c.compress_zstd && !c.follow_redirects);
        assert_eq!(c.proxy.as_deref(), Some("socks5h://127.0.0.1:1080"));
        assert_eq!(c.cookie_scope.as_deref(), Some("acct-scope"));

        let mut no_auth = spec("https://chatgpt.com/backend-api/codex/responses");
        no_auth.headers.retain(|(k, _)| k != "authorization");
        assert!(check_spec(&no_auth, "ua").is_none());
    }

    fn sends(c: Claim) -> bool {
        matches!(c, Claim::Send(_))
    }

    #[test]
    fn claim_is_once_per_interval_and_key() {
        let c = AccountsCheck::default();
        let t0 = Instant::now();
        assert!(sends(c.claim("a", t0)));
        c.done("a");
        assert!(matches!(
            c.claim("a", t0 + Duration::from_secs(29 * 60)),
            Claim::Skip
        ));
        assert!(sends(c.claim("b", t0)));
        assert!(sends(c.claim("a", t0 + MAX_INTERVAL)));
        for _ in 0..100 {
            let i = random_interval();
            assert!(i >= MIN_INTERVAL && i < MAX_INTERVAL);
        }
    }

    #[tokio::test]
    async fn requests_wait_for_the_check_in_flight() {
        let c = AccountsCheck::default();
        let t0 = Instant::now();
        let Claim::Send(tx) = c.claim("a", t0) else {
            panic!("first request sends");
        };
        let Claim::Wait(mut rx) = c.claim("a", t0) else {
            panic!("a concurrent request waits");
        };
        let waiter = tokio::spawn(async move { rx.changed().await.is_err() });
        tokio::task::yield_now().await;
        assert!(!waiter.is_finished());
        c.done("a");
        drop(tx);
        assert!(waiter.await.unwrap(), "released when the check is done");
        assert!(matches!(c.claim("a", t0), Claim::Skip));

        // A sender gone without done (its task cancelled) releases too.
        let Claim::Send(tx) = c.claim("b", t0) else {
            panic!()
        };
        drop(tx);
        assert!(matches!(c.claim("b", t0), Claim::Skip));
    }

    #[test]
    fn tracked_keys_are_capped_least_recently_used_first() {
        let c = AccountsCheck::default();
        let t0 = Instant::now();
        for i in 0..MAX_TRACKED {
            let at = t0 + Duration::from_millis(i as u64);
            assert!(sends(c.claim(&format!("k{i}"), at)));
            c.done(&format!("k{i}"));
        }
        // k0 is asked about again: k1 is now the least recently used.
        let late = t0 + Duration::from_secs(10);
        assert!(matches!(c.claim("k0", late), Claim::Skip));
        assert!(sends(c.claim("new", late)));
        let entries = c.entries.lock().unwrap();
        assert_eq!(entries.len(), MAX_TRACKED);
        assert!(entries.contains_key("k0") && entries.contains_key("new"));
        assert!(!entries.contains_key("k1"));
    }

    #[tokio::test]
    async fn only_one_node_claims_a_due_check() {
        let shared = state_backend::memory();
        let claim = |key: &'static str| {
            let shared = shared.clone();
            async move { AccountsCheck::claim_shared_via(&*shared, key).await }
        };
        let (sent_a, wait_a) = claim("acct").await.unwrap();
        let (sent_b, wait_b) = claim("acct").await.unwrap();
        assert!(
            sent_a && !sent_b,
            "one node sends, the other learns the due time"
        );
        assert!(wait_a >= MIN_INTERVAL - Duration::from_secs(1) && wait_b <= wait_a);
        assert!(claim("other").await.unwrap().0);

        // Concurrent claims on many nodes: exactly one wins.
        let nodes: Vec<_> = (0..8).map(|_| shared.clone()).collect();
        let tasks: Vec<_> = nodes
            .iter()
            .map(|n| {
                let n = n.clone();
                tokio::spawn(async move {
                    AccountsCheck::claim_shared_via(&*n, "burst")
                        .await
                        .unwrap()
                        .0
                })
            })
            .collect();
        let mut won = 0;
        for t in tasks {
            won += usize::from(t.await.unwrap());
        }
        assert_eq!(won, 1);

        let down = state_backend::DownBackend;
        assert!(AccountsCheck::claim_shared_via(&down, "acct")
            .await
            .is_err());
    }

    /// A due time far ahead (a node whose clock runs fast, a bad value)
    /// makes a node wait one interval at most.
    #[tokio::test]
    async fn a_far_due_time_waits_one_interval_at_most() {
        let shared = state_backend::memory();
        let far = state_backend::now_ms() + 30 * 24 * 3600 * 1000;
        shared
            .set(
                &state_backend::scoped_key("ac", "acct"),
                far.to_string().into_bytes(),
                None,
            )
            .await
            .unwrap();
        let (sent, wait) = AccountsCheck::claim_shared_via(&*shared, "acct")
            .await
            .unwrap();
        assert!(!sent && wait == MAX_INTERVAL);
    }

    /// The store ran our claim and answered with a replay showing our own due
    /// time: the claim is ours, so this node sends the check (#83 B3).
    #[tokio::test]
    async fn a_replayed_claim_is_still_ours() {
        let be = state_backend::ReplayBackend::new(state_backend::Replay::Resend, 1);
        let (sent, wait) = AccountsCheck::claim_shared_via(&be, "acct").await.unwrap();
        assert!(sent, "our own due time is our claim");
        assert!(wait >= MIN_INTERVAL);
    }

    /// A request dropped while it claims the shared due time leaves the
    /// check due on this node: the next request claims it again (#83 B4).
    #[tokio::test]
    async fn a_claim_dropped_midway_leaves_the_check_due() {
        let c = AccountsCheck::default();
        let pool = CodexHttpPool::with_backend(state_backend::memory());
        let mut s = spec("https://chatgpt.com/backend-api/codex/responses");
        let ua = take_wham_ua(&mut s.headers).unwrap();
        let be = state_backend::ReplayBackend::new(state_backend::Replay::Stall, 1);
        let req = c.before_upstream_via(&be, &pool, &s, Some(&ua));
        assert!(tokio::time::timeout(Duration::from_millis(50), req)
            .await
            .is_err());
        let key = AccountsCheck::check_key(&s);
        assert!(sends(c.claim(&key, Instant::now())), "still due here");
    }

    /// The claim's swap ran but its request was dropped before the answer:
    /// the shared due time is now this node's, so the next request here
    /// takes it as its own claim instead of waiting a whole interval while
    /// no node sends the check (#85 review).
    #[tokio::test]
    async fn a_claim_whose_answer_was_lost_is_still_ours_next_time() {
        let c = AccountsCheck::default();
        let be = state_backend::ReplayBackend::new(state_backend::Replay::Hang, 1);
        let Claim::Send(tx) = c.claim("acct", Instant::now()) else {
            panic!("due");
        };
        let lost = c.take_turn(&be, "acct", tx);
        assert!(tokio::time::timeout(Duration::from_millis(50), lost)
            .await
            .is_err());
        let Claim::Send(tx) = c.claim("acct", Instant::now()) else {
            panic!("still due here");
        };
        let (_turn, send) = c.take_turn(&be, "acct", tx).await.unwrap();
        assert!(send, "the due time we wrote is our claim");
    }

    #[test]
    fn an_account_test_check_leaves_the_cookie_jar_alone() {
        let mut s = spec("https://chatgpt.com/backend-api/codex/responses");
        assert!(!check_spec(&s, "ua").unwrap().ephemeral);
        s.ephemeral = true;
        assert!(check_spec(&s, "ua").unwrap().ephemeral);
    }
}
