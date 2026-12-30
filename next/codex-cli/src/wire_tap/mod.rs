//! Passive, non-blocking wire observation tap for `sub2api-codex-cli serve`.
//!
//! Emits single-line NDJSON records (`"kind": "headers"`, `"kind": "turn_started"`,
//! `"kind": "enc_items"`, `"kind": "turn_done"`, and `"kind": "ws_closed"`) over a
//! bounded `mpsc::channel(4096)`
//! via `try_send` to a single dedicated OS writer thread (`BufWriter<Stdout>`),
//! never blocking Tokio worker threads or WebSocket/SSE data paths.

mod accumulator;
mod accumulator_doc;
pub mod events;
mod http_tap;
mod obs_ctx;
mod sse_assembler;
mod stream_recorder;
mod tool_classify;
mod tool_parsers;
mod ws_tap;

#[cfg(test)]
mod tests;

use std::io::{BufWriter, Write};
use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Arc;

use http::{header, HeaderMap};
use serde_json::Value;
use tokio::sync::mpsc;

use crate::header_order::{header_map_trimmed, TURN_STATE_HEADER};

#[cfg(test)]
pub use events::TurnTools;
pub use events::{
    EncItemsEvent, HeadersEvent, ObservedEncBinding, ObservedRateLimits, TurnDoneEvent,
    TurnStartedEvent, WsClosedEvent,
};
pub use http_tap::HttpTurnTap;
pub use obs_ctx::ObsCtx;
pub(crate) use sse_assembler::SseEventAssembler;
pub use ws_tap::WsTurnTap;

pub const WIRE_TAP_QUEUE_CAPACITY: usize = 4096;

pub(crate) const SOFT_MAX_LINE_BYTES: usize = 192 * 1024;
const HARD_MAX_LINE_BYTES: usize = 256 * 1024;

/// Exact 34 explicit millisecond histogram bucket boundaries from
/// `codex-rs/otel/src/metrics/client.rs:72-77` (`MILLISECOND_DURATION_BOUNDARIES`).
pub const MILLISECOND_DURATION_BOUNDARIES: [f64; 34] = [
    0.0, 5.0, 10.0, 25.0, 50.0, 75.0, 100.0, 250.0, 500.0, 750.0, 1_000.0, 1_250.0, 1_500.0,
    1_750.0, 2_000.0, 2_250.0, 2_500.0, 3_000.0, 3_500.0, 4_000.0, 4_500.0, 5_000.0, 6_000.0,
    7_000.0, 7_500.0, 8_000.0, 9_000.0, 10_000.0, 12_000.0, 15_000.0, 20_000.0, 30_000.0, 60_000.0,
    120_000.0,
];

/// Non-blocking wire observation sink backed by a bounded MPSC queue.
#[derive(Clone, Default)]
pub struct WireTap {
    tx: Option<mpsc::Sender<Vec<u8>>>,
    dropped: Arc<AtomicU64>,
}

impl WireTap {
    #[cfg(test)]
    pub fn noop() -> Self {
        Self::default()
    }

    /// Starts the single dedicated OS thread owning `BufWriter<Stdout>` after
    /// the bridge ready banner has been flushed.
    pub fn spawn_stdout() -> Self {
        let (tx, mut rx) = mpsc::channel::<Vec<u8>>(WIRE_TAP_QUEUE_CAPACITY);
        let _ = std::thread::Builder::new()
            .name("sub2api-codex-wire-tap".to_string())
            .spawn(move || {
                let mut writer = BufWriter::with_capacity(64 * 1024, std::io::stdout());
                while let Some(first) = rx.blocking_recv() {
                    if writer.write_all(&first).is_err() {
                        break;
                    }
                    while let Ok(more) = rx.try_recv() {
                        if writer.write_all(&more).is_err() {
                            return;
                        }
                    }
                    if writer.flush().is_err() {
                        break;
                    }
                }
                let _ = writer.flush();
            });
        Self {
            tx: Some(tx),
            dropped: Arc::new(AtomicU64::new(0)),
        }
    }

    #[cfg(test)]
    pub fn with_channel(capacity: usize) -> (Self, mpsc::Receiver<Vec<u8>>) {
        let (tx, rx) = mpsc::channel(capacity);
        (
            Self {
                tx: Some(tx),
                dropped: Arc::new(AtomicU64::new(0)),
            },
            rx,
        )
    }

    #[cfg(test)]
    pub fn dropped_count(&self) -> u64 {
        self.dropped.load(Ordering::Relaxed)
    }

    pub fn is_enabled(&self) -> bool {
        self.tx.is_some()
    }

    pub fn emit_headers(
        &self,
        transport: &'static str,
        url: &str,
        status: u16,
        ctx: &ObsCtx,
        headers: &HeaderMap,
    ) {
        self.emit_headers_full(transport, url, status, ctx, headers, None, &[]);
    }

    pub fn emit_headers_with_extra_cookies(
        &self,
        transport: &'static str,
        url: &str,
        status: u16,
        ctx: &ObsCtx,
        headers: &HeaderMap,
        extra_set_cookies: &[String],
    ) {
        self.emit_headers_full(
            transport,
            url,
            status,
            ctx,
            headers,
            None,
            extra_set_cookies,
        );
    }

