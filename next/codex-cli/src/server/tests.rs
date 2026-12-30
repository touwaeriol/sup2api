use std::convert::Infallible;
use std::path::PathBuf;

use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;
use futures_util::StreamExt;
use http::{header, HeaderValue, Request, Response, StatusCode};
use http_body_util::BodyExt;
use hyper::body::Incoming;
use hyper::service::service_fn;
use hyper_util::rt::{TokioExecutor, TokioIo};
use hyper_util::server::conn::auto::Builder as ServerBuilder;
#[cfg(unix)]
use subhub_bridge_core::prepare_unix_listener;
use subhub_bridge_core::{
    bind_loopback_tcp, error_response, full_body, parse_serve_args, redact_url_userinfo,
    HEADER_BRIDGE_ERROR, HEADER_BRIDGE_META, HEADER_BRIDGE_RESP, HEADER_BRIDGE_TOKEN,
    LOCAL_CAPACITY_PREFIX,
};
use tokio::io::AsyncReadExt;
use tokio::net::TcpListener;
use tokio_tungstenite::tungstenite::client::IntoClientRequest;

use super::*;
use crate::http_client::{HttpRequestSpec, HttpResponseMeta};

fn format_ready_banner(network: &'static str, addr: &str) -> Result<String, String> {
    subhub_bridge_core::format_ready_banner(network, addr, SERVE_OPTIONS.version)
}

fn vec_args(items: &[&str]) -> Vec<String> {
    items.iter().map(|s| (*s).to_string()).collect()
}

#[test]
fn parse_serve_args_handles_default_bind_unix_and_errors() {
    assert_eq!(
        parse_serve_args(&[]).unwrap(),
        ServeListenTarget::Tcp("127.0.0.1:0".to_string())
    );
    assert_eq!(
        parse_serve_args(&vec_args(&["--bind", "127.0.0.1:9100"])).unwrap(),
        ServeListenTarget::Tcp("127.0.0.1:9100".to_string())
    );
    assert_eq!(
        parse_serve_args(&vec_args(&["--unix", "/tmp/codex-bridge.sock"])).unwrap(),
        ServeListenTarget::Unix(PathBuf::from("/tmp/codex-bridge.sock"))
    );
    assert!(parse_serve_args(&vec_args(&[
        "--bind",
        "127.0.0.1:0",
        "--unix",
        "/tmp/a.sock"
    ]))
    .is_err());
    assert!(parse_serve_args(&vec_args(&["--unix"])).is_err());
    assert!(parse_serve_args(&vec_args(&["--bind"])).is_err());
    assert!(parse_serve_args(&vec_args(&["--ws"])).is_err());
}

#[test]
fn ready_banner_serializes_network_addr_and_version() {
    let tcp_raw = format_ready_banner("tcp", "127.0.0.1:43210").unwrap();
    let tcp_val: serde_json::Value = serde_json::from_str(&tcp_raw).unwrap();
    assert_eq!(tcp_val["network"], "tcp");
    assert_eq!(tcp_val["addr"], "127.0.0.1:43210");
    assert_eq!(tcp_val["version"], "0.180.0");
    assert_eq!(tcp_val["version"], env!("CARGO_PKG_VERSION"));

    let unix_raw = format_ready_banner("unix", "/tmp/sub2api-codex.sock").unwrap();
    let unix_val: serde_json::Value = serde_json::from_str(&unix_raw).unwrap();
    assert_eq!(unix_val["network"], "unix");
    assert_eq!(unix_val["addr"], "/tmp/sub2api-codex.sock");
    assert_eq!(unix_val["version"], "0.180.0");
    assert_eq!(unix_val["version"], env!("CARGO_PKG_VERSION"));
}

#[cfg(not(unix))]
#[tokio::test]
async fn unix_target_returns_clear_platform_error_on_non_unix() {
    let err = run_serve(ServeListenTarget::Unix(PathBuf::from("bridge.sock")))
        .await
        .unwrap_err();
    assert_eq!(err, "--unix is only supported on unix platforms");
}

#[cfg(unix)]
#[tokio::test]
async fn prepare_unix_listener_replaces_stale_socket_and_cleans_up_on_drop() {
    use std::os::unix::fs::PermissionsExt;

    let dir = std::env::temp_dir().join(format!("sub2api-codex-uds-{}", std::process::id()));
    let sock_path = dir.join("nested").join("bridge.sock");
    let _ = std::fs::remove_dir_all(&dir);

    let (listener, guard) = prepare_unix_listener(&sock_path).unwrap();
    let parent_mode = std::fs::metadata(sock_path.parent().unwrap())
        .unwrap()
        .permissions()
        .mode()
        & 0o777;
    assert_eq!(parent_mode, 0o700);
    let mode = std::fs::metadata(&sock_path).unwrap().permissions().mode() & 0o777;
    assert_eq!(mode, 0o600);

    drop(listener);
    drop(guard);
    assert!(!sock_path.exists());

    // Stale regular file at socket path is also replaced cleanly, and an existing
    // overly-permissive (0o755) user-owned parent dir is tightened back to 0o700.
    std::fs::set_permissions(
        sock_path.parent().unwrap(),
        std::fs::Permissions::from_mode(0o755),
    )
    .unwrap();
    std::fs::write(&sock_path, b"stale").unwrap();
    let (listener2, guard2) = prepare_unix_listener(&sock_path).unwrap();
    let tightened_mode = std::fs::metadata(sock_path.parent().unwrap())
        .unwrap()
        .permissions()
        .mode()
        & 0o777;
    assert_eq!(tightened_mode, 0o700);
    drop(listener2);
    drop(guard2);
    assert!(!sock_path.exists());
    let _ = std::fs::remove_dir_all(&dir);
}

async fn spawn_test_bridge(token: &str) -> std::net::SocketAddr {
    spawn_test_bridge_with(BridgeState::new(
        token.to_string(),
        CodexHttpPool::new_bridge(),
        wire_tap::WireTap::noop(),
    ))
    .await
}

async fn spawn_test_bridge_with(state: BridgeState) -> std::net::SocketAddr {
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let state = Arc::new(state);
    tokio::spawn(async move {
        while let Ok((tcp, _)) = listener.accept().await {
            let st = state.clone();
            tokio::spawn(async move {
                let io = TokioIo::new(tcp);
                let svc = service_fn(move |req| {
                    let st = st.clone();
                    async move { Ok::<_, Infallible>(handle_request(st, req).await) }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection_with_upgrades(io, svc)
                    .await;
            });
        }
    });
    addr
}

#[tokio::test]
async fn bridge_proxies_http_sse_and_rejects_unknown_endpoints() {
    let up_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = up_listener.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((tcp, _)) = up_listener.accept().await {
            tokio::spawn(async move {
                let io = TokioIo::new(tcp);
                let svc = service_fn(|req: Request<Incoming>| async move {
                    if req.uri().path() != "/backend-api/codex/responses" {
                        return Ok::<_, Infallible>(error_response(
                            StatusCode::NOT_FOUND,
                            "not found",
                        ));
                    }
                    let ce = req
                        .headers()
                        .get(header::CONTENT_ENCODING)
                        .and_then(|v| v.to_str().ok())
                        .unwrap_or_default()
                        .to_string();
                    let ae = req
                        .headers()
                        .get(header::ACCEPT_ENCODING)
                        .and_then(|v| v.to_str().ok())
                        .unwrap_or_default()
                        .to_string();
                    let body = req.into_body().collect().await.unwrap().to_bytes();
                    assert_eq!(ce, "zstd");
                    assert_eq!(ae, "zstd,gzip");
                    assert_eq!(&body[..4], &[0x28, 0xB5, 0x2F, 0xFD]);
                    let mut r =
                        Response::new(full_body("data: {\"type\":\"response.completed\"}\n\n"));
                    r.headers_mut().insert(
                        header::CONTENT_TYPE,
                        HeaderValue::from_static("text/event-stream"),
                    );
                    r.headers_mut().insert(
                        "x-codex-primary-used-percent",
                        HeaderValue::from_static("17"),
                    );
                    Ok(r)
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(io, svc)
                    .await;
            });
        }
    });

    let token = "test-secret-bridge-token-0123456789";
    let bridge_addr = spawn_test_bridge(token).await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();

    // 1. Health check & unauthorized rejection
    let unauth = client
        .get(format!("http://{bridge_addr}/healthz"))
        .send()
        .await
        .unwrap();
    assert_eq!(unauth.status(), StatusCode::UNAUTHORIZED);

    let health = client
        .get(format!("http://{bridge_addr}/healthz"))
        .header(HEADER_BRIDGE_TOKEN, token)
        .send()
        .await
        .unwrap();
    assert_eq!(health.status(), StatusCode::OK);
    assert_eq!(health.text().await.unwrap(), "ok");

    // 2. Test /http SSE + zstd request compression + response metadata
    let http_spec = HttpRequestSpec {
        method: "POST".to_string(),
        url: format!("http://{up_addr}/backend-api/codex/responses"),
        headers: vec![("content-type".into(), "application/json".into())],
        proxy: None,
        follow_redirects: false,
        allow_private: true,
        allow_private_proxy: false,
        compress_zstd: true,
        cookie_scope: None,
        ephemeral: false,
        from_bridge: true,
    };
    let meta_b64 = URL_SAFE_NO_PAD.encode(serde_json::to_vec(&http_spec).unwrap());
    let resp = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, token)
        .header(HEADER_BRIDGE_META, meta_b64)
        .body(r#"{"model":"gpt-6-sol","stream":true,"store":false,"input":[]}"#)
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status().as_u16(), 200);
    let resp_meta: HttpResponseMeta = serde_json::from_slice(
        &URL_SAFE_NO_PAD
            .decode(
                resp.headers()
                    .get(HEADER_BRIDGE_RESP)
                    .unwrap()
                    .to_str()
                    .unwrap(),
            )
            .unwrap(),
    )
    .unwrap();
    assert_eq!(resp_meta.status, 200);
    assert!(resp_meta
        .headers
        .iter()
        .any(|(k, v)| k == "x-codex-primary-used-percent" && v == "17"));
    let sse = resp.text().await.unwrap();
    assert!(sse.contains("response.completed"));

    // 3. /ws exists now: a plain GET without the upgrade handshake is a
    // bad request, a wrong token is still unauthorized.
    let ws_resp = client
        .get(format!("http://{bridge_addr}/ws"))
        .header(HEADER_BRIDGE_TOKEN, token)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(
                b"{\"method\":\"GET\",\"url\":\"wss://chatgpt.com/backend-api/codex/responses\"}",
            ),
        )
        .send()
        .await
        .unwrap();
    assert_eq!(ws_resp.status(), StatusCode::BAD_REQUEST);
    assert!(ws_resp.headers().contains_key(HEADER_BRIDGE_ERROR));
    let ws_unauth = client
        .get(format!("http://{bridge_addr}/ws"))
        .send()
        .await
        .unwrap();
    assert_eq!(ws_unauth.status(), StatusCode::UNAUTHORIZED);
    let unknown = client
        .post(format!("http://{bridge_addr}/nope"))
        .header(HEADER_BRIDGE_TOKEN, token)
        .send()
        .await
        .unwrap();
    assert_eq!(unknown.status(), StatusCode::NOT_FOUND);
}

