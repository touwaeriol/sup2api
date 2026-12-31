//! Event emission methods on [`WireTap`] for headers, turns, ciphertexts, and WS lifecycle.

use std::sync::atomic::Ordering;

use http::{header, HeaderMap};
use serde_json::Value;
use tokio::sync::mpsc;

use super::{
    accumulator, encode_headers_line, encode_turn_done_line, extract_models_etag,
    extract_rate_limits_from_headers, finalize_ndjson_line, EncItemsEvent, HeadersEvent, ObsCtx,
    ObservedEncBinding, TurnDoneEvent, TurnStartedEvent, WireTap, WsClosedEvent,
    SOFT_MAX_LINE_BYTES,
};
use crate::header_order::{header_map_trimmed, TURN_STATE_HEADER};

impl WireTap {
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
