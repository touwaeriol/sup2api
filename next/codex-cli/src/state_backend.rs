//! Where the helper keeps its per-account state (session and turn pools,
//! Cloudflare cookies, turn state, the accounts check, WebSocket leases).
//!
//! `serve` keeps it in the core's plugin KV through the codex plugin's
//! `statesvc` ([`RemoteBackend`]: HTTP/1.1 + JSON over the unix socket
//! `codex-state.sock` next to the helper's own socket), so two nodes serving
//! one account look to the upstream like one process. There is no local
//! fallback: when the store cannot be reached, a request that needs it fails
//! closed ([`unavailable_body`]). The standalone CLI subcommands and the tests
//! use [`MemoryBackend`].
//!
//! No call here has a time limit of its own: a state call is part of the
//! request that makes it and ends with it. When the core gives up on the
//! request (the client went away, the admin's upstream timeout passed) it
//! closes the bridge connection, hyper drops the request's future and with it
//! the pending call or compare-and-swap retry, which also drops the statesvc
//! connection, so the plugin's handler sees its request context cancelled.

use std::collections::HashMap;
use std::path::{Path, PathBuf};
use std::sync::{Arc, Mutex, OnceLock};
use std::time::{Duration, Instant, SystemTime, UNIX_EPOCH};

use base64::engine::general_purpose::STANDARD;
use base64::Engine as _;
use bytes::Bytes;
use futures_util::future::BoxFuture;
use http_body_util::{BodyExt, Full};
use ring::digest::{digest, SHA256};
use serde::{Deserialize, Serialize};

use crate::cookies::hex_encode;
use crate::state_stats::{self, Swap, STATS};

/// File name of the plugin's state socket, in the directory of the helper's
/// own socket.
pub const STATE_SOCKET_NAME: &str = "codex-state.sock";
/// Directory the plugin bridge puts its sockets in (clibridge
/// `preferredUnixSocket`); used when the helper itself listens on TCP.
pub const PLUGIN_SOCKET_DIR_ENV: &str = "PLUGIN_UNIX_SOCKET_DIR";
/// `type` of the error a request gets when the shared state is unavailable.
pub const UNAVAILABLE_TYPE: &str = "codex_shared_state_unavailable";
pub const UNAVAILABLE_MESSAGE: &str = "shared state store unavailable";

/// A shared state call failed. The text names the operation, never a key's
/// value.
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct StateError(pub String);

impl std::fmt::Display for StateError {
    fn fmt(&self, f: &mut std::fmt::Formatter<'_>) -> std::fmt::Result {
        write!(f, "shared state: {}", self.0)
    }
}

/// The body of the 503 a request gets when its state is unavailable.
pub fn unavailable_body() -> String {
    serde_json::json!({
        "error": {"type": UNAVAILABLE_TYPE, "message": UNAVAILABLE_MESSAGE}
    })
    .to_string()
}

/// One compare-and-swap: `expect` None means "only when absent"; `value`
/// None deletes the key.
#[derive(Clone, Debug, Default)]
pub struct Cas {
    pub expect: Option<Vec<u8>>,
    pub value: Option<Vec<u8>>,
    pub ttl: Option<Duration>,
}

/// The key's value after the call (the conflicting one when not swapped).
#[derive(Clone, Debug, PartialEq, Eq)]
pub struct CasOutcome {
    pub swapped: bool,
    pub current: Option<Vec<u8>>,
}

pub type StateResult<T> = Result<T, StateError>;

/// One entry of a `set_many`: key, value, TTL.
pub type SetItem = (String, Vec<u8>, Option<Duration>);

/// Shared key-value store with TTLs and compare-and-swap (the semantics of
/// the plugin statesvc, contract B).
pub trait StateBackend: Send + Sync {
    fn get_many<'a>(
        &'a self,
        keys: &'a [String],
    ) -> BoxFuture<'a, StateResult<Vec<Option<Vec<u8>>>>>;
    fn set<'a>(
        &'a self,
        key: &'a str,
        value: Vec<u8>,
        ttl: Option<Duration>,
    ) -> BoxFuture<'a, StateResult<()>>;
    fn delete<'a>(&'a self, keys: &'a [String]) -> BoxFuture<'a, StateResult<()>>;
    fn cas<'a>(&'a self, key: &'a str, req: Cas) -> BoxFuture<'a, StateResult<CasOutcome>>;
    /// Writes every item (each with its own TTL); the remote store does it in
    /// one call per [`SET_MANY_CHUNK`] items.
    fn set_many<'a>(&'a self, items: &'a [SetItem]) -> BoxFuture<'a, StateResult<()>> {
        Box::pin(async move {
            for (k, v, ttl) in items {
                self.set(k, v.clone(), *ttl).await?;
            }
            Ok(())
        })
    }
}

/// Items per `set_many` call of the remote store (the core's batch calls
/// take up to 512 keys).
pub const SET_MANY_CHUNK: usize = 256;

pub type SharedBackend = Arc<dyn StateBackend>;

pub fn memory() -> SharedBackend {
    Arc::new(MemoryBackend::default())
}

/// Reads one key.
pub async fn get(be: &dyn StateBackend, key: &str) -> StateResult<Option<Vec<u8>>> {
    let keys = [key.to_string()];
    let mut v = be.get_many(&keys).await?;
    Ok(v.pop().flatten())
}

/// `prefix:hex(sha256(scope))`: keys never carry the scope in clear.
pub fn scoped_key(prefix: &str, scope: &str) -> String {
    format!("{prefix}:{}", sha_hex(scope))
}

pub fn sha_hex(raw: &str) -> String {
    hex_encode(digest(&SHA256, raw.as_bytes()).as_ref())
}

pub fn now_ms() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis() as u64)
        .unwrap_or(0)
}

