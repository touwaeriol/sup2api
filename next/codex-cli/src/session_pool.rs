#[cfg(test)]
use std::collections::HashSet;
use std::collections::{BTreeMap, BTreeSet, HashMap};
use std::sync::Mutex;
use std::time::{Duration, SystemTime, UNIX_EPOCH};

use http::{HeaderMap, HeaderName, HeaderValue};
use serde::de::DeserializeOwned;
use serde::{Deserialize, Serialize};
use serde_json::Value;

use crate::state_backend::{self, Next, SetItem, SharedBackend, StateBackend, StateResult};

pub const POOL_SIZE_HEADER: &str = "x-sub2api-codex-pool-size";
pub const POOL_TTL_MINUTES_HEADER: &str = "x-sub2api-codex-pool-ttl-min";
pub const TURN_POOL_SIZE_HEADER: &str = "x-sub2api-codex-turn-pool-size";
pub const TURN_POOL_TTL_MINUTES_HEADER: &str = "x-sub2api-codex-turn-ttl-min";

pub const POOL_SIZE_ENV: &str = "SUB2API_CODEX_SESSION_POOL_SIZE";
pub const POOL_TTL_MINUTES_ENV: &str = "SUB2API_CODEX_SESSION_TTL_MINUTES";
pub const TURN_POOL_SIZE_ENV: &str = "SUB2API_CODEX_TURN_POOL_SIZE";
pub const TURN_POOL_TTL_MINUTES_ENV: &str = "SUB2API_CODEX_TURN_TTL_MINUTES";

pub const DEFAULT_SESSION_POOL_SIZE: usize = 4;
pub const MAX_SESSION_POOL_SIZE: usize = 64;
pub const DEFAULT_SESSION_TTL_MINUTES: u64 = 240;
pub const MIN_SESSION_TTL_MINUTES: u64 = 5;
pub const MAX_SESSION_TTL_MINUTES: u64 = 1440;

pub const DEFAULT_TURN_POOL_SIZE: usize = 5;
pub const DEFAULT_TURN_TTL_MINUTES: u64 = 10;
pub const MIN_TURN_TTL_MINUTES: u64 = 1;

const MAX_POOLED_ITEM_OFFSET_MS: u64 = 1_000;

#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct SessionPoolConfig {
    pub pool_size: usize,
    pub ttl: Duration,
    pub turn_pool_size: usize,
    pub turn_ttl: Duration,
}

impl Default for SessionPoolConfig {
    fn default() -> Self {
        Self {
            pool_size: DEFAULT_SESSION_POOL_SIZE,
            ttl: Duration::from_secs(DEFAULT_SESSION_TTL_MINUTES * 60),
            turn_pool_size: DEFAULT_TURN_POOL_SIZE,
            turn_ttl: Duration::from_secs(DEFAULT_TURN_TTL_MINUTES * 60),
        }
    }
}

fn apply_pool_size(target: &mut usize, raw: Option<&str>) {
    if let Some(n) = raw.and_then(|s| s.trim().parse::<usize>().ok()) {
        *target = n.min(MAX_SESSION_POOL_SIZE);
    }
}

fn apply_pool_ttl(target: &mut Duration, raw: Option<&str>, min_minutes: u64) {
    if let Some(m) = raw.and_then(|s| s.trim().parse::<u64>().ok()) {
        *target = Duration::from_secs(m.clamp(min_minutes, MAX_SESSION_TTL_MINUTES) * 60);
    }
}

impl SessionPoolConfig {
    /// Reads pool settings from internal bridge headers (always popped before
    /// trace/send), falling back to environment variables and built-in defaults.
    pub fn take_from_headers(header_map: &mut HeaderMap) -> Self {
        let mut cfg = Self::from_env();
        let pool_size_hdr = pop_header_str(header_map, POOL_SIZE_HEADER);
        let pool_ttl_hdr = pop_header_str(header_map, POOL_TTL_MINUTES_HEADER);
        let turn_size_hdr = pop_header_str(header_map, TURN_POOL_SIZE_HEADER);
        let turn_ttl_hdr = pop_header_str(header_map, TURN_POOL_TTL_MINUTES_HEADER);
        apply_pool_size(&mut cfg.pool_size, pool_size_hdr.as_deref());
        apply_pool_ttl(
            &mut cfg.ttl,
            pool_ttl_hdr.as_deref(),
            MIN_SESSION_TTL_MINUTES,
        );
        apply_pool_size(&mut cfg.turn_pool_size, turn_size_hdr.as_deref());
        apply_pool_ttl(
            &mut cfg.turn_ttl,
            turn_ttl_hdr.as_deref(),
            MIN_TURN_TTL_MINUTES,
        );
        cfg
    }

    pub fn from_env() -> Self {
        let mut cfg = Self::default();
        apply_pool_size(
            &mut cfg.pool_size,
            std::env::var(POOL_SIZE_ENV).ok().as_deref(),
        );
        apply_pool_ttl(
            &mut cfg.ttl,
            std::env::var(POOL_TTL_MINUTES_ENV).ok().as_deref(),
            MIN_SESSION_TTL_MINUTES,
        );
        apply_pool_size(
            &mut cfg.turn_pool_size,
            std::env::var(TURN_POOL_SIZE_ENV).ok().as_deref(),
        );
        apply_pool_ttl(
            &mut cfg.turn_ttl,
            std::env::var(TURN_POOL_TTL_MINUTES_ENV).ok().as_deref(),
            MIN_TURN_TTL_MINUTES,
        );
        cfg
    }
}

fn pop_header_str(header_map: &mut HeaderMap, name: &str) -> Option<String> {
    header_map
        .remove(name)
        .and_then(|v| v.to_str().ok().map(str::trim).map(str::to_string))
        .filter(|s| !s.is_empty())
}

/// A session slot lives at most this many session TTLs from its creation.
const SLOT_HARD_CAP_TTLS: u32 = 3;
/// A turn's continuation routes live this many turn TTLs.
const TURN_CONTINUATION_TTLS: u32 = 2;

fn ms(d: Duration) -> u64 {
    d.as_millis() as u64
}

fn current_unix_ms() -> u64 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis() as u64)
        .unwrap_or(1_767_225_600_000)
}

fn parse_uuid_bytes(raw: &str) -> Option<[u8; 16]> {
    let s = raw.trim();
    if s.len() != 36 {
        return None;
    }
    let bytes_in = s.as_bytes();
    if bytes_in[8] != b'-' || bytes_in[13] != b'-' || bytes_in[18] != b'-' || bytes_in[23] != b'-' {
        return None;
    }
    let mut out = [0u8; 16];
    let mut out_idx = 0usize;
    let mut i = 0usize;
    while i < 36 {
        if bytes_in[i] == b'-' {
            i += 1;
            continue;
        }
        let hi = (bytes_in[i] as char).to_digit(16)? as u8;
        let lo = (bytes_in[i + 1] as char).to_digit(16)? as u8;
        out[out_idx] = (hi << 4) | lo;
        out_idx += 1;
        i += 2;
    }
    Some(out)
}

fn uuid_version_from_bytes(bytes: &[u8; 16]) -> u8 {
    (bytes[6] >> 4) & 0x0f
}

fn uuid_v7_ts_from_bytes(bytes: &[u8; 16]) -> Option<u64> {
    if uuid_version_from_bytes(bytes) != 7 {
        return None;
    }
    let ts = ((bytes[0] as u64) << 40)
        | ((bytes[1] as u64) << 32)
        | ((bytes[2] as u64) << 24)
        | ((bytes[3] as u64) << 16)
        | ((bytes[4] as u64) << 8)
        | (bytes[5] as u64);
    Some(ts)
}

#[cfg_attr(not(test), allow(dead_code))]
pub(crate) fn uuid_v7_ts_ms(raw: &str) -> Option<u64> {
    let bytes = parse_uuid_bytes(raw)?;
    uuid_v7_ts_from_bytes(&bytes)
}

fn write_uuid_v7_ts_ms(bytes: &mut [u8; 16], ts_ms: u64) {
    bytes[0] = ((ts_ms >> 40) & 0xff) as u8;
    bytes[1] = ((ts_ms >> 32) & 0xff) as u8;
    bytes[2] = ((ts_ms >> 24) & 0xff) as u8;
    bytes[3] = ((ts_ms >> 16) & 0xff) as u8;
    bytes[4] = ((ts_ms >> 8) & 0xff) as u8;
    bytes[5] = (ts_ms & 0xff) as u8;
}

fn format_uuid_bytes(bytes: &[u8; 16]) -> String {
    format!(
        "{:02x}{:02x}{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}-{:02x}{:02x}{:02x}{:02x}{:02x}{:02x}",
        bytes[0], bytes[1], bytes[2], bytes[3],
        bytes[4], bytes[5], bytes[6], bytes[7],
        bytes[8], bytes[9], bytes[10], bytes[11],
        bytes[12], bytes[13], bytes[14], bytes[15]
    )
}

fn mint_uuid_v7_with_min_ts(min_ts_ms: u64) -> String {
    let ts_ms = current_unix_ms().max(min_ts_ms);
    let mut bytes = [0u8; 16];
    let _ = getrandom::fill(&mut bytes);
    write_uuid_v7_ts_ms(&mut bytes, ts_ms);
    bytes[6] = (bytes[6] & 0x0f) | 0x70;
    bytes[8] = (bytes[8] & 0x3f) | 0x80;
    format_uuid_bytes(&bytes)
}

/// Ensures a canonical UUIDv7 has timestamp >= `min_ts_ms` while preserving its
/// deterministic lower 80 bits (non-UUID strings are returned unchanged).
fn align_uuid_v7_min_ts(raw: &str, min_ts_ms: u64) -> String {
    if min_ts_ms == 0 {
        return raw.to_string();
    }
    let Some(mut bytes) = parse_uuid_bytes(raw) else {
        return raw.to_string();
    };
    let Some(cur_ts) = uuid_v7_ts_from_bytes(&bytes) else {
        return raw.to_string();
    };
    if cur_ts >= min_ts_ms {
        return raw.to_string();
    }
    write_uuid_v7_ts_ms(&mut bytes, min_ts_ms);
    format_uuid_bytes(&bytes)
}

fn rewrite_uuid_v7_exact_ts(raw: &str, target_ts_ms: u64) -> Option<String> {
    let mut bytes = parse_uuid_bytes(raw)?;
    if uuid_v7_ts_from_bytes(&bytes)? == target_ts_ms {
        return None;
    }
    write_uuid_v7_ts_ms(&mut bytes, target_ts_ms);
    Some(format_uuid_bytes(&bytes))
}

fn mint_distinct_uuid_v7(avoid: Option<&str>, min_ts_ms: u64) -> String {
    let mut id = mint_uuid_v7_with_min_ts(min_ts_ms);
    while avoid.is_some_and(|a| id.eq_ignore_ascii_case(a)) {
        id = mint_uuid_v7_with_min_ts(min_ts_ms);
    }
    id
}

fn lock<T>(m: &Mutex<T>) -> std::sync::MutexGuard<'_, T> {
    m.lock().unwrap_or_else(|e| e.into_inner())
}

/// How stale a slot's last-use time or idle deadline may get before a hit
/// writes it back: a sixteenth of the pool's TTL, at most a minute. Hits on
/// a warm conversation then leave the account's slot table alone.
fn touch_step(ttl: Duration) -> u64 {
    (ms(ttl) / 16).clamp(1, 60_000)
}

/// A last-use time after every one in `used`: wall clock, nudged forward
/// when several uses fall in one millisecond, so the borrow LRU keeps a
/// strict order.
fn use_stamp(used: impl Iterator<Item = u64>, now: u64) -> u64 {
    used.max().map_or(now, |m| now.max(m.saturating_add(1)))
}

/// Moves `at` to `stamp` when it is at least `step` older than `now`.
fn touch(at: &mut u64, now: u64, step: u64, stamp: u64) {
    if now >= at.saturating_add(step) {
        *at = stamp;
    }
}

// ---------------------------------------------------------------------------
// Shared layout (codex 0.7.8+)
//
// One account's pools are split over small keys so that requests of one
// account do not queue on one large value:
//
// - `pool:<sha(scope)>:t2` — the slot table ([`PoolTable`]): both pools'
//   slots and mint floors, ~1.5 KiB at the default sizes (4 + 5 slots). Every
//   decision that changes a slot (a new conversation, a borrow, a new root
//   turn, an expiry, a last-use or idle deadline older than [`touch_step`])
//   is one compare-and-swap here, so the account's slot limits and the root
//   turn window hold across nodes. A hit on a warm conversation (a tool
//   continuation, the next request of the same turn) changes nothing and
//   writes nothing.
// - `pool:<sha(scope)>:r2:<kind>:<sha(raw id)>` — one route per conversation
//   or turn ([`Route`]), written after the table (one `set_many`) with a TTL
//   equal to its own lifetime (session route: its slot's hard deadline; turn
//   routes: the continuation window). Routes are never trimmed. A route lost
//   to a concurrent writer falls back to the slot the conversation or turn
//   owns (`b`, `k`, `g` in the table), so the conversation keeps its slot;
//   only two nodes borrowing for the same brand-new conversation at the same
//   moment can each use their own borrow once (the last route written wins).
// ---------------------------------------------------------------------------

/// What a route key points at.
#[derive(Clone, Copy)]
enum Route {
    /// Conversation (thread, session, parent, prompt cache key) -> session slot.
    Session,
    /// Root turn key or `sub:<root>:<turn>` -> (root_turn_id, turn_id).
    Turn,
    /// Logical root turn -> root turn slot.
    Lineage,
    /// Client turn id (lowercase) -> pooled turn id.
    TurnMap,
}

impl Route {
    fn tag(self) -> &'static str {
        match self {
            Route::Session => "s",
            Route::Turn => "r",
            Route::Lineage => "g",
            Route::TurnMap => "m",
        }
    }
}

/// The route entries one run of the pool algorithms reads (`read`, which a
/// dry run collects so a request can fetch them in one batch) and writes
/// (`writes`, stored after the table landed). Reads see this run's writes.
struct Routes<'a> {
    base: &'a str,
    loaded: &'a HashMap<String, Option<Vec<u8>>>,
    read: Mutex<BTreeSet<String>>,
    /// key -> (value, TTL in ms).
    writes: Mutex<BTreeMap<String, (Vec<u8>, u64)>>,
}

impl<'a> Routes<'a> {
    fn new(base: &'a str, loaded: &'a HashMap<String, Option<Vec<u8>>>) -> Self {
        Self {
            base,
            loaded,
            read: Mutex::default(),
            writes: Mutex::default(),
        }
    }

    fn key(&self, kind: Route, raw: &str) -> String {
        format!(
            "{}:{}:{}",
            self.base,
            kind.tag(),
            state_backend::sha_hex(raw)
        )
    }

    fn get<T: DeserializeOwned>(&self, kind: Route, raw: &str) -> Option<T> {
        if raw.is_empty() {
            return None;
        }
        let key = self.key(kind, raw);
        let pending = lock(&self.writes).get(&key).map(|(v, _)| v.clone());
        let value = pending.or_else(|| self.loaded.get(&key).cloned().flatten());
        lock(&self.read).insert(key);
        value.and_then(|v| serde_json::from_slice(&v).ok())
    }