#[tokio::test]
async fn bridge_http_is_stateless_strips_sub2api_headers_and_emits_wire_tap_ndjson() {
    use serde_json::Value;
    use std::sync::Mutex;

    #[derive(Clone)]
    struct SeenReq {
        headers: http::HeaderMap,
        raw_body: Vec<u8>,
    }

    let seen_reqs: Arc<Mutex<Vec<SeenReq>>> = Arc::new(Mutex::new(Vec::new()));
    let seen_clone = seen_reqs.clone();
    let fernet_sig =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y";

    let upstream = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let upstream_addr = upstream.local_addr().unwrap();
    tokio::spawn(async move {
        let mut call_seq = 0usize;
        while let Ok((stream, _)) = upstream.accept().await {
            call_seq += 1;
            let this_call = call_seq;
            let seen_inner = seen_clone.clone();
            tokio::spawn(async move {
                let svc = service_fn(move |req: Request<Incoming>| {
                    let seen_req = seen_inner.clone();
                    async move {
                        let headers = req.headers().clone();
                        let raw_bytes =
                            req.into_body().collect().await.unwrap().to_bytes().to_vec();
                        seen_req.lock().unwrap().push(SeenReq {
                            headers,
                            raw_body: raw_bytes,
                        });
                        if this_call == 1 {
                            let sse = format!(
                                "data: {{\"type\":\"response.created\",\"response\":{{\"id\":\"resp_b1\"}}}}\n\n\
                                 data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"rs_1\",\"type\":\"reasoning\",\"summary\":[],\"encrypted_content\":\"{fernet_sig}\"}}}}\n\n\
                                 data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"call_abc\",\"name\":\"exec_command\",\"arguments\":\"{{}}\"}}}}\n\n\
                                 data: {{\"type\":\"response.completed\",\"response\":{{\"id\":\"resp_b1\",\"usage\":{{\"input_tokens\":100,\"input_tokens_details\":{{\"cached_tokens\":40}},\"output_tokens\":25,\"output_tokens_details\":{{\"reasoning_tokens\":8}},\"total_tokens\":125}}}}}}\n\n"
                            );
                            let mut resp = Response::new(full_body(sse));
                            resp.headers_mut().insert(
                                header::CONTENT_TYPE,
                                HeaderValue::from_static("text/event-stream"),
                            );
                            resp.headers_mut().append(
                                header::SET_COOKIE,
                                HeaderValue::from_static("__cf_bm=bm_1; Path=/; HttpOnly"),
                            );
                            resp.headers_mut().append(
                                header::SET_COOKIE,
                                HeaderValue::from_static("__oailb=lb_1; Path=/"),
                            );
                            resp.headers_mut().insert(
                                "x-codex-turn-state",
                                HeaderValue::from_static("ts-step-1"),
                            );
                            resp.headers_mut().insert(
                                "x-models-etag",
                                HeaderValue::from_static("\"etag-step-1\""),
                            );
                            Ok::<_, Infallible>(resp)
                        } else {
                            let mut resp = Response::new(full_body(
                                r#"{"error":{"code":"server_is_overloaded"}}"#,
                            ));
                            *resp.status_mut() = StatusCode::from_u16(529).unwrap();
                            resp.headers_mut().insert(
                                header::CONTENT_TYPE,
                                HeaderValue::from_static("application/json"),
                            );
                            Ok::<_, Infallible>(resp)
                        }
                    }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(TokioIo::new(stream), svc)
                    .await;
            });
        }
    });

    let token = "bridge-stateless-wire-tap-test";
    let (tap, mut tap_rx) = wire_tap::WireTap::with_channel(32);
    let bridge_addr = spawn_test_bridge_with(BridgeState::new(
        token.to_string(),
        CodexHttpPool::new_bridge(),
        tap,
    ))
    .await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();

    // Pre-compress with a non-level-3 encoder so zero-copy forwarding is provable byte-for-byte.
    let step1_json = br#"{"model":"gpt-6.2-sol","stream":true,"prompt_cache_key":"logical-conv-A","input":[{"id":"msg_u1","type":"message","role":"user","content":[{"type":"input_text","text":"inspect"}]}]}"#;
    let mut custom_enc = zstd::stream::Encoder::new(Vec::new(), 17).unwrap();
    custom_enc.include_checksum(true).unwrap();
    std::io::Write::write_all(&mut custom_enc, step1_json).unwrap();
    let step1_zstd = custom_enc.finish().unwrap();

    let spec1 = HttpRequestSpec {
        method: "POST".to_string(),
        url: format!("http://{upstream_addr}/backend-api/codex/responses"),
        headers: vec![
            ("content-type".into(), "application/json".into()),
            ("content-encoding".into(), "zstd".into()),
            ("thread-id".into(), "logical-conv-A".into()),
            ("session-id".into(), "logical-conv-A".into()),
            ("cookie".into(), "__cf_bm=caller_a".into()),
            ("Cookie".into(), "__oailb=caller_b".into()),
            ("x-sub2api-codex-pool-size".into(), "1".into()),
            ("X-Sub2api-Codex-Wham-Ua".into(), "codex_cli_rs/0.180.0".into()),
            (
                "x-sub2api-codex-obs-ctx".into(),
                r#"{"account_id":42,"proxy_fp":"0123456789abcdef","thread_id":"logical-conv-A","turn_id":"turn-1","request_kind":"turn"}"#.into(),
            ),
        ],
        allow_private: true,
        cookie_scope: Some("account:42".into()),
        from_bridge: true,
        ..Default::default()
    };
    let r1 = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, token)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec1).unwrap()),
        )
        .body(step1_zstd.clone())
        .send()
        .await
        .unwrap();
    assert_eq!(r1.status(), StatusCode::OK);
    // Event 1 (`headers`) MUST already be queued before we even read the SSE body!
    let hdr_line1 = tap_rx
        .try_recv()
        .expect("headers event must be emitted before returning Response to Core");
    let hdr_ev1: Value = serde_json::from_slice(&hdr_line1[..hdr_line1.len() - 1]).unwrap();
    assert_eq!(hdr_ev1["kind"], "headers");
    assert_eq!(hdr_ev1["transport"], "http");
    assert_eq!(hdr_ev1["status"], 200);
    assert_eq!(hdr_ev1["account_id"], 42);
    assert_eq!(hdr_ev1["proxy_fp"], "0123456789abcdef");
    assert_eq!(hdr_ev1["thread_id"], "logical-conv-A");
    assert_eq!(hdr_ev1["turn_id"], "turn-1");
    assert_eq!(hdr_ev1["request_kind"], "turn");
    assert_eq!(
        hdr_ev1["set_cookies"],
        serde_json::json!(["__cf_bm=bm_1; Path=/; HttpOnly", "__oailb=lb_1; Path=/"])
    );
    assert_eq!(hdr_ev1["turn_state"], "ts-step-1");
    assert_eq!(hdr_ev1["models_etag"], "\"etag-step-1\"");

    let _ = r1.text().await.unwrap();
    let started_line1 = tap_rx.recv().await.expect("turn_started event for step 1");
    let started_ev1: Value =
        serde_json::from_slice(&started_line1[..started_line1.len() - 1]).unwrap();
    assert_eq!(started_ev1["kind"], "turn_started");
    assert_eq!(started_ev1["transport"], "http");
    assert_eq!(started_ev1["status"], 200);
    assert_eq!(started_ev1["account_id"], 42);
    assert_eq!(started_ev1["response_id"], "resp_b1");
    assert_eq!(started_ev1["turn_state"], "ts-step-1");
    assert_eq!(started_ev1["models_etag"], "\"etag-step-1\"");

    let enc_line1 = tap_rx.recv().await.expect("enc_items event for step 1");
    let enc_ev1: Value = serde_json::from_slice(&enc_line1[..enc_line1.len() - 1]).unwrap();
    assert_eq!(enc_ev1["kind"], "enc_items");
    assert_eq!(enc_ev1["account_id"], 42);
    assert_eq!(enc_ev1["enc_items"][0]["id"], "rs_1");
    assert_eq!(enc_ev1["enc_items"][0]["h"].as_str().unwrap().len(), 32);

    let done_line1 = tap_rx.recv().await.expect("turn_done event for step 1");
    let done_ev1: Value = serde_json::from_slice(&done_line1[..done_line1.len() - 1]).unwrap();
    assert_eq!(done_ev1["kind"], "turn_done");
    assert_eq!(done_ev1["transport"], "http");
    assert_eq!(done_ev1["status"], 200);
    assert_eq!(done_ev1["account_id"], 42);
    assert_eq!(done_ev1["response_id"], "resp_b1");
    assert_eq!(done_ev1["turn_state"], "ts-step-1");
    assert_eq!(done_ev1["models_etag"], "\"etag-step-1\"");
    assert_eq!(done_ev1["completed_status"], "completed");
    assert_eq!(done_ev1["usage"]["input_tokens"], 100);
    assert_eq!(done_ev1["usage"]["cached_input_tokens"], 40);
    assert_eq!(done_ev1["usage"]["output_tokens"], 25);
    assert_eq!(done_ev1["usage"]["reasoning_output_tokens"], 8);
    assert_eq!(done_ev1["usage"]["total_tokens"], 125);
    assert_eq!(done_ev1["tools"]["total"], 1);
    assert_eq!(done_ev1["tools"]["shell_command"], 1);
    assert_eq!(done_ev1["reasoning_items"][0]["anchor_kind"], "call_id");
    assert_eq!(done_ev1["reasoning_items"][0]["anchor"], "call_abc");

    // Step 2: tool continuation WITHOUT x-codex-turn-state, WITHOUT reasoning item, WITHOUT cookie.
    // Stateless bridge MUST NOT inject cached turn_state, reasoning, session_pool IDs, or cookies!
    let step2_json = br#"{"model":"gpt-6.2-sol","stream":true,"prompt_cache_key":"logical-conv-A","input":[{"id":"msg_u1","type":"message","role":"user","content":[{"type":"input_text","text":"inspect"}]},{"type":"function_call","call_id":"call_abc","name":"exec_command","arguments":"{}"},{"id":"fco_1","type":"function_call_output","call_id":"call_abc","output":"ok"}]}"#;
    let step2_zstd =
        zstd::stream::encode_all(std::io::Cursor::new(step2_json.as_slice()), 3).unwrap();
    let spec2 = HttpRequestSpec {
        method: "POST".to_string(),
        url: format!("http://{upstream_addr}/backend-api/codex/responses"),
        headers: vec![
            ("content-type".into(), "application/json".into()),
            ("content-encoding".into(), "zstd".into()),
            ("thread-id".into(), "logical-conv-A".into()),
            ("session-id".into(), "logical-conv-A".into()),
            ("x-sub2api-secret-flag".into(), "must-strip".into()),
        ],
        allow_private: true,
        cookie_scope: Some("account:42".into()),
        from_bridge: true,
        ..Default::default()
    };
    let r2 = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, token)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec2).unwrap()),
        )
        .body(step2_zstd.clone())
        .send()
        .await
        .unwrap();
    assert_eq!(r2.status(), StatusCode::OK);
    let _ = r2.text().await.unwrap();

    let hdr_line2 = tap_rx.recv().await.unwrap();
    let hdr_ev2: Value = serde_json::from_slice(&hdr_line2[..hdr_line2.len() - 1]).unwrap();
    assert_eq!(hdr_ev2["kind"], "headers");
    assert_eq!(hdr_ev2["status"], 529);
    assert_eq!(hdr_ev2["account_id"], 42);
    assert_eq!(hdr_ev2["proxy_fp"], "direct");

    let done_line2 = tap_rx.recv().await.unwrap();
    let done_ev2: Value = serde_json::from_slice(&done_line2[..done_line2.len() - 1]).unwrap();
    assert_eq!(done_ev2["kind"], "turn_done");
    assert_eq!(done_ev2["status"], 529);
    assert_eq!(done_ev2["completed_status"], "failed");
    assert_eq!(done_ev2["http_error_status"], 529);
    assert_eq!(done_ev2["error_code"], "server_is_overloaded");

    let captured = seen_reqs.lock().unwrap().clone();
    assert_eq!(captured.len(), 2);
    // Call 1: zero-copy precompressed bytes, merged Cookie, untouched thread-id, zero x-sub2api-* headers!
    assert_eq!(captured[0].raw_body, step1_zstd);
    assert_eq!(captured[0].headers["thread-id"], "logical-conv-A");
    assert_eq!(
        captured[0].headers["cookie"],
        "__cf_bm=caller_a; __oailb=caller_b"
    );
    assert!(!captured[0]
        .headers
        .keys()
        .any(|k| k.as_str().starts_with("x-sub2api-")));

    // Call 2: zero-copy precompressed bytes, NO auto-replayed turn-state, NO cookie jar leak, NO reasoning splice!
    assert_eq!(captured[1].raw_body, step2_zstd);
    assert!(captured[1].headers.get("x-codex-turn-state").is_none());
    assert!(captured[1].headers.get("cookie").is_none());
    assert!(!captured[1]
        .headers
        .keys()
        .any(|k| k.as_str().starts_with("x-sub2api-")));
}

#[tokio::test]
async fn bind_loopback_tcp_rejects_non_loopback_addresses() {
    let err = bind_loopback_tcp("0.0.0.0:0").await.unwrap_err();
    assert!(err.contains("non-loopback"));
    let (_, addr) = bind_loopback_tcp("127.0.0.1:0").await.unwrap();
    assert!(addr.ip().is_loopback());
}

#[test]
fn redact_url_userinfo_removes_proxy_credentials() {
    for (input, want) in [
        ("", ""),
        (
            "connect failed: IO error: early eof",
            "connect failed: IO error: early eof",
        ),
        (
            "proxy socks5h://user:p@ss@proxy.test:7000 refused",
            "proxy socks5h://[redacted]@proxy.test:7000 refused",
        ),
        (
            "error sending request for url (https://chatgpt.com/backend-api/codex/responses)",
            "error sending request for url (https://chatgpt.com/backend-api/codex/responses)",
        ),
        (
            "a http://u:p@h:1/x?y=a@b and socks5://v:w@k",
            "a http://[redacted]@h:1/x?y=a@b and socks5://[redacted]@k",
        ),
    ] {
        assert_eq!(redact_url_userinfo(input), want, "{input}");
    }
}

