//! Loopback HTTP/WebSocket bridge server (`sub2api-codex-cli serve`).
//!
//! Pure stateless transport bridge: zero dependency on standalone CLI caches.
//! The IPC server itself (ready line, shutdown, listeners, envelope) is
//! `subhub-bridge-core`.

mod envelope;
mod images_sse;
mod proxy;
mod proxy_http;
mod proxy_ws;
mod turn_lease_gate;

#[cfg(test)]
mod tests;

use std::sync::Arc;
use std::time::Duration;

use subhub_bridge_core::{
    read_bridge_token_from_env, serve_with_handler, ServeListenTarget, ServeOptions,
};

use crate::encrypted_rectify::RectifyMemory;
use crate::http_client::CodexHttpPool;
use crate::{wire_tap, ws_upstream};
pub(crate) use envelope::build_bridge_request_spec;
pub(crate) use proxy::handle_request;

pub const BRIDGE_TOKEN_ENV: &str = "SUB2API_CODEX_BRIDGE_TOKEN";
/// Concurrent `/ws` relays one bridge process serves (design §6.5).
pub const MAX_WS_RELAYS: usize = 1024;

const SERVE_OPTIONS: ServeOptions = ServeOptions {
    version: env!("CARGO_PKG_VERSION"),
    // codex-hub restarts the helper on purpose; calls in flight end at once.
    drain_timeout: Duration::ZERO,
};

pub(crate) struct BridgeState {
    pub(crate) token: String,
    pub(crate) pool: CodexHttpPool,
    pub(crate) rectify_memory: RectifyMemory,
    pub(crate) ws_permits: Arc<tokio::sync::Semaphore>,
    pub(crate) ws_accounts: Arc<ws_upstream::AccountConns>,
    pub(crate) wire_tap: wire_tap::WireTap,
}

impl BridgeState {
    pub(crate) fn new(token: String, pool: CodexHttpPool, wire_tap: wire_tap::WireTap) -> Self {
        Self {
            token,
            pool,
            rectify_memory: RectifyMemory::new(),
            ws_permits: Arc::new(tokio::sync::Semaphore::new(MAX_WS_RELAYS)),
            ws_accounts: Arc::new(ws_upstream::AccountConns::default()),
            wire_tap,
        }
    }
}

pub async fn run_serve(target: ServeListenTarget) -> Result<(), String> {
    target.ensure_supported()?;
    let token = read_bridge_token_from_env(BRIDGE_TOKEN_ENV)?;
    let pool = CodexHttpPool::new_bridge();
    serve_with_handler(target, SERVE_OPTIONS, move || {
        let wire_tap = wire_tap::WireTap::spawn_stdout();
        let state = Arc::new(BridgeState::new(token, pool, wire_tap));
        move |req| handle_request(state.clone(), req)
    })
    .await
}
