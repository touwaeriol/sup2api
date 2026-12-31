//! Passive, non-blocking wire observation tap for `sub2api-codex-cli serve`.
//!
//! Emits single-line NDJSON records (`"kind": "headers"`, `"kind": "turn_started"`,
//! `"kind": "enc_items"`, `"kind": "turn_done"`, and `"kind": "ws_closed"`) over a
//! bounded `mpsc::channel(4096)`
//! via `try_send` to a single dedicated OS writer thread (`BufWriter<Stdout>`),
//! never blocking Tokio worker threads or WebSocket/SSE data paths.

mod accumulator;
mod accumulator_doc;
mod emit;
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
use std::sync::atomic::AtomicU64;
#[cfg(test)]
use std::sync::atomic::Ordering;
use std::sync::Arc;

use http::{header, HeaderMap};
use tokio::sync::mpsc;

use crate::header_order::header_map_trimmed;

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
