//! `/healthz`, `/http`, and `/ws` request handlers for the bridge server.

use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::Arc;

use bytes::Bytes;
use futures_util::{Stream, StreamExt};
use http::{header, HeaderMap, HeaderValue, Method, Request, Response, StatusCode};
use http_body_util::{BodyExt, StreamBody};
use hyper::body::{Frame, Incoming};
use hyper_util::rt::TokioIo;
use tokio::sync::OwnedSemaphorePermit;
use tungstenite::handshake::derive_accept_key;

use super::{
    build_bridge_request_spec, constant_time_eq, decode_meta, encode_resp_meta, error_response,
    full_body, redact_url_userinfo, sanitize_bridge_error_ascii, BoxBody, BridgeState,
    HEADER_BRIDGE_RESP, HEADER_BRIDGE_TOKEN, LOCAL_CAPACITY_PREFIX, MAX_WS_RELAYS,
};
use crate::encrypted_rectify;
use crate::http_client::{response_headers_vec, HttpRequestSpec, HttpResponseMeta};
use crate::sse_terminal::{spawn_sse_tail_drain, SseTerminal, SSE_TAIL_DRAIN_MAX_BYTES};
use crate::turn_anchor::is_codex_responses_endpoint;
use crate::{wire_tap, ws_relay, ws_upstream};

static NEXT_WS_CONN_ID: AtomicU64 = AtomicU64::new(1);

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

pub(crate) async fn handle_request(
    state: Arc<BridgeState>,
    req: Request<Incoming>,
) -> Response<BoxBody> {
    let given = req
        .headers()
        .get(HEADER_BRIDGE_TOKEN)
        .map(HeaderValue::as_bytes)
        .unwrap_or_default();
    if !constant_time_eq(given, state.token.as_bytes()) {
        return error_response(StatusCode::UNAUTHORIZED, "unauthorized bridge call");
    }

    match (req.method(), req.uri().path()) {
        (&Method::GET, "/healthz") => Response::new(full_body("ok")),
        (&Method::POST, "/http") => handle_http_proxy(&state, req).await,
        (&Method::GET, "/ws") => handle_ws_proxy(state, req).await,
        _ => error_response(StatusCode::NOT_FOUND, "unknown bridge endpoint"),
    }
}

async fn handle_http_proxy(state: &BridgeState, req: Request<Incoming>) -> Response<BoxBody> {
    match proxy_http_inner(state, req).await {
        Ok(resp) => resp,
        Err((status, msg)) => {
            if status == StatusCode::BAD_GATEWAY {
                log_upstream_error("http", &msg);
            }
            error_response(status, &msg)
        }
    }
}

