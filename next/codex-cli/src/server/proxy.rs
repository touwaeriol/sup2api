//! `/healthz`, `/http`, and `/ws` request router for the bridge server.

use std::sync::atomic::{AtomicU64, Ordering};
use std::sync::{Arc, OnceLock};
use std::time::{SystemTime, UNIX_EPOCH};

use http::{Method, Request, Response, StatusCode};
use hyper::body::Incoming;
use subhub_bridge_core::{
    error_response, healthz_response, redact_url_userinfo, sanitize_bridge_error_ascii,
    verify_request_token, BoxBody,
};

use super::proxy_http::handle_http_proxy;
use super::proxy_ws::handle_ws_proxy;
use super::BridgeState;

static WS_BOOT_HEX: OnceLock<String> = OnceLock::new();
static NEXT_WS_CONN_ID: AtomicU64 = AtomicU64::new(1);

pub(crate) fn ws_boot_hex() -> &'static str {
    WS_BOOT_HEX.get_or_init(|| {
        let nanos = SystemTime::now()
            .duration_since(UNIX_EPOCH)
            .map(|d| d.as_nanos() as u64)
            .unwrap_or(0);
        let pid = u64::from(std::process::id());
        let mixed = nanos.rotate_left(17) ^ pid.wrapping_mul(0x9e37_79b9_7f4a_7c15);
        format!("{mixed:016x}")
    })
}

pub(crate) fn next_ws_conn_id() -> String {
    let seq = NEXT_WS_CONN_ID.fetch_add(1, Ordering::Relaxed);
    format!("wsc-{}-{seq}", ws_boot_hex())
}

pub(crate) async fn handle_request(
    state: Arc<BridgeState>,
    req: Request<Incoming>,
) -> Response<BoxBody> {
    if !verify_request_token(&req, &state.token) {
        return error_response(StatusCode::UNAUTHORIZED, "unauthorized bridge call");
    }

    match (req.method(), req.uri().path()) {
        (&Method::GET, "/healthz") => healthz_response(),
        (&Method::POST, "/http") => handle_http_proxy(&state, req).await,
        (&Method::GET, "/ws") => handle_ws_proxy(state, req).await,
        _ => error_response(StatusCode::NOT_FOUND, "unknown bridge endpoint"),
    }
}

pub(super) fn log_upstream_error(transport: &str, msg: &str) {
    eprintln!(
        "sub2api-codex-cli: {transport} upstream error: {}",
        sanitize_bridge_error_ascii(&redact_url_userinfo(msg))
    );
}
