//! Relay between the core's loopback WebSocket and the upstream Responses
//! WebSocket.
//!
//! Core → upstream: `response.create` is rewritten per frame (session pool,
//! per-connection turn state, `previous_response_id` ownership check,
//! `x-codex-ws-stream-request-start-ms` restamp, `client_metadata` as a Rust
//! `HashMap`, outbound size limit), every other message passes through. Text
//! goes out in 1 MiB fragments like `request_frames`.
//!
//! Upstream → core: messages pass through unchanged; response ids and the
//! `response.metadata` turn state are recorded. The upstream never receives a
//! Ping or a Close from us; Pongs are automatic (tungstenite) and flushed before
//! the next data frame, as in codex-rs `WsPump`.

use std::collections::{HashMap, HashSet, VecDeque};
use std::future::{poll_fn, Future};
use std::sync::Arc;
use std::task::{ready, Context, Poll};
use std::time::{SystemTime, UNIX_EPOCH};

use bytes::Bytes;
use futures_util::{Sink, SinkExt, Stream, StreamExt};
use http::HeaderMap;
use serde_json::{Map, Value};
use tokio::sync::mpsc;
use tokio_tungstenite::tungstenite::protocol::frame::coding::{CloseCode, Data};
use tokio_tungstenite::tungstenite::protocol::frame::{Fragment, Frame};
use tokio_tungstenite::tungstenite::protocol::CloseFrame;
use tokio_tungstenite::tungstenite::{Error as WsError, Message, Utf8Bytes};
use tokio_util::sync::PollSender;

use crate::cookies::ChatGptCookieStore;
use crate::session_pool::{SessionPool, SessionPoolConfig};
use crate::turn_state::scan_responses_turn;

/// `responses_websocket.rs` `FRAGMENT_SIZE`.
pub(crate) const FRAGMENT_SIZE: usize = 1024 * 1024;
/// `responses_websocket.rs` `RECEIVE_BATCH_SIZE`.
const RECEIVE_BATCH_SIZE: usize = 32;
/// `responses_websocket.rs` `UPLOAD_READ_AHEAD_BYTES`.
const UPLOAD_READ_AHEAD_BYTES: usize = 1024 * 1024;
/// Messages queued toward the core before the relay stops reading upstream.
const TO_CORE_QUEUE: usize = 64;
/// Response ids remembered per upstream connection (oldest dropped first).
const MAX_TRACKED_RESPONSE_IDS: usize = 4096;

pub(crate) const TURN_STATE_KEY: &str = "x-codex-turn-state";
pub(crate) const STREAM_REQUEST_START_MS_KEY: &str = "x-codex-ws-stream-request-start-ms";

/// `responses_websocket.rs` `request_frames`: one Text frame up to 1 MiB,
/// otherwise Text + Continue fragments of 1 MiB.
pub(crate) fn request_frames(text: Utf8Bytes) -> impl Iterator<Item = Message> {
    let (message, mut data) = if text.len() <= FRAGMENT_SIZE {
        (Some(Message::Text(text)), Bytes::new())
    } else {
        (None, Bytes::from(text))
    };
    let mut opcode = Data::Text;
    message.into_iter().chain(std::iter::from_fn(move || {
        if data.is_empty() {
            return None;
        }
        let payload = data.split_to(data.len().min(FRAGMENT_SIZE));
        let fragment = if data.is_empty() {
            Fragment::Final
        } else {
            Fragment::More
        };
        // `message_fragment` keeps the negotiated permessage-deflate for every
        // fragment (fork commit "Preserve negotiated compression when writing
        // WebSocket fragments").
        let frame = Frame::message_fragment(payload, opcode, fragment);
        opcode = Data::Continue;
        Some(Message::Frame(frame))
    }))
}

/// Per user turn turn-state, as `ModelClientSession::turn_state` (a
/// `OnceLock` per turn): the first value of a turn wins, a new turn clears it.
///
/// The 101's `x-codex-turn-state` only counts when a turn opened the
/// connection: the official client opens it for the session prewarm
/// (`generate:false`) without keeping that value, so the prewarm carries no
/// turn state and the first turn carries the one of the prewarm's
/// `response.metadata` (golden-0.174.0/codex-tui/ws-direct). Since 0.178.0 a
/// turn may claim that socket before the warmup is sent and carries no turn
/// state at all (golden codex-0.178.0/codex-tui/ws-direct, the title thread):
/// `ConnState::new` drops the 101's value whenever the handshake metadata is
/// a prewarm's. A prewarm belongs to no turn: it neither sets nor clears the
/// turn key.
#[derive(Debug, Default)]
pub(crate) struct TurnTracker {
    key: Option<String>,
    state: Option<String>,
    handshake: Option<String>,
    started: bool,
    requests: usize,
}

impl TurnTracker {
    pub(crate) fn with_handshake(state: Option<String>) -> Self {
        Self {
            key: None,
            state: None,
            handshake: state,
            started: false,
            requests: 0,
        }
    }

    /// Called for each `response.create`; returns the turn state to carry.
    ///
    /// `key` is the request's turn (turn id or last user message anchor). With
    /// no key the turn cannot be told (design §3.2): an incremental request
    /// (`continuation`: a `previous_response_id` of this connection) stays in
    /// its turn, the connection's first request keeps the turn state, and any
    /// other request starts clean rather than carry a state into what may be a
    /// later user turn. A `prewarm` is no request of a turn here.
    pub(crate) fn on_request(
        &mut self,
        key: Option<String>,
        continuation: bool,
        prewarm: bool,
    ) -> Option<String> {
        if !self.started {
            self.started = true;
            let handshake = self.handshake.take();
            if !prewarm {
                self.state = handshake;
            }
        }
        if prewarm {
            return self.state.clone();
        }
        let first = self.requests == 0;
        self.requests += 1;
        match key {
            Some(k) => match &self.key {
                Some(old) if *old != k => {
                    self.state = None;
                    self.key = Some(k);
                }
                Some(_) => {}
                None => self.key = Some(k),
            },
            None if continuation || first => {}
            None => {
                self.state = None;
                self.key = None;
            }
        }
        self.state.clone()
    }

    pub(crate) fn capture(&mut self, value: &str) {
        let v = value.trim();
        if self.state.is_none() && !v.is_empty() {
            self.state = Some(v.to_string());
        }
    }

    pub(crate) fn evict_current(&mut self) {
        self.state = None;
    }
}

/// Whether the handshake's `x-codex-turn-metadata` is a prewarm's
/// (`request_kind: "prewarm"`): the official startup prewarm opened the socket.
fn opened_by_prewarm(headers: &HeaderMap) -> bool {
    headers
        .get("x-codex-turn-metadata")
        .and_then(|v| v.to_str().ok())
        .and_then(|v| serde_json::from_str::<Value>(v).ok())
        .and_then(|v| {
            v.get("request_kind")?
                .as_str()
                .map(|k| k.eq_ignore_ascii_case("prewarm"))
        })
        .unwrap_or(false)
}

/// Whether `ConnState::observe_upstream` looks at this upstream event (a
/// cheap pre-filter of the event types it handles).
fn observes(text: &str) -> bool {
    [
        "\"response.metadata\"",
        "\"response.created\"",
        "\"response.in_progress\"",
        "\"response.completed\"",
        "\"response.incomplete\"",
        "\"response.failed\"",
        "\"response.done\"",
        "\"error\"",
    ]
    .iter()
    .any(|kind| text.contains(kind))
}

/// Messages from the core kept while a frame waits on the store; past this
/// the core is not read until the frame is ready.
const MAX_HELD_MESSAGES: usize = 8;

/// What to do with one message from the core.
#[derive(Debug, PartialEq, Eq)]
pub(crate) enum Outbound {
    /// Send this text upstream.
    Send(String),
    /// Answer the core locally with this event; nothing goes upstream.
    Reply(String),
}

#[derive(Clone, Debug)]
struct ActiveTurnIds {
    turn_id: String,
    root_turn_id: Option<String>,
    parent_turn_id: Option<String>,
}

/// Per upstream connection state.
pub(crate) struct ConnState {
    pub scope: String,
    pub pool_cfg: SessionPoolConfig,
    /// Plugin handshake headers before pooling (with per-turn
    /// `x-codex-turn-metadata` stripped), the connection-level input of the
    /// session pool mapping.
    pub logical_headers: HeaderMap,
    pub session_pool: Arc<SessionPool>,
    pub cookies: Option<Arc<ChatGptCookieStore>>,
    pub max_message_bytes: Option<usize>,
    response_ids: HashSet<String>,
    prewarm_response_ids: HashSet<String>,
    response_order: VecDeque<String>,
    awaiting_prewarm_response: bool,
    active_turn: Option<ActiveTurnIds>,
    pub turn: TurnTracker,
}

impl ConnState {
    pub(crate) fn new(
        scope: String,
        pool_cfg: SessionPoolConfig,
        mut logical_headers: HeaderMap,
        session_pool: Arc<SessionPool>,
        cookies: Option<Arc<ChatGptCookieStore>>,
        max_message_bytes: Option<usize>,
        handshake_turn_state: Option<String>,
    ) -> Self {
        // A socket the downstream's startup prewarm opened keeps none of the
        // 101's turn state: the turn that claims it (with or without the
        // empty warmup, codex-rs 0.178.0 PR #67074) has its own session.
        let handshake_turn_state =
            handshake_turn_state.filter(|_| !opened_by_prewarm(&logical_headers));
        // `x-codex-turn-metadata` on the handshake belongs only to the frame
        // that opened the socket (often a `prewarm` or turn 1); keeping it on
        // `logical_headers` would leak handshake turn fields into later frames.
        logical_headers.remove("x-codex-turn-metadata");
        Self {
            scope,
            pool_cfg,
            logical_headers,
            session_pool,
            cookies,
            max_message_bytes,
            response_ids: HashSet::new(),
            prewarm_response_ids: HashSet::new(),
            response_order: VecDeque::new(),
            awaiting_prewarm_response: false,
            active_turn: None,
            turn: TurnTracker::with_handshake(handshake_turn_state),
        }
    }

    fn pool_active(&self) -> bool {
        self.pool_cfg.pool_size > 0 || self.pool_cfg.turn_pool_size > 0
    }

    pub(crate) fn remember_response_id(&mut self, id: &str) {
        if id.is_empty() {
            return;
        }
        if self.awaiting_prewarm_response {
            self.prewarm_response_ids.insert(id.to_string());
        }
        if self.response_ids.contains(id) {
            return;
        }
        if self.response_order.len() >= MAX_TRACKED_RESPONSE_IDS {
            if let Some(old) = self.response_order.pop_front() {
                self.response_ids.remove(&old);
                self.prewarm_response_ids.remove(&old);
            }
        }
        self.response_ids.insert(id.to_string());
        self.response_order.push_back(id.to_string());
    }