#[tokio::test]
async fn bridge_errors_never_carry_proxy_credentials() {
    let token = "bridge-redact-token-0123456789";
    let bridge_addr = spawn_test_bridge(token).await;
    // Refused by the address policy, unsupported, and nothing listening.
    let closed = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let closed_addr = closed.local_addr().unwrap();
    drop(closed);
    for proxy in [
        "http://user:s3cret@169.254.169.254:80".to_string(),
        "ftp://user:s3cret@1.1.1.1:21".to_string(),
        format!("http://user:s3cret@{closed_addr}"),
        format!("socks5h://user:s3cret@{closed_addr}"),
    ] {
        let spec = HttpRequestSpec {
            method: "GET".into(),
            url: "http://127.0.0.1:1/".into(),
            proxy: Some(proxy.clone()),
            allow_private: true,
            allow_private_proxy: true,
            ..Default::default()
        };
        let resp = reqwest::Client::builder()
            .no_proxy()
            .build()
            .unwrap()
            .post(format!("http://{bridge_addr}/http"))
            .header(HEADER_BRIDGE_TOKEN, token)
            .header(
                HEADER_BRIDGE_META,
                URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap()),
            )
            .send()
            .await
            .unwrap();
        assert_eq!(resp.status(), StatusCode::BAD_GATEWAY, "{proxy}");
        let header = resp.headers()[HEADER_BRIDGE_ERROR]
            .to_str()
            .unwrap()
            .to_string();
        assert!(!header.contains("s3cret"), "{header}");
        assert_eq!(resp.text().await.unwrap(), header);
    }

    // Whatever an error quotes, the shared constructor cuts the credentials out.
    let resp = error_response(
        StatusCode::BAD_GATEWAY,
        "connect failed: proxy socks5h://user:s3cret@10.0.0.1:1080: refused",
    );
    let want = "connect failed: proxy socks5h://[redacted]@10.0.0.1:1080: refused";
    assert_eq!(resp.headers()[HEADER_BRIDGE_ERROR], want);
    assert_eq!(resp.into_body().collect().await.unwrap().to_bytes(), want);
}

#[test]
fn error_response_ascii_escapes_non_ascii_and_never_drops_bridge_error_header() {
    let localized =
        "connect failed: tcp connect error: 由于目标计算机积极拒绝，无法连接。 (os error 10061)\r\n🚀";
    let resp = error_response(StatusCode::BAD_GATEWAY, localized);
    assert_eq!(resp.status(), StatusCode::BAD_GATEWAY);
    let hv = resp
        .headers()
        .get(HEADER_BRIDGE_ERROR)
        .expect("x-sub2api-bridge-error header must be present even on non-ASCII OS errors")
        .to_str()
        .unwrap();
    assert!(hv.starts_with("connect failed: tcp connect error: "));
    assert!(hv.contains("\\u{7531}"));
    assert!(hv.contains("\\u{1f680}"));
    assert!(hv.contains("(os error 10061)"));
    assert!(!hv.contains('\r') && !hv.contains('\n'));
}

/// Splits recorded client→server WebSocket bytes into frame headers:
/// `(fin, rsv1, opcode, masked, payload_len)`.
fn parse_client_frames(mut b: &[u8]) -> Vec<(bool, bool, u8, bool, usize)> {
    let mut out = Vec::new();
    while b.len() >= 2 {
        let (b0, b1) = (b[0], b[1]);
        let mut i = 2;
        let mut len = (b1 & 0x7f) as usize;
        if len == 126 {
            len = u16::from_be_bytes([b[2], b[3]]) as usize;
            i = 4;
        } else if len == 127 {
            len = u64::from_be_bytes(b[2..10].try_into().unwrap()) as usize;
            i = 10;
        }
        let masked = b1 & 0x80 != 0;
        if masked {
            i += 4;
        }
        if b.len() < i + len {
            break;
        }
        out.push((b0 & 0x80 != 0, b0 & 0x40 != 0, b0 & 0x0f, masked, len));
        b = &b[i + len..];
    }
    out
}

/// Forwards one TCP connection to `target`, recording what the bridge sends.
async fn spawn_tap(
    target: std::net::SocketAddr,
) -> (std::net::SocketAddr, tokio::task::JoinHandle<Vec<u8>>) {
    use tokio::io::AsyncWriteExt;
    let l = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = l.local_addr().unwrap();
    let h = tokio::spawn(async move {
        let (client, _) = l.accept().await.unwrap();
        let server = tokio::net::TcpStream::connect(target).await.unwrap();
        let (mut cr, mut cw) = client.into_split();
        let (mut sr, mut sw) = server.into_split();
        let down = tokio::spawn(async move {
            let _ = tokio::io::copy(&mut sr, &mut cw).await;
            let _ = cw.shutdown().await;
        });
        let mut seen = Vec::new();
        let mut buf = vec![0u8; 64 * 1024];
        loop {
            match cr.read(&mut buf).await {
                Ok(0) | Err(_) => break,
                Ok(n) => {
                    seen.extend_from_slice(&buf[..n]);
                    if sw.write_all(&buf[..n]).await.is_err() {
                        break;
                    }
                }
            }
        }
        let _ = sw.shutdown().await;
        down.abort();
        seen
    });
    (addr, h)
}