    pub fn emit_headers_with_ws_conn(
        &self,
        transport: &'static str,
        url: &str,
        status: u16,
        ctx: &ObsCtx,
        headers: &HeaderMap,
        ws_conn_id: Option<String>,
    ) {
        self.emit_headers_full(transport, url, status, ctx, headers, ws_conn_id, &[]);
    }

    #[allow(clippy::too_many_arguments)]
    fn emit_headers_full(
        &self,
        transport: &'static str,
        url: &str,
        status: u16,
        ctx: &ObsCtx,
        headers: &HeaderMap,
        ws_conn_id: Option<String>,
        extra_set_cookies: &[String],
    ) {
        let Some(ref tx) = self.tx else {
            return;
        };
        let mut set_cookies: Vec<String> = Vec::new();
        for c in extra_set_cookies {
            let trimmed = c.trim();
            if !trimmed.is_empty() && !set_cookies.iter().any(|existing| existing == trimmed) {
                set_cookies.push(trimmed.to_string());
            }
        }
        for c in headers
            .get_all(header::SET_COOKIE)
            .iter()
            .filter_map(|v| v.to_str().ok())
            .map(str::trim)
            .filter(|s| !s.is_empty())
        {
            if !set_cookies.iter().any(|existing| existing == c) {
                set_cookies.push(c.to_string());
            }
        }
        let turn_state = header_map_trimmed(headers, TURN_STATE_HEADER);
        let models_etag = extract_models_etag(url, headers);
        let rate_limits = extract_rate_limits_from_headers(headers);

        let mut ev = HeadersEvent {
            kind: "headers",
            transport,
            url: url.to_string(),
            status,
            account_id: ctx.account_id,
            proxy_fp: ctx.proxy_fp.clone(),
            thread_id: ctx.thread_id.clone(),
            logical_thread_id: ctx.logical_thread_id.clone(),
            turn_id: ctx.turn_id.clone(),
            request_kind: ctx.request_kind.clone(),
            set_cookies,
            turn_state,
            models_etag,
            ws_conn_id,
            ws_pending_key: if transport == "ws" {
                ctx.ws_pending_key.clone()
            } else {
                String::new()
            },
            rate_limits,
        };

        if let Some(line) = encode_headers_line(&mut ev) {
            if tx.try_send(line).is_err() {
                self.dropped.fetch_add(1, Ordering::Relaxed);
            }
        }
    }

    pub fn emit_ws_closed(&self, account_id: i64, ws_conn_id: &str) {
        if account_id <= 0 || ws_conn_id.is_empty() {
            return;
        }
        let Some(ref tx) = self.tx else {
            return;
        };
        let ev = WsClosedEvent {
            kind: "ws_closed",
            account_id,
            ws_conn_id: ws_conn_id.to_string(),
        };
        if let Some(line) = serde_json::to_vec(&ev).ok().and_then(finalize_ndjson_line) {
            if tx.try_send(line).is_err() {
                self.dropped.fetch_add(1, Ordering::Relaxed);
            }
        }
    }

    pub fn emit_turn_started(&self, ev: TurnStartedEvent) {
        let Some(ref tx) = self.tx else {
            return;
        };
        if let Some(line) = serde_json::to_vec(&ev).ok().and_then(finalize_ndjson_line) {
            if tx.try_send(line).is_err() {
                self.dropped.fetch_add(1, Ordering::Relaxed);
            }
        }
    }

    pub(crate) fn emit_enc_items(&self, ev: EncItemsEvent) {
        if ev.account_id <= 0 || ev.enc_items.is_empty() {
            return;
        }
        let Some(ref tx) = self.tx else {
            return;
        };
        if let Ok(buf) = serde_json::to_vec(&ev) {
            if buf.len() <= SOFT_MAX_LINE_BYTES {
                if let Some(line) = finalize_ndjson_line(buf) {
                    if tx.try_send(line).is_err() {
                        self.dropped.fetch_add(1, Ordering::Relaxed);
                    }
                }
                return;
            }
        }
        self.emit_enc_items_slice(tx, ev.account_id, &ev.enc_items);
    }

    fn emit_enc_items_slice(
        &self,
        tx: &mpsc::Sender<Vec<u8>>,
        account_id: i64,
        slice: &[ObservedEncBinding],
    ) {
        if slice.is_empty() {
            return;
        }
        let part = EncItemsEvent {
            kind: "enc_items",
            account_id,
            enc_items: slice.to_vec(),
        };
        if let Ok(buf) = serde_json::to_vec(&part) {
            if buf.len() <= SOFT_MAX_LINE_BYTES {
                if let Some(line) = finalize_ndjson_line(buf) {
                    if tx.try_send(line).is_err() {
                        self.dropped.fetch_add(1, Ordering::Relaxed);
                    }
                }
                return;
            }
        }
        if slice.len() <= 1 {
            return;
        }
        let mid = slice.len() / 2;
        self.emit_enc_items_slice(tx, account_id, &slice[..mid]);
        self.emit_enc_items_slice(tx, account_id, &slice[mid..]);
    }