fn log_upstream_error(transport: &str, msg: &str) {
    eprintln!(
        "sub2api-codex-cli: {transport} upstream error: {}",
        sanitize_bridge_error_ascii(&redact_url_userinfo(msg))
    );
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
        if let (Ok(hn), Ok(hv)) = (
            http::HeaderName::from_bytes(k.as_bytes()),
            HeaderValue::from_str(v),
        ) {
            if hn != header::CONTENT_LENGTH {
                resp.headers_mut().append(hn, hv);
            }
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
    let ws_conn_id = format!("wsc-{}", NEXT_WS_CONN_ID.fetch_add(1, Ordering::Relaxed));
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
        ws_conn_id,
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
    );
    let on_upgrade = hyper::upgrade::on(req);
    tokio::spawn(async move {
        let (_permit, _account_slot, _close_guard) = (permit, account_slot, close_guard);
        let Ok(upgraded) = on_upgrade.await else {
            return;
        };
        let local = tokio_tungstenite::WebSocketStream::from_raw_socket(
            TokioIo::new(upgraded),
            tungstenite::protocol::Role::Server,
            None,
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

async fn handle_ws_proxy(state: Arc<BridgeState>, mut req: Request<Incoming>) -> Response<BoxBody> {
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
            if !obs_ctx.ws_pending_key.is_empty() {
                state.wire_tap.emit_transport_failure(
                    "ws",
                    &spec.url,
                    &obs_ctx,
                    None,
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

type HttpStreamState<S> = (
    Option<S>,
    Option<wire_tap::HttpTurnTap>,
    Option<SseTerminal>,
);

async fn poll_next_http_frame<S>(
    (mut upstream_opt, mut turn_tap, mut scanner): HttpStreamState<S>,
) -> Option<(Result<Frame<Bytes>, std::io::Error>, HttpStreamState<S>)>
where
    S: Stream<Item = reqwest::Result<Bytes>> + Send + Unpin + 'static,
{
    let mut upstream = upstream_opt.take()?;
    match upstream.next().await {
        None => {
            if let Some(ref mut tap) = turn_tap {
                tap.finish(false);
            }
            None
        }
        Some(Err(err)) => {
            if let Some(ref mut tap) = turn_tap {
                tap.finish(true);
            }
            Some((Err(std::io::Error::other(err)), (None, turn_tap, scanner)))
        }
        Some(Ok(chunk)) => {
            let end = scanner.as_mut().and_then(|s| s.feed(&chunk));
            let (chunk, trailing_in_chunk) = match end {
                Some(n) => (chunk.slice(..n), chunk.len() - n),
                None => (chunk, 0),
            };
            if let Some(ref mut tap) = turn_tap {
                tap.observe_chunk(&chunk);
                if end.is_some() {
                    tap.finish(false);
                }
            }
            if end.is_some() {
                if trailing_in_chunk <= SSE_TAIL_DRAIN_MAX_BYTES {
                    spawn_sse_tail_drain(upstream, SSE_TAIL_DRAIN_MAX_BYTES - trailing_in_chunk);
                }
                Some((Ok(Frame::data(chunk)), (None, turn_tap, scanner)))
            } else {
                Some((Ok(Frame::data(chunk)), (Some(upstream), turn_tap, scanner)))
            }
        }
    }
}

async fn proxy_http_inner(
    state: &BridgeState,
    req: Request<Incoming>,
) -> Result<Response<BoxBody>, (StatusCode, String)> {
    let raw_spec: HttpRequestSpec = decode_meta(&req).map_err(|e| (StatusCode::BAD_REQUEST, e))?;
    let rectify_enabled = encrypted_rectify::is_rectify_enabled(&raw_spec.headers);
    let (spec, obs_ctx) = build_bridge_request_spec(raw_spec, true);
    let is_codex_post = spec.method.trim().eq_ignore_ascii_case("POST")
        && url::Url::parse(&spec.url).is_ok_and(|u| is_codex_responses_endpoint(&u));
    let collected = req
        .into_body()
        .collect()
        .await
        .map_err(|e| (StatusCode::BAD_REQUEST, format!("read body: {e}")))?;

    let started_at = std::time::Instant::now();
    let upstream_resp = match encrypted_rectify::execute(
        &state.pool,
        &state.rectify_memory,
        &spec,
        collected.to_bytes(),
        rectify_enabled && is_codex_post,
        obs_ctx.account_id,
    )
    .await
    {
        Ok(resp) => resp,
        Err(e) => {
            if is_codex_post {
                let elapsed_ms = started_at.elapsed().as_millis() as u64;
                state.wire_tap.emit_transport_failure(
                    "http",
                    &spec.url,
                    &obs_ctx,
                    Some(elapsed_ms),
                    "transport_error",
                );
            }
            return Err((StatusCode::BAD_GATEWAY, e));
        }
    };
    let headers_received_at = std::time::Instant::now();
    let connect_ms = headers_received_at
        .saturating_duration_since(started_at)
        .as_millis() as u64;
    let status_u16 = upstream_resp.status().as_u16();
    state.wire_tap.emit_headers(
        "http",
        &spec.url,
        status_u16,
        &obs_ctx,
        upstream_resp.headers(),
    );

    let turn_tap = is_codex_post
        .then(|| {
            wire_tap::HttpTurnTap::new(
                state.wire_tap.clone(),
                status_u16,
                obs_ctx,
                started_at,
                headers_received_at,
                connect_ms,
                upstream_resp.headers(),
            )
        })
        .flatten();
    let scanner = SseTerminal::for_response(
        is_codex_post,
        upstream_resp.version(),
        upstream_resp.headers(),
    );
    let meta = HttpResponseMeta {
        status: status_u16,
        version: format!("{:?}", upstream_resp.version()),
        headers: response_headers_vec(upstream_resp.headers()),
    };
    let meta_hv = encode_resp_meta(&meta).map_err(|e| (StatusCode::INTERNAL_SERVER_ERROR, e))?;
    let stream = futures_util::stream::unfold(
        (
            Some(Box::pin(upstream_resp.bytes_stream())),
            turn_tap,
            scanner,
        ),
        poll_next_http_frame,
    );

    let mut resp = Response::new(BodyExt::boxed(StreamBody::new(stream)));
    *resp.status_mut() = StatusCode::OK;
    resp.headers_mut().insert(HEADER_BRIDGE_RESP, meta_hv);
    Ok(resp)
}