#[tokio::test]
async fn ws_bridge_relays_with_the_official_frame_layer() {
    use futures_util::{SinkExt, StreamExt};
    use tokio_tungstenite::tungstenite::handshake::server::{Request as WsReq, Response as WsResp};
    use tokio_tungstenite::tungstenite::protocol::frame::coding::CloseCode;
    use tokio_tungstenite::tungstenite::protocol::CloseFrame;
    use tokio_tungstenite::tungstenite::Message;

    // Mock upstream: deflate enabled, 101 carries turn state + size limit.
    let up = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = up.local_addr().unwrap();
    let (seen_tx, mut seen_rx) = tokio::sync::mpsc::unbounded_channel::<String>();
    let upstream = tokio::spawn(async move {
        let (tcp, _) = up.accept().await.unwrap();
        #[allow(clippy::result_large_err)]
        let cb = |req: &WsReq, mut resp: WsResp| {
            assert_eq!(req.uri().path(), "/backend-api/codex/responses");
            let h = resp.headers_mut();
            h.insert("x-codex-turn-state", HeaderValue::from_static("ts-hs"));
            h.insert(
                "x-codex-websocket-max-message-bytes",
                HeaderValue::from_static("4000000"),
            );
            h.insert("x-models-etag", HeaderValue::from_static("etag-1"));
            h.append(
                header::SET_COOKIE,
                HeaderValue::from_static("__cf_bm=ws_bm_1; Path=/; HttpOnly"),
            );
            Ok(resp)
        };
        let mut ws = tokio_tungstenite::accept_hdr_async_with_config(
            tcp,
            cb,
            Some(crate::ws_upstream::websocket_config()),
        )
        .await
        .unwrap();
        let mut pongs = 0;
        let mut texts = Vec::new();
        while let Some(Ok(m)) = ws.next().await {
            match m {
                Message::Text(t) => {
                    let t = t.to_string();
                    texts.push(t.clone());
                    let _ = seen_tx.send(t.clone());
                    if texts.len() == 1 {
                        for ev in [
                            r#"{"type":"response.created","response":{"id":"resp_1"}}"#,
                            r#"{"type":"response.metadata","headers":{"x-codex-turn-state":"ts-later"}}"#,
                            r#"{"type":"response.completed","response":{"id":"resp_1","usage":{"input_tokens":1}}}"#,
                        ] {
                            ws.send(Message::text(ev)).await.unwrap();
                        }
                        ws.send(Message::Ping(b"hb".to_vec().into())).await.unwrap();
                    }
                    if t.contains("response.interrupt") {
                        break;
                    }
                }
                Message::Pong(p) => {
                    assert_eq!(&p[..], b"hb");
                    pongs += 1;
                }
                Message::Ping(_) => panic!("the client must never ping"),
                Message::Close(_) => panic!("the client must never send Close"),
                _ => {}
            }
        }
        ws.send(Message::Close(Some(CloseFrame {
            code: CloseCode::from(4000),
            reason: "bye".into(),
        })))
        .await
        .unwrap();
        // The bridge drops the socket without answering the Close.
        while let Some(Ok(m)) = ws.next().await {
            assert!(
                !matches!(m, Message::Close(_)),
                "close must not be answered"
            );
        }
        (texts, pongs)
    });
    let (tap_addr, tap) = spawn_tap(up_addr).await;

    let token = "test-secret-bridge-token-0123456789";
    let (tap_sink, mut tap_rx) = wire_tap::WireTap::with_channel(16);
    let bridge_addr = spawn_test_bridge_with(BridgeState::new(
        token.to_string(),
        CodexHttpPool::new_bridge(),
        tap_sink,
    ))
    .await;
    let spec = HttpRequestSpec {
        method: "GET".into(),
        url: format!("ws://{tap_addr}/backend-api/codex/responses"),
        headers: vec![
            ("authorization".into(), "Bearer tok".into()),
            ("thread-id".into(), "th-1".into()),
            (
                "openai-beta".into(),
                "responses_websockets=2026-02-06".into(),
            ),
            (
                "x-sub2api-codex-obs-ctx".into(),
                r#"{"account_id":9,"proxy_fp":"direct","thread_id":"th-1","request_kind":"turn"}"#
                    .into(),
            ),
            ("x-sub2api-codex-pool-size".into(), "0".into()),
            ("x-sub2api-codex-turn-pool-size".into(), "0".into()),
        ],
        allow_private: true,
        cookie_scope: Some("account:9".into()),
        from_bridge: true,
        ..HttpRequestSpec::default()
    };
    let mut req = format!("ws://{bridge_addr}/ws")
        .into_client_request()
        .unwrap();
    let h = req.headers_mut();
    h.insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
    h.insert(
        HEADER_BRIDGE_META,
        HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap())).unwrap(),
    );
    // The core may offer compression; the loopback hop must not take it.
    h.insert(
        "sec-websocket-extensions",
        HeaderValue::from_static("permessage-deflate; client_max_window_bits"),
    );
    let (mut core, resp) = tokio_tungstenite::connect_async(req).await.unwrap();
    assert_eq!(resp.status(), StatusCode::SWITCHING_PROTOCOLS);
    assert!(resp.headers().get("sec-websocket-extensions").is_none());
    let meta: HttpResponseMeta = serde_json::from_slice(
        &URL_SAFE_NO_PAD
            .decode(resp.headers().get(HEADER_BRIDGE_RESP).unwrap().as_bytes())
            .unwrap(),
    )
    .unwrap();
    assert_eq!(meta.status, 101);
    assert!(meta
        .headers
        .iter()
        .any(|(k, v)| k == "x-codex-turn-state" && v == "ts-hs"));
    assert!(meta
        .headers
        .iter()
        .any(|(k, v)| k == "x-models-etag" && v == "etag-1"));

    let create = |turn: &str, extra: &str| {
        format!(
            r#"{{"type":"response.create","model":"gpt-6","stream":true,{extra}"input":[],"client_metadata":{{"turn_id":"{turn}","x-codex-turn-state":"from-core","__sub2api_obs_ctx":"{{\"thread_id\":\"th-1\",\"turn_id\":\"{turn}\",\"request_kind\":\"turn\"}}"}}}}"#
        )
    };
    // WS 101 `headers` event was emitted immediately upon handshake.
    let ws_hdr_raw = tap_rx.try_recv().expect("ws 101 headers event");
    let ws_hdr: serde_json::Value =
        serde_json::from_slice(&ws_hdr_raw[..ws_hdr_raw.len() - 1]).unwrap();
    assert_eq!(ws_hdr["kind"], "headers");
    assert_eq!(ws_hdr["transport"], "ws");
    assert_eq!(ws_hdr["status"], 101);
    assert_eq!(ws_hdr["account_id"], 9);
    assert_eq!(ws_hdr["turn_state"], "ts-hs");
    assert_eq!(ws_hdr["models_etag"], "etag-1");
    let ws_conn_id = ws_hdr["ws_conn_id"]
        .as_str()
        .expect("101 headers must carry ws_conn_id")
        .to_string();
    assert!(ws_conn_id.starts_with("wsc-"), "{ws_conn_id}");
    assert_eq!(
        ws_hdr["set_cookies"],
        serde_json::json!(["__cf_bm=ws_bm_1; Path=/; HttpOnly"])
    );

    // Turn 1: the handshake turn state takes priority over `from-core`, and `__sub2api_obs_ctx` is stripped!
    core.send(Message::text(create("t1", ""))).await.unwrap();
    let first: serde_json::Value = serde_json::from_str(&seen_rx.recv().await.unwrap()).unwrap();
    assert_eq!(first["client_metadata"]["x-codex-turn-state"], "ts-hs");
    assert!(first["client_metadata"].get("__sub2api_obs_ctx").is_none());
    assert!(first["client_metadata"]["x-codex-ws-stream-request-start-ms"].is_string());
    let mut events = Vec::new();
    while events.len() < 3 {
        if let Message::Text(t) = core.next().await.unwrap().unwrap() {
            events.push(t.to_string());
        }
    }
    assert_eq!(
        events[2],
        r#"{"type":"response.completed","response":{"id":"resp_1","usage":{"input_tokens":1}}}"#
    );
    let ws_started_raw = tap_rx.recv().await.expect("ws turn 1 turn_started event");
    let ws_started: serde_json::Value =
        serde_json::from_slice(&ws_started_raw[..ws_started_raw.len() - 1]).unwrap();
    assert_eq!(ws_started["kind"], "turn_started");
    assert_eq!(ws_started["transport"], "ws");
    assert_eq!(ws_started["ws_conn_id"], ws_conn_id);
    assert_eq!(ws_started["account_id"], 9);
    assert_eq!(ws_started["turn_id"], "t1");
    assert_eq!(ws_started["response_id"], "resp_1");
    assert_eq!(ws_started["turn_state"], "ts-hs");

    let ws_done_raw = tap_rx.recv().await.expect("ws turn 1 turn_done event");
    let ws_done: serde_json::Value =
        serde_json::from_slice(&ws_done_raw[..ws_done_raw.len() - 1]).unwrap();
    assert_eq!(ws_done["kind"], "turn_done");
    assert_eq!(ws_done["transport"], "ws");
    assert_eq!(ws_done["ws_conn_id"], ws_conn_id);
    assert_eq!(ws_done["account_id"], 9);
    assert_eq!(ws_done["thread_id"], "th-1");
    assert_eq!(ws_done["turn_id"], "t1");
    assert_eq!(ws_done["response_id"], "resp_1");
    assert_eq!(ws_done["completed_status"], "completed");
    assert_eq!(ws_done["usage"]["input_tokens"], 1);

    // Same turn, incremental and larger than one fragment.
    let big = format!(r#""instructions_pad":"{}","#, "a".repeat(2_500_000));
    core.send(Message::text(create(
        "t1",
        &format!(r#""previous_response_id":"resp_1",{big}"#),
    )))
    .await
    .unwrap();
    let second: serde_json::Value = serde_json::from_str(&seen_rx.recv().await.unwrap()).unwrap();
    assert_eq!(second["previous_response_id"], "resp_1");
    assert_eq!(second["client_metadata"]["x-codex-turn-state"], "ts-hs");

    // A response id this connection never produced is answered locally.
    core.send(Message::text(create(
        "t2",
        r#""previous_response_id":"resp_elsewhere","#,
    )))
    .await
    .unwrap();
    let reply = loop {
        if let Message::Text(t) = core.next().await.unwrap().unwrap() {
            break t.to_string();
        }
    };
    let reply: serde_json::Value = serde_json::from_str(&reply).unwrap();
    assert_eq!(reply["status"], 400);
    assert_eq!(reply["error"]["code"], "previous_response_not_found");

    // Non-whitelisted WS client event types are rejected locally at the bridge boundary.
    core.send(Message::text(
        r#"{"type":"session.update","stream_id":"s-bad","traceparent":"00-leak"}"#,
    ))
    .await
    .unwrap();
    let bad_type_reply = loop {
        if let Message::Text(t) = core.next().await.unwrap().unwrap() {
            break t.to_string();
        }
    };
    let bad_type_reply: serde_json::Value = serde_json::from_str(&bad_type_reply).unwrap();
    assert_eq!(bad_type_reply["status"], 400);
    assert_eq!(bad_type_reply["stream_id"], "s-bad");
    assert_eq!(bad_type_reply["error"]["code"], "unsupported_event_type");

    // Control messages pass through byte for byte.
    let interrupt =
        r#"{"type":"response.interrupt","response_id":"resp_1","mode":"discard_partial_items"}"#;
    core.send(Message::text(interrupt)).await.unwrap();
    assert_eq!(seen_rx.recv().await.unwrap(), interrupt);

    // The upstream close code reaches the core.
    let close = loop {
        match core.next().await {
            Some(Ok(Message::Close(f))) => break f,
            Some(Ok(_)) => continue,
            other => panic!("expected a close frame, got {other:?}"),
        }
    };
    let close = close.unwrap();
    assert_eq!(u16::from(close.code), 4000);
    assert_eq!(close.reason.as_str(), "bye");

    let (texts, pongs) = upstream.await.unwrap();
    assert_eq!(
        texts.len(),
        3,
        "the foreign previous_response_id never went upstream"
    );
    assert_eq!(pongs, 1);

    let raw = tap.await.unwrap();
    let head_end = raw.windows(4).position(|w| w == b"\r\n\r\n").unwrap() + 4;
    let head = String::from_utf8_lossy(&raw[..head_end]);
    assert!(
        head.contains("sec-websocket-extensions: permessage-deflate; client_max_window_bits\r\n")
    );
    let frames = parse_client_frames(&raw[head_end..]);
    assert!(frames.iter().all(|f| f.3), "client frames are masked");
    let shape: Vec<(bool, bool, u8)> = frames.iter().map(|f| (f.0, f.1, f.2)).collect();
    assert_eq!(
        shape,
        vec![
            (true, true, 0x1),   // turn 1, compressed
            (true, false, 0xA),  // automatic pong
            (false, true, 0x1),  // 1 MiB fragment, RSV1 on the first frame
            (false, false, 0x0), // continuation
            (true, false, 0x0),  // last continuation
            (true, true, 0x1),   // interrupt
        ]
    );
    assert!(frames[2].4 < 1024 * 1024, "every fragment is deflated");

    // After the relay task finishes, `WsCloseGuard` must emit `"kind": "ws_closed"`
    // with matching `(account_id, ws_conn_id)`.
    let mut saw_ws_closed = false;
    let deadline = tokio::time::Instant::now() + std::time::Duration::from_secs(5);
    while tokio::time::Instant::now() < deadline {
        if let Ok(Some(line)) =
            tokio::time::timeout(std::time::Duration::from_millis(200), tap_rx.recv()).await
        {
            let ev: serde_json::Value = serde_json::from_slice(&line[..line.len() - 1]).unwrap();
            if ev["kind"] == "ws_closed" {
                assert_eq!(ev["account_id"], 9);
                assert_eq!(ev["ws_conn_id"], ws_conn_id);
                saw_ws_closed = true;
                break;
            }
        }
    }
    assert!(saw_ws_closed, "expected ws_closed event on relay exit");
}

#[tokio::test]
async fn ws_relays_are_capped() {
    assert_eq!(MAX_WS_RELAYS, 1024);
    let token = "test-secret-bridge-token-0123456789";
    let mut state = BridgeState::new(
        token.to_string(),
        CodexHttpPool::new_bridge(),
        wire_tap::WireTap::noop(),
    );
    state.ws_permits = Arc::new(tokio::sync::Semaphore::new(0));
    let addr = spawn_test_bridge_with(state).await;
    let spec = HttpRequestSpec {
        method: "GET".into(),
        url: "ws://127.0.0.1:9/backend-api/codex/responses".into(),
        allow_private: true,
        ..HttpRequestSpec::default()
    };
    let mut req = format!("ws://{addr}/ws").into_client_request().unwrap();
    req.headers_mut()
        .insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
    req.headers_mut().insert(
        HEADER_BRIDGE_META,
        HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap())).unwrap(),
    );
    match tokio_tungstenite::connect_async(req).await {
        Err(tungstenite::Error::Http(resp)) => {
            assert_eq!(resp.status(), StatusCode::SERVICE_UNAVAILABLE);
            let e = resp
                .headers()
                .get(HEADER_BRIDGE_ERROR)
                .unwrap()
                .to_str()
                .unwrap();
            assert!(
                e.starts_with("local capacity: too many concurrent websocket relays"),
                "{e}"
            );
            assert!(resp.headers().get(HEADER_BRIDGE_RESP).is_none());
        }
        other => panic!("expected 503, got {:?}", other.map(|(_, r)| r.status())),
    }
}

#[tokio::test]
async fn ws_local_errors_carry_the_bridge_error_header() {
    let token = "test-secret-bridge-token-0123456789";
    let addr = spawn_test_bridge(token).await;
    // Nothing listens on the upstream port: a local error, not a rejection.
    let closed = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let dead = closed.local_addr().unwrap();
    drop(closed);
    let spec = HttpRequestSpec {
        method: "GET".into(),
        url: format!("ws://{dead}/backend-api/codex/responses"),
        allow_private: true,
        ..HttpRequestSpec::default()
    };
    let mut req = format!("ws://{addr}/ws").into_client_request().unwrap();
    req.headers_mut()
        .insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
    req.headers_mut().insert(
        HEADER_BRIDGE_META,
        HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap())).unwrap(),
    );
    match tokio_tungstenite::connect_async(req).await {
        Err(tungstenite::Error::Http(resp)) => {
            assert_eq!(resp.status(), StatusCode::BAD_GATEWAY);
            let e = resp
                .headers()
                .get(HEADER_BRIDGE_ERROR)
                .unwrap()
                .to_str()
                .unwrap();
            assert!(e.starts_with("connect failed: "), "{e}");
            assert!(resp.headers().get(HEADER_BRIDGE_RESP).is_none());
        }
        other => panic!("expected 502, got {:?}", other.map(|(_, r)| r.status())),
    }
}

#[tokio::test]
async fn ws_per_account_cap_rejects_locally_and_frees_on_close() {
    use futures_util::StreamExt;
    let up = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = up.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((tcp, _)) = up.accept().await {
            tokio::spawn(async move {
                if let Ok(mut ws) = tokio_tungstenite::accept_async(tcp).await {
                    while let Some(Ok(_)) = ws.next().await {}
                }
            });
        }
    });
    let token = "test-secret-bridge-token-0123456789";
    let addr = spawn_test_bridge(token).await;
    let dial = || {
        let spec = HttpRequestSpec {
            method: "GET".into(),
            url: format!("ws://{up_addr}/backend-api/codex/responses"),
            headers: vec![("x-sub2api-codex-ws-max-conns".into(), "1".into())],
            allow_private: true,
            cookie_scope: Some("account:42".into()),
            ..HttpRequestSpec::default()
        };
        let mut req = format!("ws://{addr}/ws").into_client_request().unwrap();
        req.headers_mut()
            .insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
        req.headers_mut().insert(
            HEADER_BRIDGE_META,
            HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap()))
                .unwrap(),
        );
        tokio_tungstenite::connect_async(req)
    };
    let (first, _) = dial().await.unwrap();
    match dial().await {
        Err(tungstenite::Error::Http(resp)) => {
            assert_eq!(resp.status(), StatusCode::SERVICE_UNAVAILABLE);
            let e = resp
                .headers()
                .get(HEADER_BRIDGE_ERROR)
                .unwrap()
                .to_str()
                .unwrap();
            assert!(
                e.starts_with("local capacity: websocket connection limit for this account"),
                "{e}"
            );
            assert!(resp.headers().get(HEADER_BRIDGE_RESP).is_none());
        }
        other => panic!("expected 503, got {:?}", other.map(|(_, r)| r.status())),
    }
    drop(first);
    // The slot is released when the relay ends.
    let mut ok = false;
    for _ in 0..50 {
        if dial().await.is_ok() {
            ok = true;
            break;
        }
        tokio::time::sleep(std::time::Duration::from_millis(20)).await;
    }
    assert!(ok, "slot not released after the first relay closed");
}