    /// Stores `value` until `until` (unix ms); nothing when the store already
    /// holds it.
    fn put<T: Serialize>(&self, kind: Route, raw: &str, value: &T, until: u64, now: u64) {
        if raw.is_empty() {
            return;
        }
        let Ok(bytes) = serde_json::to_vec(value) else {
            return;
        };
        let key = self.key(kind, raw);
        let mut writes = lock(&self.writes);
        if self.loaded.get(&key).and_then(Option::as_deref) == Some(bytes.as_slice()) {
            writes.remove(&key);
        } else {
            writes.insert(key, (bytes, until.saturating_sub(now).max(1_000)));
        }
    }

    fn into_read(self) -> Vec<String> {
        self.read
            .into_inner()
            .unwrap_or_else(|e| e.into_inner())
            .into_iter()
            .collect()
    }

    fn into_writes(self) -> Vec<SetItem> {
        self.writes
            .into_inner()
            .unwrap_or_else(|e| e.into_inner())
            .into_iter()
            .map(|(k, (v, ttl))| (k, v, Some(Duration::from_millis(ttl))))
            .collect()
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct SessionSlot {
    #[serde(rename = "i")]
    id: String,
    /// The conversation the slot was minted for (its owner).
    #[serde(rename = "b")]
    bound_logical: String,
    /// Unix milliseconds (shared across nodes, so wall clock).
    #[serde(rename = "d")]
    idle_deadline: u64,
    #[serde(rename = "h")]
    hard_deadline: u64,
    /// Unix ms of the last use (the borrow LRU), refreshed by hits at most
    /// every [`touch_step`].
    #[serde(rename = "u")]
    last_used: u64,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct SessionRoute {
    #[serde(rename = "x")]
    slot_idx: usize,
    #[serde(rename = "i")]
    id: String,
}

#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
struct SessionTable {
    #[serde(rename = "l")]
    last_ts_ms: u64,
    #[serde(rename = "s")]
    slots: Vec<Option<SessionSlot>>,
}

/// Bounded per-account `session/thread` slot pool (default 4 slots / 240 min).
///
/// Only hits from a slot's primary `bound_logical` conversation extend its
/// `idle_deadline` (capped by `hard_deadline = created_at + 3 * ttl`), so active
/// long coding sessions stay warm while overflow borrows from excess concurrent
/// conversations NEVER extend `idle_deadline` or pin the 4 slots forever.
struct SessionSlotPool<'a> {
    pool_size: usize,
    ttl: Duration,
    state: Mutex<SessionTable>,
    routes: &'a Routes<'a>,
}

impl<'a> SessionSlotPool<'a> {
    /// A view over one account's loaded table; `into_state` hands it back.
    fn from_state(
        pool_size: usize,
        ttl: Duration,
        mut st: SessionTable,
        routes: &'a Routes<'a>,
    ) -> Self {
        st.slots.resize_with(pool_size, || None);
        Self {
            pool_size,
            ttl,
            state: Mutex::new(st),
            routes,
        }
    }

    fn into_state(self) -> SessionTable {
        self.state.into_inner().unwrap_or_else(|e| e.into_inner())
    }

    /// Points `logical_id` at slot `idx` until the slot's hard deadline.
    fn route(&self, logical_id: &str, idx: usize, id: &str, until: u64, now: u64) {
        let r = SessionRoute {
            slot_idx: idx,
            id: id.to_string(),
        };
        self.routes.put(Route::Session, logical_id, &r, until, now);
    }

    fn resolve(&self, logical_id: &str, avoid_id: Option<&str>) -> String {
        if self.pool_size == 0 {
            return logical_id.to_string();
        }
        let mut st = lock(&self.state);
        let now = current_unix_ms();
        let step = touch_step(self.ttl);

        for slot_opt in &mut st.slots {
            if slot_opt
                .as_ref()
                .is_some_and(|s| now >= s.idle_deadline || now >= s.hard_deadline)
            {
                *slot_opt = None;
            }
        }

        let stamp = use_stamp(st.slots.iter().flatten().map(|s| s.last_used), now);

        if !logical_id.is_empty() {
            // The conversation's route or, when that was lost to a
            // concurrent writer, the slot it owns.
            let routed = self
                .routes
                .get::<SessionRoute>(Route::Session, logical_id)
                .filter(|r| {
                    st.slots
                        .get(r.slot_idx)
                        .and_then(Option::as_ref)
                        .is_some_and(|s| s.id == r.id)
                })
                .map(|r| r.slot_idx);
            let hit = routed.or_else(|| {
                st.slots
                    .iter()
                    .position(|s| s.as_ref().is_some_and(|s| s.bound_logical == logical_id))
            });
            if let Some(idx) = hit {
                let slot = st.slots[idx].as_mut().expect("hit slot is live");
                if avoid_id != Some(slot.id.as_str()) {
                    touch(&mut slot.last_used, now, step, stamp);
                    if slot.bound_logical == logical_id {
                        let d = now.saturating_add(ms(self.ttl)).min(slot.hard_deadline);
                        if d >= slot.idle_deadline.saturating_add(step) {
                            slot.idle_deadline = d;
                        }
                    }
                    let (id, until) = (slot.id.clone(), slot.hard_deadline);
                    self.route(logical_id, idx, &id, until, now);
                    return id;
                }
            }
        }

        if let Some(idx) = st.slots.iter().position(Option::is_none) {
            let min_ts = st.last_ts_ms.saturating_add(1);
            let new_id = mint_distinct_uuid_v7(avoid_id, min_ts);
            if let Some(ts) = uuid_v7_ts_ms(&new_id) {
                st.last_ts_ms = st.last_ts_ms.max(ts);
            }
            let hard_deadline = now + ms(self.ttl.saturating_mul(SLOT_HARD_CAP_TTLS));
            let idle_deadline = now + ms(self.ttl);
            st.slots[idx] = Some(SessionSlot {
                id: new_id.clone(),
                bound_logical: logical_id.to_string(),
                idle_deadline,
                hard_deadline,
                last_used: stamp,
            });
            self.route(logical_id, idx, &new_id, hard_deadline, now);
            return new_id;
        }

        let mut best_lru: Option<(usize, u64)> = None;
        let mut fallback_lru: Option<(usize, u64)> = None;
        for (idx, slot_opt) in st.slots.iter().enumerate() {
            let Some(slot) = slot_opt else {
                continue;
            };
            if fallback_lru.is_none_or(|(_, best)| slot.last_used < best) {
                fallback_lru = Some((idx, slot.last_used));
            }
            if avoid_id == Some(slot.id.as_str()) && self.pool_size > 1 {
                continue;
            }
            if best_lru.is_none_or(|(_, best)| slot.last_used < best) {
                best_lru = Some((idx, slot.last_used));
            }
        }

        let target_idx = best_lru.or(fallback_lru).map(|(i, _)| i).unwrap_or(0);
        let (borrowed_id, until) = {
            let slot = st.slots[target_idx]
                .as_mut()
                .expect("target session slot must exist");
            slot.last_used = stamp;
            (slot.id.clone(), slot.hard_deadline)
        };
        self.route(logical_id, target_idx, &borrowed_id, until, now);
        borrowed_id
    }
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct RootTurnSlot {
    #[serde(rename = "i")]
    id: String,
    #[serde(rename = "o")]
    owner_session: String,
    /// Strict fixed window (`created_at + turn_ttl`, unix ms), NEVER extended
    /// on read, continuation, subagent reference, or overflow borrow.
    #[serde(rename = "e")]
    expires_at: u64,
    /// Unix ms of the last use (the borrow LRU), see [`touch_step`].
    #[serde(rename = "u")]
    last_used: u64,
    /// The root turn admitted into the slot (`root_turn_id == turn_id`).
    #[serde(rename = "k", default, skip_serializing_if = "String::is_empty")]
    turn_key: String,
    /// The logical root turn the slot was minted for.
    #[serde(rename = "g", default, skip_serializing_if = "String::is_empty")]
    logical_root: String,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct RootTurnRoute {
    #[serde(rename = "x")]
    slot_idx: usize,
    #[serde(rename = "r")]
    root_turn_id: String,
    #[serde(rename = "t")]
    turn_id: String,
    #[serde(rename = "e")]
    expires_at: u64,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct RootLineageEntry {
    #[serde(rename = "x")]
    slot_idx: usize,
    #[serde(rename = "r")]
    root_turn_id: String,
    #[serde(rename = "e")]
    expires_at: u64,
}

#[derive(Clone, Debug, PartialEq, Eq, Serialize, Deserialize)]
struct MappedTurnEntry {
    #[serde(rename = "t")]
    turn_id: String,
    #[serde(rename = "e")]
    expires_at: u64,
}

#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
struct TurnTable {
    #[serde(rename = "l")]
    last_ts_ms: u64,
    #[serde(rename = "s")]
    slots: Vec<Option<RootTurnSlot>>,
}

struct ResolvedTurnIds {
    root_turn_id: String,
    parent_turn_id: Option<String>,
    turn_id: String,
}

/// Bounded per-account `root_turn_id` quota pool (default 5 slots / 10 min fixed window).
///
/// - Genuine root user turns (`!is_subagent`) arriving while a quota slot is free
///   are admitted directly into that slot (`expires_at = now + turn_ttl`) and emit
///   authentic official `root_turn_id == turn_id` across all tool continuations of
///   that turn.
/// - Subsequent user turns within the quota allocate the next free slot instead of
///   being pinned back to an old `root_turn_id` by session affinity.
/// - Only when > `pool_size` distinct root turns arrive within the same fixed
///   `turn_ttl` window do excess turns borrow an existing live slot (preferring
///   same `owner_session` to avoid cross-thread drift) with `turn_id != root_turn_id`
///   and WITHOUT extending `slot.expires_at`, guaranteeing that slots rotate on
///   schedule even under continuous burst traffic.
struct RootTurnPool<'a> {
    ttl: Duration,
    state: Mutex<TurnTable>,
    routes: &'a Routes<'a>,
}

impl<'a> RootTurnPool<'a> {
    fn from_state(
        pool_size: usize,
        ttl: Duration,
        mut st: TurnTable,
        routes: &'a Routes<'a>,
    ) -> Self {
        st.slots.resize_with(pool_size, || None);
        Self {
            ttl,
            state: Mutex::new(st),
            routes,
        }
    }

    fn into_state(self) -> TurnTable {
        self.state.into_inner().unwrap_or_else(|e| e.into_inner())
    }

    fn pick_borrow_slot(slots: &[Option<RootTurnSlot>], owner_session: &str) -> usize {
        let mut best_owner_lru: Option<(usize, u64)> = None;
        let mut best_global_lru: Option<(usize, u64)> = None;
        for (idx, slot_opt) in slots.iter().enumerate() {
            let Some(slot) = slot_opt else {
                continue;
            };
            if !owner_session.is_empty()
                && slot.owner_session == owner_session
                && best_owner_lru.is_none_or(|(_, best)| slot.last_used < best)
            {
                best_owner_lru = Some((idx, slot.last_used));
            }
            if best_global_lru.is_none_or(|(_, best)| slot.last_used < best) {
                best_global_lru = Some((idx, slot.last_used));
            }
        }
        best_owner_lru
            .or(best_global_lru)
            .map(|(i, _)| i)
            .unwrap_or(0)
    }

    /// The routes of a root turn resolved to (`root_id`, `turn_id`) in slot
    /// `idx`: the turn, its logical root and the client turn id.
    #[allow(clippy::too_many_arguments)]
    fn record_root_turn(
        &self,
        idx: usize,
        root_id: &str,
        turn_id: &str,
        turn_key: &str,
        logical_root: &str,
        orig_turn_id: Option<&str>,
        cont_exp: u64,
        now: u64,
    ) {
        let route = RootTurnRoute {
            slot_idx: idx,
            root_turn_id: root_id.to_string(),
            turn_id: turn_id.to_string(),
            expires_at: cont_exp,
        };
        self.routes
            .put(Route::Turn, turn_key, &route, cont_exp, now);
        let lineage = RootLineageEntry {
            slot_idx: idx,
            root_turn_id: root_id.to_string(),
            expires_at: cont_exp,
        };
        self.routes
            .put(Route::Lineage, logical_root, &lineage, cont_exp, now);
        if let Some(ot) = orig_turn_id.filter(|s| !s.is_empty()) {
            let mapped = MappedTurnEntry {
                turn_id: turn_id.to_string(),
                expires_at: cont_exp,
            };
            self.routes.put(
                Route::TurnMap,
                &ot.to_ascii_lowercase(),
                &mapped,
                cont_exp,
                now,
            );
        }
    }

    /// The pooled id of client turn `orig_turn_id`: its mapping or, when that
    /// was lost, the root turn admitted under it.
    fn mapped_turn(&self, st: &TurnTable, orig_turn_id: &str, now: u64) -> Option<String> {
        let key = orig_turn_id.trim().to_ascii_lowercase();
        if key.is_empty() {
            return None;
        }
        self.routes
            .get::<MappedTurnEntry>(Route::TurnMap, &key)
            .filter(|m| now < m.expires_at)
            .map(|m| m.turn_id)
            .or_else(|| {
                st.slots
                    .iter()
                    .flatten()
                    .find(|s| s.turn_key.eq_ignore_ascii_case(&key))
                    .map(|s| s.id.clone())
            })
    }

    #[allow(clippy::too_many_arguments)]
    fn resolve_turn(
        &self,
        logical_root: &str,
        orig_turn_id: Option<&str>,
        orig_parent_turn_id: Option<&str>,
        is_subagent: bool,
        owner_session: &str,
        min_ts_ms: u64,
        parent_thread_ts_ms: u64,
    ) -> ResolvedTurnIds {
        let mut st = lock(&self.state);
        let now = current_unix_ms();
        let step = touch_step(self.ttl);
        let cont_exp = now + ms(self.ttl.saturating_mul(TURN_CONTINUATION_TTLS));

        for slot_opt in &mut st.slots {
            if slot_opt.as_ref().is_some_and(|s| now >= s.expires_at) {
                *slot_opt = None;
            }
        }
        let stamp = use_stamp(st.slots.iter().flatten().map(|s| s.last_used), now);

        if !is_subagent {
            let turn_key = orig_turn_id
                .filter(|s| !s.is_empty())
                .unwrap_or(logical_root);
            if let Some(route) = self
                .routes
                .get::<RootTurnRoute>(Route::Turn, turn_key)
                .filter(|r| now < r.expires_at)
            {
                if let Some(Some(slot)) = st.slots.get_mut(route.slot_idx) {
                    if slot.id == route.root_turn_id {
                        touch(&mut slot.last_used, now, step, stamp);
                    }
                }
                return ResolvedTurnIds {
                    root_turn_id: route.root_turn_id,
                    parent_turn_id: None,
                    turn_id: route.turn_id,
                };
            }

            // Admitted already (its routes lost to a concurrent writer), or a
            // free slot to admit it into.
            let admitted = (!turn_key.is_empty())
                .then(|| {
                    st.slots
                        .iter()
                        .position(|s| s.as_ref().is_some_and(|s| s.turn_key == turn_key))
                })
                .flatten();
            let slot_idx = admitted.or_else(|| st.slots.iter().position(Option::is_none));
            if let Some(idx) = slot_idx {
                let root_id = if admitted.is_some() {
                    let slot = st.slots[idx].as_mut().expect("admitted slot is live");
                    touch(&mut slot.last_used, now, step, stamp);
                    slot.id.clone()
                } else {
                    let floor = min_ts_ms.max(st.last_ts_ms.saturating_add(1));
                    let root_id = mint_uuid_v7_with_min_ts(floor);
                    if let Some(ts) = uuid_v7_ts_ms(&root_id) {
                        st.last_ts_ms = st.last_ts_ms.max(ts);
                    }
                    st.slots[idx] = Some(RootTurnSlot {
                        id: root_id.clone(),
                        owner_session: owner_session.to_string(),
                        expires_at: now + ms(self.ttl),
                        last_used: stamp,
                        turn_key: turn_key.to_string(),
                        logical_root: logical_root.to_string(),
                    });
                    root_id
                };
                self.record_root_turn(
                    idx,
                    &root_id,
                    &root_id,
                    turn_key,
                    logical_root,
                    orig_turn_id,
                    cont_exp,
                    now,
                );
                return ResolvedTurnIds {
                    root_turn_id: root_id.clone(),
                    parent_turn_id: None,
                    turn_id: root_id,
                };
            }

            // Overflow beyond `pool_size` root turns within the fixed `ttl` window:
            // borrow an existing slot (preferring same `owner_session`) WITHOUT
            // extending `slot.expires_at`.
            let target_idx = Self::pick_borrow_slot(&st.slots, owner_session);
            let borrowed_root = {
                let slot = st.slots[target_idx]
                    .as_mut()
                    .expect("target root_turn slot must exist");
                slot.last_used = stamp;
                slot.id.clone()
            };
            let r_ts = uuid_v7_ts_ms(&borrowed_root).unwrap_or(0);
            let t_min = min_ts_ms
                .max(r_ts.saturating_add(1))
                .max(st.last_ts_ms.saturating_add(1));
            let turn_id = match orig_turn_id.filter(|s| uuid_v7_ts_ms(s).is_some()) {
                Some(ot) => {
                    let aligned = align_uuid_v7_min_ts(ot, t_min);
                    if !aligned.eq_ignore_ascii_case(&borrowed_root) {
                        aligned
                    } else {
                        mint_distinct_uuid_v7(Some(&borrowed_root), t_min)
                    }
                }
                None => mint_distinct_uuid_v7(Some(&borrowed_root), t_min),
            };
            if let Some(ts) = uuid_v7_ts_ms(&turn_id) {
                st.last_ts_ms = st.last_ts_ms.max(ts);
            }
            self.record_root_turn(
                target_idx,
                &borrowed_root,
                &turn_id,
                turn_key,
                logical_root,
                orig_turn_id,
                cont_exp,
                now,
            );
            return ResolvedTurnIds {
                root_turn_id: borrowed_root,
                parent_turn_id: None,
                turn_id,
            };
        }

        // Subagent (`Root -> Child -> Grandchild`) resolution:
        let lineage = self
            .routes
            .get::<RootLineageEntry>(Route::Lineage, logical_root)
            .filter(|l| now < l.expires_at);
        let (root_slot_idx, effective_root_turn) = if let Some(lin) = lineage {
            if let Some(Some(slot)) = st.slots.get_mut(lin.slot_idx) {
                if slot.id == lin.root_turn_id {
                    touch(&mut slot.last_used, now, step, stamp);
                }
            }
            (lin.slot_idx, lin.root_turn_id)
        } else {
            let owned = (!logical_root.is_empty())
                .then(|| {
                    st.slots
                        .iter()
                        .position(|s| s.as_ref().is_some_and(|s| s.logical_root == logical_root))
                })
                .flatten();
            let (idx, root_id) = if let Some(idx) = owned {
                let slot = st.slots[idx].as_mut().expect("owned slot is live");
                touch(&mut slot.last_used, now, step, stamp);
                (idx, slot.id.clone())
            } else if let Some(idx) = st.slots.iter().position(Option::is_none) {
                let floor = min_ts_ms.max(st.last_ts_ms.saturating_add(1));
                let root_id = mint_uuid_v7_with_min_ts(floor);
                if let Some(ts) = uuid_v7_ts_ms(&root_id) {
                    st.last_ts_ms = st.last_ts_ms.max(ts);
                }
                st.slots[idx] = Some(RootTurnSlot {
                    id: root_id.clone(),
                    owner_session: owner_session.to_string(),
                    expires_at: now + ms(self.ttl),
                    last_used: stamp,
                    turn_key: String::new(),
                    logical_root: logical_root.to_string(),
                });
                (idx, root_id)
            } else {
                let target_idx = Self::pick_borrow_slot(&st.slots, owner_session);
                let slot = st.slots[target_idx]
                    .as_mut()
                    .expect("target root_turn slot must exist");
                slot.last_used = stamp;
                (target_idx, slot.id.clone())
            };
            let lin = RootLineageEntry {
                slot_idx: idx,
                root_turn_id: root_id.clone(),
                expires_at: cont_exp,
            };
            self.routes
                .put(Route::Lineage, logical_root, &lin, cont_exp, now);
            (idx, root_id)
        };

        let root_ts = uuid_v7_ts_ms(&effective_root_turn).unwrap_or(0);
        let effective_parent_turn = orig_parent_turn_id.map(|pt| {
            self.mapped_turn(&st, pt, now).unwrap_or_else(|| {
                let p_min = root_ts.max(parent_thread_ts_ms).saturating_add(1);
                align_uuid_v7_min_ts(pt, p_min)
            })
        });

        let sub_key = orig_turn_id
            .filter(|s| !s.is_empty())
            .map(|ot| format!("sub:{logical_root}:{ot}"));
        if let Some(ref sk) = sub_key {
            if let Some(route) = self
                .routes
                .get::<RootTurnRoute>(Route::Turn, sk)
                .filter(|r| now < r.expires_at)
            {
                return ResolvedTurnIds {
                    root_turn_id: effective_root_turn,
                    parent_turn_id: effective_parent_turn,
                    turn_id: route.turn_id,
                };
            }
        }

        let parent_turn_ts = effective_parent_turn
            .as_deref()
            .and_then(uuid_v7_ts_ms)
            .unwrap_or(0);
        let t_min = min_ts_ms
            .max(root_ts.saturating_add(1))
            .max(parent_turn_ts.saturating_add(1))
            .max(st.last_ts_ms.saturating_add(1));
        let sub_turn_id = match orig_turn_id.filter(|s| uuid_v7_ts_ms(s).is_some()) {
            Some(ot) => {
                let aligned = align_uuid_v7_min_ts(ot, t_min);
                let collides_root = aligned.eq_ignore_ascii_case(&effective_root_turn);
                let collides_parent = effective_parent_turn
                    .as_deref()
                    .is_some_and(|p| aligned.eq_ignore_ascii_case(p));
                if !collides_root && !collides_parent {
                    aligned
                } else {
                    mint_distinct_uuid_v7(Some(&effective_root_turn), t_min)
                }
            }
            None => mint_distinct_uuid_v7(Some(&effective_root_turn), t_min),
        };
        if let Some(ts) = uuid_v7_ts_ms(&sub_turn_id) {
            st.last_ts_ms = st.last_ts_ms.max(ts);
        }
        if let Some(sk) = sub_key {
            let route = RootTurnRoute {
                slot_idx: root_slot_idx,
                root_turn_id: effective_root_turn.clone(),
                turn_id: sub_turn_id.clone(),
                expires_at: cont_exp,
            };
            self.routes.put(Route::Turn, &sk, &route, cont_exp, now);
        }
        if let Some(ot) = orig_turn_id.filter(|s| !s.is_empty()) {
            let mapped = MappedTurnEntry {
                turn_id: sub_turn_id.clone(),
                expires_at: cont_exp,
            };
            self.routes.put(
                Route::TurnMap,
                &ot.to_ascii_lowercase(),
                &mapped,
                cont_exp,
                now,
            );
        }
        ResolvedTurnIds {
            root_turn_id: effective_root_turn,
            parent_turn_id: effective_parent_turn,
            turn_id: sub_turn_id,
        }
    }

    fn lookup_mapped_turn(&self, orig_turn_id: &str) -> Option<String> {
        let st = lock(&self.state);
        self.mapped_turn(&st, orig_turn_id, current_unix_ms())
    }
}

/// Bounded per-account session/thread pool (default 4 / 240 min) and
/// fixed-window `root_turn_id` quota pool (default 5 / 10 min), shared by
/// every node serving the account (layout above).
pub struct SessionPool {
    backend: SharedBackend,
}

impl Default for SessionPool {
    fn default() -> Self {
        Self::new()
    }
}

const POOL_TABLE_VERSION: u32 = 2;
/// An idle account's slot table goes after this at the least.
const POOL_STATE_TTL: Duration = Duration::from_secs(12 * 60 * 60);

/// How long an idle account's slot table lives: no shorter than any route
/// pointing into it (a session route lives to its slot's hard cap,
/// [`SLOT_HARD_CAP_TTLS`] x the session TTL; a turn's continuation routes
/// [`TURN_CONTINUATION_TTLS`] x the turn TTL), so routes never outlive the
/// table.
fn pool_table_ttl(cfg: &SessionPoolConfig) -> Duration {
    POOL_STATE_TTL
        .max(cfg.ttl.saturating_mul(SLOT_HARD_CAP_TTLS))
        .max(cfg.turn_ttl.saturating_mul(TURN_CONTINUATION_TTLS))
}

/// One account's slot table as stored. A pool whose size or TTL changed
/// starts over, as the in-process pools keyed by `(scope, size, ttl)` did.
/// A value that does not decode as this version is an empty table (never an
/// error): the key name carries the format (`t2`), so a later format takes
/// a new key instead of overwriting this one.
#[derive(Clone, Debug, Default, PartialEq, Eq, Serialize, Deserialize)]
struct PoolTable {
    #[serde(rename = "v")]
    version: u32,
    #[serde(rename = "sc")]
    session_cfg: (usize, u64),
    #[serde(rename = "tc")]
    turn_cfg: (usize, u64),
    #[serde(rename = "s")]
    session: SessionTable,
    #[serde(rename = "t")]
    turn: TurnTable,
}

impl PoolTable {
    fn decode(raw: &[u8]) -> Self {
        serde_json::from_slice::<Self>(raw)
            .ok()
            .filter(|s| s.version == POOL_TABLE_VERSION)
            .unwrap_or_default()
    }
}

/// The pools of one account loaded for one request.
struct AccountPools<'a> {
    session: Option<SessionSlotPool<'a>>,
    turn: Option<RootTurnPool<'a>>,
}

impl<'a> AccountPools<'a> {
    fn load(st: &PoolTable, cfg: &SessionPoolConfig, routes: &'a Routes<'a>) -> Self {
        let session_cfg = (cfg.pool_size, ms(cfg.ttl));
        let turn_cfg = (cfg.turn_pool_size, ms(cfg.turn_ttl));
        let session = (cfg.pool_size > 0).then(|| {
            let prev = (st.session_cfg == session_cfg).then(|| st.session.clone());
            SessionSlotPool::from_state(cfg.pool_size, cfg.ttl, prev.unwrap_or_default(), routes)
        });
        let turn = (cfg.turn_pool_size > 0).then(|| {
            let prev = (st.turn_cfg == turn_cfg).then(|| st.turn.clone());
            RootTurnPool::from_state(
                cfg.turn_pool_size,
                cfg.turn_ttl,
                prev.unwrap_or_default(),
                routes,
            )
        });
        Self { session, turn }
    }

    fn save(self, cfg: &SessionPoolConfig, mut st: PoolTable) -> PoolTable {
        st.version = POOL_TABLE_VERSION;
        if let Some(sp) = self.session {
            st.session_cfg = (cfg.pool_size, ms(cfg.ttl));
            st.session = sp.into_state();
        }
        if let Some(rtp) = self.turn {
            st.turn_cfg = (cfg.turn_pool_size, ms(cfg.turn_ttl));
            st.turn = rtp.into_state();
        }
        st
    }
}

/// `pool:<sha(scope)>`, the prefix of every pool key of `scope`.
fn pool_base(scope: &str) -> String {
    state_backend::scoped_key("pool", scope)
}

/// The slot table of `scope`'s pools.
pub(crate) fn pool_table_key(scope: &str) -> String {
    format!("{}:t2", pool_base(scope))
}

/// The prefix of `scope`'s route keys.
fn route_base(scope: &str) -> String {
    format!("{}:r2", pool_base(scope))
}

/// Whether a request with these settings and headers touches the pools.
pub(crate) fn pools_in_use(cfg: &SessionPoolConfig, scope: &str, header_map: &HeaderMap) -> bool {
    (cfg.pool_size > 0 || cfg.turn_pool_size > 0)
        && !scope.is_empty()
        && header_str(header_map, "thread-id").is_some()
}

/// The keys a request with these headers reads from the pools (the slot
/// table and the routes its headers name), for the request's prefetch
/// batch. Routes named only in the body are fetched when the pools run.
pub(crate) fn pool_prefetch_keys(
    cfg: &SessionPoolConfig,
    scope: &str,
    header_map: &HeaderMap,
) -> Vec<String> {
    if !pools_in_use(cfg, scope, header_map) {
        return Vec::new();
    }
    let mut keys = vec![pool_table_key(scope)];
    keys.extend(dry_run(&route_base(scope), cfg, |pools| {
        pools.rewrite(cfg, &mut header_map.clone(), None)
    }));
    keys
}

/// The route keys `f` reads, from a run on empty pools: the reads follow
/// from the request alone (a hit only skips some), so the real run finds
/// all of them in the batch.
fn dry_run<T>(
    base: &str,
    cfg: &SessionPoolConfig,
    f: impl FnOnce(&AccountPools<'_>) -> T,
) -> Vec<String> {
    let empty = HashMap::new();
    let routes = Routes::new(base, &empty);
    let pools = AccountPools::load(&PoolTable::default(), cfg, &routes);
    let _ = f(&pools);
    drop(pools);
    routes.into_read()
}

impl SessionPool {
    /// In-process pools (standalone CLI, tests).
    pub fn new() -> Self {
        Self::with_backend(state_backend::memory())
    }

    pub fn with_backend(backend: SharedBackend) -> Self {
        Self { backend }
    }

    /// Loads the account's slot table and the routes `f` reads (one batch),
    /// runs `f` on them, swaps the table in when it changed (`f` reruns on a
    /// conflicting write) and then stores the routes `f` wrote (one batch).
    async fn update_pools<T>(
        be: &dyn StateBackend,
        scope: &str,
        cfg: &SessionPoolConfig,
        mut f: impl FnMut(&AccountPools<'_>) -> T,
    ) -> StateResult<T> {
        let base = route_base(scope);
        let table_key = pool_table_key(scope);
        let mut keys = vec![table_key.clone()];
        keys.extend(dry_run(&base, cfg, &mut f));
        let mut values = be.get_many(&keys).await?.into_iter();
        let table_now = values.next().flatten();
        let loaded: HashMap<String, Option<Vec<u8>>> =
            keys.into_iter().skip(1).zip(values).collect();
        let ttl = Some(pool_table_ttl(cfg));
        // Idempotent: a table holding our own earlier write (a replayed
        // swap) resolves to the same slots and changes nothing.
        let (out, writes) = state_backend::update_from(be, &table_key, ttl, table_now, |cur| {
            let table = cur.map(PoolTable::decode).unwrap_or_default();
            let routes = Routes::new(&base, &loaded);
            let pools = AccountPools::load(&table, cfg, &routes);
            let out = f(&pools);
            let bytes = serde_json::to_vec(&pools.save(cfg, table)).unwrap_or_default();
            let writes = routes.into_writes();
            if cur == Some(bytes.as_slice()) {
                (Next::Keep, (out, writes))
            } else {
                (Next::Put(bytes), (out, writes))
            }
        })
        .await?;
        if !writes.is_empty() {
            be.set_many(&writes).await?;
        }
        Ok(out)
    }

    #[cfg(test)]
    pub(crate) async fn resolve_id(
        &self,
        scope: &str,
        cfg: &SessionPoolConfig,
        logical_id: &str,
        avoid_id: Option<&str>,
    ) -> String {
        if cfg.pool_size == 0 || scope.is_empty() {
            return logical_id.to_string();
        }
        Self::update_pools(&*self.backend, scope, cfg, |p| {
            p.session
                .as_ref()
                .map(|sp| sp.resolve(logical_id, avoid_id))
                .unwrap_or_default()
        })
        .await
        .unwrap()
    }

    /// Rewrites outbound `session-id`, `thread-id`, `x-client-request-id`,
    /// `x-codex-window-id`, `x-codex-parent-thread-id`, `x-codex-turn-metadata`,
    /// `client_metadata`, `prompt_cache_key`, and thread/turn-bound `input[]`
    /// item identifiers into the account's bounded session slots (default 4 / 240 min)
    /// and fixed-window `root_turn_id` quota slots (default 5 / 10 min) while
    /// preserving official `root_turn_id == turn_id` on admitted root user turns
    /// and all parent/subagent/prefix invariants.
    ///
    /// Returns `Some(updated_json_bytes)` when the JSON body was modified, and
    /// an error (nothing rewritten) when the shared state is unavailable.
    pub(crate) async fn rewrite_outbound_request(
        &self,
        scope: &str,
        cfg: &SessionPoolConfig,
        header_map: &mut HeaderMap,
        plain_json: Option<&[u8]>,
    ) -> StateResult<Option<Vec<u8>>> {
        self.rewrite_outbound_via(&*self.backend, scope, cfg, header_map, plain_json)
            .await
    }

    /// `rewrite_outbound_request` through `be` (a request's prefetched view:
    /// the first swap uses the batch, a conflict reruns on the current value).
    pub(crate) async fn rewrite_outbound_via(
        &self,
        be: &dyn StateBackend,
        scope: &str,
        cfg: &SessionPoolConfig,
        header_map: &mut HeaderMap,
        plain_json: Option<&[u8]>,
    ) -> StateResult<Option<Vec<u8>>> {
        if !pools_in_use(cfg, scope, header_map) {
            return Ok(None);
        }
        let orig = header_map.clone();
        let (headers, body) = Self::update_pools(be, scope, cfg, |pools| {
            let mut headers = orig.clone();
            let body = pools.rewrite(cfg, &mut headers, plain_json);
            (headers, body)
        })
        .await?;
        *header_map = headers;
        Ok(body)
    }
}

impl AccountPools<'_> {
    fn rewrite(
        &self,
        cfg: &SessionPoolConfig,
        header_map: &mut HeaderMap,
        plain_json: Option<&[u8]>,
    ) -> Option<Vec<u8>> {
        let orig_thread_id = header_str(header_map, "thread-id")?;
        let orig_session_hdr = header_str(header_map, "session-id");
        let orig_parent_hdr = header_str(header_map, "x-codex-parent-thread-id");

        let mut doc_opt: Option<Value> =
            plain_json.and_then(|raw| serde_json::from_slice::<Value>(raw).ok());

        let orig_pck = doc_opt
            .as_ref()
            .and_then(|d| d.get("prompt_cache_key"))
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_string);

        let session_pool = self.session.as_ref();

        let pooled_parent = match (&session_pool, orig_parent_hdr.as_deref()) {
            (Some(sp), Some(p)) => Some(sp.resolve(p, None)),
            (None, Some(p)) => Some(p.to_string()),
            _ => None,
        };
        let avoid_for_thread = match (&orig_parent_hdr, &pooled_parent) {
            (Some(raw_p), Some(pooled_p)) if !raw_p.eq_ignore_ascii_case(&orig_thread_id) => {
                Some(pooled_p.as_str())
            }
            _ => None,
        };
        let pooled_thread = match &session_pool {
            Some(sp) => sp.resolve(&orig_thread_id, avoid_for_thread),
            None => orig_thread_id.clone(),
        };

        let resolve_bare = |raw: &str| -> String {
            if raw.eq_ignore_ascii_case(&orig_thread_id) {
                return pooled_thread.clone();
            }
            if let (Some(raw_p), Some(pooled_p)) = (&orig_parent_hdr, &pooled_parent) {
                if raw.eq_ignore_ascii_case(raw_p) {
                    return pooled_p.clone();
                }
            }
            match &session_pool {
                Some(sp) => sp.resolve(raw, None),
                None => raw.to_string(),
            }
        };

        let resolve_maybe_prefixed = |raw: &str| -> (String, String) {
            if let Some((pfx, rhs)) = split_prefixed_session_key(raw) {
                let bare = resolve_bare(rhs);
                (format!("{pfx}:{bare}"), bare)
            } else {
                let bare = resolve_bare(raw);
                (bare.clone(), bare)
            }
        };

        let (pooled_hdr_session, pooled_body_session) = match orig_session_hdr.as_deref() {
            Some(s) => resolve_maybe_prefixed(s),
            None => (pooled_thread.clone(), pooled_thread.clone()),
        };
        let pooled_pck = orig_pck.as_deref().map(|p| resolve_maybe_prefixed(p).0);

        let hdr_tm_raw = header_str(header_map, "x-codex-turn-metadata");
        let hdr_tm_val = hdr_tm_raw
            .as_deref()
            .and_then(|raw| serde_json::from_str::<Value>(raw).ok());
        let body_cm = doc_opt.as_ref().and_then(|d| d.get("client_metadata"));
        let body_tm_val = body_cm
            .and_then(|cm| cm.get("x-codex-turn-metadata"))
            .and_then(Value::as_str)
            .and_then(|raw| serde_json::from_str::<Value>(raw).ok());
        let pick_meta_str = |key: &str| -> Option<String> {
            let from_val = |v: &Value| {
                v.get(key)
                    .and_then(Value::as_str)
                    .map(str::trim)
                    .filter(|s| !s.is_empty())
                    .map(str::to_string)
            };
            body_tm_val
                .as_ref()
                .and_then(from_val)
                .or_else(|| body_cm.and_then(from_val))
                .or_else(|| hdr_tm_val.as_ref().and_then(from_val))
        };
        let orig_root_turn_id = pick_meta_str("root_turn_id");
        let orig_parent_turn_id = pick_meta_str("parent_turn_id");
        let orig_parent_thread_meta = pick_meta_str("parent_thread_id");
        let orig_turn_id = pick_meta_str("turn_id");
        let request_kind = pick_meta_str("request_kind");
        let thread_source = pick_meta_str("thread_source");
        let orig_ctx_win = pick_meta_str("context_window_id");
        let has_subagent_hdr = header_str(header_map, "x-openai-subagent").is_some()
            || pick_meta_str("x-openai-subagent").is_some();

        let is_memory_without_root = request_kind
            .as_deref()
            .is_some_and(|rk| rk.eq_ignore_ascii_case("memory"))
            && orig_root_turn_id.is_none()
            && orig_parent_turn_id.is_none();
        let is_prewarm = request_kind
            .as_deref()
            .is_some_and(|rk| rk.eq_ignore_ascii_case("prewarm"))
            || doc_opt
                .as_ref()
                .and_then(|d| d.get("generate"))
                .and_then(Value::as_bool)
                == Some(false);

        let orig_thread_ts = uuid_v7_ts_ms(&orig_thread_id).unwrap_or(0);
        let thread_ts = uuid_v7_ts_ms(&pooled_thread).unwrap_or(0);
        let parent_ts = pooled_parent
            .as_deref()
            .and_then(uuid_v7_ts_ms)
            .unwrap_or(0);
        let root_session = pooled_parent.as_deref().unwrap_or(&pooled_thread);
        let root_session_ts = uuid_v7_ts_ms(root_session).unwrap_or(0);

        // Synchronize thread-bound `input[]` item IDs (`at_<uuidv5>`, `msg_<uuidv5>`,
        // and pre-thread UUIDv7 client item timestamps) with `pooled_thread` first so
        // `max_input_item_ts` can floor newly minted turn timestamps (`thread_ts < item_ts <= turn_ts`).
        let mut body_changed = false;
        let mut max_input_item_ts = 0u64;
        if cfg.pool_size > 0 {
            if let Some(ref mut doc) = doc_opt {
                let (changed, max_ts) = rewrite_input_thread_items(
                    doc,
                    &orig_thread_id,
                    orig_thread_ts,
                    &pooled_thread,
                    thread_ts,
                );
                if changed {
                    body_changed = true;
                }
                max_input_item_ts = max_ts;
            }
        }

        let effective_ctx_win = if cfg.pool_size > 0 && thread_ts > 0 {
            orig_ctx_win
                .as_deref()
                .map(|cw| align_uuid_v7_min_ts(cw, thread_ts))
        } else {
            None
        };

        let is_subagent = orig_parent_hdr.is_some()
            || orig_parent_thread_meta.is_some()
            || orig_parent_turn_id.is_some()
            || has_subagent_hdr
            || thread_source
                .as_deref()
                .is_some_and(|ts| ts.eq_ignore_ascii_case("subagent"))
            || match (orig_root_turn_id.as_deref(), orig_turn_id.as_deref()) {
                (Some(rt), Some(ti)) => !rt.eq_ignore_ascii_case(ti),
                _ => false,
            };

        let rt_pool = self
            .turn
            .as_ref()
            .filter(|_| !is_memory_without_root && !is_prewarm);

        let (effective_root_turn, effective_parent_turn, effective_turn_id) =
            if let Some(rtp) = rt_pool {
                let logical_root = orig_root_turn_id
                    .as_deref()
                    .or(orig_parent_turn_id.as_deref())
                    .or(orig_parent_hdr.as_deref())
                    .or(orig_turn_id.as_deref())
                    .unwrap_or(&orig_thread_id);
                let (owner, floor_ts) = if cfg.pool_size > 0 {
                    (
                        root_session,
                        root_session_ts.max(thread_ts).max(max_input_item_ts),
                    )
                } else {
                    ("", max_input_item_ts)
                };
                let resolved = rtp.resolve_turn(
                    logical_root,
                    orig_turn_id.as_deref(),
                    orig_parent_turn_id.as_deref(),
                    is_subagent,
                    owner,
                    floor_ts,
                    parent_ts,
                );
                (
                    Some(resolved.root_turn_id),
                    resolved.parent_turn_id,
                    Some(resolved.turn_id),
                )
            } else {
                (None, None, None)
            };

        if let Some(ref mut doc) = doc_opt {
            if rewrite_input_passthrough_turn_ids(
                doc,
                orig_turn_id.as_deref(),
                effective_turn_id.as_deref(),
                rt_pool,
                if cfg.pool_size > 0 { thread_ts } else { 0 },
            ) {
                body_changed = true;
            }
        }

        // Update HTTP headers consistently when the respective pool is active.
        if cfg.pool_size > 0 {
            set_header(header_map, "thread-id", &pooled_thread);
            set_header(header_map, "x-client-request-id", &pooled_thread);
            if orig_session_hdr.is_some() {
                set_header(header_map, "session-id", &pooled_hdr_session);
            }
            if let Some(ref p_id) = pooled_parent {
                set_header(header_map, "x-codex-parent-thread-id", p_id);
            }
        }
        let win_num = header_str(header_map, "x-codex-window-id")
            .and_then(|w| parse_window_suffix(&w).map(str::to_string))
            .unwrap_or_else(|| "0".to_string());
        let pooled_window_id = format!("{pooled_thread}:{win_num}");
        if cfg.pool_size > 0 {
            set_header(header_map, "x-codex-window-id", &pooled_window_id);
        }

        // Update `x-codex-turn-metadata` header.
        let mut forked_cache: Option<(String, String)> = None;
        let mut resolve_forked = |raw_f: &str| -> String {
            if let Some((ref k, ref v)) = forked_cache {
                if k.eq_ignore_ascii_case(raw_f) {
                    return v.clone();
                }
            }
            let mapped = resolve_bare(raw_f);
            forked_cache = Some((raw_f.to_string(), mapped.clone()));
            mapped
        };

        if let Some(raw_tm) = hdr_tm_raw {
            if let Some(rewritten_tm) = patch_turn_metadata_json(
                &raw_tm,
                cfg.pool_size > 0,
                &pooled_body_session,
                &pooled_thread,
                &pooled_window_id,
                pooled_parent.as_deref(),
                effective_ctx_win.as_deref(),
                effective_root_turn.as_deref(),
                effective_parent_turn.as_deref(),
                effective_turn_id.as_deref(),
                &mut resolve_forked,
            ) {
                set_header(header_map, "x-codex-turn-metadata", &rewritten_tm);
            }
        }

        let doc = doc_opt.as_mut()?;
        let obj = doc.as_object_mut()?;

        if cfg.pool_size > 0 {
            if let Some(ref pck) = pooled_pck {
                if obj.get("prompt_cache_key").and_then(Value::as_str) != Some(pck.as_str()) {
                    obj.insert("prompt_cache_key".to_string(), Value::String(pck.clone()));
                    body_changed = true;
                }
            }
        }

        if let Some(cm) = obj
            .get_mut("client_metadata")
            .and_then(Value::as_object_mut)
        {
            if cfg.pool_size > 0 {
                if cm.contains_key("session_id") {
                    cm.insert(
                        "session_id".to_string(),
                        Value::String(pooled_body_session.clone()),
                    );
                    body_changed = true;
                }
                if cm.contains_key("thread_id") {
                    cm.insert(
                        "thread_id".to_string(),
                        Value::String(pooled_thread.clone()),
                    );
                    body_changed = true;
                }
                if cm.contains_key("x-codex-window-id") {
                    cm.insert(
                        "x-codex-window-id".to_string(),
                        Value::String(pooled_window_id.clone()),
                    );
                    body_changed = true;
                }
                if let Some(ref p_id) = pooled_parent {
                    if cm.contains_key("x-codex-parent-thread-id") {
                        cm.insert(
                            "x-codex-parent-thread-id".to_string(),
                            Value::String(p_id.clone()),
                        );
                        body_changed = true;
                    }
                }
            }
            if let Some(ref rt) = effective_root_turn {
                if cm.contains_key("root_turn_id") {
                    cm.insert("root_turn_id".to_string(), Value::String(rt.clone()));
                    body_changed = true;
                }
            }
            if let Some(ref pt) = effective_parent_turn {
                if cm.contains_key("parent_turn_id") {
                    cm.insert("parent_turn_id".to_string(), Value::String(pt.clone()));
                    body_changed = true;
                }
            }
            if let Some(ref ti) = effective_turn_id {
                if cm.contains_key("turn_id") {
                    cm.insert("turn_id".to_string(), Value::String(ti.clone()));
                    body_changed = true;
                }
            }
            if let Some(raw_tm) = cm.get("x-codex-turn-metadata").and_then(Value::as_str) {
                if let Some(rewritten_tm) = patch_turn_metadata_json(
                    raw_tm,
                    cfg.pool_size > 0,
                    &pooled_body_session,
                    &pooled_thread,
                    &pooled_window_id,
                    pooled_parent.as_deref(),
                    effective_ctx_win.as_deref(),
                    effective_root_turn.as_deref(),
                    effective_parent_turn.as_deref(),
                    effective_turn_id.as_deref(),
                    &mut resolve_forked,
                ) {
                    cm.insert(
                        "x-codex-turn-metadata".to_string(),
                        Value::String(rewritten_tm),
                    );
                    body_changed = true;
                }
            }
        }

        if !body_changed {
            return None;
        }
        serde_json::to_vec(doc).ok()
    }
}

fn extract_message_content_text(content: Option<&Value>) -> String {
    match content {
        Some(Value::String(s)) => s.clone(),
        Some(Value::Array(arr)) => arr
            .iter()
            .filter_map(|p| p.get("text").and_then(Value::as_str))
            .collect(),
        _ => String::new(),
    }
}

fn split_pooled_client_v7_item_id(raw: &str) -> Option<(&'static str, &str)> {
    for prefix in [
        "msg_input_",
        "cu_",
        "ctco_",
        "mtco_",
        "lsco_",
        "fco_",
        "tso_",
    ] {
        if let Some(rest) = raw.strip_prefix(prefix) {
            return Some((prefix, rest));
        }
    }
    None
}

fn rewrite_input_thread_items(
    doc: &mut Value,
    orig_thread_id: &str,
    orig_thread_ts: u64,
    pooled_thread: &str,
    thread_ts: u64,
) -> (bool, u64) {
    let Some(items) = doc.get_mut("input").and_then(Value::as_array_mut) else {
        return (false, 0);
    };
    let thread_changed = !pooled_thread.eq_ignore_ascii_case(orig_thread_id);
    let mut changed = false;
    let mut max_item_ts = 0u64;

    for item in items.iter_mut() {
        let Some(map) = item.as_object_mut() else {
            continue;
        };
        let Some(cur_id) = map.get("id").and_then(Value::as_str).map(str::to_string) else {
            continue;
        };
        let item_type = map.get("type").and_then(Value::as_str).unwrap_or("");

        if thread_changed && item_type == "additional_tools" {
            if let Some(uuid_part) = cur_id.strip_prefix("at_") {
                if parse_uuid_bytes(uuid_part).is_some_and(|b| uuid_version_from_bytes(&b) == 5) {
                    if let Some(tools_val) = map.get("tools") {
                        if let Ok(raw_tools) = serde_json::to_vec(tools_val) {
                            let expected =
                                crate::wire::thread_content_uuid_v5(orig_thread_id, &raw_tools);
                            if uuid_part.eq_ignore_ascii_case(&expected) {
                                let rebound =
                                    crate::wire::thread_content_uuid_v5(pooled_thread, &raw_tools);
                                map.insert(
                                    "id".to_string(),
                                    Value::String(format!("at_{rebound}")),
                                );
                                changed = true;
                            }
                        }
                    }
                }
            }
            continue;
        }

        if thread_changed && (item_type.is_empty() || item_type == "message") {
            let role = map.get("role").and_then(Value::as_str).unwrap_or("");
            if matches!(role, "developer" | "system") {
                if let Some(uuid_part) = cur_id.strip_prefix("msg_") {
                    if parse_uuid_bytes(uuid_part).is_some_and(|b| uuid_version_from_bytes(&b) == 5)
                    {
                        let txt = extract_message_content_text(map.get("content"));
                        let expected =
                            crate::wire::thread_content_uuid_v5(orig_thread_id, txt.as_bytes());
                        if uuid_part.eq_ignore_ascii_case(&expected) {
                            let rebound =
                                crate::wire::thread_content_uuid_v5(pooled_thread, txt.as_bytes());
                            map.insert("id".to_string(), Value::String(format!("msg_{rebound}")));
                            changed = true;
                        }
                    }
                }
                continue;
            }
        }

        if thread_ts > 0 {
            if let Some((prefix, uuid_part)) = split_pooled_client_v7_item_id(&cur_id) {
                if let Some(item_ts) = uuid_v7_ts_ms(uuid_part) {
                    let final_ts = if item_ts < thread_ts {
                        let delta = if orig_thread_ts > 0 && item_ts > orig_thread_ts {
                            (item_ts - orig_thread_ts).min(MAX_POOLED_ITEM_OFFSET_MS)
                        } else {
                            1
                        };
                        let target_ts = thread_ts.saturating_add(delta);
                        if let Some(rewritten_uuid) = rewrite_uuid_v7_exact_ts(uuid_part, target_ts)
                        {
                            map.insert(
                                "id".to_string(),
                                Value::String(format!("{prefix}{rewritten_uuid}")),
                            );
                            changed = true;
                        }
                        target_ts
                    } else {
                        item_ts
                    };
                    max_item_ts = max_item_ts.max(final_ts);
                }
            }
        }
    }

    (changed, max_item_ts)
}

fn rewrite_input_passthrough_turn_ids(
    doc: &mut Value,
    orig_turn_id: Option<&str>,
    effective_turn_id: Option<&str>,
    rt_pool: Option<&RootTurnPool<'_>>,
    thread_ts: u64,
) -> bool {
    let Some(items) = doc.get_mut("input").and_then(Value::as_array_mut) else {
        return false;
    };
    let mut changed = false;
    for item in items.iter_mut() {
        let Some(pt) = item
            .get_mut("internal_chat_message_metadata_passthrough")
            .and_then(Value::as_object_mut)
        else {
            continue;
        };
        let Some(raw_pt_turn) = pt
            .get("turn_id")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_string)
        else {
            continue;
        };
        let replacement = if let (Some(ot), Some(et)) = (orig_turn_id, effective_turn_id) {
            if raw_pt_turn.eq_ignore_ascii_case(ot) {
                Some(et.to_string())
            } else {
                rt_pool.and_then(|rtp| rtp.lookup_mapped_turn(&raw_pt_turn))
            }
        } else {
            rt_pool.and_then(|rtp| rtp.lookup_mapped_turn(&raw_pt_turn))
        }
        .or_else(|| {
            (thread_ts > 0).then(|| align_uuid_v7_min_ts(&raw_pt_turn, thread_ts.saturating_add(1)))
        });

        if let Some(new_tid) = replacement {
            if new_tid != raw_pt_turn {
                pt.insert("turn_id".to_string(), Value::String(new_tid));
                changed = true;
            }
        }
    }
    changed
}

#[allow(clippy::too_many_arguments)]
fn patch_turn_metadata_json<F>(
    raw: &str,
    rewrite_session: bool,
    pooled_session: &str,
    pooled_thread: &str,
    pooled_window_id: &str,
    pooled_parent: Option<&str>,
    effective_ctx_win: Option<&str>,
    effective_root_turn: Option<&str>,
    effective_parent_turn: Option<&str>,
    effective_turn_id: Option<&str>,
    resolve_forked: &mut F,
) -> Option<String>
where
    F: FnMut(&str) -> String,
{
    let mut val: Value = serde_json::from_str(raw).ok()?;
    let obj = val.as_object_mut()?;
    if rewrite_session {
        if obj.contains_key("session_id") {
            obj.insert(
                "session_id".to_string(),
                Value::String(pooled_session.to_string()),
            );
        }
        if obj.contains_key("thread_id") {
            obj.insert(
                "thread_id".to_string(),
                Value::String(pooled_thread.to_string()),
            );
        }
        if obj.contains_key("window_id") {
            obj.insert(
                "window_id".to_string(),
                Value::String(pooled_window_id.to_string()),
            );
        }
        if let Some(cw) = effective_ctx_win {
            if obj.contains_key("context_window_id") {
                obj.insert(
                    "context_window_id".to_string(),
                    Value::String(cw.to_string()),
                );
            }
        }
        if let Some(p_id) = pooled_parent {
            if obj.contains_key("parent_thread_id") {
                obj.insert(
                    "parent_thread_id".to_string(),
                    Value::String(p_id.to_string()),
                );
            }
        }
        if let Some(f) = obj
            .get("forked_from_thread_id")
            .and_then(Value::as_str)
            .map(str::trim)
            .filter(|s| !s.is_empty())
            .map(str::to_string)
        {
            obj.insert(
                "forked_from_thread_id".to_string(),
                Value::String(resolve_forked(&f)),
            );
        }
    }
    if let Some(rt) = effective_root_turn {
        if obj.contains_key("root_turn_id") {
            obj.insert("root_turn_id".to_string(), Value::String(rt.to_string()));
        }
    }
    if let Some(pt) = effective_parent_turn {
        if obj.contains_key("parent_turn_id") {
            obj.insert("parent_turn_id".to_string(), Value::String(pt.to_string()));
        }
    }
    if let Some(ti) = effective_turn_id {
        if obj.contains_key("turn_id") {
            obj.insert("turn_id".to_string(), Value::String(ti.to_string()));
        }
    }
    let json_str = serde_json::to_string(&val).ok()?;
    Some(to_ascii_json_string(&json_str))
}

pub(crate) fn to_ascii_json_string(raw: &str) -> String {
    if raw.is_ascii() {
        return raw.to_string();
    }
    let mut out = String::with_capacity(raw.len() + 16);
    for ch in raw.chars() {
        if (ch as u32) < 0x80 {
            out.push(ch);
        } else if (ch as u32) <= 0xFFFF {
            use std::fmt::Write;
            let _ = write!(out, "\\u{:04x}", ch as u32);
        } else {
            let mut buf = [0u16; 2];
            for unit in ch.encode_utf16(&mut buf) {
                use std::fmt::Write;
                let _ = write!(out, "\\u{:04x}", unit);
            }
        }
    }
    out
}

fn split_prefixed_session_key(raw: &str) -> Option<(&str, &str)> {
    let s = raw.trim();
    let idx = s.find(':')?;
    if idx == 0 || idx >= s.len() - 1 {
        return None;
    }
    let (prefix, rhs) = (&s[..idx], s[idx + 1..].trim());
    if rhs.is_empty() || rhs.parse::<u64>().is_ok() {
        return None;
    }
    let mut bytes = prefix.bytes();
    let first = bytes.next()?;
    if !first.is_ascii_lowercase() {
        return None;
    }
    if !bytes.all(|b| b.is_ascii_lowercase() || b.is_ascii_digit() || b == b'_' || b == b'-') {
        return None;
    }
    Some((prefix, rhs))
}

fn parse_window_suffix(window_id: &str) -> Option<&str> {
    let (_, suffix) = window_id.trim().rsplit_once(':')?;
    let trimmed = suffix.trim();
    if trimmed.is_empty() || trimmed.parse::<u64>().is_err() {
        return None;
    }
    Some(trimmed)
}

fn header_str(header_map: &HeaderMap, name: &str) -> Option<String> {
    header_map
        .get(name)
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_string)
}

fn set_header(header_map: &mut HeaderMap, name: &str, value: &str) {
    if let (Ok(hn), Ok(hv)) = (
        HeaderName::from_bytes(name.as_bytes()),
        HeaderValue::from_str(value),
    ) {
        header_map.insert(hn, hv);
    }
}

#[cfg(test)]
pub(crate) fn unique_count(ids: &[String]) -> usize {
    let set: HashSet<&str> = ids.iter().map(String::as_str).collect();
    set.len()
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::sync::Arc;
    use std::thread;

    #[tokio::test]
    async fn bounds_sessions_extends_owner_idle_ttl_and_expires_despite_overflow_borrows() {
        let pool = SessionPool::new();
        let cfg = SessionPoolConfig {
            pool_size: 4,
            ttl: Duration::from_millis(120),
            turn_pool_size: 5,
            turn_ttl: Duration::from_millis(120),
        };

        // 1. First 4 distinct conversations get 4 distinct slots.
        let mut first_four = Vec::new();
        for i in 0..4 {
            first_four.push(
                pool.resolve_id("account:1", &cfg, &format!("conv-{i}"), None)
                    .await,
            );
        }
        assert_eq!(unique_count(&first_four), 4);
        for id in &first_four {
            assert_eq!(id.len(), 36);
            assert_eq!(&id[14..15], "7");
        }

        // 2. Conversations 5..24 MUST converge into the exact 4 active slots (no 5th ID!).
        let mut overflow = Vec::new();
        for i in 4..24 {
            overflow.push(
                pool.resolve_id("account:1", &cfg, &format!("conv-{i}"), None)
                    .await,
            );
        }
        for id in &overflow {
            assert!(
                first_four.contains(id),
                "overflow conv created unexpected 5th session id {id}"
            );
        }

        // 3. Account 2 is completely isolated from Account 1.
        let acc2_id = pool.resolve_id("account:2", &cfg, "conv-0", None).await;
        assert!(!first_four.contains(&acc2_id));

        // 4. Primary owner hits (`conv-0`) extend slot 0's `idle_deadline`, while continuous
        //    overflow borrows (`conv-overflow-*`) MUST NOT extend slots 1..3 past `ttl`!
        let pinned_id = first_four[0].clone();
        for step in 0..4 {
            thread::sleep(Duration::from_millis(45));
            assert_eq!(
                pool.resolve_id("account:1", &cfg, "conv-0", None).await,
                pinned_id
            );
            let _ = pool
                .resolve_id("account:1", &cfg, &format!("conv-overflow-{step}"), None)
                .await;
        }
        // >180ms elapsed (`ttl = 120ms`): slots 1..3 expired right on schedule despite
        // continuous overflow traffic, while `conv-0`'s actively used slot stays warm!
        let fresh_after_expiry = pool
            .resolve_id("account:1", &cfg, "brand-new-after-idle", None)
            .await;
        assert!(
            !first_four.contains(&fresh_after_expiry),
            "expired slot must mint a fresh UUIDv7 even after overflow traffic"
        );
        assert_eq!(
            pool.resolve_id("account:1", &cfg, "conv-0", None).await,
            pinned_id
        );
    }

    #[tokio::test]
    async fn avoids_parent_collision_for_subagent_and_rewrites_headers_and_body_consistently() {
        let pool = SessionPool::new();
        let cfg = SessionPoolConfig {
            pool_size: 4,
            ttl: Duration::from_secs(600),
            turn_pool_size: 5,
            turn_ttl: Duration::from_secs(600),
        };

        let mut hdrs = HeaderMap::new();
        hdrs.insert("session-id", HeaderValue::from_static("raw-root-1"));
        hdrs.insert("thread-id", HeaderValue::from_static("raw-child-1"));
        hdrs.insert(
            "x-client-request-id",
            HeaderValue::from_static("raw-child-1"),
        );
        hdrs.insert(
            "x-codex-window-id",
            HeaderValue::from_static("raw-child-1:2"),
        );
        hdrs.insert(
            "x-codex-parent-thread-id",
            HeaderValue::from_static("raw-root-1"),
        );
        hdrs.insert(
            "x-codex-turn-metadata",
            HeaderValue::from_static(
                r#"{"session_id":"raw-root-1","thread_id":"raw-child-1","parent_thread_id":"raw-root-1","parent_turn_id":"raw-parent-turn","root_turn_id":"raw-parent-turn","turn_id":"raw-child-turn","window_id":"raw-child-1:2"}"#,
            ),
        );

        let body = serde_json::json!({
            "model": "gpt-6-sol",
            "prompt_cache_key": "raw-root-1",
            "client_metadata": {
                "session_id": "raw-root-1",
                "thread_id": "raw-child-1",
                "root_turn_id": "raw-parent-turn",
                "parent_turn_id": "raw-parent-turn",
                "turn_id": "raw-child-turn",
                "x-codex-window-id": "raw-child-1:2",
                "x-codex-parent-thread-id": "raw-root-1",
                "x-codex-turn-metadata": r#"{"session_id":"raw-root-1","thread_id":"raw-child-1","parent_thread_id":"raw-root-1","parent_turn_id":"raw-parent-turn","root_turn_id":"raw-parent-turn","turn_id":"raw-child-turn","window_id":"raw-child-1:2"}"#
            }
        });
        let raw_body = serde_json::to_vec(&body).unwrap();
        let updated = pool
            .rewrite_outbound_request("account:10", &cfg, &mut hdrs, Some(&raw_body))
            .await
            .unwrap()
            .expect("expected pooled body rewrite");
        let parsed: Value = serde_json::from_slice(&updated).unwrap();

        let out_sess = hdrs.get("session-id").unwrap().to_str().unwrap();
        let out_thr = hdrs.get("thread-id").unwrap().to_str().unwrap();
        let out_parent = hdrs
            .get("x-codex-parent-thread-id")
            .unwrap()
            .to_str()
            .unwrap();
        assert_eq!(out_sess, out_parent);
        assert_ne!(out_thr, out_parent);
        assert_eq!(
            hdrs.get("x-client-request-id").unwrap().to_str().unwrap(),
            out_thr
        );
        assert_eq!(
            hdrs.get("x-codex-window-id").unwrap().to_str().unwrap(),
            format!("{out_thr}:2")
        );
        let hdr_tm: Value =
            serde_json::from_str(hdrs.get("x-codex-turn-metadata").unwrap().to_str().unwrap())
                .unwrap();
        assert_ne!(hdr_tm["root_turn_id"], hdr_tm["turn_id"]);
        assert_eq!(hdr_tm["parent_turn_id"], "raw-parent-turn");
        assert_eq!(parsed["prompt_cache_key"], out_sess);
        assert_eq!(parsed["client_metadata"]["session_id"], out_sess);
        assert_eq!(parsed["client_metadata"]["thread_id"], out_thr);
        assert_eq!(
            parsed["client_metadata"]["root_turn_id"],
            hdr_tm["root_turn_id"]
        );
        assert_eq!(
            parsed["client_metadata"]["parent_turn_id"],
            "raw-parent-turn"
        );
        assert_eq!(parsed["client_metadata"]["turn_id"], hdr_tm["turn_id"]);
        assert_eq!(
            parsed["client_metadata"]["x-codex-window-id"],
            format!("{out_thr}:2")
        );
        let body_tm: Value = serde_json::from_str(
            parsed["client_metadata"]["x-codex-turn-metadata"]
                .as_str()
                .unwrap(),
        )
        .unwrap();
        assert_eq!(body_tm["root_turn_id"], hdr_tm["root_turn_id"]);
        assert_eq!(body_tm["turn_id"], hdr_tm["turn_id"]);
    }

    #[tokio::test]
    async fn admits_real_root_user_turns_with_equal_turn_id_and_rotates_on_fixed_window() {
        let pool = SessionPool::new();
        let def = SessionPoolConfig::default();
        assert_eq!(def.pool_size, 4);
        assert_eq!(def.ttl, Duration::from_secs(240 * 60));
        assert_eq!(def.turn_pool_size, 5);
        assert_eq!(def.turn_ttl, Duration::from_secs(10 * 60));

        // Verify `take_from_headers` parses and unconditionally strips all 4 internal headers.
        let mut hdrs = HeaderMap::new();
        hdrs.insert(POOL_SIZE_HEADER, HeaderValue::from_static("4"));
        hdrs.insert(POOL_TTL_MINUTES_HEADER, HeaderValue::from_static("240"));
        hdrs.insert(TURN_POOL_SIZE_HEADER, HeaderValue::from_static("5"));
        hdrs.insert(TURN_POOL_TTL_MINUTES_HEADER, HeaderValue::from_static("10"));
        let parsed_cfg = SessionPoolConfig::take_from_headers(&mut hdrs);
        assert_eq!(parsed_cfg, def);
        assert!(
            hdrs.is_empty(),
            "all internal pool headers must be stripped"
        );

        let cfg = SessionPoolConfig {
            pool_size: 4,
            ttl: Duration::from_secs(240 * 60),
            turn_pool_size: 5,
            turn_ttl: Duration::from_millis(120),
        };

        let send_user_turn = async |conv: &str, turn: &str| -> (String, String, String) {
            let mut req_hdrs = HeaderMap::new();
            req_hdrs.insert("thread-id", HeaderValue::from_str(conv).unwrap());
            req_hdrs.insert("session-id", HeaderValue::from_str(conv).unwrap());
            req_hdrs.insert(
                "x-codex-turn-metadata",
                HeaderValue::from_str(&format!(
                    r#"{{"session_id":"{conv}","thread_id":"{conv}","root_turn_id":"{turn}","turn_id":"{turn}","request_kind":"turn"}}"#
                ))
                .unwrap(),
            );
            let body = serde_json::json!({
                "model": "gpt-6-astra",
                "prompt_cache_key": conv,
                "client_metadata": {
                    "session_id": conv,
                    "thread_id": conv,
                    "root_turn_id": turn,
                    "turn_id": turn,
                }
            });
            let raw = serde_json::to_vec(&body).unwrap();
            let updated = pool
                .rewrite_outbound_request("account:49", &cfg, &mut req_hdrs, Some(&raw))
                .await
                .unwrap()
                .unwrap();
            let parsed: Value = serde_json::from_slice(&updated).unwrap();
            let thr = req_hdrs
                .get("thread-id")
                .unwrap()
                .to_str()
                .unwrap()
                .to_string();
            let tm: Value = serde_json::from_str(
                req_hdrs
                    .get("x-codex-turn-metadata")
                    .unwrap()
                    .to_str()
                    .unwrap(),
            )
            .unwrap();
            let rt = tm["root_turn_id"].as_str().unwrap().to_string();
            let ti = tm["turn_id"].as_str().unwrap().to_string();
            assert_eq!(parsed["client_metadata"]["root_turn_id"], rt);
            assert_eq!(parsed["client_metadata"]["turn_id"], ti);
            (thr, rt, ti)
        };

        // 1. Multi-turn on the SAME conversation (`conv-0` Turns 0..4):
        //    All 5 genuine user turns within quota MUST be admitted with `root_turn_id == turn_id`
        //    and advance to 5 distinct UUIDv7s instead of sticking to Turn 0's `root_turn_id`!
        let mut first_five_roots = Vec::new();
        for i in 0..5 {
            let (thr, rt, ti) = send_user_turn("conv-0", &format!("user-turn-{i}")).await;
            assert_eq!(
                rt, ti,
                "admitted root user turn {i} must emit official root_turn_id == turn_id"
            );
            assert_eq!(&rt[14..15], "7");
            assert!(uuid_v7_ts_ms(&thr).unwrap() <= uuid_v7_ts_ms(&rt).unwrap());
            // Same-turn tool continuation must keep exact `(rt, ti)`!
            let (_, cont_rt, cont_ti) = send_user_turn("conv-0", &format!("user-turn-{i}")).await;
            assert_eq!((cont_rt, cont_ti), (rt.clone(), ti.clone()));
            first_five_roots.push(rt);
        }
        assert_eq!(
            unique_count(&first_five_roots),
            5,
            "5 user turns on same conversation must advance through 5 distinct root_turn_ids"
        );

        // 2. Burst overflow turns 5..9 within the same 120ms fixed window borrow from the
        //    5 active `root_turn_id`s with `turn_id != root_turn_id` and DO NOT extend the window!
        for step in 5..10 {
            thread::sleep(Duration::from_millis(30));
            let (_, rt, ti) = send_user_turn("conv-0", &format!("overflow-turn-{step}")).await;
            if first_five_roots.contains(&rt) {
                assert_ne!(
                    rt, ti,
                    "overflow borrow must differentiate turn_id from borrowed root_turn_id"
                );
            }
        }

        // 3. Now >150ms elapsed since the initial 120ms window: even though overflow turns
        //    fired every 30ms with zero idle gap, the fixed window expired and the next real
        //    user turn immediately gets a fresh admitted `root_turn_id == turn_id`!
        let (_, fresh_rt, fresh_ti) = send_user_turn("conv-0", "post-window-real-user-turn").await;
        assert_eq!(fresh_rt, fresh_ti);
        assert!(
            !first_five_roots.contains(&fresh_rt),
            "fixed window must expire and mint a fresh root_turn_id despite continuous overflow traffic"
        );
    }

    #[tokio::test]
    async fn nested_subagents_share_root_turn_preserve_parent_turn_and_skip_memory_requests() {
        let pool = SessionPool::new();
        let cfg = SessionPoolConfig {
            pool_size: 4,
            ttl: Duration::from_secs(600),
            turn_pool_size: 5,
            turn_ttl: Duration::from_secs(600),
        };
        let old_root_thr = "019b0000-0000-7000-8000-000000000001";
        let old_root_turn = "019b0000-0001-7000-8000-000000000002";
        let old_child_thr = "019b0000-0002-7000-8000-000000000003";
        let old_child_turn = "019b0000-0003-7000-8000-000000000004";
        let old_gc_thr = "019b0000-0004-7000-8000-000000000005";
        let old_gc_turn = "019b0000-0005-7000-8000-000000000006";
        let old_ctx_win = "019b0000-0000-7000-8000-000000000099";

        let send = async |thr: &str,
                          sess: &str,
                          parent_thr: Option<&str>,
                          parent_turn: Option<&str>,
                          root_turn: &str,
                          turn: &str| {
            let mut h = HeaderMap::new();
            h.insert("thread-id", HeaderValue::from_str(thr).unwrap());
            h.insert("session-id", HeaderValue::from_str(sess).unwrap());
            if let Some(pt) = parent_thr {
                h.insert(
                    "x-codex-parent-thread-id",
                    HeaderValue::from_str(pt).unwrap(),
                );
            }
            let mut tm = serde_json::json!({
                "session_id": sess,
                "thread_id": thr,
                "context_window_id": old_ctx_win,
                "root_turn_id": root_turn,
                "turn_id": turn,
                "request_kind": "turn"
            });
            if let Some(pt) = parent_thr {
                tm["parent_thread_id"] = Value::String(pt.to_string());
            }
            if let Some(pturn) = parent_turn {
                tm["parent_turn_id"] = Value::String(pturn.to_string());
            }
            let tm_str = tm.to_string();
            h.insert(
                "x-codex-turn-metadata",
                HeaderValue::from_str(&tm_str).unwrap(),
            );
            let mut cm = serde_json::json!({
                "session_id": sess,
                "thread_id": thr,
                "root_turn_id": root_turn,
                "turn_id": turn,
                "x-codex-turn-metadata": tm_str
            });
            if let Some(pturn) = parent_turn {
                cm["parent_turn_id"] = Value::String(pturn.to_string());
            }
            let body = serde_json::json!({
                "model": "gpt-6-astra",
                "prompt_cache_key": sess,
                "client_metadata": cm
            });
            let raw = serde_json::to_vec(&body).unwrap();
            let out = pool
                .rewrite_outbound_request("account:99", &cfg, &mut h, Some(&raw))
                .await
                .unwrap()
                .unwrap();
            let parsed: Value = serde_json::from_slice(&out).unwrap();
            let out_tm: Value =
                serde_json::from_str(h.get("x-codex-turn-metadata").unwrap().to_str().unwrap())
                    .unwrap();
            (h, parsed, out_tm)
        };

        // 1. Root turn -> Child subagent -> Grandchild subagent.
        let (rh, rp, rtm) = send(
            old_root_thr,
            old_root_thr,
            None,
            None,
            old_root_turn,
            old_root_turn,
        )
        .await;
        let (ch, cp, ctm) = send(
            old_child_thr,
            old_root_thr,
            Some(old_root_thr),
            Some(old_root_turn),
            old_root_turn,
            old_child_turn,
        )
        .await;
        let (gh, gp, gtm) = send(
            old_gc_thr,
            old_root_thr,
            Some(old_child_thr),
            Some(old_child_turn),
            old_root_turn,
            old_gc_turn,
        )
        .await;

        let root_thr = rh.get("thread-id").unwrap().to_str().unwrap().to_string();
        let child_thr = ch.get("thread-id").unwrap().to_str().unwrap().to_string();
        let gc_thr = gh.get("thread-id").unwrap().to_str().unwrap().to_string();
        assert_ne!(root_thr, child_thr);
        assert_ne!(child_thr, gc_thr);

        let r_root = rtm["root_turn_id"].as_str().unwrap();
        let r_turn = rtm["turn_id"].as_str().unwrap();
        assert_eq!(
            r_root, r_turn,
            "admitted root user turn must satisfy root_turn_id == turn_id"
        );
        assert_eq!(ctm["root_turn_id"], r_root);
        assert_eq!(
            gtm["root_turn_id"], r_root,
            "grandchild must keep root's root_turn_id"
        );
        assert_eq!(
            ctm["parent_turn_id"], r_turn,
            "child parent_turn_id must match parent outbound turn_id"
        );
        assert_eq!(cp["client_metadata"]["parent_turn_id"], r_turn);
        assert_ne!(ctm["turn_id"], r_turn);
        assert_eq!(
            gtm["parent_turn_id"], ctm["turn_id"],
            "grandchild parent_turn_id must match child outbound turn_id"
        );
        assert_eq!(gp["client_metadata"]["parent_turn_id"], ctm["turn_id"]);
        assert_ne!(gtm["turn_id"], ctm["turn_id"]);
        assert_eq!(rp["client_metadata"]["root_turn_id"], r_root);

        // Monotonic UUIDv7 timestamps across thread -> context_window -> root -> child -> grandchild.
        assert!(
            uuid_v7_ts_ms(&root_thr).unwrap()
                <= uuid_v7_ts_ms(rtm["context_window_id"].as_str().unwrap()).unwrap()
        );
        assert!(uuid_v7_ts_ms(&root_thr).unwrap() <= uuid_v7_ts_ms(r_root).unwrap());
        assert!(
            uuid_v7_ts_ms(r_turn).unwrap()
                < uuid_v7_ts_ms(ctm["turn_id"].as_str().unwrap()).unwrap()
        );
        assert!(
            uuid_v7_ts_ms(ctm["turn_id"].as_str().unwrap()).unwrap()
                < uuid_v7_ts_ms(gtm["turn_id"].as_str().unwrap()).unwrap()
        );

        // 2. Memory consolidation (`request_kind: "memory"` without `root_turn_id`) must NOT get `root_turn_id` inserted.
        let mut mem_h = HeaderMap::new();
        mem_h.insert("thread-id", HeaderValue::from_static("mem-thr-1"));
        mem_h.insert(
            "session-id",
            HeaderValue::from_static("memory_consolidation:mem-thr-1"),
        );
        mem_h.insert(
            "x-codex-turn-metadata",
            HeaderValue::from_static(r#"{"session_id":"mem-thr-1","thread_id":"mem-thr-1","turn_id":"019c0000-0000-7000-8000-000000000010","request_kind":"memory"}"#),
        );
        let mem_body = serde_json::json!({
            "model": "gpt-6-astra",
            "client_metadata": {
                "session_id": "mem-thr-1",
                "thread_id": "mem-thr-1",
                "turn_id": "019c0000-0000-7000-8000-000000000010",
                "x-codex-turn-metadata": r#"{"session_id":"mem-thr-1","thread_id":"mem-thr-1","turn_id":"019c0000-0000-7000-8000-000000000010","request_kind":"memory"}"#
            }
        });
        let mem_out = pool
            .rewrite_outbound_request(
                "account:99",
                &cfg,
                &mut mem_h,
                Some(&serde_json::to_vec(&mem_body).unwrap()),
            )
            .await
            .unwrap()
            .unwrap();
        let mem_parsed: Value = serde_json::from_slice(&mem_out).unwrap();
        let mem_hdr_tm: Value = serde_json::from_str(
            mem_h
                .get("x-codex-turn-metadata")
                .unwrap()
                .to_str()
                .unwrap(),
        )
        .unwrap();
        assert!(mem_hdr_tm.get("root_turn_id").is_none());
        assert!(mem_parsed["client_metadata"].get("root_turn_id").is_none());
    }

    #[tokio::test]
    async fn root_turn_overflow_prefers_same_session_slot_without_cross_session_drift() {
        let pool = SessionPool::new();
        let cfg = SessionPoolConfig::default();
        let mut pairs: Vec<(String, String)> = Vec::new();
        for i in 0..10 {
            let old_id = format!("019b0000-{i:04x}-7000-8000-000000000001");
            let old_turn = format!("019b0000-{i:04x}-7000-8000-000000000002");
            let mut h = HeaderMap::new();
            h.insert("thread-id", HeaderValue::from_str(&old_id).unwrap());
            h.insert("session-id", HeaderValue::from_str(&old_id).unwrap());
            let tm_raw = format!(
                r#"{{"session_id":"{old_id}","thread_id":"{old_id}","root_turn_id":"{old_turn}","turn_id":"{old_turn}","request_kind":"turn"}}"#
            );
            h.insert(
                "x-codex-turn-metadata",
                HeaderValue::from_str(&tm_raw).unwrap(),
            );
            let body = serde_json::json!({
                "model": "gpt-6-astra",
                "prompt_cache_key": old_id,
                "client_metadata": {
                    "session_id": old_id,
                    "thread_id": old_id,
                    "root_turn_id": old_turn,
                    "turn_id": old_turn,
                    "x-codex-turn-metadata": tm_raw
                }
            });
            let _ = pool
                .rewrite_outbound_request(
                    "account:49",
                    &cfg,
                    &mut h,
                    Some(&serde_json::to_vec(&body).unwrap()),
                )
                .await
                .unwrap()
                .unwrap();
            let thr = h.get("thread-id").unwrap().to_str().unwrap().to_string();
            let tm: Value =
                serde_json::from_str(h.get("x-codex-turn-metadata").unwrap().to_str().unwrap())
                    .unwrap();
            let rt = tm["root_turn_id"].as_str().unwrap().to_string();
            let ti = tm["turn_id"].as_str().unwrap().to_string();
            assert!(uuid_v7_ts_ms(&thr).unwrap() <= uuid_v7_ts_ms(&rt).unwrap());
            if i < 5 {
                assert_eq!(
                    rt, ti,
                    "first 5 turns within quota must keep root_turn_id == turn_id"
                );
            } else {
                assert!(uuid_v7_ts_ms(&rt).unwrap() < uuid_v7_ts_ms(&ti).unwrap());
            }
            pairs.push((thr, rt));
        }
        // For sessions #5..#9 reusing session slots 1..3 & 0, their borrowed `root_turn_id`
        // must belong to that exact same `thread-id` without cross-session drift!
        assert_eq!(pairs[5], pairs[1]);
        assert_eq!(pairs[6], pairs[2]);
        assert_eq!(pairs[7], pairs[3]);
        assert_eq!(pairs[8].0, pairs[0].0);
        assert!(pairs[8].1 == pairs[0].1 || pairs[8].1 == pairs[4].1);
        assert_eq!(pairs[9], pairs[1]);
    }

    #[tokio::test]
    async fn rebinds_input_uuidv5_items_client_v7_timestamps_and_passthrough_turn_id() {
        let pool = SessionPool::new();
        let cfg = SessionPoolConfig::default();

        let orig_thr = "019b0000-0000-7000-8000-000000000001";
        let orig_turn = "019b0000-0000-7000-8000-000000000099";
        let tools_val =
            serde_json::json!([{"type":"function","name":"shell","parameters":{"type":"object"}}]);
        let tools_bytes = serde_json::to_vec(&tools_val).unwrap();
        let orig_at_id = format!(
            "at_{}",
            crate::wire::thread_content_uuid_v5(orig_thr, &tools_bytes)
        );
        let dev_text = "You are Codex.";
        let orig_dev_id = format!(
            "msg_{}",
            crate::wire::thread_content_uuid_v5(orig_thr, dev_text.as_bytes())
        );
        let orig_user_id = "msg_input_019b0000-0002-7000-8000-111122223333";
        let orig_fco_id = "fco_019b0000-0004-7000-8000-444455556666";

        let build_req = |extra_user: bool| {
            let mut h = HeaderMap::new();
            h.insert("thread-id", HeaderValue::from_static(orig_thr));
            h.insert("session-id", HeaderValue::from_static(orig_thr));
            let tm_raw = format!(
                r#"{{"session_id":"{orig_thr}","thread_id":"{orig_thr}","root_turn_id":"{orig_turn}","turn_id":"{orig_turn}","request_kind":"turn"}}"#
            );
            h.insert(
                "x-codex-turn-metadata",
                HeaderValue::from_str(&tm_raw).unwrap(),
            );
            let mut input = vec![
                serde_json::json!({"id": orig_at_id, "type": "additional_tools", "tools": tools_val}),
                serde_json::json!({"id": orig_dev_id, "type": "message", "role": "developer", "content": [{"type": "input_text", "text": dev_text}]}),
                serde_json::json!({
                    "id": orig_user_id,
                    "type": "message",
                    "role": "user",
                    "content": [{"type": "input_text", "text": "fix bug"}],
                    "internal_chat_message_metadata_passthrough": {"turn_id": orig_turn}
                }),
                serde_json::json!({"type": "function_call", "call_id": "call_1", "name": "shell", "arguments": "{}"}),
                serde_json::json!({"id": orig_fco_id, "type": "function_call_output", "call_id": "call_1", "output": "ok"}),
            ];
            if extra_user {
                input.push(serde_json::json!({
                    "id": "msg_input_019b0000-0006-7000-8000-777788889999",
                    "type": "message",
                    "role": "user",
                    "content": [{"type": "input_text", "text": "turn 2"}]
                }));
            }
            let body = serde_json::json!({
                "model": "gpt-6-astra",
                "prompt_cache_key": orig_thr,
                "client_metadata": {
                    "session_id": orig_thr,
                    "thread_id": orig_thr,
                    "root_turn_id": orig_turn,
                    "turn_id": orig_turn,
                    "x-codex-turn-metadata": tm_raw
                },
                "input": input
            });
            (h, serde_json::to_vec(&body).unwrap())
        };

        let (mut h1, raw1) = build_req(false);
        let out1 = pool
            .rewrite_outbound_request("account:77", &cfg, &mut h1, Some(&raw1))
            .await
            .unwrap()
            .unwrap();
        let p1: Value = serde_json::from_slice(&out1).unwrap();
        let pooled_thr = h1.get("thread-id").unwrap().to_str().unwrap().to_string();
        let thr_ts = uuid_v7_ts_ms(&pooled_thr).unwrap();
        let eff_turn = p1["client_metadata"]["turn_id"]
            .as_str()
            .unwrap()
            .to_string();

        assert_eq!(
            p1["input"][0]["id"],
            format!(
                "at_{}",
                crate::wire::thread_content_uuid_v5(&pooled_thr, &tools_bytes)
            )
        );
        assert_eq!(
            p1["input"][1]["id"],
            format!(
                "msg_{}",
                crate::wire::thread_content_uuid_v5(&pooled_thr, dev_text.as_bytes())
            )
        );
        let u1_id = p1["input"][2]["id"].as_str().unwrap().to_string();
        let fco1_id = p1["input"][4]["id"].as_str().unwrap().to_string();
        let u1_ts = uuid_v7_ts_ms(u1_id.strip_prefix("msg_input_").unwrap()).unwrap();
        let fco1_ts = uuid_v7_ts_ms(fco1_id.strip_prefix("fco_").unwrap()).unwrap();
        let turn_ts = uuid_v7_ts_ms(&eff_turn).unwrap();
        assert!(thr_ts < u1_ts && u1_ts < fco1_ts && fco1_ts <= turn_ts);
        assert!(u1_id.ends_with("8000-111122223333"));
        assert_eq!(
            p1["input"][2]["internal_chat_message_metadata_passthrough"]["turn_id"],
            eff_turn
        );

        // Turn 2 on the same conversation MUST keep the exact same prefix item IDs
        // (`at_`, `msg_`, `u1_id`, `fco1_id`, and Turn 1's mapped `passthrough.turn_id`)!
        let (mut h2, raw2) = build_req(true);
        let out2 = pool
            .rewrite_outbound_request("account:77", &cfg, &mut h2, Some(&raw2))
            .await
            .unwrap()
            .unwrap();
        let p2: Value = serde_json::from_slice(&out2).unwrap();
        assert_eq!(p2["input"][0]["id"], p1["input"][0]["id"]);
        assert_eq!(p2["input"][1]["id"], p1["input"][1]["id"]);
        assert_eq!(p2["input"][2]["id"], u1_id);
        assert_eq!(p2["input"][4]["id"], fco1_id);
        assert_eq!(
            p2["input"][2]["internal_chat_message_metadata_passthrough"]["turn_id"],
            eff_turn
        );

        // WebSocket prewarm (`generate: false` / `request_kind: "prewarm"`) pools `thread-id`
        // without burning a `RootTurnPool` quota slot or overwriting `turn_id: ""`.
        let mut pw_h = HeaderMap::new();
        pw_h.insert("thread-id", HeaderValue::from_static(orig_thr));
        pw_h.insert("session-id", HeaderValue::from_static(orig_thr));
        let pw_tm = format!(
            r#"{{"session_id":"{orig_thr}","thread_id":"{orig_thr}","turn_id":"","request_kind":"prewarm"}}"#
        );
        pw_h.insert(
            "x-codex-turn-metadata",
            HeaderValue::from_str(&pw_tm).unwrap(),
        );
        let pw_body = serde_json::json!({
            "type": "response.create",
            "model": "gpt-6-astra",
            "generate": false,
            "prompt_cache_key": orig_thr,
            "client_metadata": {
                "session_id": orig_thr,
                "thread_id": orig_thr,
                "turn_id": "",
                "x-codex-turn-metadata": pw_tm
            }
        });
        let pw_out = pool
            .rewrite_outbound_request(
                "account:77-pw",
                &SessionPoolConfig {
                    pool_size: 4,
                    ttl: Duration::from_secs(600),
                    turn_pool_size: 1,
                    turn_ttl: Duration::from_secs(600),
                },
                &mut pw_h,
                Some(&serde_json::to_vec(&pw_body).unwrap()),
            )
            .await
            .unwrap()
            .unwrap();
        let pw_parsed: Value = serde_json::from_slice(&pw_out).unwrap();
        assert_eq!(pw_parsed["client_metadata"]["turn_id"], "");
        assert!(pw_parsed["client_metadata"].get("root_turn_id").is_none());
        let pw_hdr_tm: Value =
            serde_json::from_str(pw_h.get("x-codex-turn-metadata").unwrap().to_str().unwrap())
                .unwrap();
        assert_eq!(pw_hdr_tm["turn_id"], "");
        assert!(pw_hdr_tm.get("root_turn_id").is_none());

        // Even when a HeaderMap retains stale handshake `x-codex-turn-metadata`
        // (such as `request_kind: "prewarm"`), a JSON body's own turn metadata
        // takes precedence and enters `RootTurnPool` cleanly.
        let t1_id = "0193f2a0-0000-7000-8000-0000000000a1";
        let t1_tm = format!(
            r#"{{"session_id":"{orig_thr}","thread_id":"{orig_thr}","turn_id":"{t1_id}","root_turn_id":"{t1_id}","request_kind":"turn"}}"#
        );
        let t1_body = serde_json::json!({
            "type": "response.create",
            "model": "gpt-6.3-astra",
            "prompt_cache_key": orig_thr,
            "client_metadata": {
                "session_id": orig_thr,
                "thread_id": orig_thr,
                "turn_id": t1_id,
                "root_turn_id": t1_id,
                "x-codex-turn-metadata": t1_tm
            }
        });
        let t1_out = pool
            .rewrite_outbound_request(
                "account:77-pw",
                &SessionPoolConfig {
                    pool_size: 4,
                    ttl: Duration::from_secs(600),
                    turn_pool_size: 1,
                    turn_ttl: Duration::from_secs(600),
                },
                &mut pw_h,
                Some(&serde_json::to_vec(&t1_body).unwrap()),
            )
            .await
            .unwrap()
            .unwrap();
        let t1_parsed: Value = serde_json::from_slice(&t1_out).unwrap();
        let t1_root = t1_parsed["client_metadata"]["root_turn_id"]
            .as_str()
            .unwrap();
        let t1_turn = t1_parsed["client_metadata"]["turn_id"].as_str().unwrap();
        assert!(!t1_root.is_empty());
        assert_ne!(t1_root, t1_id);
        assert_eq!(t1_root, t1_turn);
    }

    /// One user turn of conversation `conv` through `pool`: the pooled
    /// (thread-id, session-id, prompt_cache_key, root_turn_id, turn_id).
    async fn node_turn(
        pool: &SessionPool,
        cfg: &SessionPoolConfig,
        conv: &str,
        turn: &str,
    ) -> (String, String, String, String, String) {
        let mut h = HeaderMap::new();
        h.insert("thread-id", HeaderValue::from_str(conv).unwrap());
        h.insert("session-id", HeaderValue::from_str(conv).unwrap());
        h.insert(
            "x-codex-turn-metadata",
            HeaderValue::from_str(&format!(
                r#"{{"session_id":"{conv}","thread_id":"{conv}","root_turn_id":"{turn}","turn_id":"{turn}","request_kind":"turn"}}"#
            ))
            .unwrap(),
        );
        let body = serde_json::json!({
            "prompt_cache_key": conv,
            "client_metadata": {"session_id": conv, "thread_id": conv, "root_turn_id": turn, "turn_id": turn}
        });
        let raw = serde_json::to_vec(&body).unwrap();
        let out = pool
            .rewrite_outbound_request("account:63|proxy:abc|id:none", cfg, &mut h, Some(&raw))
            .await
            .unwrap()
            .unwrap();
        let parsed: Value = serde_json::from_slice(&out).unwrap();
        let tm: Value =
            serde_json::from_str(h.get("x-codex-turn-metadata").unwrap().to_str().unwrap())
                .unwrap();
        let hv = |k: &str| h.get(k).unwrap().to_str().unwrap().to_string();
        (
            hv("thread-id"),
            hv("session-id"),
            parsed["prompt_cache_key"].as_str().unwrap().to_string(),
            tm["root_turn_id"].as_str().unwrap().to_string(),
            tm["turn_id"].as_str().unwrap().to_string(),
        )
    }

    fn two_nodes() -> (SessionPool, SessionPool, SharedBackend) {
        let shared = state_backend::memory();
        (
            SessionPool::with_backend(shared.clone()),
            SessionPool::with_backend(shared.clone()),
            shared,
        )
    }

    /// Two helpers (two nodes) on one store behave like one process: the same
    /// conversation gets the same pooled ids on either node, the account
    /// holds at most 4 session slots, and at most 5 root turns per window.
    #[tokio::test]
    async fn two_nodes_share_slots_ids_and_the_root_turn_window() {
        let (a, b, shared) = two_nodes();
        let cfg = SessionPoolConfig::default();
        let conv = "019b0000-0000-7000-8000-00000000c0a1";

        let on_a = node_turn(&a, &cfg, conv, "019b0000-0001-7000-8000-000000000001").await;
        // The tool continuation of the same turn lands on node B.
        let on_b = node_turn(&b, &cfg, conv, "019b0000-0001-7000-8000-000000000001").await;
        assert_eq!(
            on_a, on_b,
            "same thread/session/prompt_cache_key/turn ids on both nodes"
        );
        assert_ne!(on_a.0, conv, "the id is pooled, not passed through");
        assert_eq!(on_a.0, on_a.1);
        assert_eq!(on_a.0, on_a.2);

        // Ten conversations spread over both nodes share 4 slots.
        let mut threads = Vec::new();
        for i in 0..10 {
            let node = if i % 2 == 0 { &a } else { &b };
            let c = format!("019b0000-0000-7000-8000-0000000c{i:04}");
            threads.push(
                node_turn(
                    node,
                    &cfg,
                    &c,
                    &format!("019b0000-0002-7000-8000-00000000{i:04}"),
                )
                .await
                .0,
            );
        }
        assert!(
            unique_count(&threads) <= 4,
            "{} slots",
            unique_count(&threads)
        );

        // A fresh account: 8 user turns alternating nodes within the 10 min
        // window admit exactly 5 root turns (root_turn_id == turn_id).
        let (a, b, _) = two_nodes();
        let mut admitted = Vec::new();
        for i in 0..8 {
            let node = if i % 2 == 0 { &a } else { &b };
            let (_, _, _, root, turn) = node_turn(
                node,
                &cfg,
                conv,
                &format!("019b0000-0003-7000-8000-00000000{i:04}"),
            )
            .await;
            if root == turn {
                admitted.push(root);
            }
        }
        assert_eq!(admitted.len(), 5);
        assert_eq!(unique_count(&admitted), 5);

        // The stored table carries no scope in clear and is small.
        let key = pool_table_key("account:63|proxy:abc|id:none");
        let raw = state_backend::get(&*shared, &key).await.unwrap().unwrap();
        assert!(raw.len() < 4096, "{} bytes", raw.len());
        assert!(!String::from_utf8_lossy(&raw).contains("account:63"));
    }

    /// Both nodes resolving at once (compare-and-swap conflicts) still hand
    /// out at most 4 slots and agree on every conversation's slot.
    #[tokio::test(flavor = "multi_thread", worker_threads = 4)]
    async fn concurrent_nodes_never_exceed_the_pool() {
        let (a, b, _) = two_nodes();
        let (a, b) = (Arc::new(a), Arc::new(b));
        let cfg = SessionPoolConfig::default();
        let mut tasks = Vec::new();
        for i in 0..24 {
            let node = if i % 2 == 0 { a.clone() } else { b.clone() };
            let cfg = cfg.clone();
            tasks.push(tokio::spawn(async move {
                let conv = format!("conv-{}", i % 6);
                let id = node.resolve_id("account:1", &cfg, &conv, None).await;
                (conv, id)
            }));
        }
        let mut by_conv: std::collections::HashMap<String, std::collections::HashSet<String>> =
            Default::default();
        let mut all = Vec::new();
        for t in tasks {
            let (conv, id) = t.await.unwrap();
            by_conv.entry(conv).or_default().insert(id.clone());
            all.push(id);
        }
        assert!(unique_count(&all) <= 4);
        // Conversations that got their own slot keep it; overflow borrows
        // may differ, but never beyond the 4 slots.
        assert!(by_conv.values().all(|ids| ids.len() <= 4));
    }

    /// Routes live in their own keys: hundreds of conversations keep their
    /// pooled ids (nothing is trimmed) while the slot table stays small.
    #[tokio::test]
    async fn routes_are_never_trimmed_and_the_table_stays_small() {
        let (a, b, shared) = two_nodes();
        let cfg = SessionPoolConfig::default();
        let mut first = Vec::new();
        for i in 0..400 {
            let conv = format!("019b0000-0000-7000-8000-{i:012}");
            let turn = format!("019b0000-0004-7000-8000-{i:012}");
            first.push(node_turn(&a, &cfg, &conv, &turn).await);
        }
        for (i, want) in first.iter().enumerate() {
            let conv = format!("019b0000-0000-7000-8000-{i:012}");
            let turn = format!("019b0000-0004-7000-8000-{i:012}");
            assert_eq!(&node_turn(&b, &cfg, &conv, &turn).await, want, "conv {i}");
        }
        let threads: Vec<String> = first.iter().map(|t| t.0.clone()).collect();
        assert_eq!(unique_count(&threads), 4);
        let key = pool_table_key("account:63|proxy:abc|id:none");
        let raw = state_backend::get(&*shared, &key).await.unwrap().unwrap();
        assert!(raw.len() < 4096, "{} bytes", raw.len());
    }

    /// A warm request (the next request of the same turn) reads one batch
    /// and writes nothing: no compare-and-swap, no route write.
    #[tokio::test]
    async fn a_warm_request_reads_one_batch_and_writes_nothing() {
        let counting = Arc::new(state_backend::CountingBackend::new());
        let pool = SessionPool::with_backend(counting.clone());
        let cfg = SessionPoolConfig::default();
        let conv = "019b0000-0000-7000-8000-00000000c0b1";
        let turn = "019b0000-0001-7000-8000-0000000000b1";
        let cold = node_turn(&pool, &cfg, conv, turn).await;
        // Cold: batch, table swap, route batch.
        assert_eq!(counting.count(), 3);
        let warm = node_turn(&pool, &cfg, conv, turn).await;
        assert_eq!(cold, warm);
        assert_eq!(counting.count(), 4, "a warm request is one read");
        // A new user turn of the same conversation: a slot of the turn
        // window changes (one swap) and its routes are stored (one batch).
        node_turn(&pool, &cfg, conv, "019b0000-0001-7000-8000-0000000000b2").await;
        assert_eq!(counting.count(), 7);
    }

    /// Two nodes admitting root turns at once: the window admits exactly
    /// `turn_pool_size` root turns over both, and a turn admitted on one node
    /// gets the same ids on the other even when its routes race.
    #[tokio::test(flavor = "multi_thread", worker_threads = 4)]
    async fn concurrent_nodes_share_the_root_turn_window() {
        let (a, b, _) = two_nodes();
        let (a, b) = (Arc::new(a), Arc::new(b));
        let cfg = SessionPoolConfig::default();
        let conv = "019b0000-0000-7000-8000-00000000c0c1";
        let mut tasks = Vec::new();
        for i in 0..8 {
            for node in [a.clone(), b.clone()] {
                let cfg = cfg.clone();
                tasks.push(tokio::spawn(async move {
                    let turn = format!("019b0000-0005-7000-8000-00000000{i:04}");
                    (i, node_turn(&node, &cfg, conv, &turn).await)
                }));
            }
        }
        let mut by_turn: BTreeMap<usize, Vec<(String, String)>> = BTreeMap::new();
        for t in tasks {
            let (i, r) = t.await.unwrap();
            by_turn.entry(i).or_default().push((r.3, r.4));
        }
        let roots: Vec<String> = by_turn.values().flatten().map(|(r, _)| r.clone()).collect();
        assert_eq!(unique_count(&roots), 5, "five root turns over both nodes");
        let admitted: Vec<&Vec<(String, String)>> = by_turn
            .values()
            .filter(|v| v.iter().any(|(r, t)| r == t))
            .collect();
        assert_eq!(admitted.len(), 5);
        for v in admitted {
            assert_eq!(v[0], v[1], "an admitted turn has one pair of ids");
        }
    }

    const BROKEN_SCOPE: &str = "account:63|proxy:abc|id:none";

    /// A table of another version, a table that does not decode and a
    /// broken route all read as empty, and the request goes on.
    #[tokio::test]
    async fn foreign_or_broken_values_read_as_empty() {
        let (a, _, shared) = two_nodes();
        let cfg = SessionPoolConfig::default();
        let other = serde_json::to_vec(&PoolTable {
            version: POOL_TABLE_VERSION + 1,
            ..Default::default()
        })
        .unwrap();
        assert_eq!(PoolTable::decode(&other), PoolTable::default());

        let id = a.resolve_id(BROKEN_SCOPE, &cfg, "conv", None).await;
        assert_eq!(id.len(), 36);
        // A broken table and a broken route: the conversation gets a slot.
        shared
            .set(&pool_table_key(BROKEN_SCOPE), b"\x00garbage".to_vec(), None)
            .await
            .unwrap();
        let route = format!(
            "{}:s:{}",
            route_base(BROKEN_SCOPE),
            state_backend::sha_hex("conv")
        );
        shared.set(&route, b"[1,2".to_vec(), None).await.unwrap();
        let again = a.resolve_id(BROKEN_SCOPE, &cfg, "conv", None).await;
        assert_eq!(again.len(), 36);
        assert_eq!(a.resolve_id(BROKEN_SCOPE, &cfg, "conv", None).await, again);
    }

    /// A route lost to a concurrent writer: the conversation still finds the
    /// slot it owns, and the admitted turn the slot it was admitted into.
    #[tokio::test]
    async fn a_lost_route_falls_back_to_the_owned_slot() {
        let (a, b, shared) = two_nodes();
        let cfg = SessionPoolConfig::default();
        let conv = "019b0000-0000-7000-8000-00000000c0e1";
        let turn = "019b0000-0007-7000-8000-0000000000e1";
        let first = node_turn(&a, &cfg, conv, turn).await;
        let base = route_base("account:63|proxy:abc|id:none");
        let lost: Vec<String> = [("s", conv.to_string()), ("r", turn.to_string())]
            .iter()
            .map(|(k, raw)| format!("{base}:{k}:{}", state_backend::sha_hex(raw)))
            .collect();
        shared.delete(&lost).await.unwrap();
        assert_eq!(node_turn(&b, &cfg, conv, turn).await, first);
    }

    /// The slot table lives at least as long as the longest slot it holds
    /// (3 x the session TTL), and never less than 12 hours.
    #[tokio::test]
    async fn the_slot_table_outlives_its_longest_slot() {
        let table_ttl = |cfg: SessionPoolConfig| async move {
            let be = Arc::new(state_backend::MemoryBackend::default());
            let pool = SessionPool::with_backend(be.clone());
            node_turn(
                &pool,
                &cfg,
                "conv-ttl",
                "019b0000-0008-7000-8000-0000000000f1",
            )
            .await;
            be.ttl_left(&pool_table_key("account:63|proxy:abc|id:none"))
                .unwrap()
        };
        let hour = Duration::from_secs(3600);
        let default = table_ttl(SessionPoolConfig::default()).await;
        assert!(default > 11 * hour && default <= 12 * hour, "{default:?}");
        let long = SessionPoolConfig {
            ttl: Duration::from_secs(20 * 3600),
            ..SessionPoolConfig::default()
        };
        let long = table_ttl(long).await;
        assert!(long > 59 * hour && long <= 60 * hour, "{long:?}");
        // A turn's continuation routes live 2 x the turn TTL.
        let turns = SessionPoolConfig {
            turn_ttl: Duration::from_secs(10 * 3600),
            ..SessionPoolConfig::default()
        };
        let turns = table_ttl(turns).await;
        assert!(turns > 19 * hour && turns <= 20 * hour, "{turns:?}");
    }

    /// The table swap lands but the route write after it fails: the request
    /// fails, and the next one finds the slot the table recorded (no second
    /// slot, the same ids).
    #[tokio::test]
    async fn a_failed_route_write_after_the_table_swap_finds_the_slot_again() {
        struct NoBatch(SharedBackend);
        impl StateBackend for NoBatch {
            fn get_many<'a>(
                &'a self,
                keys: &'a [String],
            ) -> futures_util::future::BoxFuture<'a, StateResult<Vec<Option<Vec<u8>>>>>
            {
                self.0.get_many(keys)
            }
            fn set<'a>(
                &'a self,
                key: &'a str,
                value: Vec<u8>,
                ttl: Option<Duration>,
            ) -> futures_util::future::BoxFuture<'a, StateResult<()>> {
                self.0.set(key, value, ttl)
            }
            fn delete<'a>(
                &'a self,
                keys: &'a [String],
            ) -> futures_util::future::BoxFuture<'a, StateResult<()>> {
                self.0.delete(keys)
            }
            fn cas<'a>(
                &'a self,
                key: &'a str,
                req: state_backend::Cas,
            ) -> futures_util::future::BoxFuture<'a, StateResult<state_backend::CasOutcome>>
            {
                self.0.cas(key, req)
            }
            fn set_many<'a>(
                &'a self,
                _: &'a [SetItem],
            ) -> futures_util::future::BoxFuture<'a, StateResult<()>> {
                Box::pin(async { Err(state_backend::StateError("set_many: down".into())) })
            }
        }

        let (good, _, shared) = two_nodes();
        let broken = SessionPool::with_backend(Arc::new(NoBatch(shared.clone())));
        let cfg = SessionPoolConfig::default();
        let scope = "account:63|proxy:abc|id:none";
        let conv = "019b0000-0000-7000-8000-00000000c0f1";
        let turn = "019b0000-0009-7000-8000-0000000000f1";
        let mut h = HeaderMap::new();
        h.insert("thread-id", HeaderValue::from_static(conv));
        assert!(broken
            .rewrite_outbound_request(scope, &cfg, &mut h, None)
            .await
            .is_err());
        let raw = state_backend::get(&*shared, &pool_table_key(scope))
            .await
            .unwrap()
            .expect("the table swap landed");
        let slots: Vec<String> = PoolTable::decode(&raw)
            .session
            .slots
            .into_iter()
            .flatten()
            .map(|s| s.id)
            .collect();
        assert_eq!(slots.len(), 1);

        let got = node_turn(&good, &cfg, conv, turn).await;
        assert_eq!(got.0, slots[0], "the recorded slot, not a new one");
        assert_eq!(node_turn(&good, &cfg, conv, turn).await, got);
        let raw = state_backend::get(&*shared, &pool_table_key(scope))
            .await
            .unwrap()
            .unwrap();
        assert_eq!(
            PoolTable::decode(&raw)
                .session
                .slots
                .iter()
                .flatten()
                .count(),
            1
        );
    }

    #[tokio::test]
    async fn an_unavailable_store_fails_the_rewrite_and_leaves_headers_alone() {
        let pool = SessionPool::with_backend(Arc::new(state_backend::DownBackend));
        let mut h = HeaderMap::new();
        h.insert("thread-id", HeaderValue::from_static("conv-1"));
        let before = h.clone();
        let res = pool
            .rewrite_outbound_request("account:1", &SessionPoolConfig::default(), &mut h, None)
            .await;
        assert!(res.is_err());
        assert_eq!(h, before);
    }
}