/// What a read-modify-write does with the key.
pub enum Next {
    Keep,
    Put(Vec<u8>),
    /// `Put` with this TTL instead of the call's.
    PutFor(Vec<u8>, Duration),
    Delete,
}

/// Reads `key`, runs `f` on its value and swaps in the result, rerunning `f`
/// on the value that won a conflict (jittered backoff) until it lands. Every
/// conflict is another writer landing, so contention always makes progress;
/// the caller's request bounds the retries (dropping the future stops them),
/// and a store error ends them at once. `Next::Keep` writes nothing.
///
/// A swap's outcome can be unsure: the core's Redis client resends a script
/// whose reply timed out (the resend then conflicts with our own write), and
/// a dropped or failed call may still have run. A conflict showing exactly
/// the value we wrote is taken as our write landing; beyond that `f` must be
/// idempotent: the value it reruns on may hold its own earlier write.
pub async fn update<T>(
    be: &dyn StateBackend,
    key: &str,
    ttl: Option<Duration>,
    f: impl FnMut(Option<&[u8]>) -> (Next, T),
) -> StateResult<T> {
    let current = get(be, key).await?;
    update_from(be, key, ttl, current, f).await
}

/// `update` starting from `current`, the key's value as the caller just read
/// it (in a batch with other keys).
pub async fn update_from<T>(
    be: &dyn StateBackend,
    key: &str,
    ttl: Option<Duration>,
    mut current: Option<Vec<u8>>,
    mut f: impl FnMut(Option<&[u8]>) -> (Next, T),
) -> StateResult<T> {
    for attempt in 0u32.. {
        let (next, out) = f(current.as_deref());
        let (value, ttl) = match next {
            Next::Keep => return Ok(out),
            Next::Put(v) => (Some(v), ttl),
            Next::PutFor(v, t) => (Some(v), Some(t)),
            Next::Delete if current.is_none() => return Ok(out),
            Next::Delete => (None, ttl),
        };
        let req = Cas {
            expect: current.take(),
            value: value.clone(),
            ttl,
        };
        let res = be.cas(key, req).await?;
        STATS.swap(Swap::of(
            res.swapped,
            value.as_deref(),
            res.current.as_deref(),
        ));
        if res.swapped || res.current == value {
            return Ok(out);
        }
        current = res.current;
        tokio::time::sleep(backoff(attempt)).await;
    }
    unreachable!()
}

/// 2^attempt ms (capped at 64) plus up to as much again of jitter.
fn backoff(attempt: u32) -> Duration {
    let base = 1u64 << attempt.min(6);
    Duration::from_millis(base + random_u64() % (base + 1))
}

pub fn random_u64() -> u64 {
    let mut b = [0u8; 8];
    let _ = getrandom::fill(&mut b);
    u64::from_le_bytes(b)
}

/// Logs a shared state failure at most once a minute per kind (the store
/// being down must not flood the log), never with a value.
pub fn warn_limited(kind: &'static str, err: &StateError) {
    static LAST: OnceLock<Mutex<HashMap<&'static str, Instant>>> = OnceLock::new();
    let mut last = LAST
        .get_or_init(Default::default)
        .lock()
        .unwrap_or_else(|e| e.into_inner());
    let now = Instant::now();
    if last
        .get(kind)
        .is_some_and(|t| now.duration_since(*t) < Duration::from_secs(60))
    {
        return;
    }
    last.insert(kind, now);
    eprintln!("sub2api-codex-cli: warning: {kind}: {err}");
}

/// Runs a fire-and-forget state write when a runtime is around (a stream
/// observer's drop, a lease release).
pub fn spawn_background(fut: impl std::future::Future<Output = ()> + Send + 'static) {
    if let Ok(handle) = tokio::runtime::Handle::try_current() {
        handle.spawn(fut);
    }
}

// ---------------------------------------------------------------------------
// Prefetched

/// One request's view of the store: the keys it will read are fetched in one
/// `get_many` up front, later reads of them are served from that batch, and
/// writes go through (keeping the batch current). A read-modify-write then
/// costs the batch plus its compare-and-swap.
pub struct Prefetched {
    inner: SharedBackend,
    cache: Mutex<HashMap<String, Option<Vec<u8>>>>,
}

impl Prefetched {
    pub async fn load(inner: SharedBackend, mut keys: Vec<String>) -> StateResult<Self> {
        keys.sort();
        keys.dedup();
        let values = if keys.is_empty() {
            Vec::new()
        } else {
            inner.get_many(&keys).await?
        };
        Ok(Self {
            inner,
            cache: Mutex::new(keys.into_iter().zip(values).collect()),
        })
    }

    fn cache(&self) -> std::sync::MutexGuard<'_, HashMap<String, Option<Vec<u8>>>> {
        self.cache.lock().unwrap_or_else(|e| e.into_inner())
    }

    fn remember(&self, key: &str, value: Option<Vec<u8>>) {
        self.cache().insert(key.to_string(), value);
    }
}

