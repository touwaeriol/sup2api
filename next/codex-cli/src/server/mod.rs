//! Loopback HTTP/WebSocket bridge server (`sub2api-codex-cli serve`).
//!
//! Pure stateless transport bridge: zero dependency on standalone CLI caches.

mod envelope;
mod proxy;

#[cfg(test)]
mod tests;

use std::convert::Infallible;
use std::io::Write;
use std::path::PathBuf;
use std::sync::Arc;

use bytes::Bytes;
use hyper::service::service_fn;
use hyper_util::rt::{TokioExecutor, TokioIo};
use hyper_util::server::conn::auto::Builder as ServerBuilder;
use serde::Serialize;
use tokio::io::{AsyncRead, AsyncReadExt, AsyncWrite};
use tokio::net::TcpListener;
use tokio::task::JoinSet;

use crate::encrypted_rectify::RectifyMemory;
use crate::http_client::CodexHttpPool;
use crate::{wire_tap, ws_upstream};
pub(crate) use envelope::{
    build_bridge_request_spec, constant_time_eq, decode_meta, encode_resp_meta, error_response,
    full_body, redact_url_userinfo, sanitize_bridge_error_ascii,
};
pub(crate) use proxy::handle_request;

pub const BRIDGE_TOKEN_ENV: &str = "SUB2API_CODEX_BRIDGE_TOKEN";
pub const HEADER_BRIDGE_TOKEN: &str = "x-sub2api-bridge-token";
pub const HEADER_BRIDGE_META: &str = "x-sub2api-bridge-meta";
pub const HEADER_BRIDGE_RESP: &str = "x-sub2api-bridge-resp";
pub const HEADER_BRIDGE_ERROR: &str = "x-sub2api-bridge-error";
pub const DEFAULT_SERVE_BIND: &str = "127.0.0.1:0";
/// Prefix of `X-Sub2api-Bridge-Error` when the helper refuses for its own
/// capacity (CONTRACTS §157.2): the core switches accounts without cooling.
pub const LOCAL_CAPACITY_PREFIX: &str = "local capacity: ";
/// Concurrent `/ws` relays one bridge process serves (design §6.5).
pub const MAX_WS_RELAYS: usize = 1024;

pub(crate) type BoxBody = http_body_util::combinators::BoxBody<Bytes, std::io::Error>;

#[derive(Debug, Clone, PartialEq, Eq)]
pub enum ServeListenTarget {
    Tcp(String),
    Unix(PathBuf),
}

pub fn parse_serve_args(args: &[String]) -> Result<ServeListenTarget, String> {
    let mut bind: Option<String> = None;
    let mut unix_path: Option<PathBuf> = None;
    let mut i = 0;

    while i < args.len() {
        match args[i].as_str() {
            "--bind" => {
                i += 1;
                let addr = args
                    .get(i)
                    .map(|s| s.trim())
                    .filter(|s| !s.is_empty())
                    .ok_or_else(|| "--bind requires an address".to_string())?;
                bind = Some(addr.to_string());
            }
            "--unix" => {
                i += 1;
                let raw = args
                    .get(i)
                    .map(|s| s.trim())
                    .filter(|s| !s.is_empty())
                    .ok_or_else(|| "--unix requires a socket path".to_string())?;
                unix_path = Some(PathBuf::from(raw));
            }
            other => return Err(format!("unknown serve flag {other:?}")),
        }
        i += 1;
    }

    match (unix_path, bind) {
        (Some(_), Some(_)) => Err("cannot specify both --unix and --bind".to_string()),
        (Some(path), None) => Ok(ServeListenTarget::Unix(path)),
        (None, Some(addr)) => Ok(ServeListenTarget::Tcp(addr)),
        (None, None) => Ok(ServeListenTarget::Tcp(DEFAULT_SERVE_BIND.to_string())),
    }
}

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

#[derive(Debug, Serialize)]
struct ReadyBanner<'a> {
    network: &'static str,
    addr: &'a str,
    version: &'static str,
}

pub(crate) fn format_ready_banner(network: &'static str, addr: &str) -> Result<String, String> {
    serde_json::to_string(&ReadyBanner {
        network,
        addr,
        version: env!("CARGO_PKG_VERSION"),
    })
    .map_err(|e| e.to_string())
}

fn write_ready_banner(network: &'static str, addr: &str) -> Result<(), String> {
    let banner = format_ready_banner(network, addr)?;
    let mut stdout = std::io::stdout().lock();
    writeln!(stdout, "{banner}").map_err(|e| format!("write ready banner: {e}"))?;
    stdout
        .flush()
        .map_err(|e| format!("flush ready banner: {e}"))
}