#[tokio::test]
async fn ws_rejected_handshake_emits_headers_event_before_returning_rejection() {
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let up = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = up.local_addr().unwrap();
    tokio::spawn(async move {
        let (mut s, _) = up.accept().await.unwrap();
        let mut buf = [0u8; 2048];
        let _ = s.read(&mut buf).await;
        s.write_all(
            b"HTTP/1.1 426 Upgrade Required\r\nSet-Cookie: __cf_bm=rej_bm; Path=/\r\nContent-Length: 4\r\n\r\nnope",
        )
        .await
        .unwrap();
    });

    let token = "test-secret-bridge-token-0123456789";
    let (tap_sink, mut tap_rx) = wire_tap::WireTap::with_channel(8);
    let addr = spawn_test_bridge_with(BridgeState::new(
        token.to_string(),
        CodexHttpPool::new_bridge(),
        tap_sink,
    ))
    .await;
    let spec = HttpRequestSpec {
        method: "GET".into(),
        url: format!("ws://{up_addr}/backend-api/codex/responses"),
        allow_private: true,
        cookie_scope: Some("account:55".into()),
        ..HttpRequestSpec::default()
    };
    let mut req = format!("ws://{addr}/ws").into_client_request().unwrap();
    req.headers_mut()
        .insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
    req.headers_mut().insert(
        HEADER_BRIDGE_META,
        HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap())).unwrap(),
    );
    match tokio_tungstenite::connect_async(req).await {
        Err(tungstenite::Error::Http(resp)) => assert_eq!(resp.status().as_u16(), 426),
        other => panic!(
            "expected 426 rejection, got {:?}",
            other.map(|(_, r)| r.status())
        ),
    }
    let raw = tap_rx.try_recv().expect("ws rejected headers event");
    let ev: serde_json::Value = serde_json::from_slice(&raw[..raw.len() - 1]).unwrap();
    assert_eq!(ev["kind"], "headers");
    assert_eq!(ev["transport"], "ws");
    assert_eq!(ev["status"], 426);
    assert_eq!(ev["account_id"], 55);
    assert_eq!(
        ev["set_cookies"],
        serde_json::json!(["__cf_bm=rej_bm; Path=/"])
    );
}

