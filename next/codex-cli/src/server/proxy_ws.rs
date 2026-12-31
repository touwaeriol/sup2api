//! `/ws` WebSocket upgrade, handshake observation, and relay spawn handlers.

use std::sync::Arc;

use bytes::Bytes;
use http::{header, HeaderMap, HeaderValue, Request, Response, StatusCode};
use hyper::body::Incoming;
use hyper_util::rt::TokioIo;
use subhub_bridge_core::{
    decode_meta, encode_resp_meta, error_response, full_body, BoxBody, HEADER_BRIDGE_RESP,
    LOCAL_CAPACITY_PREFIX,
};
use tokio::sync::OwnedSemaphorePermit;
use tungstenite::handshake::derive_accept_key;

use super::proxy::{log_upstream_error, next_ws_conn_id};
use super::{build_bridge_request_spec, BridgeState, MAX_WS_RELAYS};
use crate::http_client::{HttpRequestSpec, HttpResponseMeta};
use crate::{wire_tap, ws_relay, ws_upstream};

struct WsCloseGuard {
    wire_tap: wire_tap::WireTap,
    account_id: i64,
    ws_conn_id: String,
}

impl Drop for WsCloseGuard {
    fn drop(&mut self) {
        if self.account_id > 0 {
            self.wire_tap
                .emit_ws_closed(self.account_id, &self.ws_conn_id);
        }
    }
}

#[allow(clippy::result_large_err)]
fn validate_ws_upgrade_headers(req: &Request<Incoming>) -> Result<String, Response<BoxBody>> {
    let upgrade_requested = req
        .headers()
        .get(header::UPGRADE)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|v| v.eq_ignore_ascii_case("websocket"));
    let Some(accept_key) = req
        .headers()
        .get(header::SEC_WEBSOCKET_KEY)
        .map(|k| derive_accept_key(k.as_bytes()))
    else {
        return Err(error_response(
            StatusCode::BAD_REQUEST,
            "missing Sec-WebSocket-Key",
        ));
    };
    if !upgrade_requested {
        return Err(error_response(
            StatusCode::BAD_REQUEST,
            "missing Upgrade: websocket",
        ));
    }
    Ok(accept_key)
}

fn build_ws_rejected_response(
    state: &BridgeState,
    spec_url: &str,
    obs_ctx: &wire_tap::ObsCtx,
    connect_ms: u64,
    meta: HttpResponseMeta,
    headers: HeaderMap,
    body: Vec<u8>,
) -> Response<BoxBody> {
    state
        .wire_tap
        .emit_headers("ws", spec_url, meta.status, obs_ctx, &headers);
    state
        .wire_tap
        .emit_ws_handshake_rejection(meta.status, obs_ctx, connect_ms, &headers, &body);
    let mut resp = Response::new(full_body(body));
    *resp.status_mut() = StatusCode::from_u16(meta.status).unwrap_or(StatusCode::BAD_GATEWAY);
    for (k, v) in &meta.headers {
        let (Ok(hn), Ok(hv)) = (
            http::HeaderName::from_bytes(k.as_bytes()),
            HeaderValue::from_str(v),
        ) else {
            continue;
        };
        if hn != header::CONTENT_LENGTH {
            resp.headers_mut().append(hn, hv);
        }
    }
    if let Ok(hv) = encode_resp_meta(&meta) {
        resp.headers_mut().insert(HEADER_BRIDGE_RESP, hv);
    }
    resp
}