fn spawn_shutdown_watcher() -> tokio::sync::watch::Receiver<bool> {
    let (shutdown_tx, shutdown_rx) = tokio::sync::watch::channel(false);
    let stdin_tx = shutdown_tx.clone();
    tokio::spawn(async move {
        let mut stdin = tokio::io::stdin();
        let mut buf = [0u8; 64];
        loop {
            match stdin.read(&mut buf).await {
                Ok(0) | Err(_) => {
                    let _ = stdin_tx.send(true);
                    break;
                }
                Ok(_) => {}
            }
        }
    });
    tokio::spawn(async move {
        #[cfg(unix)]
        {
            use tokio::signal::unix::{signal, SignalKind};
            match signal(SignalKind::terminate()) {
                Ok(mut sigterm) => {
                    tokio::select! {
                        _ = tokio::signal::ctrl_c() => {}
                        _ = sigterm.recv() => {}
                    }
                }
                Err(_) => {
                    let _ = tokio::signal::ctrl_c().await;
                }
            }
        }
        #[cfg(not(unix))]
        {
            let _ = tokio::signal::ctrl_c().await;
        }
        let _ = shutdown_tx.send(true);
    });
    shutdown_rx
}

fn spawn_bridge_conn<IO>(conns: &mut JoinSet<()>, io: IO, state: Arc<BridgeState>)
where
    IO: AsyncRead + AsyncWrite + Unpin + Send + 'static,
{
    conns.spawn(async move {
        let io = TokioIo::new(io);
        let svc = service_fn(move |req| {
            let st = state.clone();
            async move { Ok::<_, Infallible>(handle_request(st, req).await) }
        });
        let _ = ServerBuilder::new(TokioExecutor::new())
            .serve_connection_with_upgrades(io, svc)
            .await;
    });
}

trait BridgeAccept {
    type Stream: AsyncRead + AsyncWrite + Unpin + Send + 'static;
    async fn accept_stream(&self) -> std::io::Result<Self::Stream>;
}

impl BridgeAccept for TcpListener {
    type Stream = tokio::net::TcpStream;

    async fn accept_stream(&self) -> std::io::Result<Self::Stream> {
        let (tcp, _) = self.accept().await?;
        let _ = tcp.set_nodelay(true);
        Ok(tcp)
    }
}

#[cfg(unix)]
impl BridgeAccept for tokio::net::UnixListener {
    type Stream = tokio::net::UnixStream;

    async fn accept_stream(&self) -> std::io::Result<Self::Stream> {
        let (stream, _) = self.accept().await?;
        Ok(stream)
    }
}

async fn run_accept_loop<L: BridgeAccept>(listener: &L, state: Arc<BridgeState>) {
    let mut shutdown_rx = spawn_shutdown_watcher();
    let mut conns = JoinSet::new();

    loop {
        tokio::select! {
            changed = shutdown_rx.changed() => {
                if changed.is_err() || *shutdown_rx.borrow() {
                    break;
                }
            }
            Some(_) = conns.join_next(), if !conns.is_empty() => {}
            accepted = listener.accept_stream() => {
                if let Ok(stream) = accepted {
                    spawn_bridge_conn(&mut conns, stream, state.clone());
                }
            }
        }
    }
    conns.abort_all();
}

pub async fn run_serve(target: ServeListenTarget) -> Result<(), String> {
    #[cfg(not(unix))]
    if matches!(target, ServeListenTarget::Unix(_)) {
        return Err("--unix is only supported on unix platforms".to_string());
    }

    let token = std::env::var(BRIDGE_TOKEN_ENV).unwrap_or_default();
    if token.len() < 16 {
        return Err(format!(
            "{BRIDGE_TOKEN_ENV} must be set to at least 16 characters"
        ));
    }

    let pool = CodexHttpPool::new_bridge();

    match target {
        ServeListenTarget::Tcp(bind_addr) => serve_tcp(&bind_addr, token, pool).await,
        #[cfg(unix)]
        ServeListenTarget::Unix(path) => serve_unix(path, token, pool).await,
        #[cfg(not(unix))]
        ServeListenTarget::Unix(_) => unreachable!(),
    }
}

