//! `/http` upstream execution and streaming response forwarding handlers.

use bytes::Bytes;
use futures_util::{Stream, StreamExt};
use http::{Request, Response, StatusCode};
use http_body_util::{BodyExt, StreamBody};
use hyper::body::{Frame, Incoming};
use subhub_bridge_core::{
    decode_meta, encode_resp_meta, error_response, BoxBody, HEADER_BRIDGE_RESP,
};

use super::images_sse::{build_images_sse_response, parse_image_stream_event};
use super::proxy::log_upstream_error;
use super::turn_lease_gate::TurnLeaseGate;
use super::{build_bridge_request_spec, BridgeState};
use crate::encrypted_rectify;
use crate::header_order::{take_pair_header_ci, IMAGE_STREAM_HEADER, TLS_PROFILE_HEADER};
use crate::http_client::{response_headers_vec, HttpRequestSpec, HttpResponseMeta};
use crate::sse_terminal::{spawn_sse_tail_drain, SseTerminal, SSE_TAIL_DRAIN_MAX_BYTES};
use crate::turn_anchor::is_codex_responses_endpoint;
use crate::wire_tap;

pub(super) async fn handle_http_proxy(
    state: &BridgeState,
    req: Request<Incoming>,
) -> Response<BoxBody> {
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

type HttpStreamState<S> = (
    Option<S>,
    Option<wire_tap::HttpTurnTap>,
    Option<SseTerminal>,
    Option<TurnLeaseGate>,
);

fn handle_upstream_http_chunk<S>(
    upstream: S,
    mut turn_tap: Option<wire_tap::HttpTurnTap>,
    mut scanner: Option<SseTerminal>,
    mut lease_gate: Option<TurnLeaseGate>,
    chunk: Bytes,
) -> (Result<Frame<Bytes>, std::io::Error>, HttpStreamState<S>)
where
    S: Stream<Item = reqwest::Result<Bytes>> + Send + Unpin + 'static,
{
    let end = scanner.as_mut().and_then(|s| s.feed(&chunk));
    let (chunk, trailing_in_chunk) = match end {
        Some(n) => (chunk.slice(..n), chunk.len() - n),
        None => (chunk, 0),
    };
    if let Some(ref mut gate) = lease_gate {
        gate.observe_chunk(&chunk);
        if end.is_some() {
            gate.finish_early_cutoff();
        }
    }
    if let Some(ref mut tap) = turn_tap {
        tap.observe_chunk(&chunk);
        if end.is_some() {
            tap.finish(false);
        }
    }
    if end.is_none() {
        return (
            Ok(Frame::data(chunk)),
            (Some(upstream), turn_tap, scanner, lease_gate),
        );
    }
    if trailing_in_chunk <= SSE_TAIL_DRAIN_MAX_BYTES {
        spawn_sse_tail_drain(upstream, SSE_TAIL_DRAIN_MAX_BYTES - trailing_in_chunk);
    }
    (Ok(Frame::data(chunk)), (None, turn_tap, scanner, None))
}

async fn poll_next_http_frame<S>(
    (mut upstream_opt, mut turn_tap, scanner, mut lease_gate): HttpStreamState<S>,
) -> Option<(Result<Frame<Bytes>, std::io::Error>, HttpStreamState<S>)>
where
    S: Stream<Item = reqwest::Result<Bytes>> + Send + Unpin + 'static,
{
    let mut upstream = upstream_opt.take()?;
    match upstream.next().await {
        None => {
            if let Some(ref mut gate) = lease_gate {
                gate.finish_eof();
            }
            if let Some(ref mut tap) = turn_tap {
                tap.finish(tap.is_sse());
            }
            None
        }
        Some(Err(err)) => {
            if let Some(ref mut gate) = lease_gate {
                gate.finish_error();
            }
            if let Some(ref mut tap) = turn_tap {
                tap.finish(true);
            }
            Some((
                Err(std::io::Error::other(err)),
                (None, turn_tap, scanner, None),
            ))
        }
        Some(Ok(chunk)) => Some(handle_upstream_http_chunk(
            upstream, turn_tap, scanner, lease_gate, chunk,
        )),
    }
}

async fn proxy_http_inner(
    state: &BridgeState,
    req: Request<Incoming>,
) -> Result<Response<BoxBody>, (StatusCode, String)> {
    let mut raw_spec: HttpRequestSpec =
        decode_meta(&req).map_err(|e| (StatusCode::BAD_REQUEST, e))?;
    let rectify_enabled = encrypted_rectify::is_rectify_enabled(&raw_spec.headers);
    let tls_profile = take_pair_header_ci(&mut raw_spec.headers, TLS_PROFILE_HEADER);
    let image_stream_event = take_pair_header_ci(&mut raw_spec.headers, IMAGE_STREAM_HEADER)
        .as_deref()
        .and_then(parse_image_stream_event);
    let (spec, obs_ctx) = build_bridge_request_spec(raw_spec, true);
    let is_codex_post = spec.method.trim().eq_ignore_ascii_case("POST")
        && url::Url::parse(&spec.url).is_ok_and(|u| is_codex_responses_endpoint(&u));
    let collected = req
        .into_body()
        .collect()
        .await
        .map_err(|e| (StatusCode::BAD_REQUEST, format!("read body: {e}")))?;

    let started_at = std::time::Instant::now();
    let obs_proxy_fp = (!obs_ctx.proxy_fp.is_empty()).then_some(obs_ctx.proxy_fp.as_str());
    let outcome = match encrypted_rectify::execute(
        &state.pool,
        &state.rectify_memory,
        encrypted_rectify::RectifyRequest {
            spec: &spec,
            body: collected.to_bytes(),
            enabled: rectify_enabled && is_codex_post,
            account_id: obs_ctx.account_id,
            tls_profile: tls_profile.as_deref(),
            obs_proxy_fp,
        },
    )
    .await
    {
        Ok(out) => out,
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
    let upstream_resp = outcome.response;
    let headers_received_at = std::time::Instant::now();
    let connect_ms = headers_received_at
        .saturating_duration_since(outcome.attempt_started_at)
        .as_millis() as u64;
    let status_u16 = upstream_resp.status().as_u16();
    state.wire_tap.emit_headers_with_extra_cookies(
        "http",
        &spec.url,
        status_u16,
        &obs_ctx,
        upstream_resp.headers(),
        &outcome.prior_set_cookies,
    );

    if let Some(event_name) = image_stream_event.filter(|_| upstream_resp.status().is_success()) {
        return build_images_sse_response(upstream_resp, status_u16, event_name).await;
    }

    let lease_gate = (is_codex_post && upstream_resp.status().is_success())
        .then(|| TurnLeaseGate::for_response(outcome.turn_lease, upstream_resp.headers()))
        .flatten();
    let turn_tap = is_codex_post
        .then(|| {
            wire_tap::HttpTurnTap::new_with_rectify(
                state.wire_tap.clone(),
                status_u16,
                obs_ctx,
                started_at,
                outcome.attempt_started_at,
                headers_received_at,
                connect_ms,
                upstream_resp.headers(),
                outcome.retry_count,
                outcome.rectified_enc_hashes,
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
            lease_gate,
        ),
        poll_next_http_frame,
    );

    let mut resp = Response::new(BodyExt::boxed(StreamBody::new(stream)));
    *resp.status_mut() = StatusCode::OK;
    resp.headers_mut().insert(HEADER_BRIDGE_RESP, meta_hv);
    Ok(resp)
}
