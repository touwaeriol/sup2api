//! SSE terminal JSON object gate for `TurnClientLease` connection reuse.

use http::{header, HeaderMap};

use crate::http_client::TurnClientLease;
use crate::json_scan::extract_event_type_fast;
use crate::stream_decode::{StreamDecoder, MAX_STREAM_LINE_BUFFER_BYTES};
use crate::wire_tap;

#[derive(Debug, PartialEq, Eq)]
enum SseOutcome {
    Pending,
    Completed,
    Failed,
}

fn is_sse_failure_type(kind: &str) -> bool {
    ["error", "response.failed"]
        .iter()
        .any(|t| kind.trim().eq_ignore_ascii_case(t))
}

fn is_sse_success_type(kind: &str) -> bool {
    [
        "response.completed",
        "response.incomplete",
        "response.done",
        "image_generation.completed",
        "image_edit.completed",
    ]
    .iter()
    .any(|t| kind.trim().eq_ignore_ascii_case(t))
}

/// What one SSE event says about the turn, by the rules of `codex-hub`
/// (`dataplane_stream.go`): only a complete JSON object completes it. The `event:` name
/// stands in for a `type` the object lacks, never for the object.
fn classify_sse_event(ev_name: &str, raw_data: &str) -> SseOutcome {
    if is_sse_failure_type(ev_name) {
        return SseOutcome::Failed;
    }
    let payload = raw_data.trim();
    if payload.is_empty() {
        return SseOutcome::Pending;
    }
    let data_type = extract_event_type_fast(payload);
    let kind = data_type
        .as_deref()
        .filter(|t| !t.trim().is_empty())
        .unwrap_or(ev_name);
    // Deltas are most of a stream; only the events that decide are parsed as a whole.
    let failure = is_sse_failure_type(kind);
    if !failure && !is_sse_success_type(kind) && !is_sse_success_type(ev_name) {
        return SseOutcome::Pending;
    }
    let complete =
        payload.starts_with('{') && serde_json::from_str::<serde::de::IgnoredAny>(payload).is_ok();
    if failure || !complete {
        return SseOutcome::Failed;
    }
    if is_sse_success_type(kind) {
        SseOutcome::Completed
    } else {
        SseOutcome::Pending
    }
}

/// Returns the turn's upstream connection for reuse once its stream ended well.
pub(super) struct TurnLeaseGate {
    lease: Option<TurnClientLease>,
    decoder: StreamDecoder,
    assembler: wire_tap::SseEventAssembler,
    saw_clean_terminal: bool,
    saw_failed: bool,
}

impl TurnLeaseGate {
    pub(super) fn for_response(
        lease: Option<TurnClientLease>,
        resp_headers: &HeaderMap,
    ) -> Option<Self> {
        let lease = lease?;
        let ct = resp_headers
            .get(header::CONTENT_TYPE)
            .and_then(|v| v.to_str().ok())
            .unwrap_or("");
        if !ct.to_ascii_lowercase().contains("text/event-stream") {
            return None;
        }
        let ce = resp_headers
            .get(header::CONTENT_ENCODING)
            .and_then(|v| v.to_str().ok());
        Some(Self {
            lease: Some(lease),
            decoder: StreamDecoder::new(ce),
            assembler: wire_tap::SseEventAssembler::default(),
            saw_clean_terminal: false,
            saw_failed: false,
        })
    }

    pub(super) fn observe_chunk(&mut self, raw_chunk: &[u8]) {
        if raw_chunk.is_empty() || self.lease.is_none() {
            return;
        }
        let plain = self.decoder.push_and_take(raw_chunk);
        if plain.is_empty() {
            return;
        }
        let mut assembler = std::mem::take(&mut self.assembler);
        assembler.feed_chunk(&plain, MAX_STREAM_LINE_BUFFER_BYTES, |ev_name, raw_data| {
            self.on_sse_event(ev_name, raw_data)
        });
        self.assembler = assembler;
    }

    fn on_sse_event(&mut self, ev_name: &str, raw_data: &str) -> bool {
        match classify_sse_event(ev_name, raw_data) {
            SseOutcome::Completed => self.saw_clean_terminal = true,
            SseOutcome::Failed => self.saw_failed = true,
            SseOutcome::Pending => {}
        }
        false
    }

    fn finish_with(&mut self, commit: bool) {
        let Some(lease) = self.lease.take() else {
            return;
        };
        if commit {
            lease.commit();
        }
    }

    pub(super) fn finish_early_cutoff(&mut self) {
        self.finish_with(self.saw_clean_terminal && !self.saw_failed);
    }

    pub(super) fn finish_eof(&mut self) {
        self.assembler.flush_eof();
        self.finish_with(self.saw_clean_terminal && !self.saw_failed);
    }

    pub(super) fn finish_error(&mut self) {
        self.finish_with(false);
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn only_complete_json_objects_complete_a_turn() {
        use SseOutcome::{Completed, Failed, Pending};
        for (name, data, want) in [
            (
                "",
                r#"{"type":"response.completed","response":{}}"#,
                Completed,
            ),
            (
                "",
                r#"{"response":{},"type":"response.incomplete"}"#,
                Completed,
            ),
            ("message", r#" {"type":"response.done"} "#, Completed),
            ("", r#"{"type":"image_generation.completed"}"#, Completed),
            ("", r#"{"type":"image_edit.completed"}"#, Completed),
            ("response.completed", r#"{"response":{}}"#, Completed),
            ("", r#"{"type":"response.failed"}"#, Failed),
            ("", r#"{"type":"error"}"#, Failed),
            ("error", "boom", Failed),
            // Cut off, not JSON, or not an object.
            ("", r#"{"type":"response.completed","response":{"#, Failed),
            ("", r#"{"type":"response.completed"} x"#, Failed),
            ("response.completed", "ok", Failed),
            ("response.completed", "[1]", Failed),
            ("response.completed", "[DONE]", Failed),
            ("", "[DONE]", Pending),
            ("response.completed", "", Pending),
            ("", r#"{"type":"response.output_text.delta"}"#, Pending),
            (
                "response.completed",
                r#"{"type":"response.created"}"#,
                Pending,
            ),
            ("", r#"{"delta":"response.completed"}"#, Pending),
        ] {
            assert_eq!(classify_sse_event(name, data), want, "{name:?} {data}");
        }
    }
}