#[tokio::test]
async fn transport_failures_and_non_426_ws_rejections_emit_turn_done_observations() {
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let token = "test-secret-bridge-token-0123456789";
    let (tap_sink, mut tap_rx) = wire_tap::WireTap::with_channel(16);
    let addr = spawn_test_bridge_with(BridgeState::new(
        token.to_string(),
        CodexHttpPool::new_bridge(),
        tap_sink,
    ))
    .await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();

    let closed = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let dead = closed.local_addr().unwrap();
    drop(closed);

    // 1. HTTP `/codex/responses` connect failure emits `turn_done` (`transport_error`).
    let http_spec = HttpRequestSpec {
        method: "POST".into(),
        url: format!("http://{dead}/backend-api/codex/responses"),
        headers: vec![
            ("content-type".into(), "application/json".into()),
            (
                "x-sub2api-codex-obs-ctx".into(),
                r#"{"account_id":42,"proxy_fp":"direct","thread_id":"th-fail","turn_id":"tu-http"}"#.into(),
            ),
        ],
        allow_private: true,
        ..HttpRequestSpec::default()
    };
    let http_resp = client
        .post(format!("http://{addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, token)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&http_spec).unwrap()),
        )
        .body(r#"{"model":"gpt-6","stream":true,"input":[]}"#)
        .send()
        .await
        .unwrap();
    assert_eq!(http_resp.status(), StatusCode::BAD_GATEWAY);
    let ev1_raw = tap_rx.try_recv().expect("http transport_error turn_done");
    let ev1: serde_json::Value = serde_json::from_slice(&ev1_raw[..ev1_raw.len() - 1]).unwrap();
    assert_eq!(ev1["kind"], "turn_done");
    assert_eq!(ev1["transport"], "http");
    assert_eq!(ev1["status"], 0);
    assert_eq!(ev1["account_id"], 42);
    assert_eq!(ev1["turn_id"], "tu-http");
    assert_eq!(ev1["completed_status"], "failed");
    assert_eq!(ev1["error_code"], "transport_error");
    assert!(ev1.get("usage").is_none());

    // 2. WS cluster-exhausted budget (`x-sub2api-codex-ws-max-conns: -1`) refuses with 503
    // `LOCAL_CAPACITY_PREFIX` and emits `turn_done` (`ws_local_capacity`).
    let ws_cap_spec = HttpRequestSpec {
        method: "GET".into(),
        url: format!("ws://{dead}/backend-api/codex/responses"),
        headers: vec![
            ("x-sub2api-codex-ws-max-conns".into(), "-1".into()),
            (
                "x-sub2api-codex-obs-ctx".into(),
                r#"{"account_id":42,"proxy_fp":"direct","thread_id":"th-fail","turn_id":"tu-ws-cap"}"#.into(),
            ),
        ],
        allow_private: true,
        cookie_scope: Some("account:42".into()),
        ..HttpRequestSpec::default()
    };
    let mut req_cap = format!("ws://{addr}/ws").into_client_request().unwrap();
    req_cap
        .headers_mut()
        .insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
    req_cap.headers_mut().insert(
        HEADER_BRIDGE_META,
        HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&ws_cap_spec).unwrap()))
            .unwrap(),
    );
    match tokio_tungstenite::connect_async(req_cap).await {
        Err(tungstenite::Error::Http(resp)) => {
            assert_eq!(resp.status(), StatusCode::SERVICE_UNAVAILABLE);
            let err_hdr = resp
                .headers()
                .get(HEADER_BRIDGE_ERROR)
                .unwrap()
                .to_str()
                .unwrap();
            assert!(err_hdr.starts_with(LOCAL_CAPACITY_PREFIX), "{err_hdr}");
        }
        other => panic!("expected 503 capacity refusal, got {other:?}"),
    }
    let ev2_raw = tap_rx.try_recv().expect("ws_local_capacity turn_done");
    let ev2: serde_json::Value = serde_json::from_slice(&ev2_raw[..ev2_raw.len() - 1]).unwrap();
    assert_eq!(ev2["kind"], "turn_done");
    assert_eq!(ev2["transport"], "ws");
    assert_eq!(ev2["status"], 0);
    assert_eq!(ev2["turn_id"], "tu-ws-cap");
    assert_eq!(ev2["error_code"], "ws_local_capacity");

    // 3. WS connect failure to dead port emits `turn_done` (`transport_error`).
    let ws_dead_spec = HttpRequestSpec {
        method: "GET".into(),
        url: format!("ws://{dead}/backend-api/codex/responses"),
        headers: vec![(
            "x-sub2api-codex-obs-ctx".into(),
            r#"{"account_id":42,"proxy_fp":"direct","thread_id":"th-fail","turn_id":"tu-ws-dead"}"#
                .into(),
        )],
        allow_private: true,
        ..HttpRequestSpec::default()
    };
    let mut req_dead = format!("ws://{addr}/ws").into_client_request().unwrap();
    req_dead
        .headers_mut()
        .insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
    req_dead.headers_mut().insert(
        HEADER_BRIDGE_META,
        HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&ws_dead_spec).unwrap()))
            .unwrap(),
    );
    assert!(matches!(
        tokio_tungstenite::connect_async(req_dead).await,
        Err(tungstenite::Error::Http(ref r)) if r.status() == StatusCode::BAD_GATEWAY
    ));
    let ev3_raw = tap_rx.try_recv().expect("ws transport_error turn_done");
    let ev3: serde_json::Value = serde_json::from_slice(&ev3_raw[..ev3_raw.len() - 1]).unwrap();
    assert_eq!(ev3["transport"], "ws");
    assert_eq!(ev3["status"], 0);
    assert_eq!(ev3["turn_id"], "tu-ws-dead");
    assert_eq!(ev3["error_code"], "transport_error");

    // 4. Non-101 WS handshake rejections (both 403 and 426) emit `headers` plus
    // exactly 1 `turn_done` handshake-failure observation.
    let up = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = up.local_addr().unwrap();
    tokio::spawn(async move {
        for reply in [
            b"HTTP/1.1 403 Forbidden\r\nContent-Type: application/json\r\nContent-Length: 40\r\n\r\n{\"error\":{\"code\":\"account_deactivated\"}}".as_slice(),
            b"HTTP/1.1 426 Upgrade Required\r\nContent-Length: 4\r\n\r\nnope".as_slice(),
        ] {
            let (mut s, _) = up.accept().await.unwrap();
            let mut buf = [0u8; 2048];
            let _ = s.read(&mut buf).await;
            s.write_all(reply).await.unwrap();
        }
    });

    for (turn_id, expect_status) in [("tu-ws-403", 403u16), ("tu-ws-426", 426u16)] {
        let ws_rej_spec = HttpRequestSpec {
            method: "GET".into(),
            url: format!("ws://{up_addr}/backend-api/codex/responses"),
            headers: vec![(
                "x-sub2api-codex-obs-ctx".into(),
                format!(
                    r#"{{"account_id":42,"proxy_fp":"direct","thread_id":"th-fail","turn_id":"{turn_id}"}}"#
                ),
            )],
            allow_private: true,
            ..HttpRequestSpec::default()
        };
        let mut req_rej = format!("ws://{addr}/ws").into_client_request().unwrap();
        req_rej
            .headers_mut()
            .insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
        req_rej.headers_mut().insert(
            HEADER_BRIDGE_META,
            HeaderValue::from_str(
                &URL_SAFE_NO_PAD.encode(serde_json::to_vec(&ws_rej_spec).unwrap()),
            )
            .unwrap(),
        );
        match tokio_tungstenite::connect_async(req_rej).await {
            Err(tungstenite::Error::Http(resp)) => {
                assert_eq!(resp.status().as_u16(), expect_status);
            }
            other => panic!("expected {expect_status}, got {other:?}"),
        }
    }

    let rej403_hdr: serde_json::Value = {
        let raw = tap_rx.try_recv().expect("403 headers");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(rej403_hdr["kind"], "headers");
    assert_eq!(rej403_hdr["status"], 403);

    let rej403_done: serde_json::Value = {
        let raw = tap_rx.try_recv().expect("403 turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(rej403_done["kind"], "turn_done");
    assert_eq!(rej403_done["status"], 403);
    assert_eq!(rej403_done["http_error_status"], 403);
    assert_eq!(rej403_done["completed_status"], "failed");
    assert_eq!(rej403_done["error_code"], "account_deactivated");
    assert_eq!(rej403_done["turn_id"], "tu-ws-403");

    let rej426_hdr: serde_json::Value = {
        let raw = tap_rx.try_recv().expect("426 headers");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(rej426_hdr["kind"], "headers");
    assert_eq!(rej426_hdr["status"], 426);

    let rej426_done: serde_json::Value = {
        let raw = tap_rx.try_recv().expect("426 turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(rej426_done["kind"], "turn_done");
    assert_eq!(rej426_done["transport"], "ws");
    assert_eq!(rej426_done["status"], 426);
    assert_eq!(rej426_done["http_error_status"], 426);
    assert_eq!(rej426_done["completed_status"], "failed");
    assert_eq!(rej426_done["error_code"], "upgrade_required");
    assert_eq!(rej426_done["turn_id"], "tu-ws-426");
    assert!(rej426_done["connect_ms"].as_u64().is_some());
    assert!(rej426_done["duration_ms"].as_u64().is_some());
    assert!(
        tap_rx.try_recv().is_err(),
        "426 handshake rejection must emit exactly one turn_done"
    );
}

#[tokio::test]
async fn ws_bridge_emits_single_failure_obs_on_426_502_and_tls_errors_without_duplicating_101() {
    use futures_util::SinkExt;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let token = "ws-handshake-obs-parity-token";
    let (tap_sink, mut tap_rx) = wire_tap::WireTap::with_channel(32);
    let addr = spawn_test_bridge_with(BridgeState::new(
        token.to_string(),
        CodexHttpPool::new_bridge(),
        tap_sink,
    ))
    .await;

    let up = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = up.local_addr().unwrap();
    tokio::spawn(async move {
        // 1) 426 Upgrade Required
        let (mut s1, _) = up.accept().await.unwrap();
        let mut buf = [0u8; 2048];
        let _ = s1.read(&mut buf).await;
        s1.write_all(
            b"HTTP/1.1 426 Upgrade Required\r\nContent-Length: 16\r\n\r\nUpgrade Required",
        )
        .await
        .unwrap();

        // 2) 502 Bad Gateway
        let (mut s2, _) = up.accept().await.unwrap();
        let _ = s2.read(&mut buf).await;
        s2.write_all(b"HTTP/1.1 502 Bad Gateway\r\nContent-Length: 11\r\n\r\nBad Gateway")
            .await
            .unwrap();

        // 3) Plaintext garbage on a `wss://` dial -> triggers TLS handshake failure!
        let (mut s3, _) = up.accept().await.unwrap();
        let _ = s3.read(&mut buf).await;
        let _ = s3.write_all(b"NOT_TLS_SERVER_HELLO\r\n").await;
        drop(s3);

        // 4) Clean 101 Switching Protocols + 1 completed turn (stays open until client drops)
        let (s4, _) = up.accept().await.unwrap();
        let mut ws = tokio_tungstenite::accept_async(s4).await.unwrap();
        if let Some(Ok(_)) = ws.next().await {
            ws.send(tungstenite::Message::text(
                r#"{"type":"response.completed","response":{"id":"resp_101_ok","usage":{"input_tokens":3,"output_tokens":2,"total_tokens":5}}}"#,
            ))
            .await
            .unwrap();
        }
        while let Some(Ok(_)) = ws.next().await {}
    });

    let dial_bridge = |url: String, obs_hdr_name: &str, obs_json: &str| {
        let spec = HttpRequestSpec {
            method: "GET".into(),
            url,
            headers: vec![(obs_hdr_name.into(), obs_json.into())],
            allow_private: true,
            ..Default::default()
        };
        let mut req = format!("ws://{addr}/ws").into_client_request().unwrap();
        req.headers_mut()
            .insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
        req.headers_mut().insert(
            HEADER_BRIDGE_META,
            HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap()))
                .unwrap(),
        );
        tokio_tungstenite::connect_async(req)
    };

    // Case 1: 426 Upgrade Required with `x-sub2api-codex-obs` alias and no turn_id (e.g. prewarm).
    match dial_bridge(
        format!("ws://{up_addr}/backend-api/codex/responses"),
        "x-sub2api-codex-obs",
        r#"{"account_id":81,"proxy_fp":"direct","request_kind":"prewarm"}"#,
    )
    .await
    {
        Err(tungstenite::Error::Http(resp)) => assert_eq!(resp.status().as_u16(), 426),
        other => panic!("expected 426 rejection, got {other:?}"),
    }
    let hdr_426: serde_json::Value = {
        let raw = tap_rx.try_recv().expect("426 headers");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(hdr_426["kind"], "headers");
    assert_eq!(hdr_426["transport"], "ws");
    assert_eq!(hdr_426["status"], 426);
    let done_426: serde_json::Value = {
        let raw = tap_rx.try_recv().expect("426 turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(done_426["kind"], "turn_done");
    assert_eq!(done_426["transport"], "ws");
    assert_eq!(done_426["status"], 426);
    assert_eq!(done_426["http_error_status"], 426);
    assert_eq!(done_426["account_id"], 81);
    assert_eq!(done_426["completed_status"], "failed");
    assert_eq!(done_426["error_code"], "upgrade_required");
    assert!(done_426["duration_ms"].as_u64().is_some());
    assert!(done_426["connect_ms"].as_u64().is_some());
    assert!(tap_rx.try_recv().is_err());

    // Case 2: 502 Bad Gateway.
    match dial_bridge(
        format!("ws://{up_addr}/backend-api/codex/responses"),
        "x-sub2api-codex-obs-ctx",
        r#"{"account_id":81,"proxy_fp":"direct","thread_id":"th-502","turn_id":"tu-502"}"#,
    )
    .await
    {
        Err(tungstenite::Error::Http(resp)) => assert_eq!(resp.status().as_u16(), 502),
        other => panic!("expected 502 rejection, got {other:?}"),
    }
    let _ = tap_rx.try_recv().expect("502 headers");
    let done_502: serde_json::Value = {
        let raw = tap_rx.try_recv().expect("502 turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(done_502["kind"], "turn_done");
    assert_eq!(done_502["transport"], "ws");
    assert_eq!(done_502["status"], 502);
    assert_eq!(done_502["http_error_status"], 502);
    assert_eq!(done_502["error_code"], "http_502");
    assert!(tap_rx.try_recv().is_err());

    // Case 3: TLS handshake failure (`wss://` against non-TLS socket) -> status 0, 1 turn_done, 0 headers.
    match dial_bridge(
        format!("wss://{up_addr}/backend-api/codex/responses"),
        "x-sub2api-codex-obs-ctx",
        r#"{"account_id":81,"proxy_fp":"direct"}"#,
    )
    .await
    {
        Err(tungstenite::Error::Http(resp)) => assert_eq!(resp.status(), StatusCode::BAD_GATEWAY),
        other => panic!("expected 502 BAD_GATEWAY on TLS handshake failure, got {other:?}"),
    }
    let done_tls: serde_json::Value = {
        let raw = tap_rx.try_recv().expect("TLS failure turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(done_tls["kind"], "turn_done");
    assert_eq!(done_tls["transport"], "ws");
    assert_eq!(done_tls["status"], 0);
    assert!(done_tls["http_error_status"].is_null());
    assert_eq!(done_tls["completed_status"], "failed");
    assert_eq!(done_tls["error_code"], "transport_error");
    assert!(done_tls["duration_ms"].as_u64().is_some());
    assert!(tap_rx.try_recv().is_err());

    // Case 4: Normal 101 Switching Protocols session -> zero handshake-failure turn_done,
    // exactly 1 completed turn_done for the turn, and 1 ws_closed on disconnect.
    let (mut ws_ok, resp_ok) = dial_bridge(
        format!("ws://{up_addr}/backend-api/codex/responses"),
        "x-sub2api-codex-obs-ctx",
        r#"{"account_id":81,"proxy_fp":"direct","thread_id":"th-101","turn_id":"tu-101"}"#,
    )
    .await
    .unwrap();
    assert_eq!(resp_ok.status(), StatusCode::SWITCHING_PROTOCOLS);
    let hdr_101: serde_json::Value = {
        let raw = tap_rx.recv().await.expect("101 headers");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(hdr_101["kind"], "headers");
    assert_eq!(hdr_101["status"], 101);
    assert!(
        tap_rx.try_recv().is_err(),
        "101 upgrade must never emit a handshake failure turn_done"
    );

    ws_ok
        .send(tungstenite::Message::text(
            r#"{"type":"response.create","model":"gpt-6","input":[]}"#,
        ))
        .await
        .unwrap();
    let _ = ws_ok.next().await;
    let done_101: serde_json::Value = {
        let raw = tap_rx.recv().await.expect("101 turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(done_101["kind"], "turn_done");
    assert_eq!(done_101["transport"], "ws");
    assert_eq!(done_101["status"], 101);
    assert_eq!(done_101["completed_status"], "completed");
    assert!(tap_rx.try_recv().is_err());
    drop(ws_ok);
    let closed_101: serde_json::Value = {
        let raw = tap_rx.recv().await.expect("101 ws_closed");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(closed_101["kind"], "ws_closed");
    assert!(tap_rx.try_recv().is_err());
}

#[tokio::test]
async fn sse_terminal_drains_late_done_chunk_in_background_without_tcp_rst_or_added_latency() {
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let up = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = up.local_addr().unwrap();
    let (done_ready_tx, done_ready_rx) = tokio::sync::oneshot::channel::<()>();

    let server_outcome = tokio::spawn(async move {
        let (mut sock, _) = up.accept().await.unwrap();
        let mut req_buf = Vec::new();
        let mut tmp = [0u8; 2048];
        let head_end = loop {
            let n = sock.read(&mut tmp).await.unwrap();
            req_buf.extend_from_slice(&tmp[..n]);
            if let Some(p) = req_buf.windows(4).position(|w| w == b"\r\n\r\n") {
                break p + 4;
            }
        };
        let head = String::from_utf8_lossy(&req_buf[..head_end]);
        let body_len: usize = head
            .lines()
            .find_map(|l| {
                let (k, v) = l.split_once(':')?;
                k.trim()
                    .eq_ignore_ascii_case("content-length")
                    .then(|| v.trim().parse().ok())
                    .flatten()
            })
            .unwrap_or(0);
        while req_buf.len() < head_end + body_len {
            let n = sock.read(&mut tmp).await.unwrap();
            req_buf.extend_from_slice(&tmp[..n]);
        }

        let c1 =
            b"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_drain\"}}\r\n\r\n";
        let hdr = format!(
            "HTTP/1.1 200 OK\r\ncontent-type: text/event-stream\r\ntransfer-encoding: chunked\r\n\r\n{:x}\r\n",
            c1.len()
        );
        sock.write_all(hdr.as_bytes()).await.unwrap();
        sock.write_all(c1).await.unwrap();
        sock.write_all(b"\r\n").await.unwrap();
        sock.flush().await.unwrap();

        // Wait until downstream Core has ALREADY finished reading the terminal response
        // (proving 0ms added latency!), then send `data: [DONE]\r\n\r\n` + `0\r\n\r\n`.
        let _ = done_ready_rx.await;
        let done_chunk = b"data: [DONE]\r\n\r\n";
        sock.write_all(format!("{:x}\r\n", done_chunk.len()).as_bytes())
            .await
            .unwrap();
        sock.write_all(done_chunk).await.unwrap();
        sock.write_all(b"\r\n0\r\n\r\n").await.unwrap();
        sock.flush().await.unwrap();

        // If the bridge drained `[DONE]` + `0\r\n\r\n` before dropping the socket,
        // the OS closes cleanly with TCP `FIN` (`Ok(0)`), NEVER `Err(ConnectionReset)`!
        let mut close_probe = [0u8; 16];
        tokio::time::timeout(
            std::time::Duration::from_secs(2),
            sock.read(&mut close_probe),
        )
        .await
        .expect("upstream socket close timed out")
    });

    let token = "test-secret-bridge-token-0123456789";
    let bridge_addr = spawn_test_bridge(token).await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();
    let spec = HttpRequestSpec {
        method: "POST".into(),
        url: format!("http://{up_addr}/backend-api/codex/responses"),
        headers: vec![("content-type".into(), "application/json".into())],
        allow_private: true,
        from_bridge: true,
        ..Default::default()
    };
    let resp = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, token)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap()),
        )
        .body(r#"{"model":"gpt-6","stream":true,"input":[]}"#)
        .send()
        .await
        .unwrap();
    assert_eq!(resp.status(), StatusCode::OK);
    let body_text = resp.text().await.unwrap();
    assert!(body_text.contains("response.completed"));
    assert!(!body_text.contains("[DONE]"));

    // Signal upstream to emit `[DONE]` + `0\r\n\r\n` AFTER downstream already completed!
    let _ = done_ready_tx.send(());
    let close_read = server_outcome.await.unwrap();
    assert_eq!(
        close_read.expect("upstream saw TCP RST instead of clean FIN"),
        0,
        "expected clean TCP FIN (EOF = 0 bytes) after draining [DONE]"
    );
}

#[test]
fn build_bridge_request_spec_backfills_acct_scope_and_marks_unauthenticated_flows_ephemeral() {
    // 1. Missing cookie_scope + obs_ctx.account_id > 0 -> backfills `acct:<id>`, not ephemeral.
    let (s1, obs1) = build_bridge_request_spec(
        HttpRequestSpec {
            method: "GET".into(),
            url: "https://chatgpt.com/backend-api/wham/usage".into(),
            headers: vec![(
                "x-sub2api-codex-obs-ctx".into(),
                r#"{"account_id":73,"proxy_fp":"direct"}"#.into(),
            )],
            ..Default::default()
        },
        true,
    );
    assert!(s1.from_bridge);
    assert_eq!(obs1.account_id, 73);
    assert_eq!(s1.cookie_scope.as_deref(), Some("acct:73"));
    assert!(!s1.ephemeral);
    assert!(s1.headers.is_empty());

    // 2. Unauthenticated OAuth / device-code flow (no cookie_scope, account_id <= 0, no authorization)
    // -> forces `spec.ephemeral = true` so shared `"default"` scope never pools across callers.
    let (s2, obs2) = build_bridge_request_spec(
        HttpRequestSpec {
            method: "POST".into(),
            url: "https://auth.openai.com/api/accounts/deviceauth/usercode".into(),
            headers: vec![("content-type".into(), "application/json".into())],
            cookie_scope: Some("   ".into()),
            ..Default::default()
        },
        true,
    );
    assert_eq!(obs2.account_id, 0);
    assert!(s2.ephemeral);

    // 3. No cookie_scope, account_id <= 0, WITH Authorization header -> not forced ephemeral.
    let (s3, _) = build_bridge_request_spec(
        HttpRequestSpec {
            method: "GET".into(),
            url: "https://chatgpt.com/backend-api/wham/usage".into(),
            headers: vec![("Authorization".into(), "Bearer tok-123".into())],
            ..Default::default()
        },
        true,
    );
    assert!(!s3.ephemeral);

    // 4. Explicit cookie_scope is preserved untouched.
    let (s4, obs4) = build_bridge_request_spec(
        HttpRequestSpec {
            method: "GET".into(),
            url: "https://chatgpt.com/backend-api/wham/usage".into(),
            cookie_scope: Some("account:88".into()),
            ..Default::default()
        },
        true,
    );
    assert_eq!(s4.cookie_scope.as_deref(), Some("account:88"));
    assert_eq!(obs4.account_id, 88);
    assert!(!s4.ephemeral);
}

#[tokio::test]
async fn ws_pending_key_propagates_across_101_rejected_and_capacity_handshake_observations() {
    use futures_util::SinkExt;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let token = "test-secret-bridge-token-0123456789";
    let (tap_sink, mut tap_rx) = wire_tap::WireTap::with_channel(32);
    let addr = spawn_test_bridge_with(BridgeState::new(
        token.to_string(),
        CodexHttpPool::new_bridge(),
        tap_sink,
    ))
    .await;

    // 1. Capacity refusal (`x-sub2api-codex-ws-max-conns: -1`) WITH `ws_pending_key`
    // and WITHOUT `thread_id`/`turn_id` MUST still emit `turn_done` carrying `ws_pending_key`!
    let cap_spec = HttpRequestSpec {
        method: "GET".into(),
        url: "ws://127.0.0.1:9/backend-api/codex/responses".into(),
        headers: vec![
            ("x-sub2api-codex-ws-max-conns".into(), "-1".into()),
            (
                "x-sub2api-codex-obs-ctx".into(),
                r#"{"account_id":42,"proxy_fp":"direct","ws_pending_key":"wspk-cap-1"}"#.into(),
            ),
        ],
        allow_private: true,
        ..Default::default()
    };
    let mut req_cap = format!("ws://{addr}/ws").into_client_request().unwrap();
    req_cap
        .headers_mut()
        .insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
    req_cap.headers_mut().insert(
        HEADER_BRIDGE_META,
        HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&cap_spec).unwrap()))
            .unwrap(),
    );
    assert!(tokio_tungstenite::connect_async(req_cap).await.is_err());
    let cap_ev: serde_json::Value = {
        let raw = tap_rx
            .try_recv()
            .expect("capacity turn_done with ws_pending_key");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(cap_ev["kind"], "turn_done");
    assert_eq!(cap_ev["ws_pending_key"], "wspk-cap-1");
    assert_eq!(cap_ev["error_code"], "ws_local_capacity");

    // 2. Non-101 handshake rejection (429) and 101 upgrade both carry exact `ws_pending_key`,
    // while post-handshake WS frames do NOT repeat `ws_pending_key`.
    let up = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = up.local_addr().unwrap();
    tokio::spawn(async move {
        // Connection 1 -> 429 Too Many Requests
        let (mut s1, _) = up.accept().await.unwrap();
        let mut buf = [0u8; 2048];
        let _ = s1.read(&mut buf).await;
        s1.write_all(
            b"HTTP/1.1 429 Too Many Requests\r\nContent-Type: application/json\r\nContent-Length: 31\r\n\r\n{\"error\":{\"code\":\"rate_limit\"}}",
        )
        .await
        .unwrap();

        // Connection 2 -> 101 Switching Protocols + one completed turn
        let (s2, _) = up.accept().await.unwrap();
        let mut ws = tokio_tungstenite::accept_async(s2).await.unwrap();
        if let Some(Ok(_)) = ws.next().await {
            ws.send(tungstenite::Message::text(
                r#"{"type":"response.completed","response":{"id":"resp_pk_1","usage":{"input_tokens":2,"output_tokens":1,"total_tokens":3}}}"#,
            ))
            .await
            .unwrap();
        }
    });

    // 2a. 429 rejected handshake
    let rej_spec = HttpRequestSpec {
        method: "GET".into(),
        url: format!("ws://{up_addr}/backend-api/codex/responses"),
        headers: vec![(
            "x-sub2api-codex-obs-ctx".into(),
            r#"{"account_id":42,"proxy_fp":"direct","thread_id":"th-pk","turn_id":"tu-pk-429","ws_pending_key":"wspk-429"}"#.into(),
        )],
        allow_private: true,
        ..Default::default()
    };
    let mut req_rej = format!("ws://{addr}/ws").into_client_request().unwrap();
    req_rej
        .headers_mut()
        .insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
    req_rej.headers_mut().insert(
        HEADER_BRIDGE_META,
        HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&rej_spec).unwrap()))
            .unwrap(),
    );
    assert!(tokio_tungstenite::connect_async(req_rej).await.is_err());
    let rej_hdr: serde_json::Value = {
        let raw = tap_rx.try_recv().expect("429 headers");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(rej_hdr["kind"], "headers");
    assert_eq!(rej_hdr["status"], 429);
    assert_eq!(rej_hdr["ws_pending_key"], "wspk-429");
    assert!(rej_hdr.get("ws_conn_id").is_none());

    let rej_done: serde_json::Value = {
        let raw = tap_rx.try_recv().expect("429 turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(rej_done["kind"], "turn_done");
    assert_eq!(rej_done["ws_pending_key"], "wspk-429");
    assert!(rej_done.get("ws_conn_id").is_none());

    // 2b. 101 upgraded handshake + turn
    let ok_spec = HttpRequestSpec {
        method: "GET".into(),
        url: format!("ws://{up_addr}/backend-api/codex/responses"),
        headers: vec![(
            "x-sub2api-codex-obs-ctx".into(),
            r#"{"account_id":42,"proxy_fp":"direct","thread_id":"th-pk","turn_id":"tu-pk-101","ws_pending_key":"wspk-101"}"#.into(),
        )],
        allow_private: true,
        ..Default::default()
    };
    let mut req_ok = format!("ws://{addr}/ws").into_client_request().unwrap();
    req_ok
        .headers_mut()
        .insert(HEADER_BRIDGE_TOKEN, HeaderValue::from_static(token));
    req_ok.headers_mut().insert(
        HEADER_BRIDGE_META,
        HeaderValue::from_str(&URL_SAFE_NO_PAD.encode(serde_json::to_vec(&ok_spec).unwrap()))
            .unwrap(),
    );
    let (mut client_ws, _) = tokio_tungstenite::connect_async(req_ok).await.unwrap();
    let ok_hdr: serde_json::Value = {
        let raw = tap_rx.recv().await.expect("101 headers");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(ok_hdr["kind"], "headers");
    assert_eq!(ok_hdr["status"], 101);
    assert_eq!(ok_hdr["ws_pending_key"], "wspk-101");
    assert!(ok_hdr["ws_conn_id"].as_str().unwrap().starts_with("wsc-"));

    client_ws
        .send(tungstenite::Message::text(
            r#"{"type":"response.create","model":"gpt-6","input":[]}"#,
        ))
        .await
        .unwrap();
    let _ = client_ws.next().await;
    let turn_done: serde_json::Value = {
        let raw = tap_rx.recv().await.expect("ws turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(turn_done["kind"], "turn_done");
    assert_eq!(turn_done["ws_conn_id"], ok_hdr["ws_conn_id"]);
    assert!(
        turn_done.get("ws_pending_key").is_none(),
        "post-101 turn_done must not repeat handshake ws_pending_key: {turn_done}"
    );
}

#[tokio::test]
async fn bridge_http_turn_clients_commit_only_on_clean_sse_and_strip_tls_profile_header() {
    use std::sync::atomic::{AtomicUsize, Ordering};
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = listener.local_addr().unwrap();
    let accepted = Arc::new(AtomicUsize::new(0));
    let accepted_srv = accepted.clone();
    let req_seq = Arc::new(AtomicUsize::new(0));
    let req_seq_srv = req_seq.clone();
    let leaked_sub2api = Arc::new(AtomicUsize::new(0));
    let leaked_srv = leaked_sub2api.clone();

    // Sequence of upstream SSE responses across keep-alive / reconnected TCP sockets:
    // 1. Clean `response.completed` -> commits turn client!
    // 2. Clean `response.incomplete` (reusing socket #1) -> commits turn client!
    // 3. Bare `data: [DONE]` (reusing socket #1) -> no terminal object, drops turn client!
    // 4. Next request on same turn_id MUST open fresh socket #2 (ends without a terminal event -> drops turn client)!
    // 5. Next request on same turn_id MUST open fresh socket #3 (`response.failed` -> drops turn client)!
    // 6. Next request on same turn_id MUST open fresh socket #4 (clean `response.completed`)!
    tokio::spawn(async move {
        while let Ok((mut sock, _)) = listener.accept().await {
            accepted_srv.fetch_add(1, Ordering::SeqCst);
            let seq_conn = req_seq_srv.clone();
            let leak_conn = leaked_srv.clone();
            tokio::spawn(async move {
                let mut buf = Vec::new();
                let mut tmp = [0u8; 4096];
                loop {
                    let head_end = loop {
                        if let Some(p) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
                            break Some(p + 4);
                        }
                        match sock.read(&mut tmp).await {
                            Ok(0) | Err(_) => break None,
                            Ok(n) => buf.extend_from_slice(&tmp[..n]),
                        }
                    };
                    let Some(head_end) = head_end else {
                        break;
                    };
                    let head = String::from_utf8_lossy(&buf[..head_end]).to_ascii_lowercase();
                    if head.contains("x-sub2api-") {
                        leak_conn.fetch_add(1, Ordering::SeqCst);
                    }
                    let len: usize = head
                        .lines()
                        .find_map(|l| l.strip_prefix("content-length:")?.trim().parse().ok())
                        .unwrap_or(0);
                    while buf.len() < head_end + len {
                        match sock.read(&mut tmp).await {
                            Ok(0) | Err(_) => return,
                            Ok(n) => buf.extend_from_slice(&tmp[..n]),
                        }
                    }
                    buf.drain(..head_end + len);

                    let step = seq_conn.fetch_add(1, Ordering::SeqCst) + 1;
                    match step {
                        1 | 6 => {
                            let sse = b"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\"}}\n\n";
                            let resp = format!(
                                "HTTP/1.1 200 OK\r\ncontent-type: text/event-stream\r\ncontent-length: {}\r\n\r\n",
                                sse.len()
                            );
                            let _ = sock.write_all(resp.as_bytes()).await;
                            let _ = sock.write_all(sse).await;
                        }
                        2 => {
                            let sse = b"data: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"r2\"}}\n\n";
                            let resp = format!(
                                "HTTP/1.1 200 OK\r\ncontent-type: text/event-stream\r\ncontent-length: {}\r\n\r\n",
                                sse.len()
                            );
                            let _ = sock.write_all(resp.as_bytes()).await;
                            let _ = sock.write_all(sse).await;
                        }
                        3 => {
                            let sse = b"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\ndata: [DONE]\n\n";
                            let resp = format!(
                                "HTTP/1.1 200 OK\r\ncontent-type: text/event-stream\r\ncontent-length: {}\r\n\r\n",
                                sse.len()
                            );
                            let _ = sock.write_all(resp.as_bytes()).await;
                            let _ = sock.write_all(sse).await;
                        }
                        4 => {
                            let partial = b"data: {\"type\":\"response.output_text.delta\",\"delta\":\"cut\"}\n\n";
                            let resp = format!(
                                "HTTP/1.1 200 OK\r\ncontent-type: text/event-stream\r\ncontent-length: {}\r\n\r\n",
                                partial.len()
                            );
                            let _ = sock.write_all(resp.as_bytes()).await;
                            let _ = sock.write_all(partial).await;
                        }
                        5 => {
                            let failed = b"data: {\"type\":\"response.failed\",\"response\":{\"id\":\"r5\"}}\n\n";
                            let resp = format!(
                                "HTTP/1.1 200 OK\r\ncontent-type: text/event-stream\r\ncontent-length: {}\r\n\r\n",
                                failed.len()
                            );
                            let _ = sock.write_all(resp.as_bytes()).await;
                            let _ = sock.write_all(failed).await;
                        }
                        _ => break,
                    }
                }
            });
        }
    });

    let token = "bridge-turn-gate-token-0123456789";
    let bridge_addr = spawn_test_bridge(token).await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();
    let spec = HttpRequestSpec {
        method: "POST".into(),
        url: format!("http://{up_addr}/backend-api/codex/responses"),
        headers: vec![
            ("content-type".into(), "application/json".into()),
            ("x-sub2api-codex-tls-profile".into(), "rustls".into()),
            (
                "x-codex-turn-metadata".into(),
                r#"{"turn_id":"turn-gated-1","request_kind":"turn"}"#.into(),
            ),
        ],
        allow_private: true,
        cookie_scope: Some("account:501".into()),
        ..Default::default()
    };
    let meta_b64 = URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap());

    for expected_conns in [1usize, 1, 1, 2, 3, 4] {
        let resp = client
            .post(format!("http://{bridge_addr}/http"))
            .header(HEADER_BRIDGE_TOKEN, token)
            .header(HEADER_BRIDGE_META, &meta_b64)
            .body(r#"{"model":"gpt-6","stream":true,"input":[]}"#)
            .send()
            .await
            .unwrap();
        assert_eq!(resp.status(), StatusCode::OK);
        let _ = resp.bytes().await.unwrap();
        assert_eq!(accepted.load(Ordering::SeqCst), expected_conns);
    }
    assert_eq!(
        leaked_sub2api.load(Ordering::SeqCst),
        0,
        "x-sub2api-codex-tls-profile must never reach upstream"
    );
}

#[tokio::test]
async fn bridge_frames_codex_images_json_as_sse_and_passes_errors_through() {
    use std::sync::atomic::{AtomicUsize, Ordering};
    use std::sync::Arc;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let up_listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = up_listener.local_addr().unwrap();
    let leaked_sub2api = Arc::new(AtomicUsize::new(0));
    let leaked_cl = Arc::clone(&leaked_sub2api);
    let call_idx = Arc::new(AtomicUsize::new(0));
    let call_idx_cl = Arc::clone(&call_idx);

    tokio::spawn(async move {
        while let Ok((mut sock, _)) = up_listener.accept().await {
            let leaked = Arc::clone(&leaked_cl);
            let idx = call_idx_cl.fetch_add(1, Ordering::SeqCst);
            tokio::spawn(async move {
                let mut buf = Vec::new();
                let mut tmp = [0u8; 4096];
                while let Ok(n) = sock.read(&mut tmp).await {
                    if n == 0 {
                        return;
                    }
                    buf.extend_from_slice(&tmp[..n]);
                    if buf.windows(4).any(|w| w == b"\r\n\r\n") {
                        break;
                    }
                }
                let head_str = String::from_utf8_lossy(&buf).to_ascii_lowercase();
                if head_str.contains("x-sub2api-") {
                    leaked.fetch_add(1, Ordering::SeqCst);
                }
                let (status_line, body): (&str, &[u8]) = match idx {
                    0 => (
                        "HTTP/1.1 200 OK",
                        br#"{"created":1778832973,"background":"opaque","data":[{"b64_json":"aW1nLTE=","revised_prompt":"refined"},{"b64_json":"aW1nLTI="}],"output_format":"png","quality":"low","size":"1024x1024","usage":{"input_tokens":1474,"input_tokens_details":{"image_tokens":1457,"text_tokens":17},"output_tokens":1372,"output_tokens_details":{"image_tokens":1372,"text_tokens":0},"total_tokens":2846}}"#,
                    ),
                    1 => (
                        "HTTP/1.1 429 Too Many Requests",
                        br#"{"error":{"message":"Image rate limit","type":"usage_limit_reached"}}"#,
                    ),
                    _ => (
                        "HTTP/1.1 200 OK",
                        br#"{"created":1778832974,"data":[],"usage":{"input_tokens":52,"output_tokens":0,"total_tokens":52}}"#,
                    ),
                };
                let resp = format!(
                    "{status_line}\r\ncontent-type: application/json\r\ncontent-length: {}\r\n\r\n",
                    body.len()
                );
                let _ = sock.write_all(resp.as_bytes()).await;
                let _ = sock.write_all(body).await;
            });
        }
    });

    let token = "bridge-img-sse-token-0123456789";
    let bridge_addr = spawn_test_bridge(token).await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();
    let spec = HttpRequestSpec {
        method: "POST".into(),
        url: format!("http://{up_addr}/backend-api/codex/images/edits"),
        headers: vec![
            ("content-type".into(), "application/json".into()),
            (
                "x-sub2api-codex-image-stream".into(),
                "image_edit.completed".into(),
            ),
        ],
        allow_private: true,
        cookie_scope: Some("account:602".into()),
        ..Default::default()
    };
    let meta_b64 = URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap());

    // 1. 200 OK JSON -> converted to 200 text/event-stream SSE with two image_edit.completed events.
    let resp_ok = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, token)
        .header(HEADER_BRIDGE_META, &meta_b64)
        .body(r#"{"model":"gpt-image-2","prompt":"add a hat","images":[]}"#)
        .send()
        .await
        .unwrap();
    assert_eq!(resp_ok.status(), StatusCode::OK);
    let meta_raw = URL_SAFE_NO_PAD
        .decode(resp_ok.headers()[HEADER_BRIDGE_RESP].to_str().unwrap())
        .unwrap();
    let resp_meta: crate::http_client::HttpResponseMeta =
        serde_json::from_slice(&meta_raw).unwrap();
    assert_eq!(resp_meta.status, 200);
    assert!(resp_meta
        .headers
        .iter()
        .any(|(k, v)| k.eq_ignore_ascii_case("content-type") && v == "text/event-stream"));
    let sse_text = String::from_utf8(resp_ok.bytes().await.unwrap().to_vec()).unwrap();
    assert_eq!(sse_text.matches("event: image_edit.completed\n").count(), 2);
    assert!(sse_text.contains(r#""b64_json":"aW1nLTE=""#));
    assert!(sse_text.contains(r#""revised_prompt":"refined""#));
    assert!(sse_text.contains(r#""b64_json":"aW1nLTI=""#));
    assert_eq!(sse_text.matches(r#""usage":"#).count(), 1);
    assert!(sse_text.contains(r#""input_tokens":1474"#));

    // 2. 429 error -> passed straight through as 429 application/json without SSE framing.
    let resp_err = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, token)
        .header(HEADER_BRIDGE_META, &meta_b64)
        .body(r#"{"model":"gpt-image-2","prompt":"add a hat","images":[]}"#)
        .send()
        .await
        .unwrap();
    assert_eq!(resp_err.status(), StatusCode::OK);
    let err_meta_raw = URL_SAFE_NO_PAD
        .decode(resp_err.headers()[HEADER_BRIDGE_RESP].to_str().unwrap())
        .unwrap();
    let err_meta: crate::http_client::HttpResponseMeta =
        serde_json::from_slice(&err_meta_raw).unwrap();
    assert_eq!(err_meta.status, 429);
    let err_body = String::from_utf8(resp_err.bytes().await.unwrap().to_vec()).unwrap();
    assert!(err_body.contains("Image rate limit"));

    // 3. 200 OK with empty `data: []` and top-level `usage` -> SSE `error` event preserves `usage`.
    let resp_empty = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, token)
        .header(HEADER_BRIDGE_META, &meta_b64)
        .body(r#"{"model":"gpt-image-2","prompt":"refused","images":[]}"#)
        .send()
        .await
        .unwrap();
    assert_eq!(resp_empty.status(), StatusCode::OK);
    let empty_sse = String::from_utf8(resp_empty.bytes().await.unwrap().to_vec()).unwrap();
    assert!(empty_sse.starts_with("event: error\ndata: "));
    let empty_json_str = empty_sse
        .strip_prefix("event: error\ndata: ")
        .unwrap()
        .trim();
    let empty_ev: serde_json::Value = serde_json::from_str(empty_json_str).unwrap();
    assert_eq!(empty_ev["type"], "error");
    assert_eq!(
        empty_ev["error"]["message"],
        "the model finished without an image"
    );
    assert_eq!(empty_ev["usage"]["input_tokens"], 52);
    assert_eq!(empty_ev["usage"]["total_tokens"], 52);

    assert_eq!(
        leaked_sub2api.load(Ordering::SeqCst),
        0,
        "x-sub2api-codex-image-stream must never reach upstream"
    );
}

#[tokio::test]
async fn premature_sse_eof_marks_turn_done_failed_without_affecting_json_and_ws_conn_id_has_boot_hex(
) {
    use std::sync::atomic::{AtomicUsize, Ordering};

    // 1. Verify ws_conn_id uses `wsc-<16-char boot hex>-<seq>` and is monotonic within a process.
    let id1 = proxy::next_ws_conn_id();
    let id2 = proxy::next_ws_conn_id();
    let parts1: Vec<&str> = id1.split('-').collect();
    let parts2: Vec<&str> = id2.split('-').collect();
    assert_eq!(parts1.len(), 3, "unexpected ws_conn_id format: {id1}");
    assert_eq!(parts2.len(), 3, "unexpected ws_conn_id format: {id2}");
    assert_eq!(parts1[0], "wsc");
    assert_eq!(parts1[1], proxy::ws_boot_hex());
    assert_eq!(parts1[1], parts2[1]);
    assert_eq!(parts1[1].len(), 16);
    assert!(parts1[1].chars().all(|c| c.is_ascii_hexdigit()));
    let seq1: u64 = parts1[2].parse().unwrap();
    let seq2: u64 = parts2[2].parse().unwrap();
    assert!(seq2 > seq1, "{id1} vs {id2}");

    // 2. Verify premature HTTP SSE EOF marks turn_done as "failed" (not "interrupted"),
    //    while non-SSE JSON responses remain unaffected.
    let req_idx = Arc::new(AtomicUsize::new(0));
    let req_idx_srv = req_idx.clone();
    let up_listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = up_listener.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((tcp, _)) = up_listener.accept().await {
            let idx_ref = req_idx_srv.clone();
            tokio::spawn(async move {
                let io = TokioIo::new(tcp);
                let svc = service_fn(move |_req: Request<Incoming>| {
                    let n = idx_ref.fetch_add(1, Ordering::SeqCst);
                    async move {
                        if n == 0 {
                            let mut r = Response::new(full_body(concat!(
                                "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_trunc_1\"}}\n\n",
                                "data: {\"type\":\"response.output_text.delta\",\"delta\":\"cut off early\"}\n\n"
                            )));
                            r.headers_mut().insert(
                                header::CONTENT_TYPE,
                                HeaderValue::from_static("text/event-stream"),
                            );
                            r.headers_mut().insert(
                                "x-codex-turn-state",
                                HeaderValue::from_static("ts-should-clear-on-fail"),
                            );
                            Ok::<_, Infallible>(r)
                        } else {
                            let mut r = Response::new(full_body(
                                r#"{"id":"resp_json_200","status":"completed","output":[]}"#,
                            ));
                            r.headers_mut().insert(
                                header::CONTENT_TYPE,
                                HeaderValue::from_static("application/json"),
                            );
                            Ok::<_, Infallible>(r)
                        }
                    }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(io, svc)
                    .await;
            });
        }
    });

    let token = "test-b4-premature-sse-token";
    let (tap, mut tap_rx) = wire_tap::WireTap::with_channel(32);
    let bridge_addr = spawn_test_bridge_with(BridgeState::new(
        token.to_string(),
        CodexHttpPool::new_bridge(),
        tap,
    ))
    .await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();

    let make_spec = |turn_id: &str| HttpRequestSpec {
        method: "POST".into(),
        url: format!("http://{up_addr}/backend-api/codex/responses"),
        headers: vec![
            ("content-type".into(), "application/json".into()),
            (
                "x-sub2api-codex-obs-ctx".into(),
                format!(
                    r#"{{"account_id":77,"proxy_fp":"direct","thread_id":"thr-b4","turn_id":"{turn_id}"}}"#
                ),
            ),
        ],
        allow_private: true,
        from_bridge: true,
        ..Default::default()
    };

    // Request 0: Premature SSE EOF without response.completed -> completed_status == "failed"!
    let meta0 = URL_SAFE_NO_PAD.encode(serde_json::to_vec(&make_spec("tu-sse-eof")).unwrap());
    let resp0 = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, token)
        .header(HEADER_BRIDGE_META, meta0)
        .body(r#"{"model":"gpt-5.3-codex","stream":true,"input":[]}"#)
        .send()
        .await
        .unwrap();
    let body0 = resp0.text().await.unwrap();
    assert!(body0.contains("cut off early"));

    let mut saw_trunc_done = None;
    while let Ok(line) = tap_rx.try_recv() {
        let ev: serde_json::Value = serde_json::from_slice(&line[..line.len() - 1]).unwrap();
        if ev["kind"] == "turn_done" && ev["turn_id"] == "tu-sse-eof" {
            saw_trunc_done = Some(ev);
        }
    }
    let trunc_done = saw_trunc_done.expect("turn_done for premature SSE EOF");
    assert_eq!(trunc_done["completed_status"], "failed", "{trunc_done}");
    assert!(trunc_done["turn_state"].is_null(), "{trunc_done}");

    // Request 1: Non-SSE application/json 200 response -> completed_status == "completed" (unaffected).
    let meta1 = URL_SAFE_NO_PAD.encode(serde_json::to_vec(&make_spec("tu-json-ok")).unwrap());
    let resp1 = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, token)
        .header(HEADER_BRIDGE_META, meta1)
        .body(r#"{"model":"gpt-5.3-codex","stream":false,"input":[]}"#)
        .send()
        .await
        .unwrap();
    let _ = resp1.text().await.unwrap();

    let mut saw_json_done = None;
    while let Ok(line) = tap_rx.try_recv() {
        let ev: serde_json::Value = serde_json::from_slice(&line[..line.len() - 1]).unwrap();
        if ev["kind"] == "turn_done" && ev["turn_id"] == "tu-json-ok" {
            saw_json_done = Some(ev);
        }
    }
    let json_done = saw_json_done.expect("turn_done for JSON response");
    assert_eq!(json_done["completed_status"], "completed", "{json_done}");
    assert_eq!(json_done["response_id"], "resp_json_200", "{json_done}");
}