    /// Records response ids and the `response.metadata` turn state of one
    /// upstream event (the event itself is forwarded unchanged).
    pub(crate) fn observe_upstream(&mut self, text: &str) {
        if !observes(text) {
            return;
        }
        let Ok(Value::Object(event)) = serde_json::from_str::<Value>(text) else {
            return;
        };
        let kind = event.get("type").and_then(Value::as_str).unwrap_or("");
        if kind == "error" || kind == "response.failed" {
            self.awaiting_prewarm_response = false;
            self.turn.evict_current();
            if let Some(jar) = self.cookies.clone() {
                let scope = self.scope.clone();
                crate::state_backend::spawn_background(async move {
                    jar.evict_routing_affinity(&scope).await;
                });
            }
        }
        if kind == "response.metadata" {
            if let Some(headers) = event.get("headers").and_then(Value::as_object) {
                for (name, value) in headers {
                    if name.eq_ignore_ascii_case(TURN_STATE_KEY) {
                        let candidate = match value {
                            Value::String(s) => Some(s.as_str()),
                            Value::Array(a) => a.first().and_then(Value::as_str),
                            _ => None,
                        };
                        if let Some(s) = candidate {
                            self.turn.capture(s);
                        }
                        break;
                    }
                }
            }
            return;
        }
        if let Some(id) = event
            .get("response")
            .and_then(|r| r.get("id"))
            .and_then(Value::as_str)
        {
            self.remember_response_id(id);
        }
        if matches!(
            kind,
            "response.completed" | "response.incomplete" | "response.done"
        ) {
            self.awaiting_prewarm_response = false;
        }
    }

    /// Rewrites one message from the core before it goes upstream.
    pub(crate) async fn prepare_outbound(&mut self, text: &str) -> Outbound {
        let Ok(Value::Object(mut original)) = serde_json::from_str::<Value>(text) else {
            return self.limit(text.to_string());
        };
        match original.get("type").and_then(Value::as_str) {
            Some("response.create") => {}
            Some(kind @ (INTERRUPT_TYPE | CANCEL_TYPE)) => {
                return self.prepare_interrupt(kind, &original);
            }
            _ => return self.limit(text.to_string()),
        }

        let mut continuation = false;
        let mut prev_is_turn = false;
        if let Some(prev) = original
            .get("previous_response_id")
            .and_then(Value::as_str)
            .filter(|s| !s.is_empty())
        {
            if !self.response_ids.contains(prev) {
                return Outbound::Reply(previous_response_not_found(
                    prev,
                    original.get("stream_id").and_then(Value::as_str),
                ));
            }
            continuation = true;
            prev_is_turn = !self.prewarm_response_ids.contains(prev);
        }

        let prewarm = is_prewarm_request(&original);
        self.awaiting_prewarm_response = prewarm;

        // An incremental request continuing a non-prewarm response whose new
        // input has no user message is a tool follow-up of that turn: a
        // client without explicit turn ids would otherwise carry a synthetic
        // per-frame turn id from the plugin and burn a new RootTurnPool slot.
        let is_incremental_tool_followup = !prewarm
            && continuation
            && prev_is_turn
            && scan_responses_turn(text.as_bytes()).is_none();
        let turn_key = if is_incremental_tool_followup {
            None
        } else {
            turn_key(&original, text.as_bytes())
        };

        let mut restored_turn = false;
        if is_incremental_tool_followup {
            if let Some(ref active) = self.active_turn {
                restored_turn = apply_active_turn_ids(&mut original, active);
            }
        } else if !prewarm {
            self.active_turn = extract_active_turn_ids(&original);
        }

        let mut body = original;
        if self.pool_active() {
            let mut headers = self.logical_headers.clone();
            let serialized = restored_turn
                .then(|| serde_json::to_vec(&Value::Object(body.clone())).ok())
                .flatten();
            let raw_input = serialized.as_deref().unwrap_or(text.as_bytes());
            match self
                .session_pool
                .rewrite_outbound_request(
                    &self.scope,
                    &self.pool_cfg,
                    &mut headers,
                    Some(raw_input),
                )
                .await
            {
                Ok(Some(pooled)) => {
                    if let Ok(Value::Object(m)) = serde_json::from_slice::<Value>(&pooled) {
                        body = m;
                    }
                }
                Ok(None) => {}
                // Nothing goes upstream without the account's pool state.
                Err(_) => return Outbound::Reply(shared_state_unavailable()),
            }
        }

        let turn_state = self.turn.on_request(turn_key, continuation, prewarm);
        let metadata = rebuild_client_metadata(
            body.get("client_metadata"),
            turn_state.as_deref(),
            now_unix_ms(),
        );
        set_client_metadata(&mut body, metadata);

        match serde_json::to_string(&Value::Object(body)) {
            Ok(s) => self.limit(s),
            Err(_) => self.limit(text.to_string()),
        }
    }

    /// Mid-turn control messages. codex-rs sends exactly one,
    /// `{"type":"response.interrupt","response_id":…,"mode":"discard_partial_items"}`
    /// (`codex-api/src/endpoint/responses_websocket.rs:1120-1135` in
    /// thread27/codex-rs-ref-4a7cc49; `serde_json::json!` with `preserve_order`,
    /// which codex-tui enables, so the keys go out in that order). It is
    /// rebuilt with only those fields. `response.cancel` has no counterpart in
    /// the official client and goes out as that same interrupt. A `response_id`
    /// this connection never produced is not sent: the core gets a local
    /// `response.interrupt.failed` (what the client awaits after an interrupt,
    /// `InterruptAcknowledgement { response_id }`), not an `error` event, which
    /// would end the turn still streaming upstream. The mode is always the
    /// official `discard_partial_items`, whatever the client asked for.
    fn prepare_interrupt(&mut self, kind: &str, msg: &Map<String, Value>) -> Outbound {
        let id = msg
            .get("response_id")
            .and_then(Value::as_str)
            .unwrap_or_default();
        if id.is_empty() || !self.response_ids.contains(id) {
            return Outbound::Reply(interrupt_failed(kind, id));
        }
        // The official client only ever sends this mode; a client's own is
        // not passed on.
        let mut out = Map::new();
        out.insert("type".into(), INTERRUPT_TYPE.into());
        out.insert("response_id".into(), id.into());
        out.insert("mode".into(), INTERRUPT_MODE.into());
        self.limit(Value::Object(out).to_string())
    }

    /// `queue_request`: a message over the handshake's
    /// `x-codex-websocket-max-message-bytes` is never sent.
    fn limit(&self, text: String) -> Outbound {
        match self.max_message_bytes {
            Some(limit) if text.len() > limit => {
                Outbound::Reply(message_too_large(text.len(), limit))
            }
            _ => Outbound::Send(text),
        }
    }
}

/// The turn a `response.create` belongs to: `client_metadata.turn_id`, the
/// `turn_id` inside `x-codex-turn-metadata`, or the last user message anchor.
fn turn_key(body: &Map<String, Value>, raw: &[u8]) -> Option<String> {
    let cm = body.get("client_metadata").and_then(Value::as_object);
    let direct = cm
        .and_then(|m| m.get("turn_id"))
        .and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(str::to_string);
    let from_meta = || {
        cm.and_then(|m| m.get("x-codex-turn-metadata"))
            .and_then(Value::as_str)
            .and_then(|s| serde_json::from_str::<Value>(s).ok())
            .and_then(|v| v.get("turn_id").and_then(Value::as_str).map(str::to_string))
            .filter(|s| !s.trim().is_empty())
    };
    direct
        .or_else(from_meta)
        .map(|id| format!("turn:{id}"))
        .or_else(|| scan_responses_turn(raw).map(|s| format!("anchor:{}", s.user_anchor)))
}

fn is_prewarm_request(body: &Map<String, Value>) -> bool {
    if body.get("generate") == Some(&Value::Bool(false)) {
        return true;
    }
    body.get("client_metadata")
        .and_then(Value::as_object)
        .and_then(|cm| cm.get("x-codex-turn-metadata"))
        .and_then(Value::as_str)
        .and_then(|s| serde_json::from_str::<Value>(s).ok())
        .and_then(|v| {
            v.get("request_kind")
                .and_then(Value::as_str)
                .map(|rk| rk.trim().eq_ignore_ascii_case("prewarm"))
        })
        .unwrap_or(false)
}

fn extract_active_turn_ids(body: &Map<String, Value>) -> Option<ActiveTurnIds> {
    let cm = body.get("client_metadata").and_then(Value::as_object)?;
    let tm_val = cm
        .get("x-codex-turn-metadata")
        .and_then(Value::as_str)
        .and_then(|s| serde_json::from_str::<Value>(s).ok());
    let pick = |key: &str| -> Option<String> {
        let from_obj = |obj: &Map<String, Value>| {
            obj.get(key)
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(str::to_string)
        };
        tm_val
            .as_ref()
            .and_then(Value::as_object)
            .and_then(from_obj)
            .or_else(|| from_obj(cm))
    };
    let turn_id = pick("turn_id")?;
    Some(ActiveTurnIds {
        turn_id,
        root_turn_id: pick("root_turn_id"),
        parent_turn_id: pick("parent_turn_id"),
    })
}