impl StateBackend for Prefetched {
    fn get_many<'a>(
        &'a self,
        keys: &'a [String],
    ) -> BoxFuture<'a, StateResult<Vec<Option<Vec<u8>>>>> {
        Box::pin(async move {
            let missing: Vec<String> = {
                let cache = self.cache();
                keys.iter()
                    .filter(|k| !cache.contains_key(*k))
                    .cloned()
                    .collect()
            };
            if !missing.is_empty() {
                let fetched = self.inner.get_many(&missing).await?;
                let mut cache = self.cache();
                cache.extend(missing.into_iter().zip(fetched));
            }
            let cache = self.cache();
            Ok(keys
                .iter()
                .map(|k| cache.get(k).cloned().flatten())
                .collect())
        })
    }

    fn set<'a>(
        &'a self,
        key: &'a str,
        value: Vec<u8>,
        ttl: Option<Duration>,
    ) -> BoxFuture<'a, StateResult<()>> {
        Box::pin(async move {
            self.inner.set(key, value.clone(), ttl).await?;
            self.remember(key, Some(value));
            Ok(())
        })
    }

    fn delete<'a>(&'a self, keys: &'a [String]) -> BoxFuture<'a, StateResult<()>> {
        Box::pin(async move {
            self.inner.delete(keys).await?;
            for k in keys {
                self.remember(k, None);
            }
            Ok(())
        })
    }

    fn cas<'a>(&'a self, key: &'a str, req: Cas) -> BoxFuture<'a, StateResult<CasOutcome>> {
        Box::pin(async move {
            let out = self.inner.cas(key, req).await?;
            self.remember(key, out.current.clone());
            Ok(out)
        })
    }

    fn set_many<'a>(&'a self, items: &'a [SetItem]) -> BoxFuture<'a, StateResult<()>> {
        Box::pin(async move {
            self.inner.set_many(items).await?;
            for (k, v, _) in items {
                self.remember(k, Some(v.clone()));
            }
            Ok(())
        })
    }
}

// ---------------------------------------------------------------------------
// MemoryBackend

const MAX_MEMORY_ENTRIES: usize = 65_536;

/// In-process store: the standalone CLI and the tests.
#[derive(Default)]
pub struct MemoryBackend {
    entries: Mutex<HashMap<String, MemEntry>>,
}

struct MemEntry {
    value: Vec<u8>,
    expires_ms: Option<u64>,
}

impl MemEntry {
    fn live(&self, now: u64) -> bool {
        self.expires_ms.is_none_or(|e| now < e)
    }
}

fn expiry(ttl: Option<Duration>, now: u64) -> Option<u64> {
    ttl.filter(|t| !t.is_zero())
        .map(|t| now.saturating_add(t.as_millis() as u64))
}

impl MemoryBackend {
    fn lock(&self) -> std::sync::MutexGuard<'_, HashMap<String, MemEntry>> {
        self.entries.lock().unwrap_or_else(|e| e.into_inner())
    }

    fn current(map: &HashMap<String, MemEntry>, key: &str, now: u64) -> Option<Vec<u8>> {
        map.get(key)
            .filter(|e| e.live(now))
            .map(|e| e.value.clone())
    }

    fn put(map: &mut HashMap<String, MemEntry>, key: &str, value: Vec<u8>, ttl: Option<Duration>) {
        let now = now_ms();
        if !map.contains_key(key) && map.len() >= MAX_MEMORY_ENTRIES {
            map.retain(|_, e| e.live(now));
            if map.len() >= MAX_MEMORY_ENTRIES {
                if let Some(victim) = map.keys().next().cloned() {
                    map.remove(&victim);
                }
            }
        }
        map.insert(
            key.to_string(),
            MemEntry {
                value,
                expires_ms: expiry(ttl, now),
            },
        );
    }

    fn cas_now(&self, key: &str, req: Cas) -> CasOutcome {
        let mut map = self.lock();
        let now = now_ms();
        let cur = Self::current(&map, key, now);
        if cur != req.expect {
            return CasOutcome {
                swapped: false,
                current: cur,
            };
        }
        match req.value {
            Some(v) => {
                Self::put(&mut map, key, v.clone(), req.ttl);
                CasOutcome {
                    swapped: true,
                    current: Some(v),
                }
            }
            None => {
                map.remove(key);
                CasOutcome {
                    swapped: true,
                    current: None,
                }
            }
        }
    }
}

impl StateBackend for MemoryBackend {
    fn get_many<'a>(
        &'a self,
        keys: &'a [String],
    ) -> BoxFuture<'a, StateResult<Vec<Option<Vec<u8>>>>> {
        Box::pin(async move {
            let map = self.lock();
            let now = now_ms();
            Ok(keys.iter().map(|k| Self::current(&map, k, now)).collect())
        })
    }

    fn set<'a>(
        &'a self,
        key: &'a str,
        value: Vec<u8>,
        ttl: Option<Duration>,
    ) -> BoxFuture<'a, StateResult<()>> {
        Box::pin(async move {
            Self::put(&mut self.lock(), key, value, ttl);
            Ok(())
        })
    }

    fn delete<'a>(&'a self, keys: &'a [String]) -> BoxFuture<'a, StateResult<()>> {
        Box::pin(async move {
            let mut map = self.lock();
            for k in keys {
                map.remove(k);
            }
            Ok(())
        })
    }

    fn cas<'a>(&'a self, key: &'a str, req: Cas) -> BoxFuture<'a, StateResult<CasOutcome>> {
        Box::pin(async move { Ok(self.cas_now(key, req)) })
    }
}

// ---------------------------------------------------------------------------
// RemoteBackend

/// Where `serve` finds the plugin's state socket: next to its own unix socket
/// or, when it listens on TCP, in `$PLUGIN_UNIX_SOCKET_DIR` (where the plugin
/// bridge would have put both). None when neither is known: every call then
/// fails, so requests needing state get the 503.
pub fn state_socket_path(listen_unix: Option<&Path>) -> Option<PathBuf> {
    if let Some(dir) = listen_unix.and_then(Path::parent) {
        return Some(dir.join(STATE_SOCKET_NAME));
    }
    std::env::var(PLUGIN_SOCKET_DIR_ENV)
        .ok()
        .map(|d| d.trim().to_string())
        .filter(|d| !d.is_empty())
        .map(|d| PathBuf::from(d).join(STATE_SOCKET_NAME))
}

/// The codex plugin's statesvc (contract B): one HTTP/1.1 request per call on
/// a fresh unix socket connection.
pub struct RemoteBackend {
    path: Option<PathBuf>,
}

#[derive(Serialize)]
struct KeysReq<'a> {
    keys: &'a [String],
}