    pub fn emit_turn_done(&self, mut ev: TurnDoneEvent) {
        let Some(ref tx) = self.tx else {
            return;
        };
        if let Some(line) = encode_turn_done_line(&mut ev) {
            if tx.try_send(line).is_err() {
                self.dropped.fetch_add(1, Ordering::Relaxed);
            }
        }
    }

    pub fn emit_transport_failure(
        &self,
        transport: &'static str,
        _url: &str,
        obs: &ObsCtx,
        connect_ms: Option<u64>,
        error_code: &str,
    ) {
        let correlated = if transport == "ws" {
            obs.has_ws_correlation()
        } else {
            obs.account_id > 0 && (obs.thread_id.is_some() || obs.turn_id.is_some())
        };
        if !self.is_enabled() || !correlated {
            return;
        }
        let ws_pending = if transport == "ws" {
            obs.ws_pending_key.clone()
        } else {
            String::new()
        };
        self.emit_turn_done(TurnDoneEvent::failed_transport(
            transport,
            0,
            obs,
            connect_ms,
            Some(error_code.to_string()),
            None,
            None,
            ws_pending,
        ));
    }

    pub fn emit_ws_handshake_rejection(
        &self,
        status: u16,
        obs: &ObsCtx,
        connect_ms: u64,
        headers: &HeaderMap,
        body: &[u8],
    ) {
        if !self.is_enabled() || status == 101 || !obs.has_ws_correlation() {
            return;
        }
        let error_code = serde_json::from_slice::<Value>(body)
            .ok()
            .and_then(|doc| {
                doc.get("error")
                    .filter(|e| !e.is_null())
                    .and_then(accumulator::extract_error_code)
                    .or_else(|| accumulator::extract_error_code(&doc))
            })
            .or_else(|| {
                Some(if status == 426 {
                    "upgrade_required".to_string()
                } else {
                    format!("http_{status}")
                })
            });
        let models_etag = header_map_trimmed(headers, "x-models-etag");
        let http_error_status = (status >= 400).then_some(status);
        let mut ev = TurnDoneEvent::failed_transport(
            "ws",
            status,
            obs,
            Some(connect_ms),
            error_code,
            http_error_status,
            models_etag,
            obs.ws_pending_key.clone(),
        );
        ev.rate_limits = extract_rate_limits_from_headers(headers);
        self.emit_turn_done(ev);
    }
}

pub(crate) fn extract_rate_limits_from_headers(headers: &HeaderMap) -> Option<ObservedRateLimits> {
    stream_recorder::extract_rate_limits_by_header(|name| {
        headers
            .get(name)
            .and_then(|v| v.to_str().ok())
            .map(std::borrow::Cow::Borrowed)
    })
}

pub(crate) fn extract_models_etag(url: &str, headers: &HeaderMap) -> Option<String> {
    if let Some(etag) = header_map_trimmed(headers, "x-models-etag") {
        return Some(etag);
    }
    let is_models_url = url::Url::parse(url)
        .ok()
        .is_some_and(|u| u.path().trim_end_matches('/').ends_with("/codex/models"));
    if is_models_url {
        return header_map_trimmed(headers, header::ETAG.as_str());
    }
    None
}

fn finalize_ndjson_line(mut buf: Vec<u8>) -> Option<Vec<u8>> {
    if buf.contains(&b'\n') || buf.contains(&b'\r') {
        buf.retain(|&b| b != b'\n' && b != b'\r');
    }
    if buf.len() + 1 > HARD_MAX_LINE_BYTES {
        return None;
    }
    buf.push(b'\n');
    Some(buf)
}

fn encode_headers_line(ev: &mut HeadersEvent) -> Option<Vec<u8>> {
    let mut buf = serde_json::to_vec(ev).ok()?;
    while buf.len() > SOFT_MAX_LINE_BYTES && !ev.set_cookies.is_empty() {
        ev.set_cookies.pop();
        buf = serde_json::to_vec(ev).ok()?;
    }
    finalize_ndjson_line(buf)
}

fn encode_turn_done_line(ev: &mut TurnDoneEvent) -> Option<Vec<u8>> {
    let mut buf = serde_json::to_vec(ev).ok()?;
    if buf.len() > SOFT_MAX_LINE_BYTES {
        for idx in 0..ev.reasoning_items.len() {
            let can_clear = ev.reasoning_items[idx].anchor_kind == "id_binding"
                && ev.reasoning_items[idx].anchor.len() == 32
                && !ev.reasoning_items[idx].raw_json.is_empty();
            if can_clear {
                ev.reasoning_items[idx].raw_json.clear();
                buf = serde_json::to_vec(ev).ok()?;
                if buf.len() <= SOFT_MAX_LINE_BYTES {
                    break;
                }
            }
        }
    }
    while buf.len() > SOFT_MAX_LINE_BYTES && !ev.reasoning_items.is_empty() {
        ev.reasoning_items.remove(0);
        buf = serde_json::to_vec(ev).ok()?;
    }
    finalize_ndjson_line(buf)
}