fn apply_active_turn_ids(body: &mut Map<String, Value>, active: &ActiveTurnIds) -> bool {
    let Some(cm) = body
        .get_mut("client_metadata")
        .and_then(Value::as_object_mut)
    else {
        return false;
    };
    let mut changed = false;
    if cm.contains_key("turn_id")
        && cm.get("turn_id").and_then(Value::as_str) != Some(active.turn_id.as_str())
    {
        cm.insert("turn_id".to_string(), Value::String(active.turn_id.clone()));
        changed = true;
    }
    match &active.root_turn_id {
        Some(rt) => {
            if cm.contains_key("root_turn_id")
                && cm.get("root_turn_id").and_then(Value::as_str) != Some(rt.as_str())
            {
                cm.insert("root_turn_id".to_string(), Value::String(rt.clone()));
                changed = true;
            }
        }
        None => {
            if cm.remove("root_turn_id").is_some() {
                changed = true;
            }
        }
    }
    match &active.parent_turn_id {
        Some(pt) => {
            if cm.get("parent_turn_id").and_then(Value::as_str) != Some(pt.as_str()) {
                cm.insert("parent_turn_id".to_string(), Value::String(pt.clone()));
                changed = true;
            }
        }
        None => {
            if cm.remove("parent_turn_id").is_some() {
                changed = true;
            }
        }
    }
    if let Some(raw_tm) = cm
        .get("x-codex-turn-metadata")
        .and_then(Value::as_str)
        .map(str::to_string)
    {
        if let Ok(mut tm_val) = serde_json::from_str::<Value>(&raw_tm) {
            if let Some(tm_obj) = tm_val.as_object_mut() {
                let mut tm_changed = false;
                if tm_obj.contains_key("turn_id")
                    && tm_obj.get("turn_id").and_then(Value::as_str)
                        != Some(active.turn_id.as_str())
                {
                    tm_obj.insert("turn_id".to_string(), Value::String(active.turn_id.clone()));
                    tm_changed = true;
                }
                match &active.root_turn_id {
                    Some(rt) => {
                        if tm_obj.contains_key("root_turn_id")
                            && tm_obj.get("root_turn_id").and_then(Value::as_str)
                                != Some(rt.as_str())
                        {
                            tm_obj.insert("root_turn_id".to_string(), Value::String(rt.clone()));
                            tm_changed = true;
                        }
                    }
                    None => {
                        if tm_obj.remove("root_turn_id").is_some() {
                            tm_changed = true;
                        }
                    }
                }
                match &active.parent_turn_id {
                    Some(pt) => {
                        if tm_obj.get("parent_turn_id").and_then(Value::as_str) != Some(pt.as_str())
                        {
                            tm_obj.insert("parent_turn_id".to_string(), Value::String(pt.clone()));
                            tm_changed = true;
                        }
                    }
                    None => {
                        if tm_obj.remove("parent_turn_id").is_some() {
                            tm_changed = true;
                        }
                    }
                }
                if tm_changed {
                    if let Ok(serialized_tm) = serde_json::to_string(&tm_val) {
                        cm.insert(
                            "x-codex-turn-metadata".to_string(),
                            Value::String(crate::session_pool::to_ascii_json_string(
                                &serialized_tm,
                            )),
                        );
                        changed = true;
                    }
                }
            }
        }
    }
    changed
}

/// `client_metadata` as codex-rs serializes it: a `HashMap<String, String>`
/// (fresh `RandomState` per request, so the key order is random), without the
/// core's turn state, with this connection's turn state and a fresh
/// `x-codex-ws-stream-request-start-ms` stamped last.
pub(crate) fn rebuild_client_metadata(
    incoming: Option<&Value>,
    turn_state: Option<&str>,
    now_ms: u128,
) -> HashMap<String, String> {
    let mut out: HashMap<String, String> = HashMap::new();
    if let Some(Value::Object(m)) = incoming {
        for (k, v) in m {
            if k == TURN_STATE_KEY || k == STREAM_REQUEST_START_MS_KEY {
                continue;
            }
            let s = match v {
                Value::String(s) => s.clone(),
                Value::Null => continue,
                other => other.to_string(),
            };
            out.insert(k.clone(), s);
        }
    }
    if let Some(ts) = turn_state {
        out.insert(TURN_STATE_KEY.to_string(), ts.to_string());
    }
    out.insert(STREAM_REQUEST_START_MS_KEY.to_string(), now_ms.to_string());
    out
}

/// HTTP `ResponsesApiRequest` bodies: re-serializes an existing
/// `client_metadata` as a fresh Rust `HashMap` (random key order, like
/// codex-rs), leaving every other byte's meaning and the top-level order alone.
/// `None` when the body is not a JSON object with a `client_metadata` object.
pub(crate) fn http_client_metadata_in_hashmap_order(body: &[u8]) -> Option<Vec<u8>> {
    let Ok(Value::Object(mut obj)) = serde_json::from_slice::<Value>(body) else {
        return None;
    };
    let Some(Value::Object(cm)) = obj.get("client_metadata") else {
        return None;
    };
    let mut map: HashMap<String, String> = HashMap::with_capacity(cm.len());
    for (k, v) in cm {
        let s = match v {
            Value::String(s) => s.clone(),
            Value::Null => continue,
            other => other.to_string(),
        };
        map.insert(k.clone(), s);
    }
    set_client_metadata(&mut obj, map);
    serde_json::to_vec(&Value::Object(obj)).ok()
}

/// Keys that follow `client_metadata` in `ResponseCreateWsRequest`.
const AFTER_CLIENT_METADATA: &[&str] = &["access_programs", "request_country"];

fn set_client_metadata(body: &mut Map<String, Value>, metadata: HashMap<String, String>) {
    // `serde_json` keeps insertion order (preserve_order), so collecting the
    // HashMap keeps its iteration order on the wire.
    let value = Value::Object(
        metadata
            .into_iter()
            .map(|(k, v)| (k, Value::String(v)))
            .collect(),
    );
    if let Some(slot) = body.get_mut("client_metadata") {
        *slot = value;
        return;
    }
    let mut rebuilt = Map::with_capacity(body.len() + 1);
    let mut pending = Some(value);
    for (k, v) in std::mem::take(body) {
        if pending.is_some() && AFTER_CLIENT_METADATA.contains(&k.as_str()) {
            rebuilt.insert(
                "client_metadata".to_string(),
                pending.take().unwrap_or_default(),
            );
        }
        rebuilt.insert(k, v);
    }
    if let Some(v) = pending {
        rebuilt.insert("client_metadata".to_string(), v);
    }
    *body = rebuilt;
}

fn now_unix_ms() -> u128 {
    SystemTime::now()
        .duration_since(UNIX_EPOCH)
        .map(|d| d.as_millis())
        .unwrap_or_default()
}

/// The service's `previous_response_not_found` error event (Responses
/// WebSocket mode documentation, "Errors to handle").
pub(crate) fn previous_response_not_found(id: &str, stream_id: Option<&str>) -> String {
    let mut event = Map::new();
    event.insert("type".into(), "error".into());
    event.insert("status".into(), 400.into());
    if let Some(s) = stream_id {
        event.insert("stream_id".into(), s.into());
    }
    let mut error = Map::new();
    error.insert("type".into(), "invalid_request_error".into());
    error.insert("code".into(), "previous_response_not_found".into());
    error.insert(
        "message".into(),
        format!("Previous response with id '{id}' not found.").into(),
    );
    error.insert("param".into(), "previous_response_id".into());
    event.insert("error".into(), Value::Object(error));
    Value::Object(event).to_string()
}

pub(crate) const INTERRUPT_TYPE: &str = "response.interrupt";
pub(crate) const CANCEL_TYPE: &str = "response.cancel";
/// The only interrupt mode codex-rs sends.
const INTERRUPT_MODE: &str = "discard_partial_items";

/// Local answer to an interrupt for a response this connection never made.
pub(crate) fn interrupt_failed(kind: &str, response_id: &str) -> String {
    let mut event = Map::new();
    event.insert("type".into(), "response.interrupt.failed".into());
    event.insert("response_id".into(), response_id.into());
    let mut error = Map::new();
    error.insert("type".into(), "invalid_request_error".into());
    error.insert("code".into(), "response_not_found".into());
    error.insert(
        "message".into(),
        format!("{kind}: response '{response_id}' does not belong to this connection.").into(),
    );
    error.insert("param".into(), "response_id".into());
    event.insert("error".into(), Value::Object(error));
    Value::Object(event).to_string()
}

/// The local answer to a frame that cannot go out because the account's
/// shared state is unavailable.
pub(crate) fn shared_state_unavailable() -> String {
    serde_json::json!({
        "type": "error",
        "status": 503,
        "error": {
            "type": crate::state_backend::UNAVAILABLE_TYPE,
            "message": crate::state_backend::UNAVAILABLE_MESSAGE,
        }
    })
    .to_string()
}

pub(crate) fn message_too_large(size: usize, limit: usize) -> String {
    serde_json::json!({
        "type": "error",
        "status": 413,
        "error": {
            "type": "invalid_request_error",
            "code": "websocket_message_too_large",
            "message": format!(
                "WebSocket message of {size} bytes exceeds the connection limit of {limit} bytes."
            ),
        }
    })
    .to_string()
}

/// Port of codex-rs `WsPump`: drives the upstream socket, forwarding what it
/// reads to the core while it waits for and writes outbound frames.
pub(crate) struct UpstreamPump<S> {
    io: PumpIo<S>,
    pub state: ConnState,
}

/// The pump's sockets, apart from the connection state so the upstream can
/// be served while the state prepares a frame.
struct PumpIo<S> {
    socket: S,
    to_local: PollSender<Message>,
    read_budget: Option<usize>,
    queued_pongs: usize,
    /// The upstream's Close was passed on to the core.
    close_mirrored: bool,
}

impl<S> PumpIo<S>
where
    S: Stream<Item = Result<Message, WsError>> + Sink<Message, Error = WsError> + Unpin,
{
    /// Reads the upstream into the core's queue, answering Pings; `observe`
    /// sees each text event as it is forwarded.
    fn poll_incoming(
        &mut self,
        cx: &mut Context<'_>,
        observe: &mut impl FnMut(&Utf8Bytes),
    ) -> Poll<Result<(), WsError>> {
        if self.queued_pongs != 0 && self.socket.poll_flush_unpin(cx)?.is_ready() {
            self.queued_pongs = 0;
        }
        for _ in 0..RECEIVE_BATCH_SIZE {
            if self.read_budget == Some(0) {
                return Poll::Ready(Ok(()));
            }
            if self.queued_pongs >= RECEIVE_BATCH_SIZE {
                return Poll::Pending;
            }
            // Backpressure: read the upstream only when the core's queue has
            // room for what is read (the permit is kept across polls).
            if ready!(self.to_local.poll_reserve(cx)).is_err() {
                return Poll::Ready(Err(WsError::ConnectionClosed));
            }
            let Some(message) = ready!(self.socket.poll_next_unpin(cx)).transpose()? else {
                return Poll::Ready(Err(WsError::ConnectionClosed));
            };
            if let Some(budget) = &mut self.read_budget {
                if !matches!(message, Message::Ping(_) | Message::Pong(_)) {
                    *budget = budget.saturating_sub(message.len() + std::mem::size_of::<Message>());
                }
            }
            match message {
                Message::Ping(_) => {
                    // Queue the automatic Pong before starting the next data frame.
                    match self.socket.poll_flush_unpin(cx) {
                        Poll::Ready(Ok(())) => self.queued_pongs = 0,
                        Poll::Ready(Err(error)) => return Poll::Ready(Err(error)),
                        Poll::Pending => self.queued_pongs += 1,
                    }
                }
                Message::Pong(_) => {}
                Message::Text(text) => {
                    observe(&text);
                    if self.to_local.send_item(Message::Text(text)).is_err() {
                        return Poll::Ready(Err(WsError::ConnectionClosed));
                    }
                }
                Message::Binary(_) | Message::Frame(_) => {
                    if self.to_local.send_item(message).is_err() {
                        return Poll::Ready(Err(WsError::ConnectionClosed));
                    }
                }
                Message::Close(frame) => {
                    // Mirror the upstream close to the core; never answer it.
                    self.close_mirrored = self.to_local.send_item(Message::Close(frame)).is_ok();
                    return Poll::Ready(Err(WsError::ConnectionClosed));
                }
            }
        }
        cx.waker().wake_by_ref();
        Poll::Pending
    }
}