pub(crate) async fn bind_loopback_tcp(
    bind_addr: &str,
) -> Result<(TcpListener, std::net::SocketAddr), String> {
    let addrs: Vec<std::net::SocketAddr> = tokio::net::lookup_host(bind_addr)
        .await
        .map_err(|e| format!("resolve bind address {bind_addr}: {e}"))?
        .collect();
    if addrs.is_empty() {
        return Err(format!("bind {bind_addr}: resolved no socket addresses"));
    }
    if addrs.iter().any(|sa| !sa.ip().is_loopback()) {
        return Err(format!(
            "refusing non-loopback bind address {bind_addr:?}; bridge server must bind loopback"
        ));
    }
    let listener = TcpListener::bind(addrs.as_slice())
        .await
        .map_err(|e| format!("bind {bind_addr}: {e}"))?;
    let local_addr = listener
        .local_addr()
        .map_err(|e| format!("read local addr: {e}"))?;
    if !local_addr.ip().is_loopback() {
        return Err(format!(
            "refusing non-loopback bound address {local_addr}; bridge server must bind loopback"
        ));
    }
    Ok((listener, local_addr))
}

async fn serve_tcp(bind_addr: &str, token: String, pool: CodexHttpPool) -> Result<(), String> {
    let (listener, local_addr) = bind_loopback_tcp(bind_addr).await?;
    write_ready_banner("tcp", &local_addr.to_string())?;
    let wire_tap = wire_tap::WireTap::spawn_stdout();
    let state = Arc::new(BridgeState::new(token, pool, wire_tap));
    run_accept_loop(&listener, state).await;
    Ok(())
}

#[cfg(unix)]
pub(crate) struct UnixSocketGuard(PathBuf);

#[cfg(unix)]
impl Drop for UnixSocketGuard {
    fn drop(&mut self) {
        let _ = std::fs::remove_file(&self.0);
    }
}

#[cfg(unix)]
fn ensure_private_parent_dir(parent: &std::path::Path) -> Result<(), String> {
    use std::os::unix::fs::{DirBuilderExt, PermissionsExt};

    if parent.as_os_str().is_empty() || parent.exists() {
        return Ok(());
    }
    let mut missing = Vec::new();
    let mut cur = Some(parent);
    while let Some(dir) = cur {
        if dir.as_os_str().is_empty() || dir.exists() {
            break;
        }
        missing.push(dir.to_path_buf());
        cur = dir.parent();
    }
    std::fs::DirBuilder::new()
        .recursive(true)
        .mode(0o700)
        .create(parent)
        .map_err(|e| format!("create socket parent dir {}: {e}", parent.display()))?;
    for dir in missing {
        std::fs::set_permissions(&dir, std::fs::Permissions::from_mode(0o700))
            .map_err(|e| format!("chmod 0700 {}: {e}", dir.display()))?;
    }
    Ok(())
}

#[cfg(unix)]
pub(crate) fn prepare_unix_listener(
    path: &std::path::Path,
) -> Result<(tokio::net::UnixListener, UnixSocketGuard), String> {
    use std::os::unix::fs::PermissionsExt;

    if let Some(parent) = path.parent().filter(|p| !p.as_os_str().is_empty()) {
        ensure_private_parent_dir(parent)?;
    }
    match std::fs::symlink_metadata(path) {
        Ok(meta) => {
            if meta.is_dir() {
                return Err(format!("socket path {} is a directory", path.display()));
            }
            std::fs::remove_file(path)
                .map_err(|e| format!("remove stale socket {}: {e}", path.display()))?;
        }
        Err(e) if e.kind() == std::io::ErrorKind::NotFound => {}
        Err(e) => return Err(format!("inspect socket path {}: {e}", path.display())),
    }

    let listener = tokio::net::UnixListener::bind(path)
        .map_err(|e| format!("bind unix socket {}: {e}", path.display()))?;
    let guard = UnixSocketGuard(path.to_path_buf());
    std::fs::set_permissions(path, std::fs::Permissions::from_mode(0o600))
        .map_err(|e| format!("chmod 0600 {}: {e}", path.display()))?;
    Ok((listener, guard))
}

#[cfg(unix)]
async fn serve_unix(path: PathBuf, token: String, pool: CodexHttpPool) -> Result<(), String> {
    let (listener, socket_guard) = prepare_unix_listener(&path)?;
    write_ready_banner("unix", &path.to_string_lossy())?;
    let wire_tap = wire_tap::WireTap::spawn_stdout();
    let state = Arc::new(BridgeState::new(token, pool, wire_tap));
    run_accept_loop(&listener, state).await;
    drop(listener);
    drop(socket_guard);
    Ok(())
}