#[derive(Deserialize)]
struct GetManyResp {
    values: Vec<GetManyValue>,
}

#[derive(Deserialize)]
struct GetManyValue {
    #[serde(default)]
    found: bool,
    #[serde(default)]
    value: String,
}

#[derive(Serialize)]
struct SetReq<'a> {
    key: &'a str,
    value: String,
    ttl_ms: u64,
}

#[derive(Serialize)]
struct SetManyReq<'a> {
    items: Vec<SetReq<'a>>,
}

#[derive(Serialize)]
struct CasReq<'a> {
    key: &'a str,
    expect_found: bool,
    expect: String,
    value: String,
    delete: bool,
    ttl_ms: u64,
}

#[derive(Deserialize)]
struct CasResp {
    swapped: bool,
    #[serde(default)]
    found: bool,
    #[serde(default)]
    current: String,
}

fn ttl_ms(ttl: Option<Duration>) -> u64 {
    ttl.map(|t| t.as_millis() as u64).unwrap_or(0)
}

fn decode_b64(raw: &str) -> StateResult<Vec<u8>> {
    STANDARD
        .decode(raw)
        .map_err(|_| StateError("bad value encoding from state service".into()))
}

impl RemoteBackend {
    pub fn new(path: Option<PathBuf>) -> Self {
        Self { path }
    }

    /// One statesvc call, timed ([`crate::state_stats`]).
    async fn call<B: Serialize, R: serde::de::DeserializeOwned>(
        &self,
        op: &'static str,
        body: &B,
    ) -> StateResult<R> {
        let mut timer = state_stats::CallTimer::start();
        let res = self.exchange(op, body).await;
        if res.is_err() {
            timer.failed();
        }
        res
    }

    #[cfg(unix)]
    async fn exchange<B: Serialize, R: serde::de::DeserializeOwned>(
        &self,
        op: &'static str,
        body: &B,
    ) -> StateResult<R> {
        use hyper_util::rt::TokioIo;

        let fail = |what: &str| StateError(format!("{op}: {what}"));
        let path = self
            .path
            .as_ref()
            .ok_or_else(|| fail("no state socket configured"))?;
        let payload = serde_json::to_vec(body).map_err(|_| fail("encode request"))?;
        // No timeout of its own: the request making the call bounds it. When
        // that request is dropped, so is this future, and the guard closes
        // the connection, cancelling the statesvc handler's context.
        let stream = tokio::net::UnixStream::connect(path)
            .await
            .map_err(|e| fail(&format!("connect: {}", e.kind())))?;
        let (mut sender, conn) = hyper::client::conn::http1::handshake(TokioIo::new(stream))
            .await
            .map_err(|_| fail("handshake"))?;
        let _conn = AbortOnDrop(tokio::spawn(async move {
            let _ = conn.await;
        }));
        let req = http::Request::post(format!("/v1/{op}"))
            .header(http::header::HOST, "codex-state")
            .header(http::header::CONTENT_TYPE, "application/json")
            .body(Full::new(Bytes::from(payload)))
            .map_err(|_| fail("build request"))?;
        let resp = sender
            .send_request(req)
            .await
            .map_err(|_| fail("send request"))?;
        let status = resp.status();
        let body = resp
            .into_body()
            .collect()
            .await
            .map_err(|_| fail("read response"))?
            .to_bytes();
        if !status.is_success() {
            return Err(fail(&format!("status {}", status.as_u16())));
        }
        serde_json::from_slice::<R>(&body).map_err(|_| fail("decode response"))
    }

    #[cfg(not(unix))]
    async fn exchange<B: Serialize, R: serde::de::DeserializeOwned>(
        &self,
        op: &'static str,
        _body: &B,
    ) -> StateResult<R> {
        Err(StateError(format!("{op}: unix sockets are unavailable")))
    }
}

/// Aborts a spawned task when dropped.
#[cfg(unix)]
struct AbortOnDrop(tokio::task::JoinHandle<()>);

#[cfg(unix)]
impl Drop for AbortOnDrop {
    fn drop(&mut self) {
        self.0.abort();
    }
}

#[derive(Deserialize)]
struct Empty {}

impl StateBackend for RemoteBackend {
    fn get_many<'a>(
        &'a self,
        keys: &'a [String],
    ) -> BoxFuture<'a, StateResult<Vec<Option<Vec<u8>>>>> {
        Box::pin(async move {
            if keys.is_empty() {
                return Ok(Vec::new());
            }
            let resp: GetManyResp = self.call("get_many", &KeysReq { keys }).await?;
            if resp.values.len() != keys.len() {
                return Err(StateError("get_many: wrong number of values".into()));
            }
            resp.values
                .into_iter()
                .map(|v| v.found.then(|| decode_b64(&v.value)).transpose())
                .collect()
        })
    }

    fn set<'a>(
        &'a self,
        key: &'a str,
        value: Vec<u8>,
        ttl: Option<Duration>,
    ) -> BoxFuture<'a, StateResult<()>> {
        Box::pin(async move {
            let req = SetReq {
                key,
                value: STANDARD.encode(value),
                ttl_ms: ttl_ms(ttl),
            };
            self.call::<_, Empty>("set", &req).await.map(|_| ())
        })
    }

    fn delete<'a>(&'a self, keys: &'a [String]) -> BoxFuture<'a, StateResult<()>> {
        Box::pin(async move {
            if keys.is_empty() {
                return Ok(());
            }
            self.call::<_, Empty>("delete", &KeysReq { keys })
                .await
                .map(|_| ())
        })
    }

    fn set_many<'a>(&'a self, items: &'a [SetItem]) -> BoxFuture<'a, StateResult<()>> {
        Box::pin(async move {
            for chunk in items.chunks(SET_MANY_CHUNK) {
                let req = SetManyReq {
                    items: chunk
                        .iter()
                        .map(|(key, value, ttl)| SetReq {
                            key,
                            value: STANDARD.encode(value),
                            ttl_ms: ttl_ms(*ttl),
                        })
                        .collect(),
                };
                self.call::<_, Empty>("set_many", &req).await?;
            }
            Ok(())
        })
    }

    fn cas<'a>(&'a self, key: &'a str, req: Cas) -> BoxFuture<'a, StateResult<CasOutcome>> {
        Box::pin(async move {
            let body = CasReq {
                key,
                expect_found: req.expect.is_some(),
                expect: STANDARD.encode(req.expect.unwrap_or_default()),
                delete: req.value.is_none(),
                value: STANDARD.encode(req.value.unwrap_or_default()),
                ttl_ms: ttl_ms(req.ttl),
            };
            let resp: CasResp = self.call("cas", &body).await?;
            Ok(CasOutcome {
                swapped: resp.swapped,
                current: resp.found.then(|| decode_b64(&resp.current)).transpose()?,
            })
        })
    }
}