impl<S> UpstreamPump<S>
where
    S: Stream<Item = Result<Message, WsError>> + Sink<Message, Error = WsError> + Unpin,
{
    pub(crate) fn new(socket: S, to_local: mpsc::Sender<Message>, state: ConnState) -> Self {
        Self {
            io: PumpIo {
                socket,
                to_local: PollSender::new(to_local),
                read_budget: None,
                queued_pongs: 0,
                close_mirrored: false,
            },
            state,
        }
    }

    fn poll_incoming(&mut self, cx: &mut Context<'_>) -> Poll<Result<(), WsError>> {
        let state = &mut self.state;
        self.io
            .poll_incoming(cx, &mut |text| state.observe_upstream(text.as_str()))
    }

    async fn drive<T>(
        &mut self,
        mut operation: impl FnMut(&mut S, &mut Context<'_>) -> Poll<Result<T, WsError>>,
    ) -> Result<T, WsError> {
        let mut first = self.io.read_budget.is_some();
        poll_fn(|cx| {
            let read_first = std::mem::take(&mut first);
            if read_first {
                if let Poll::Ready(Err(e)) = self.poll_incoming(cx) {
                    return Poll::Ready(Err(e));
                }
            }
            let result = operation(&mut self.io.socket, cx);
            if !read_first && result.is_pending() {
                if let Poll::Ready(Err(e)) = self.poll_incoming(cx) {
                    return Poll::Ready(Err(e));
                }
            }
            result
        })
        .await
    }

    /// `send_frames`: writes the fragments, reading at most 1 MiB ahead.
    pub(crate) async fn send_text(&mut self, text: String) -> Result<(), WsError> {
        self.io.read_budget = Some(UPLOAD_READ_AHEAD_BYTES);
        for frame in request_frames(Utf8Bytes::from(text)) {
            self.send_one(frame).await?;
        }
        self.io.read_budget = None;
        Ok(())
    }

    pub(crate) async fn send_message(&mut self, message: Message) -> Result<(), WsError> {
        self.io.read_budget = Some(UPLOAD_READ_AHEAD_BYTES);
        self.send_one(message).await?;
        self.io.read_budget = None;
        Ok(())
    }

    async fn send_one(&mut self, message: Message) -> Result<(), WsError> {
        let mut frame = Some(message);
        self.drive(|socket, cx| {
            if frame.is_some() {
                ready!(socket.poll_ready_unpin(cx))?;
            }
            if let Some(frame) = frame.take() {
                socket.start_send_unpin(frame)?;
            }
            socket.poll_flush_unpin(cx)
        })
        .await
    }

    /// Waits for the next message from the core while forwarding upstream
    /// events. `Err` means the upstream is gone.
    pub(crate) async fn next_local<L>(&mut self, local: &mut L) -> Result<Option<Message>, WsError>
    where
        L: Stream<Item = Result<Message, WsError>> + Unpin,
    {
        poll_fn(|cx| {
            if let Poll::Ready(item) = local.poll_next_unpin(cx) {
                return Poll::Ready(Ok(item.and_then(Result::ok)));
            }
            match self.poll_incoming(cx) {
                Poll::Ready(Err(e)) => Poll::Ready(Err(e)),
                _ => Poll::Pending,
            }
        })
        .await
    }

    /// `ConnState::prepare_outbound` (which may wait on the shared store)
    /// while still serving both sides: the upstream's events go on to the
    /// core and its Pings get their Pongs, and the core closing or going away
    /// ends the wait, dropping the pending state calls (`Ok(None)`). Events
    /// read meanwhile are observed once the frame is ready, as they were when
    /// the upstream was not read meanwhile (only the events it looks at are
    /// kept until then). Messages the core sends meanwhile are kept in
    /// `held` (up to [`MAX_HELD_MESSAGES`]) for after this one, so a Close
    /// behind them still ends the wait. `Err` means the upstream is gone.
    async fn prepare<L>(
        &mut self,
        local: &mut L,
        held: &mut VecDeque<Message>,
        text: &str,
    ) -> Result<Option<Outbound>, WsError>
    where
        L: Stream<Item = Result<Message, WsError>> + Unpin,
    {
        let Self { io, state } = self;
        let mut seen = Vec::new();
        let out = {
            let mut prepare = std::pin::pin!(state.prepare_outbound(text));
            poll_fn(|cx| {
                if let Poll::Ready(out) = prepare.as_mut().poll(cx) {
                    return Poll::Ready(Ok(Some(out)));
                }
                while held.len() < MAX_HELD_MESSAGES {
                    let Poll::Ready(item) = local.poll_next_unpin(cx) else {
                        break;
                    };
                    match item {
                        Some(Ok(Message::Ping(_) | Message::Pong(_) | Message::Frame(_))) => {}
                        Some(Ok(Message::Close(_)) | Err(_)) | None => {
                            return Poll::Ready(Ok(None));
                        }
                        Some(Ok(message)) => held.push_back(message),
                    }
                }
                let mut keep = |text: &Utf8Bytes| {
                    if observes(text.as_str()) {
                        seen.push(text.clone());
                    }
                };
                match io.poll_incoming(cx, &mut keep) {
                    Poll::Ready(Err(e)) => Poll::Ready(Err(e)),
                    _ => Poll::Pending,
                }
            })
            .await
        };
        for text in seen {
            state.observe_upstream(text.as_str());
        }
        out
    }
}

/// Runs one relay until either side ends. The upstream is dropped without a
/// Close frame (and without a TLS close_notify), as codex-rs does.
pub(crate) async fn run<L, U>(local: L, upstream: U, state: ConnState)
where
    L: Stream<Item = Result<Message, WsError>>
        + Sink<Message, Error = WsError>
        + Unpin
        + Send
        + 'static,
    U: Stream<Item = Result<Message, WsError>> + Sink<Message, Error = WsError> + Unpin,
{
    let (mut local_tx, mut local_rx) = local.split();
    let (to_local, mut from_relay) = mpsc::channel::<Message>(TO_CORE_QUEUE);
    let writer = tokio::spawn(async move {
        while let Some(message) = from_relay.recv().await {
            let closing = matches!(message, Message::Close(_));
            if local_tx.send(message).await.is_err() || closing {
                break;
            }
        }
        let _ = local_tx.flush().await;
    });

    let mut pump = UpstreamPump::new(upstream, to_local.clone(), state);
    // Whether the upstream went away (rather than the core).
    let mut upstream_gone = false;
    // Messages the core sent while an earlier one was being prepared.
    let mut held = VecDeque::new();
    loop {
        let next = match held.pop_front() {
            Some(m) => Ok(Some(m)),
            None => pump.next_local(&mut local_rx).await,
        };
        let message = match next {
            Ok(Some(m)) => m,
            Ok(None) => break,
            Err(_) => {
                upstream_gone = true;
                break;
            }
        };
        let sent = match message {
            Message::Text(text) => {
                match pump.prepare(&mut local_rx, &mut held, text.as_str()).await {
                    Ok(Some(Outbound::Send(s))) => pump.send_text(s).await,
                    Ok(Some(Outbound::Reply(event))) => {
                        let _ = to_local.send(Message::text(event)).await;
                        Ok(())
                    }
                    Ok(None) => break,
                    Err(e) => Err(e),
                }
            }
            Message::Binary(b) => pump.send_message(Message::Binary(b)).await,
            // The core's keepalive ends here; tungstenite answers its Pings.
            Message::Ping(_) | Message::Pong(_) | Message::Frame(_) => Ok(()),
            Message::Close(_) => break,
        };
        if sent.is_err() {
            upstream_gone = true;
            break;
        }
    }
    // An upstream gone without a Close (reset, EOF, a protocol error) still
    // ends the core's connection with one, so the core sees the end of the
    // session at once rather than a dropped socket.
    if upstream_gone && !pump.io.close_mirrored {
        let _ = to_local.try_send(Message::Close(Some(CloseFrame {
            code: CloseCode::Error,
            reason: Utf8Bytes::from_static("upstream connection lost"),
        })));
    }
    drop(pump);
    drop(to_local);
    drop(local_rx);
    // A core that stopped reading does not hold this task forever.
    let mut writer = writer;
    if tokio::time::timeout(WRITER_DRAIN_TIMEOUT, &mut writer)
        .await
        .is_err()
    {
        writer.abort();
    }
}

/// How long the end of a relay waits for its last messages to reach the core.
const WRITER_DRAIN_TIMEOUT: std::time::Duration = std::time::Duration::from_secs(5);

#[cfg(test)]
mod tests {
    use super::*;
    use http::{HeaderName, HeaderValue};
    use std::time::Duration;

    fn state(max: Option<usize>, handshake_ts: Option<&str>) -> ConnState {
        ConnState::new(
            "account:1|proxy:direct|id:none".to_string(),
            SessionPoolConfig {
                pool_size: 0,
                ttl: Duration::from_secs(600),
                turn_pool_size: 0,
                turn_ttl: Duration::from_secs(600),
            },
            HeaderMap::new(),
            Arc::new(SessionPool::new()),
            None,
            max,
            handshake_ts.map(str::to_string),
        )
    }

    fn create(turn_id: &str, extra: &str) -> String {
        format!(
            r#"{{"type":"response.create","model":"gpt-6","stream":true,{extra}"input":[{{"type":"message","role":"user","content":[]}}],"store":false,"client_metadata":{{"turn_id":"{turn_id}","x-codex-turn-state":"from-core","x-codex-ws-stream-request-start-ms":"1","thread_id":"th"}},"access_programs":null}}"#
        )
    }

    fn sent(o: Outbound) -> Value {
        match o {
            Outbound::Send(s) => serde_json::from_str(&s).unwrap(),
            Outbound::Reply(r) => panic!("unexpected local reply {r}"),
        }
    }

    #[test]
    fn request_frames_splits_at_one_mib_and_keeps_extensions_per_fragment() {
        let small: Vec<Message> =
            request_frames(Utf8Bytes::from("x".repeat(FRAGMENT_SIZE))).collect();
        assert_eq!(small.len(), 1);
        assert!(matches!(&small[0], Message::Text(t) if t.len() == FRAGMENT_SIZE));

        let big = "y".repeat(FRAGMENT_SIZE * 2 + FRAGMENT_SIZE / 2);
        let frames: Vec<Message> = request_frames(Utf8Bytes::from(big)).collect();
        // `Frame` equality includes the "encode extensions" flag, so this also
        // proves every fragment is compressed when deflate was negotiated.
        let expected = vec![
            Message::Frame(Frame::message_fragment(
                "y".repeat(FRAGMENT_SIZE),
                Data::Text,
                Fragment::More,
            )),
            Message::Frame(Frame::message_fragment(
                "y".repeat(FRAGMENT_SIZE),
                Data::Continue,
                Fragment::More,
            )),
            Message::Frame(Frame::message_fragment(
                "y".repeat(FRAGMENT_SIZE / 2),
                Data::Continue,
                Fragment::Final,
            )),
        ];
        assert_eq!(frames, expected);
    }

    #[test]
    fn turn_tracker_carries_within_a_turn_and_clears_on_a_new_one() {
        let mut t = TurnTracker::with_handshake(Some("hs".into()));
        assert_eq!(
            t.on_request(Some("turn:a".into()), false, false).as_deref(),
            Some("hs")
        );
        t.capture("later-ignored");
        assert_eq!(
            t.on_request(Some("turn:a".into()), false, false).as_deref(),
            Some("hs")
        );
        // No key, but an incremental request of this connection: same turn.
        assert_eq!(t.on_request(None, true, false).as_deref(), Some("hs"));
        assert_eq!(t.on_request(Some("turn:b".into()), false, false), None);
        t.capture("  ts-b  ");
        t.capture("ts-b2");
        assert_eq!(
            t.on_request(Some("turn:b".into()), false, false).as_deref(),
            Some("ts-b")
        );
        assert_eq!(t.on_request(Some("turn:c".into()), false, false), None);
    }

    // golden-0.174.0/codex-tui/ws-direct: the prewarm opens the connection,
    // carries no turn state (the 101's is dropped) and the first turn carries
    // the prewarm's response.metadata value even though its turn key is new.
    #[test]
    fn turn_tracker_prewarm_drops_the_handshake_state_and_hands_over_its_own() {
        let mut t = TurnTracker::with_handshake(Some("ts_conn".into()));
        assert_eq!(t.on_request(None, false, true), None);
        t.capture("ts_prewarm");
        assert_eq!(
            t.on_request(Some("turn:a".into()), false, false).as_deref(),
            Some("ts_prewarm")
        );
        t.capture("ts_turn_a");
        assert_eq!(
            t.on_request(Some("turn:a".into()), false, false).as_deref(),
            Some("ts_prewarm")
        );
        assert_eq!(t.on_request(Some("turn:b".into()), false, false), None);
    }

    #[test]
    fn turn_tracker_without_a_key_does_not_carry_into_a_later_turn() {
        // The connection's first request keeps the 101 turn state.
        let mut t = TurnTracker::with_handshake(Some("hs".into()));
        assert_eq!(t.on_request(None, false, false).as_deref(), Some("hs"));
        // A later keyless, non-incremental request may be a new user turn.
        t.capture("x");
        assert_eq!(t.on_request(None, false, false), None);
        t.capture("ts-2");
        assert_eq!(t.on_request(None, true, false).as_deref(), Some("ts-2"));
        assert_eq!(t.on_request(None, false, false), None);
        // After a keyless reset a keyed turn starts fresh too.
        t.capture("ts-3");
        assert_eq!(
            t.on_request(Some("turn:z".into()), false, false).as_deref(),
            Some("ts-3")
        );
    }

    #[tokio::test]
    async fn turn_state_is_connection_owned_and_downstream_value_is_dropped() {
        let mut st = state(None, None);
        let first = sent(st.prepare_outbound(&create("t1", "")).await);
        let cm = first["client_metadata"].as_object().unwrap();
        assert!(
            cm.get(TURN_STATE_KEY).is_none(),
            "core value must be dropped"
        );

        st.observe_upstream(
            r#"{"type":"response.metadata","headers":{"X-Codex-Turn-State":["ts-1"]}}"#,
        );
        let second = sent(st.prepare_outbound(&create("t1", "")).await);
        assert_eq!(second["client_metadata"][TURN_STATE_KEY], "ts-1");

        let third = sent(st.prepare_outbound(&create("t2", "")).await);
        assert!(third["client_metadata"].get(TURN_STATE_KEY).is_none());

        let mut hs = state(None, Some("from-101"));
        let v = sent(hs.prepare_outbound(&create("t9", "")).await);
        assert_eq!(v["client_metadata"][TURN_STATE_KEY], "from-101");
    }

    fn state_with_handshake_kind(request_kind: &str, handshake_ts: &str) -> ConnState {
        let mut logical = HeaderMap::new();
        logical.insert(
            HeaderName::from_static("x-codex-turn-metadata"),
            HeaderValue::from_str(&format!(
                r#"{{"session_id":"th","thread_id":"th","turn_id":"","request_kind":"{request_kind}"}}"#
            ))
            .unwrap(),
        );
        ConnState::new(
            "account:1|proxy:direct|id:none".to_string(),
            SessionPoolConfig {
                pool_size: 0,
                ttl: Duration::from_secs(600),
                turn_pool_size: 0,
                turn_ttl: Duration::from_secs(600),
            },
            logical,
            Arc::new(SessionPool::new()),
            None,
            None,
            Some(handshake_ts.to_string()),
        )
    }

    /// codex-rs 0.178.0 (PR #67074): a turn that claims the socket the
    /// startup prewarm opened, before the empty warmup was sent, carries no
    /// turn state (golden codex-0.178.0/codex-tui/ws-direct, the title
    /// thread); a socket a turn opened itself keeps the 101's (ws-limit's
    /// reconnect).
    #[tokio::test]
    async fn turn_claiming_a_prewarm_socket_drops_the_handshake_turn_state() {
        let mut claimed = state_with_handshake_kind("prewarm", "ts-101");
        let v = sent(claimed.prepare_outbound(&create("t1", "")).await);
        assert!(v["client_metadata"].get(TURN_STATE_KEY).is_none());
        // The turn's own response.metadata still sets it for its follow-ups.
        claimed.observe_upstream(
            r#"{"type":"response.metadata","headers":{"x-codex-turn-state":"ts-turn"}}"#,
        );
        let v = sent(claimed.prepare_outbound(&create("t1", "")).await);
        assert_eq!(v["client_metadata"][TURN_STATE_KEY], "ts-turn");

        let mut own = state_with_handshake_kind("turn", "ts-101");
        let v = sent(own.prepare_outbound(&create("t1", "")).await);
        assert_eq!(v["client_metadata"][TURN_STATE_KEY], "ts-101");
    }

    #[tokio::test]
    async fn tool_follow_up_keeps_turn_state_despite_a_new_turn_id() {
        let mut st = state(None, Some("ts-101"));
        let first = sent(st.prepare_outbound(&create("t1", "")).await);
        assert_eq!(first["client_metadata"][TURN_STATE_KEY], "ts-101");
        st.observe_upstream(r#"{"type":"response.created","response":{"id":"resp_1"}}"#);

        // A client without turn ids: the core made up another turn id for
        // the tool output that continues resp_1.
        let follow_up = r#"{"type":"response.create","model":"gpt-6","stream":true,"previous_response_id":"resp_1","input":[{"type":"function_call_output","call_id":"c1","output":"ok"}],"client_metadata":{"turn_id":"t-other"}}"#;
        let v = sent(st.prepare_outbound(follow_up).await);
        assert_eq!(v["client_metadata"][TURN_STATE_KEY], "ts-101");

        // A continuation that brings a user message is the next user turn.
        let next = create("t-next", r#""previous_response_id":"resp_1","#);
        let v = sent(st.prepare_outbound(&next).await);
        assert!(v["client_metadata"].get(TURN_STATE_KEY).is_none());
    }

    #[test]
    fn turn_key_falls_back_to_turn_metadata_and_user_anchor() {
        let body: Map<String, Value> = serde_json::from_str(
            r#"{"client_metadata":{"x-codex-turn-metadata":"{\"turn_id\":\"m1\"}"}}"#,
        )
        .unwrap();
        assert_eq!(turn_key(&body, b"{}").as_deref(), Some("turn:m1"));
        let raw = br#"{"input":[{"type":"message","role":"user","id":"u1","content":[]}]}"#;
        let body: Map<String, Value> = serde_json::from_slice(raw).unwrap();
        assert_eq!(turn_key(&body, raw).as_deref(), Some("anchor:1:0:u1"));
    }

    #[tokio::test]
    async fn restamps_request_start_ms_at_send_time() {
        let mut st = state(None, None);
        let before = now_unix_ms();
        let v = sent(st.prepare_outbound(&create("t1", "")).await);
        let stamped: u128 = v["client_metadata"][STREAM_REQUEST_START_MS_KEY]
            .as_str()
            .unwrap()
            .parse()
            .unwrap();
        assert!(stamped >= before && stamped <= now_unix_ms());
        // Other keys survive, top-level order is kept.
        assert_eq!(v["client_metadata"]["thread_id"], "th");
        assert_eq!(v["client_metadata"]["turn_id"], "t1");
        let keys: Vec<&String> = v.as_object().unwrap().keys().collect();
        assert_eq!(
            keys,
            [
                "type",
                "model",
                "stream",
                "input",
                "store",
                "client_metadata",
                "access_programs"
            ]
        );
    }

    #[test]
    fn client_metadata_is_a_rust_hashmap_with_random_key_order() {
        let incoming = serde_json::json!({
            "a": "1", "b": "2", "c": "3", "d": "4", "e": "5", "f": "6", "g": "7", "h": "8",
            "x-codex-turn-state": "drop-me", "n": 5, "z": null
        });
        let mut orders = HashSet::new();
        for _ in 0..32 {
            let m = rebuild_client_metadata(Some(&incoming), Some("ts"), 42);
            assert_eq!(m.get(TURN_STATE_KEY).map(String::as_str), Some("ts"));
            assert_eq!(
                m.get(STREAM_REQUEST_START_MS_KEY).map(String::as_str),
                Some("42")
            );
            assert_eq!(m.get("n").map(String::as_str), Some("5"));
            assert!(!m.contains_key("z"));
            let mut body = Map::new();
            body.insert("type".into(), "response.create".into());
            set_client_metadata(&mut body, m);
            let order: Vec<String> = body["client_metadata"]
                .as_object()
                .unwrap()
                .keys()
                .cloned()
                .collect();
            orders.insert(order);
        }
        assert!(orders.len() > 1, "HashMap order should vary per request");
    }

    #[tokio::test]
    async fn client_metadata_is_inserted_before_access_programs_when_missing() {
        let mut st = state(None, None);
        let v = sent(st.prepare_outbound(
            r#"{"type":"response.create","model":"m","generate":false,"access_programs":null,"request_country":"US"}"#,
        ).await);
        let keys: Vec<&String> = v.as_object().unwrap().keys().collect();
        assert_eq!(
            keys,
            [
                "type",
                "model",
                "generate",
                "client_metadata",
                "access_programs",
                "request_country"
            ]
        );
    }

    #[tokio::test]
    async fn previous_response_id_must_belong_to_this_connection() {
        let mut st = state(None, None);
        let foreign = create("t1", r#""previous_response_id":"resp_other","#);
        let Outbound::Reply(reply) = st.prepare_outbound(&foreign).await else {
            panic!("foreign previous_response_id must not go upstream");
        };
        let v: Value = serde_json::from_str(&reply).unwrap();
        assert_eq!(
            v,
            serde_json::json!({
                "type": "error",
                "status": 400,
                "error": {
                    "type": "invalid_request_error",
                    "code": "previous_response_not_found",
                    "message": "Previous response with id 'resp_other' not found.",
                    "param": "previous_response_id"
                }
            })
        );
        let keys: Vec<&String> = v.as_object().unwrap().keys().collect();
        assert_eq!(keys, ["type", "status", "error"]);

        st.observe_upstream(r#"{"type":"response.created","response":{"id":"resp_mine"}}"#);
        let own = create("t1", r#""previous_response_id":"resp_mine","#);
        let v = sent(st.prepare_outbound(&own).await);
        assert_eq!(v["previous_response_id"], "resp_mine");

        // null / absent previous_response_id is a new chain.
        let v = sent(
            st.prepare_outbound(&create("t1", r#""previous_response_id":null,"#))
                .await,
        );
        assert!(v["previous_response_id"].is_null());
    }

    #[tokio::test]
    async fn outbound_limit_replies_locally_with_413() {
        let mut st = state(Some(64), None);
        let Outbound::Reply(r) = st.prepare_outbound(&create("t1", "")).await else {
            panic!("over-limit message must not be sent");
        };
        let v: Value = serde_json::from_str(&r).unwrap();
        assert_eq!(v["status"], 413);
        assert_eq!(v["error"]["code"], "websocket_message_too_large");
        // Control messages are limited too.
        st.remember_response_id(&"r".repeat(80));
        let interrupt =
            r#"{"type":"response.interrupt","response_id":"r","mode":"discard_partial_items"}"#;
        let Outbound::Reply(r) = st
            .prepare_outbound(&interrupt.replace("\"r\"", &format!("\"{}\"", "r".repeat(80))))
            .await
        else {
            panic!("over-limit interrupt must not be sent");
        };
        assert!(r.contains("websocket_message_too_large"), "{r}");
        let mut open = state(None, None);
        // Other messages pass through byte for byte.
        let other = r#"{"type":"session.update","x":1}"#;
        assert_eq!(
            open.prepare_outbound(other).await,
            Outbound::Send(other.to_string())
        );
        assert_eq!(
            open.prepare_outbound("not json").await,
            Outbound::Send("not json".into())
        );
    }

    #[tokio::test]
    async fn session_pool_maps_websocket_ids_like_http() {
        let pool = Arc::new(SessionPool::new());
        let cfg = SessionPoolConfig {
            pool_size: 2,
            ttl: Duration::from_secs(3600),
            turn_pool_size: 0,
            turn_ttl: Duration::from_secs(600),
        };
        let thread = "0193f2a0-0000-7000-8000-000000000001";
        let mut logical = HeaderMap::new();
        for (k, v) in [
            ("thread-id", thread),
            ("session-id", thread),
            ("x-client-request-id", thread),
            ("x-codex-window-id", &format!("{thread}:0")),
        ] {
            logical.insert(
                HeaderName::from_bytes(k.as_bytes()).unwrap(),
                HeaderValue::from_str(v).unwrap(),
            );
        }
        let scope = "account:7|proxy:direct|id:none".to_string();
        // The handshake is pooled first (server.rs), exactly like an HTTP request.
        let mut handshake = logical.clone();
        pool.rewrite_outbound_request(&scope, &cfg, &mut handshake, None)
            .await
            .unwrap();
        let pooled_thread = handshake["thread-id"].to_str().unwrap().to_string();

        let mut st = ConnState::new(scope, cfg, logical, pool, None, None, None);
        let msg = format!(
            r#"{{"type":"response.create","model":"m","prompt_cache_key":"{thread}","client_metadata":{{"session_id":"{thread}","thread_id":"{thread}","x-codex-window-id":"{thread}:0"}}}}"#
        );
        let v = sent(st.prepare_outbound(&msg).await);
        assert_eq!(v["client_metadata"]["thread_id"], pooled_thread.as_str());
        assert_eq!(v["client_metadata"]["session_id"], pooled_thread.as_str());
        assert_eq!(
            v["client_metadata"]["x-codex-window-id"],
            format!("{pooled_thread}:0").as_str()
        );
        assert_eq!(v["prompt_cache_key"], pooled_thread.as_str());
        assert_eq!(handshake["x-client-request-id"], pooled_thread.as_str());
    }

    #[tokio::test]
    async fn ws_prewarm_handshake_admits_real_turns_and_reuses_only_on_overflow() {
        let pool = Arc::new(SessionPool::new());
        let cfg = SessionPoolConfig {
            pool_size: 2,
            ttl: Duration::from_secs(3600),
            turn_pool_size: 5,
            turn_ttl: Duration::from_secs(600),
        };
        let thread = "0193f2a0-0000-7000-8000-000000000101";
        let prewarm_tm = format!(
            r#"{{"session_id":"{thread}","thread_id":"{thread}","turn_id":"","request_kind":"prewarm"}}"#
        );
        let mut logical = HeaderMap::new();
        for (k, v) in [
            ("thread-id", thread),
            ("session-id", thread),
            ("x-client-request-id", thread),
            ("x-codex-window-id", &format!("{thread}:0")),
            ("x-codex-turn-metadata", &prewarm_tm),
        ] {
            logical.insert(
                HeaderName::from_bytes(k.as_bytes()).unwrap(),
                HeaderValue::from_str(v).unwrap(),
            );
        }
        let scope = "account:81|proxy:direct|id:none".to_string();
        let mut handshake = logical.clone();
        pool.rewrite_outbound_request(&scope, &cfg, &mut handshake, None)
            .await
            .unwrap();

        let mut st = ConnState::new(scope, cfg, logical, pool, None, None, Some("ts-101".into()));
        assert!(!st.logical_headers.contains_key("x-codex-turn-metadata"));

        // Frame 0: prewarm (`generate: false`) consumes 0 RootTurnPool slots.
        let pw_msg = serde_json::json!({
            "type": "response.create",
            "model": "gpt-6.3-astra",
            "generate": false,
            "input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "warm prompt"}]}],
            "prompt_cache_key": thread,
            "client_metadata": {
                "session_id": thread,
                "thread_id": thread,
                "turn_id": "",
                "x-codex-turn-metadata": prewarm_tm
            }
        });
        let pw_out = sent(st.prepare_outbound(&pw_msg.to_string()).await);
        assert_eq!(pw_out["client_metadata"]["turn_id"], "");
        assert!(pw_out["client_metadata"].get("root_turn_id").is_none());
        st.observe_upstream(r#"{"type":"response.created","response":{"id":"warm_1"}}"#);
        st.observe_upstream(
            r#"{"type":"response.metadata","headers":{"x-codex-turn-state":"ts-warm"}}"#,
        );
        st.observe_upstream(r#"{"type":"response.completed","response":{"id":"warm_1"}}"#);

        // Turns 1..=5: Turn 1 continues `warm_1` with empty delta `input: []`
        // (restored-history warmup), Turns 2..=5 bring new user messages. All 5
        // must allocate 5 distinct fresh slots with `root_turn_id == turn_id`.
        let mut seen_roots = Vec::new();
        for idx in 1..=5 {
            let tid = format!("0193f2a0-0000-7000-8000-00000000020{idx}");
            let tm = format!(
                r#"{{"session_id":"{thread}","thread_id":"{thread}","turn_id":"{tid}","root_turn_id":"{tid}","request_kind":"turn"}}"#
            );
            let msg = if idx == 1 {
                serde_json::json!({
                    "type": "response.create",
                    "model": "gpt-6.3-astra",
                    "previous_response_id": "warm_1",
                    "input": [],
                    "prompt_cache_key": thread,
                    "client_metadata": {
                        "session_id": thread,
                        "thread_id": thread,
                        "turn_id": tid,
                        "root_turn_id": tid,
                        "x-codex-turn-metadata": tm
                    }
                })
            } else {
                serde_json::json!({
                    "type": "response.create",
                    "model": "gpt-6.3-astra",
                    "previous_response_id": format!("resp_{}", idx - 1),
                    "input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": format!("q{idx}")}]}],
                    "prompt_cache_key": thread,
                    "client_metadata": {
                        "session_id": thread,
                        "thread_id": thread,
                        "turn_id": tid,
                        "root_turn_id": tid,
                        "x-codex-turn-metadata": tm
                    }
                })
            };
            let out = sent(st.prepare_outbound(&msg.to_string()).await);
            let out_root = out["client_metadata"]["root_turn_id"]
                .as_str()
                .unwrap()
                .to_string();
            let out_turn = out["client_metadata"]["turn_id"]
                .as_str()
                .unwrap()
                .to_string();
            assert_ne!(out_root, tid, "turn {idx} must be pooled, not raw");
            assert_eq!(
                out_root, out_turn,
                "turn {idx} within 5-slot quota must emit official root_turn_id == turn_id"
            );
            let inner_tm: Value = serde_json::from_str(
                out["client_metadata"]["x-codex-turn-metadata"]
                    .as_str()
                    .unwrap(),
            )
            .unwrap();
            assert_eq!(inner_tm["root_turn_id"], out_root);
            assert_eq!(inner_tm["turn_id"], out_turn);
            if idx == 1 {
                assert_eq!(out["client_metadata"][TURN_STATE_KEY], "ts-warm");
            } else {
                assert!(out["client_metadata"].get(TURN_STATE_KEY).is_none());
            }
            assert!(!seen_roots.contains(&out_root));
            seen_roots.push(out_root);
            st.observe_upstream(&format!(
                r#"{{"type":"response.created","response":{{"id":"resp_{idx}"}}}}"#
            ));
        }
        assert_eq!(seen_roots.len(), 5);

        // Turn 6 within the fixed window overflows: borrows one of the 5 active
        // `root_turn_id`s with `turn_id != root_turn_id`.
        let t6 = "0193f2a0-0000-7000-8000-000000000206";
        let tm6 = format!(
            r#"{{"session_id":"{thread}","thread_id":"{thread}","turn_id":"{t6}","root_turn_id":"{t6}","request_kind":"turn"}}"#
        );
        let msg6 = serde_json::json!({
            "type": "response.create",
            "model": "gpt-6.3-astra",
            "previous_response_id": "resp_5",
            "input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "q6"}]}],
            "prompt_cache_key": thread,
            "client_metadata": {
                "session_id": thread,
                "thread_id": thread,
                "turn_id": t6,
                "root_turn_id": t6,
                "x-codex-turn-metadata": tm6
            }
        });
        let out6 = sent(st.prepare_outbound(&msg6.to_string()).await);
        let r6 = out6["client_metadata"]["root_turn_id"].as_str().unwrap();
        let u6 = out6["client_metadata"]["turn_id"].as_str().unwrap();
        assert!(
            seen_roots.iter().any(|r| r == r6),
            "overflow turn 6 must reuse one of the 5 active root_turn_ids"
        );
        assert_ne!(r6, u6, "overflow turn 6 must keep turn_id != root_turn_id");
    }

    #[tokio::test]
    async fn ws_direct_turn_handshake_and_incremental_tool_followups_preserve_quota() {
        let pool = Arc::new(SessionPool::new());
        let cfg = SessionPoolConfig {
            pool_size: 2,
            ttl: Duration::from_secs(3600),
            turn_pool_size: 5,
            turn_ttl: Duration::from_secs(600),
        };
        let thread = "0193f2a0-0000-7000-8000-000000000301";
        let t1 = "0193f2a0-0000-7000-8000-000000000401";
        let hs_tm = format!(
            r#"{{"session_id":"{thread}","thread_id":"{thread}","turn_id":"{t1}","root_turn_id":"{t1}","request_kind":"turn"}}"#
        );
        let mut logical = HeaderMap::new();
        for (k, v) in [
            ("thread-id", thread),
            ("session-id", thread),
            ("x-client-request-id", thread),
            ("x-codex-window-id", &format!("{thread}:0")),
            ("x-codex-turn-metadata", &hs_tm),
        ] {
            logical.insert(
                HeaderName::from_bytes(k.as_bytes()).unwrap(),
                HeaderValue::from_str(v).unwrap(),
            );
        }
        let scope = "account:82|proxy:direct|id:none".to_string();
        let mut handshake = logical.clone();
        pool.rewrite_outbound_request(&scope, &cfg, &mut handshake, None)
            .await
            .unwrap();
        let hs_parsed_tm: Value = serde_json::from_str(
            handshake
                .get("x-codex-turn-metadata")
                .unwrap()
                .to_str()
                .unwrap(),
        )
        .unwrap();
        let hs_root = hs_parsed_tm["root_turn_id"].as_str().unwrap().to_string();

        let mut st = ConnState::new(scope, cfg, logical, pool, None, None, None);

        // Turn 1 frame matches the handshake's Slot #0 (`hs_root`).
        let msg1 = serde_json::json!({
            "type": "response.create",
            "model": "gpt-6.3-astra",
            "input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "run ls"}]}],
            "prompt_cache_key": thread,
            "client_metadata": {
                "session_id": thread,
                "thread_id": thread,
                "turn_id": t1,
                "root_turn_id": t1,
                "x-codex-turn-metadata": hs_tm
            }
        });
        let out1 = sent(st.prepare_outbound(&msg1.to_string()).await);
        assert_eq!(out1["client_metadata"]["root_turn_id"], hs_root);
        assert_eq!(out1["client_metadata"]["turn_id"], hs_root);
        st.observe_upstream(r#"{"type":"response.created","response":{"id":"resp_1"}}"#);
        st.observe_upstream(
            r#"{"type":"response.metadata","headers":{"x-codex-turn-state":"ts-t1"}}"#,
        );

        // Generic WS client incremental tool follow-up (plugin fabricated a
        // fresh synthetic `t_fab` because `input` has no `user` message):
        // must stay on `(hs_root, hs_root)` and consume 0 extra slots!
        let t_fab = "0193f2a0-0000-7000-8000-000000000999";
        let fab_tm = format!(
            r#"{{"session_id":"{thread}","thread_id":"{thread}","turn_id":"{t_fab}","root_turn_id":"{t_fab}","request_kind":"turn"}}"#
        );
        let follow = serde_json::json!({
            "type": "response.create",
            "model": "gpt-6.3-astra",
            "previous_response_id": "resp_1",
            "input": [{"type": "function_call_output", "call_id": "c1", "output": "ok"}],
            "prompt_cache_key": thread,
            "client_metadata": {
                "session_id": thread,
                "thread_id": thread,
                "turn_id": t_fab,
                "root_turn_id": t_fab,
                "x-codex-turn-metadata": fab_tm
            }
        });
        let out_follow = sent(st.prepare_outbound(&follow.to_string()).await);
        assert_eq!(out_follow["client_metadata"]["root_turn_id"], hs_root);
        assert_eq!(out_follow["client_metadata"]["turn_id"], hs_root);
        assert_eq!(out_follow["client_metadata"][TURN_STATE_KEY], "ts-t1");
        let follow_inner: Value = serde_json::from_str(
            out_follow["client_metadata"]["x-codex-turn-metadata"]
                .as_str()
                .unwrap(),
        )
        .unwrap();
        assert_eq!(follow_inner["root_turn_id"], hs_root);
        assert_eq!(follow_inner["turn_id"], hs_root);
        st.observe_upstream(r#"{"type":"response.created","response":{"id":"resp_1b"}}"#);

        // Turns 2..=5 on the same WebSocket connection must advance to fresh
        // slots #1..=#4 (not stay pinned to Turn 1's `hs_root`!).
        let mut seen_roots = vec![hs_root];
        for idx in 2..=5 {
            let tid = format!("0193f2a0-0000-7000-8000-00000000040{idx}");
            let tm = format!(
                r#"{{"session_id":"{thread}","thread_id":"{thread}","turn_id":"{tid}","root_turn_id":"{tid}","request_kind":"turn"}}"#
            );
            let prev = if idx == 2 {
                "resp_1b".to_string()
            } else {
                format!("resp_{}", idx - 1)
            };
            let msg = serde_json::json!({
                "type": "response.create",
                "model": "gpt-6.3-astra",
                "previous_response_id": prev,
                "input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": format!("turn {idx}")}]}],
                "prompt_cache_key": thread,
                "client_metadata": {
                    "session_id": thread,
                    "thread_id": thread,
                    "turn_id": tid,
                    "root_turn_id": tid,
                    "x-codex-turn-metadata": tm
                }
            });
            let out = sent(st.prepare_outbound(&msg.to_string()).await);
            let r = out["client_metadata"]["root_turn_id"]
                .as_str()
                .unwrap()
                .to_string();
            let u = out["client_metadata"]["turn_id"]
                .as_str()
                .unwrap()
                .to_string();
            assert_eq!(r, u);
            assert!(!seen_roots.contains(&r), "turn {idx} must get a fresh slot");
            seen_roots.push(r);
            st.observe_upstream(&format!(
                r#"{{"type":"response.created","response":{{"id":"resp_{idx}"}}}}"#
            ));
        }
        assert_eq!(seen_roots.len(), 5);

        // Turn 6 overflows and reuses one of the 5 slots (`turn_id != root_turn_id`).
        let t6 = "0193f2a0-0000-7000-8000-000000000406";
        let tm6 = format!(
            r#"{{"session_id":"{thread}","thread_id":"{thread}","turn_id":"{t6}","root_turn_id":"{t6}","request_kind":"turn"}}"#
        );
        let msg6 = serde_json::json!({
            "type": "response.create",
            "model": "gpt-6.3-astra",
            "previous_response_id": "resp_5",
            "input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "turn 6"}]}],
            "prompt_cache_key": thread,
            "client_metadata": {
                "session_id": thread,
                "thread_id": thread,
                "turn_id": t6,
                "root_turn_id": t6,
                "x-codex-turn-metadata": tm6
            }
        });
        let out6 = sent(st.prepare_outbound(&msg6.to_string()).await);
        let r6 = out6["client_metadata"]["root_turn_id"].as_str().unwrap();
        let u6 = out6["client_metadata"]["turn_id"].as_str().unwrap();
        assert!(seen_roots.iter().any(|r| r == r6));
        assert_ne!(r6, u6);
    }

    /// `responsesapi.websocket_timing` (openai/codex #66771: the server's
    /// timing metrics, which the official client logs) is passed on as it
    /// is: it neither ends the turn nor counts as an error.
    #[test]
    fn websocket_timing_neither_ends_nor_fails_the_turn() {
        let mut st = state(None, None);
        st.awaiting_prewarm_response = true;
        st.observe_upstream(r#"{"type":"response.created","response":{"id":"resp_t"}}"#);
        st.observe_upstream(
            r#"{"type":"response.metadata","headers":{"x-codex-turn-state":"ts-1"}}"#,
        );
        st.observe_upstream(
            r#"{"type":"responsesapi.websocket_timing","timing_metrics":{"ttft_ms":12,"error":0}}"#,
        );
        assert!(st.awaiting_prewarm_response, "the turn is still open");
        assert_eq!(st.turn.state.as_deref(), Some("ts-1"), "not an error");
        assert!(st.response_ids.contains("resp_t"));
        st.observe_upstream(r#"{"type":"response.completed","response":{"id":"resp_t"}}"#);
        assert!(!st.awaiting_prewarm_response);
    }

    #[test]
    fn observe_upstream_tracks_ids_and_bounds_memory() {
        let mut st = state(None, None);
        st.observe_upstream(r#"{"type":"response.output_text.delta","delta":"resp_x"}"#);
        assert!(st.response_ids.is_empty());
        st.observe_upstream(
            r#"{"type":"response.completed","response":{"id":"resp_1","usage":{}}}"#,
        );
        assert!(st.response_ids.contains("resp_1"));
        for i in 0..(MAX_TRACKED_RESPONSE_IDS + 10) {
            st.remember_response_id(&format!("r{i}"));
        }
        assert_eq!(st.response_ids.len(), MAX_TRACKED_RESPONSE_IDS);
        assert!(!st.response_ids.contains("resp_1"));
    }

    #[test]
    fn http_client_metadata_gets_hashmap_order_and_keeps_the_rest() {
        let body = br#"{"model":"m","input":[],"client_metadata":{"a":"1","b":"2","c":"3","d":"4","e":"5","f":"6","g":"7","h":"8"},"reasoning":null}"#;
        let mut orders = HashSet::new();
        for _ in 0..32 {
            let out = http_client_metadata_in_hashmap_order(body).unwrap();
            let v: Map<String, Value> = serde_json::from_slice(&out).unwrap();
            assert_eq!(
                v.keys().collect::<Vec<_>>(),
                ["model", "input", "client_metadata", "reasoning"]
            );
            let cm = v["client_metadata"].as_object().unwrap();
            assert_eq!(cm.len(), 8);
            assert_eq!(cm["e"], "5");
            assert!(cm.get(STREAM_REQUEST_START_MS_KEY).is_none());
            orders.insert(cm.keys().cloned().collect::<Vec<_>>());
        }
        assert!(orders.len() > 1);
        assert!(http_client_metadata_in_hashmap_order(br#"{"model":"m"}"#).is_none());
        assert!(http_client_metadata_in_hashmap_order(b"not json").is_none());
    }

    #[tokio::test]
    async fn interrupts_are_checked_against_this_connection_and_rebuilt() {
        let mut st = state(None, None);
        st.observe_upstream(r#"{"type":"response.created","response":{"id":"resp_1"}}"#);

        // Official shape and key order; unknown fields dropped.
        let sent = st.prepare_outbound(
            r#"{"mode":"discard_partial_items","extra":true,"response_id":"resp_1","type":"response.interrupt","stream_id":"s"}"#,
        ).await;
        assert_eq!(
            sent,
            Outbound::Send(
                r#"{"type":"response.interrupt","response_id":"resp_1","mode":"discard_partial_items"}"#
                    .into()
            )
        );
        // Another mode is not the official client's: replaced.
        assert_eq!(
            st.prepare_outbound(
                r#"{"type":"response.interrupt","response_id":"resp_1","mode":"keep_partial_items"}"#
            ).await,
            Outbound::Send(
                r#"{"type":"response.interrupt","response_id":"resp_1","mode":"discard_partial_items"}"#
                    .into()
            )
        );
        // response.cancel has no official counterpart: sent as the interrupt.
        assert_eq!(
            st.prepare_outbound(r#"{"type":"response.cancel","response_id":"resp_1"}"#).await,
            Outbound::Send(
                r#"{"type":"response.interrupt","response_id":"resp_1","mode":"discard_partial_items"}"#
                    .into()
            )
        );

        for foreign in [
            r#"{"type":"response.interrupt","response_id":"resp_other","mode":"discard_partial_items"}"#,
            r#"{"type":"response.cancel","response_id":"resp_other"}"#,
            r#"{"type":"response.interrupt"}"#,
        ] {
            let Outbound::Reply(r) = st.prepare_outbound(foreign).await else {
                panic!("foreign interrupt must not go upstream: {foreign}");
            };
            let v: Value = serde_json::from_str(&r).unwrap();
            // Not an `error` event: the core must not end the running turn.
            assert_eq!(v["type"], "response.interrupt.failed");
            assert_eq!(v["error"]["code"], "response_not_found");
            assert_eq!(v["error"]["param"], "response_id");
        }
    }

    #[tokio::test]
    async fn upstream_reads_stop_while_the_core_queue_is_full() {
        use tokio_tungstenite::tungstenite::protocol::Role;
        use tokio_tungstenite::WebSocketStream;
        let (a, b) = tokio::io::duplex(1 << 20);
        let mut upstream_server = WebSocketStream::from_raw_socket(b, Role::Server, None).await;
        let client = WebSocketStream::from_raw_socket(a, Role::Client, None).await;
        for i in 0..20 {
            upstream_server
                .send(Message::text(format!("{{\"n\":{i}}}")))
                .await
                .unwrap();
        }
        let (tx, mut rx) = mpsc::channel::<Message>(2);
        let mut pump = UpstreamPump::new(client, tx, state(None, None));
        let mut never = futures_util::stream::pending::<Result<Message, WsError>>();
        let _ = tokio::time::timeout(
            std::time::Duration::from_millis(100),
            pump.next_local(&mut never),
        )
        .await;
        assert_eq!(rx.len(), 2, "only what the queue holds was read");
        let mut got = Vec::new();
        while got.len() < 20 {
            let _ = tokio::time::timeout(
                std::time::Duration::from_millis(20),
                pump.next_local(&mut never),
            )
            .await;
            while let Ok(m) = rx.try_recv() {
                got.push(m.into_text().unwrap().to_string());
            }
        }
        assert_eq!(got[0], r#"{"n":0}"#);
        assert_eq!(got[19], r#"{"n":19}"#);
    }

    /// While a frame waits on the shared store, the relay keeps serving both
    /// sides: the upstream's Pings get their Pongs and its events reach the
    /// core, and the core closing ends the relay (dropping the state call).
    #[tokio::test]
    async fn a_frame_waiting_on_the_store_still_serves_both_sides() {
        use tokio_tungstenite::tungstenite::protocol::Role;
        use tokio_tungstenite::WebSocketStream;
        let wait = Duration::from_secs(2);
        let (core_io, local_io) = tokio::io::duplex(1 << 16);
        let mut core = WebSocketStream::from_raw_socket(core_io, Role::Client, None).await;
        let local = WebSocketStream::from_raw_socket(local_io, Role::Server, None).await;
        let (up_io, server_io) = tokio::io::duplex(1 << 16);
        let upstream = WebSocketStream::from_raw_socket(up_io, Role::Client, None).await;
        let mut server = WebSocketStream::from_raw_socket(server_io, Role::Server, None).await;
        let mut headers = HeaderMap::new();
        headers.insert("thread-id", HeaderValue::from_static("conv-1"));
        let stalled = Arc::new(SessionPool::with_backend(Arc::new(
            crate::state_backend::StalledBackend,
        )));
        let st = ConnState::new(
            "account:1|proxy:direct|id:none".to_string(),
            SessionPoolConfig::default(),
            headers,
            stalled,
            None,
            None,
            None,
        );
        let relay = tokio::spawn(run(local, upstream, st));
        core.send(Message::text(create("t1", ""))).await.unwrap();
        tokio::time::sleep(Duration::from_millis(50)).await;

        server
            .send(Message::Ping(b"hb".to_vec().into()))
            .await
            .unwrap();
        server
            .send(Message::text(r#"{"type":"response.done"}"#))
            .await
            .unwrap();
        let pong = tokio::time::timeout(wait, server.next()).await;
        assert!(
            matches!(pong, Ok(Some(Ok(Message::Pong(ref p)))) if p.as_ref() == b"hb"),
            "the upstream Ping is answered: {pong:?}"
        );
        let event = tokio::time::timeout(wait, core.next()).await;
        assert!(
            matches!(event, Ok(Some(Ok(Message::Text(ref t)))) if t.contains("response.done")),
            "the upstream event reaches the core: {event:?}"
        );

        core.close(None).await.unwrap();
        tokio::time::timeout(wait, relay)
            .await
            .expect("the core closing ends the relay")
            .unwrap();
    }

    /// Only the events observe_upstream handles are kept while a frame
    /// waits on the store, not the streamed text.
    #[test]
    fn only_observed_events_are_kept_while_waiting() {
        assert!(observes(
            r#"{"type":"response.created","response":{"id":"r"}}"#
        ));
        assert!(observes(r#"{"type":"error","status":429}"#));
        assert!(!observes(
            r#"{"type":"response.output_text.delta","delta":"hi"}"#
        ));
    }

    /// The core sends another message while a frame waits on the store and
    /// then closes: the Close still ends the relay.
    #[tokio::test]
    async fn a_core_close_after_a_held_message_ends_the_wait() {
        use tokio_tungstenite::tungstenite::protocol::Role;
        use tokio_tungstenite::WebSocketStream;
        let (core_io, local_io) = tokio::io::duplex(1 << 16);
        let mut core = WebSocketStream::from_raw_socket(core_io, Role::Client, None).await;
        let local = WebSocketStream::from_raw_socket(local_io, Role::Server, None).await;
        let (up_io, _server_io) = tokio::io::duplex(1 << 16);
        let upstream = WebSocketStream::from_raw_socket(up_io, Role::Client, None).await;
        let mut headers = HeaderMap::new();
        headers.insert("thread-id", HeaderValue::from_static("conv-1"));
        let stalled = Arc::new(SessionPool::with_backend(Arc::new(
            crate::state_backend::StalledBackend,
        )));
        let st = ConnState::new(
            "account:1|proxy:direct|id:none".to_string(),
            SessionPoolConfig::default(),
            headers,
            stalled,
            None,
            None,
            None,
        );
        let relay = tokio::spawn(run(local, upstream, st));
        core.send(Message::text(create("t1", ""))).await.unwrap();
        core.send(Message::text(create("t2", ""))).await.unwrap();
        core.close(None).await.unwrap();
        tokio::time::timeout(Duration::from_secs(2), relay)
            .await
            .expect("the core closing ends the relay")
            .unwrap();
    }

    #[tokio::test]
    async fn an_upstream_gone_without_close_closes_the_core_connection() {
        use tokio_tungstenite::tungstenite::protocol::Role;
        use tokio_tungstenite::WebSocketStream;
        // The core's side of the helper's local connection.
        let (core_io, local_io) = tokio::io::duplex(1 << 16);
        let mut core = WebSocketStream::from_raw_socket(core_io, Role::Client, None).await;
        let local = WebSocketStream::from_raw_socket(local_io, Role::Server, None).await;
        // The upstream sends one event, then its socket is dropped (no Close).
        let (up_io, server_io) = tokio::io::duplex(1 << 16);
        let upstream = WebSocketStream::from_raw_socket(up_io, Role::Client, None).await;
        let mut server = WebSocketStream::from_raw_socket(server_io, Role::Server, None).await;
        server
            .send(Message::text(
                r#"{"type":"response.created","response":{"id":"r1"}}"#,
            ))
            .await
            .unwrap();
        drop(server);
        let relay = tokio::spawn(run(local, upstream, state(None, None)));
        let mut close = None;
        while let Ok(Some(Ok(m))) =
            tokio::time::timeout(std::time::Duration::from_secs(5), core.next()).await
        {
            if let Message::Close(frame) = m {
                close = frame;
                break;
            }
        }
        let frame = close.expect("the core got a Close");
        assert_eq!(frame.code, CloseCode::Error);
        assert_eq!(frame.reason.as_str(), "upstream connection lost");
        tokio::time::timeout(std::time::Duration::from_secs(10), relay)
            .await
            .expect("the relay ended")
            .unwrap();
    }
}