#[allow(clippy::too_many_arguments)]
fn spawn_and_ack_ws_upgrade(
    state: &BridgeState,
    req: &mut Request<Incoming>,
    spec_url: &str,
    obs_ctx: wire_tap::ObsCtx,
    connect_ms: u64,
    accept_key: &str,
    logical_headers: &HeaderMap,
    permit: OwnedSemaphorePermit,
    account_slot: ws_upstream::AccountSlot,
    socket: Box<ws_upstream::UpstreamSocket>,
    meta: HttpResponseMeta,
    headers: HeaderMap,
) -> Response<BoxBody> {
    let meta_hv = match encode_resp_meta(&meta) {
        Ok(hv) => hv,
        Err(e) => return error_response(StatusCode::INTERNAL_SERVER_ERROR, &e),
    };
    let ws_conn_id = next_ws_conn_id();
    state.wire_tap.emit_headers_with_ws_conn(
        "ws",
        spec_url,
        meta.status,
        &obs_ctx,
        &headers,
        Some(ws_conn_id.clone()),
    );
    let close_guard = WsCloseGuard {
        wire_tap: state.wire_tap.clone(),
        account_id: obs_ctx.account_id,
        ws_conn_id: ws_conn_id.clone(),
    };
    let handshake_ts = ws_upstream::handshake_turn_state(&headers)
        .filter(|_| !ws_relay::opened_by_prewarm(logical_headers));
    let conn = ws_relay::ConnState::new(
        state.wire_tap.clone(),
        obs_ctx,
        Some(connect_ms),
        ws_upstream::max_message_bytes(&headers),
        handshake_ts,
        ws_upstream::handshake_models_etag(&headers),
    )
    .with_bridge_conn(ws_conn_id);
    let on_upgrade = hyper::upgrade::on(req);
    tokio::spawn(async move {
        let (_permit, _account_slot, _close_guard) = (permit, account_slot, close_guard);
        let Ok(upgraded) = on_upgrade.await else {
            return;
        };
        let local = tokio_tungstenite::WebSocketStream::from_raw_socket(
            TokioIo::new(upgraded),
            tungstenite::protocol::Role::Server,
            Some(ws_relay::local_ipc_ws_config()),
        )
        .await;
        ws_relay::run(local, *socket, conn).await;
    });

    let mut resp = Response::new(full_body(Bytes::new()));
    *resp.status_mut() = StatusCode::SWITCHING_PROTOCOLS;
    let h = resp.headers_mut();
    h.insert(header::UPGRADE, HeaderValue::from_static("websocket"));
    h.insert(header::CONNECTION, HeaderValue::from_static("Upgrade"));
    if let Ok(hv) = HeaderValue::from_str(accept_key) {
        h.insert(header::SEC_WEBSOCKET_ACCEPT, hv);
    }
    h.insert(HEADER_BRIDGE_RESP, meta_hv);
    resp
}

pub(super) async fn handle_ws_proxy(
    state: Arc<BridgeState>,
    mut req: Request<Incoming>,
) -> Response<BoxBody> {
    let raw_spec: HttpRequestSpec = match decode_meta(&req) {
        Ok(s) => s,
        Err(e) => return error_response(StatusCode::BAD_REQUEST, &e),
    };
    let (spec, obs_ctx) = build_bridge_request_spec(raw_spec, false);
    let accept_key = match validate_ws_upgrade_headers(&req) {
        Ok(k) => k,
        Err(resp) => return resp,
    };
    let Ok(permit) = state.ws_permits.clone().try_acquire_owned() else {
        state
            .wire_tap
            .emit_transport_failure("ws", &spec.url, &obs_ctx, None, "ws_local_capacity");
        return error_response(
            StatusCode::SERVICE_UNAVAILABLE,
            &format!(
                "{LOCAL_CAPACITY_PREFIX}too many concurrent websocket relays ({MAX_WS_RELAYS})"
            ),
        );
    };

    let prepared = match ws_upstream::prepare(&spec) {
        Ok(p) => p,
        Err(e) => {
            if obs_ctx.has_ws_correlation() {
                state.wire_tap.emit_transport_failure(
                    "ws",
                    &spec.url,
                    &obs_ctx,
                    Some(0),
                    "transport_error",
                );
            }
            return error_response(StatusCode::BAD_REQUEST, &e);
        }
    };
    let Some(account_slot) = state
        .ws_accounts
        .acquire(&prepared.account_key, prepared.max_conns)
    else {
        state
            .wire_tap
            .emit_transport_failure("ws", &spec.url, &obs_ctx, None, "ws_local_capacity");
        return error_response(
            StatusCode::SERVICE_UNAVAILABLE,
            &format!(
                "{LOCAL_CAPACITY_PREFIX}websocket connection limit for this account reached ({})",
                prepared.max_conns.unwrap_or_default()
            ),
        );
    };

    let dial_started = std::time::Instant::now();
    let outcome = match ws_upstream::connect(&prepared, &prepared.logical_headers, &spec).await {
        Ok(o) => o,
        Err(e) => {
            let connect_ms = dial_started.elapsed().as_millis() as u64;
            state.wire_tap.emit_transport_failure(
                "ws",
                &spec.url,
                &obs_ctx,
                Some(connect_ms),
                "transport_error",
            );
            log_upstream_error("websocket", &e);
            return error_response(StatusCode::BAD_GATEWAY, &e);
        }
    };
    let connect_ms = dial_started.elapsed().as_millis() as u64;

    match outcome {
        ws_upstream::ConnectOutcome::Rejected {
            meta,
            headers,
            body,
        } => {
            build_ws_rejected_response(&state, &spec.url, &obs_ctx, connect_ms, meta, headers, body)
        }
        ws_upstream::ConnectOutcome::Connected {
            socket,
            meta,
            headers,
        } => spawn_and_ack_ws_upgrade(
            &state,
            &mut req,
            &spec.url,
            obs_ctx,
            connect_ms,
            &accept_key,
            &prepared.logical_headers,
            permit,
            account_slot,
            socket,
            meta,
            headers,
        ),
    }
}