// ---------------------------------------------------------------------------
// Test doubles

/// A backend whose every call fails (the store is down).
#[cfg(test)]
pub struct DownBackend;

#[cfg(test)]
impl StateBackend for DownBackend {
    fn get_many<'a>(&'a self, _: &'a [String]) -> BoxFuture<'a, StateResult<Vec<Option<Vec<u8>>>>> {
        Box::pin(async { Err(StateError("get_many: down".into())) })
    }
    fn set<'a>(
        &'a self,
        _: &'a str,
        _: Vec<u8>,
        _: Option<Duration>,
    ) -> BoxFuture<'a, StateResult<()>> {
        Box::pin(async { Err(StateError("set: down".into())) })
    }
    fn delete<'a>(&'a self, _: &'a [String]) -> BoxFuture<'a, StateResult<()>> {
        Box::pin(async { Err(StateError("delete: down".into())) })
    }
    fn cas<'a>(&'a self, _: &'a str, _: Cas) -> BoxFuture<'a, StateResult<CasOutcome>> {
        Box::pin(async { Err(StateError("cas: down".into())) })
    }
}

/// A backend whose every call waits forever (the store hangs).
#[cfg(test)]
pub struct StalledBackend;

#[cfg(test)]
impl StateBackend for StalledBackend {
    fn get_many<'a>(&'a self, _: &'a [String]) -> BoxFuture<'a, StateResult<Vec<Option<Vec<u8>>>>> {
        Box::pin(std::future::pending())
    }
    fn set<'a>(
        &'a self,
        _: &'a str,
        _: Vec<u8>,
        _: Option<Duration>,
    ) -> BoxFuture<'a, StateResult<()>> {
        Box::pin(std::future::pending())
    }
    fn delete<'a>(&'a self, _: &'a [String]) -> BoxFuture<'a, StateResult<()>> {
        Box::pin(std::future::pending())
    }
    fn cas<'a>(&'a self, _: &'a str, _: Cas) -> BoxFuture<'a, StateResult<CasOutcome>> {
        Box::pin(std::future::pending())
    }
}

/// How [`ReplayBackend`] answers a swap it has already run.
#[cfg(test)]
#[derive(Clone, Copy)]
pub enum Replay {
    /// Runs the same request again and answers with that run (go-redis
    /// resending the EVALSHA after a read timeout or an EOF).
    Resend,
    /// Fails (the reply was lost, or the request was cancelled after the
    /// store ran it).
    Lose,
    /// Never answers (the caller gives up and drops the call).
    Hang,
    /// Never answers and never runs it.
    Stall,
}

/// A store whose first `times` swaps (after `skip` normal ones) take effect
/// but are answered as `replay` says; later calls behave normally.
#[cfg(test)]
pub struct ReplayBackend {
    pub inner: MemoryBackend,
    replay: Replay,
    /// Swaps still to let through, then swaps still to answer as `replay`.
    plan: Mutex<(usize, usize)>,
}

#[cfg(test)]
impl ReplayBackend {
    pub fn new(replay: Replay, times: usize) -> Self {
        Self {
            inner: MemoryBackend::default(),
            replay,
            plan: Mutex::new((0, times)),
        }
    }

    /// Lets the first `skip` swaps through untouched.
    pub fn after(self, skip: usize) -> Self {
        self.plan.lock().unwrap().0 = skip;
        self
    }

    fn take_fault(&self) -> Option<Replay> {
        let mut plan = self.plan.lock().unwrap();
        match *plan {
            (0, 0) => None,
            (0, ref mut left) => {
                *left -= 1;
                Some(self.replay)
            }
            (ref mut skip, _) => {
                *skip -= 1;
                None
            }
        }
    }
}

#[cfg(test)]
impl StateBackend for ReplayBackend {
    fn get_many<'a>(
        &'a self,
        keys: &'a [String],
    ) -> BoxFuture<'a, StateResult<Vec<Option<Vec<u8>>>>> {
        self.inner.get_many(keys)
    }
    fn set<'a>(
        &'a self,
        key: &'a str,
        value: Vec<u8>,
        ttl: Option<Duration>,
    ) -> BoxFuture<'a, StateResult<()>> {
        self.inner.set(key, value, ttl)
    }
    fn delete<'a>(&'a self, keys: &'a [String]) -> BoxFuture<'a, StateResult<()>> {
        self.inner.delete(keys)
    }
    fn cas<'a>(&'a self, key: &'a str, req: Cas) -> BoxFuture<'a, StateResult<CasOutcome>> {
        Box::pin(async move {
            let Some(fault) = self.take_fault() else {
                return Ok(self.inner.cas_now(key, req));
            };
            if matches!(fault, Replay::Stall) {
                return std::future::pending().await;
            }
            self.inner.cas_now(key, req.clone());
            match fault {
                Replay::Resend => Ok(self.inner.cas_now(key, req)),
                Replay::Lose => Err(StateError("cas: reply lost".into())),
                Replay::Hang | Replay::Stall => std::future::pending().await,
            }
        })
    }
}

#[cfg(test)]
impl MemoryBackend {
    /// How long `key` has left to live (None: absent or no TTL).
    pub fn ttl_left(&self, key: &str) -> Option<Duration> {
        let now = now_ms();
        let map = self.lock();
        let exp = map.get(key).filter(|e| e.live(now))?.expires_ms?;
        Some(Duration::from_millis(exp - now))
    }
}

/// Counts the calls that reach the store.
#[cfg(test)]
pub struct CountingBackend {
    inner: MemoryBackend,
    pub calls: std::sync::atomic::AtomicUsize,
}

#[cfg(test)]
impl CountingBackend {
    pub fn new() -> Self {
        Self {
            inner: MemoryBackend::default(),
            calls: Default::default(),
        }
    }

    pub fn count(&self) -> usize {
        self.calls.load(std::sync::atomic::Ordering::SeqCst)
    }

    fn hit(&self) {
        self.calls.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
    }
}

#[cfg(test)]
impl StateBackend for CountingBackend {
    fn get_many<'a>(
        &'a self,
        keys: &'a [String],
    ) -> BoxFuture<'a, StateResult<Vec<Option<Vec<u8>>>>> {
        self.hit();
        self.inner.get_many(keys)
    }
    fn set<'a>(
        &'a self,
        key: &'a str,
        value: Vec<u8>,
        ttl: Option<Duration>,
    ) -> BoxFuture<'a, StateResult<()>> {
        self.hit();
        self.inner.set(key, value, ttl)
    }
    fn delete<'a>(&'a self, keys: &'a [String]) -> BoxFuture<'a, StateResult<()>> {
        self.hit();
        self.inner.delete(keys)
    }
    fn cas<'a>(&'a self, key: &'a str, req: Cas) -> BoxFuture<'a, StateResult<CasOutcome>> {
        self.hit();
        self.inner.cas(key, req)
    }
    fn set_many<'a>(&'a self, items: &'a [SetItem]) -> BoxFuture<'a, StateResult<()>> {
        self.hit();
        self.inner.set_many(items)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[tokio::test]
    async fn memory_cas_get_set_delete_and_ttl() {
        let be = MemoryBackend::default();
        let k = "pool:x".to_string();
        let r = be
            .cas(
                &k,
                Cas {
                    expect: None,
                    value: Some(b"a".to_vec()),
                    ttl: None,
                },
            )
            .await
            .unwrap();
        assert!(r.swapped);
        let r = be
            .cas(
                &k,
                Cas {
                    expect: None,
                    value: Some(b"b".to_vec()),
                    ttl: None,
                },
            )
            .await
            .unwrap();
        assert_eq!(
            r,
            CasOutcome {
                swapped: false,
                current: Some(b"a".to_vec())
            }
        );
        let r = be
            .cas(
                &k,
                Cas {
                    expect: Some(b"a".to_vec()),
                    value: None,
                    ttl: None,
                },
            )
            .await
            .unwrap();
        assert!(r.swapped);
        assert_eq!(get(&be, &k).await.unwrap(), None);
        be.set(&k, b"v".to_vec(), Some(Duration::from_millis(30)))
            .await
            .unwrap();
        assert_eq!(get(&be, &k).await.unwrap(), Some(b"v".to_vec()));
        std::thread::sleep(Duration::from_millis(40));
        assert_eq!(get(&be, &k).await.unwrap(), None);
    }

    #[tokio::test]
    async fn update_retries_on_conflict_and_keeps_without_writing() {
        let be = Arc::new(MemoryBackend::default());
        let key = "ac:k";
        be.set(key, b"1".to_vec(), None).await.unwrap();
        let mut calls = 0;
        let out = update(&*be, key, None, |cur| {
            calls += 1;
            if calls == 1 {
                // Another node writes between our read and our swap.
                be.cas_now(
                    key,
                    Cas {
                        expect: Some(b"1".to_vec()),
                        value: Some(b"2".to_vec()),
                        ttl: None,
                    },
                );
            }
            let n: u32 = std::str::from_utf8(cur.unwrap()).unwrap().parse().unwrap();
            (Next::Put((n + 10).to_string().into_bytes()), n)
        })
        .await
        .unwrap();
        assert_eq!((calls, out), (2, 2));
        assert_eq!(get(&*be, key).await.unwrap(), Some(b"12".to_vec()));
        let out = update(&*be, key, None, |_| (Next::Keep, 7)).await.unwrap();
        assert_eq!(out, 7);
        assert!(update(&DownBackend, key, None, |_| (Next::Keep, ()))
            .await
            .is_err());
    }

    /// A swap the store ran but answered as a conflict with our own value (a
    /// resent EVALSHA) is our write: `f` does not rerun on it.
    #[tokio::test]
    async fn update_takes_a_replayed_answer_as_its_own_write() {
        let be = ReplayBackend::new(Replay::Resend, 2);
        let mut calls = 0;
        update(&be, "ac:k", None, |_| {
            calls += 1;
            (Next::Put(b"mine".to_vec()), ())
        })
        .await
        .unwrap();
        assert_eq!(calls, 1, "f ran once");
        assert_eq!(get(&be, "ac:k").await.unwrap(), Some(b"mine".to_vec()));
        let mut calls = 0;
        update(&be, "ac:k", None, |_| {
            calls += 1;
            (Next::Delete, ())
        })
        .await
        .unwrap();
        assert_eq!(calls, 1, "a replayed delete is ours too");
        assert_eq!(get(&be, "ac:k").await.unwrap(), None);
    }

    /// Conflicts and replayed answers are counted for the periodic report.
    #[tokio::test]
    async fn swaps_count_conflicts_and_replays() {
        let before = STATS.peek();
        let be = ReplayBackend::new(Replay::Resend, 1);
        update(&be, "ac:k", None, |_| (Next::Put(b"1".to_vec()), ()))
            .await
            .unwrap();
        let mut first = true;
        update(&be, "ac:k", None, |cur| {
            if std::mem::take(&mut first) {
                be.inner.cas_now(
                    "ac:k",
                    Cas {
                        expect: cur.map(<[u8]>::to_vec),
                        value: Some(b"other".to_vec()),
                        ttl: None,
                    },
                );
            }
            (Next::Put(b"2".to_vec()), ())
        })
        .await
        .unwrap();
        let after = STATS.peek();
        assert!(after.replays > before.replays);
        assert!(after.conflicts > before.conflicts);
        assert!(after.swaps >= before.swaps + 3);
    }

    /// A store that answers after `delay` and whose swaps always conflict
    /// (another writer wins every time).
    struct SlowContended {
        delay: Duration,
        swaps: std::sync::atomic::AtomicUsize,
    }

    impl StateBackend for SlowContended {
        fn get_many<'a>(
            &'a self,
            keys: &'a [String],
        ) -> BoxFuture<'a, StateResult<Vec<Option<Vec<u8>>>>> {
            Box::pin(async move {
                tokio::time::sleep(self.delay).await;
                Ok(vec![Some(b"0".to_vec()); keys.len()])
            })
        }
        fn set<'a>(
            &'a self,
            _: &'a str,
            _: Vec<u8>,
            _: Option<Duration>,
        ) -> BoxFuture<'a, StateResult<()>> {
            Box::pin(async { Ok(()) })
        }
        fn delete<'a>(&'a self, _: &'a [String]) -> BoxFuture<'a, StateResult<()>> {
            Box::pin(async { Ok(()) })
        }
        fn cas<'a>(&'a self, _: &'a str, _: Cas) -> BoxFuture<'a, StateResult<CasOutcome>> {
            Box::pin(async move {
                tokio::time::sleep(self.delay).await;
                let n = self.swaps.fetch_add(1, std::sync::atomic::Ordering::SeqCst);
                Ok(CasOutcome {
                    swapped: false,
                    current: Some(n.to_string().into_bytes()),
                })
            })
        }
    }

    /// No call has a time limit of its own: a slow store is waited for, and
    /// conflicting swaps are retried until the request making them is
    /// dropped (which stops them).
    #[tokio::test(start_paused = true)]
    async fn calls_follow_the_request_not_a_fixed_deadline() {
        let be = SlowContended {
            delay: Duration::from_secs(10),
            swaps: Default::default(),
        };
        let keys = ["ck:a".to_string()];
        let read = be.get_many(&keys).await.unwrap();
        assert_eq!(read, vec![Some(b"0".to_vec())]);

        let req = update(&be, "ac:k", None, |_| (Next::Put(b"x".to_vec()), ()));
        let cut = tokio::time::timeout(Duration::from_secs(120), req).await;
        assert!(cut.is_err(), "retries run until the request ends");
        let swaps = be.swaps.load(std::sync::atomic::Ordering::SeqCst);
        assert!(swaps > 3, "{swaps} swaps in 120s");
        tokio::time::sleep(Duration::from_secs(60)).await;
        assert_eq!(
            be.swaps.load(std::sync::atomic::Ordering::SeqCst),
            swaps,
            "a dropped request swaps no more"
        );
    }

    #[tokio::test]
    async fn prefetched_reads_once_and_casts_on_the_batch() {
        let be = Arc::new(CountingBackend::new());
        be.inner.set("pool:a", b"1".to_vec(), None).await.unwrap();
        let pre = Prefetched::load(be.clone(), vec!["pool:a".into(), "ck:a".into()])
            .await
            .unwrap();
        assert_eq!(be.count(), 1);
        assert_eq!(get(&pre, "ck:a").await.unwrap(), None);
        let out = update(&pre, "pool:a", None, |cur| {
            (Next::Put(b"2".to_vec()), cur.map(<[u8]>::to_vec))
        })
        .await
        .unwrap();
        assert_eq!(out, Some(b"1".to_vec()));
        assert_eq!(be.count(), 2, "one get_many and one compare-and-swap");
        assert_eq!(get(&pre, "pool:a").await.unwrap(), Some(b"2".to_vec()));
        // A stale batch: the swap conflicts and reruns on the current value.
        be.inner.set("pool:a", b"3".to_vec(), None).await.unwrap();
        let out = update(&pre, "pool:a", None, |cur| {
            (Next::Put(b"4".to_vec()), cur.map(<[u8]>::to_vec))
        })
        .await
        .unwrap();
        assert_eq!(out, Some(b"3".to_vec()));
        assert_eq!(get(&*be, "pool:a").await.unwrap(), Some(b"4".to_vec()));
        assert!(
            Prefetched::load(Arc::new(DownBackend), vec!["pool:a".into()])
                .await
                .is_err()
        );
    }

    #[test]
    fn keys_hide_the_scope_and_the_body_is_the_contract_one() {
        let k = scoped_key("pool", "account:1|proxy:direct|id:none");
        assert!(k.starts_with("pool:") && k.len() == 5 + 64);
        assert!(!k.contains("account"));
        let v: serde_json::Value = serde_json::from_str(&unavailable_body()).unwrap();
        assert_eq!(v["error"]["type"], "codex_shared_state_unavailable");
        assert_eq!(v["error"]["message"], "shared state store unavailable");
    }

    #[test]
    fn state_socket_sits_next_to_the_helper_socket() {
        assert_eq!(
            state_socket_path(Some(Path::new("/run/p/codex.sock"))),
            Some(PathBuf::from("/run/p/codex-state.sock"))
        );
    }

    #[cfg(unix)]
    #[tokio::test]
    async fn remote_backend_speaks_the_statesvc_protocol() {
        use hyper::service::service_fn;
        use hyper_util::rt::TokioIo;

        let dir = std::env::temp_dir().join(format!("a5-state-{}", random_u64()));
        std::fs::create_dir_all(&dir).unwrap();
        let sock = dir.join(STATE_SOCKET_NAME);
        let listener = tokio::net::UnixListener::bind(&sock).unwrap();
        let store = Arc::new(MemoryBackend::default());
        let srv_store = store.clone();
        tokio::spawn(async move {
            loop {
                let Ok((stream, _)) = listener.accept().await else {
                    return;
                };
                let st = srv_store.clone();
                tokio::spawn(async move {
                    let svc = service_fn(move |req: http::Request<hyper::body::Incoming>| {
                        let st = st.clone();
                        async move {
                            let path = req.uri().path().to_string();
                            let body = req.into_body().collect().await.unwrap().to_bytes();
                            let v: serde_json::Value = serde_json::from_slice(&body).unwrap();
                            let out = fake_statesvc(&st, &path, &v).await;
                            Ok::<_, std::convert::Infallible>(http::Response::new(Full::new(
                                Bytes::from(out.to_string()),
                            )))
                        }
                    });
                    let _ = hyper::server::conn::http1::Builder::new()
                        .serve_connection(TokioIo::new(stream), svc)
                        .await;
                });
            }
        });

        let be = RemoteBackend::new(state_socket_path(Some(&dir.join("codex.sock"))));
        let k = "ck:abc".to_string();
        assert_eq!(
            be.get_many(std::slice::from_ref(&k)).await.unwrap(),
            vec![None]
        );
        be.set(&k, b"\x00jar".to_vec(), Some(Duration::from_millis(1500)))
            .await
            .unwrap();
        assert_eq!(get(&be, &k).await.unwrap(), Some(b"\x00jar".to_vec()));
        let r = be
            .cas(
                &k,
                Cas {
                    expect: Some(b"nope".to_vec()),
                    value: Some(b"x".to_vec()),
                    ttl: None,
                },
            )
            .await
            .unwrap();
        assert_eq!(
            r,
            CasOutcome {
                swapped: false,
                current: Some(b"\x00jar".to_vec())
            }
        );
        let r = be
            .cas(
                &k,
                Cas {
                    expect: Some(b"\x00jar".to_vec()),
                    value: None,
                    ttl: None,
                },
            )
            .await
            .unwrap();
        assert!(r.swapped && r.current.is_none());
        be.set(&k, b"y".to_vec(), None).await.unwrap();
        be.delete(std::slice::from_ref(&k)).await.unwrap();
        assert_eq!(get(&*store, &k).await.unwrap(), None);
        // set_many: one call per chunk of SET_MANY_CHUNK items.
        let items: Vec<SetItem> = (0..SET_MANY_CHUNK + 3)
            .map(|i| {
                (
                    format!("pool:r:{i}"),
                    vec![i as u8],
                    Some(Duration::from_secs(5)),
                )
            })
            .collect();
        be.set_many(&items).await.unwrap();
        let keys: Vec<String> = items.iter().map(|(k, _, _)| k.clone()).collect();
        let got = store.get_many(&keys).await.unwrap();
        assert!(got
            .iter()
            .zip(&items)
            .all(|(g, (_, v, _))| g.as_ref() == Some(v)));
        let _ = std::fs::remove_dir_all(&dir);

        let missing = RemoteBackend::new(Some(dir.join("gone.sock")));
        assert!(get(&missing, "pool:x").await.is_err());
        assert!(get(&RemoteBackend::new(None), "pool:x").await.is_err());
    }

    #[cfg(unix)]
    async fn fake_statesvc(
        st: &MemoryBackend,
        path: &str,
        v: &serde_json::Value,
    ) -> serde_json::Value {
        use serde_json::json;
        let ttl = |v: &serde_json::Value| {
            let ms = v["ttl_ms"].as_u64().unwrap_or(0);
            (ms > 0).then(|| Duration::from_secs(ms.div_ceil(1000)))
        };
        let b = |s: &serde_json::Value| STANDARD.decode(s.as_str().unwrap_or("")).unwrap();
        let keys: Vec<String> = v["keys"]
            .as_array()
            .map(|a| a.iter().map(|k| k.as_str().unwrap().to_string()).collect())
            .unwrap_or_default();
        match path {
            "/v1/get_many" => {
                let vals = st.get_many(&keys).await.unwrap();
                json!({"values": vals.into_iter().map(|v| match v {
                    Some(v) => json!({"found": true, "value": STANDARD.encode(v)}),
                    None => json!({"found": false}),
                }).collect::<Vec<_>>()})
            }
            "/v1/set" => {
                st.set(v["key"].as_str().unwrap(), b(&v["value"]), ttl(v))
                    .await
                    .unwrap();
                json!({})
            }
            "/v1/delete" => {
                st.delete(&keys).await.unwrap();
                json!({})
            }
            "/v1/set_many" => {
                for it in v["items"].as_array().unwrap() {
                    st.set(it["key"].as_str().unwrap(), b(&it["value"]), ttl(it))
                        .await
                        .unwrap();
                }
                json!({})
            }
            "/v1/cas" => {
                let req = Cas {
                    expect: v["expect_found"]
                        .as_bool()
                        .unwrap()
                        .then(|| b(&v["expect"])),
                    value: (!v["delete"].as_bool().unwrap()).then(|| b(&v["value"])),
                    ttl: ttl(v),
                };
                let r = st.cas(v["key"].as_str().unwrap(), req).await.unwrap();
                json!({"swapped": r.swapped, "found": r.current.is_some(),
                       "current": STANDARD.encode(r.current.unwrap_or_default())})
            }
            _ => json!({}),
        }
    }
}
