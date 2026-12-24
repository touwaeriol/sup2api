use std::io::Cursor;
use std::net::IpAddr;

use reqwest::dns::Resolve;

use super::*;

#[test]
fn compresses_codex_responses_post_when_uncompressed() {
    let spec = HttpRequestSpec {
        method: "POST".to_string(),
        url: "https://chatgpt.com/backend-api/codex/responses".to_string(),
        headers: vec![],
        proxy: None,
        follow_redirects: false,
        allow_private: false,
        allow_private_proxy: false,
        compress_zstd: true,
        cookie_scope: None,
        ephemeral: false,
        from_bridge: true,
    };
    let url = Url::parse(&spec.url).unwrap();
    let body =
        Bytes::from_static(br#"{"model":"gpt-6-sol","stream":true,"store":false,"input":[]}"#);
    assert!(should_compress_zstd(
        &spec,
        &Method::POST,
        &url,
        false,
        &body
    ));
    assert!(!should_compress_zstd(
        &spec,
        &Method::POST,
        &url,
        true,
        &body
    ));

    let mut bridge_json = spec.clone();
    bridge_json.compress_zstd = false;
    bridge_json.headers = vec![(
        "Content-Type".to_string(),
        "application/json; charset=utf-8".to_string(),
    )];
    assert!(should_compress_zstd(
        &bridge_json,
        &Method::POST,
        &url,
        false,
        &body
    ));

    let mut bridge_plain_text = bridge_json.clone();
    bridge_plain_text.headers = vec![("content-type".to_string(), "text/plain".to_string())];
    assert!(!should_compress_zstd(
        &bridge_plain_text,
        &Method::POST,
        &url,
        false,
        &body
    ));

    let mut bridge_no_ct = bridge_json.clone();
    bridge_no_ct.headers.clear();
    assert!(!should_compress_zstd(
        &bridge_no_ct,
        &Method::POST,
        &url,
        false,
        &body
    ));

    let other_url =
        Url::parse("https://chatgpt.com/backend-api/codex/analytics-events/events").unwrap();
    assert!(!should_compress_zstd(
        &bridge_json,
        &Method::POST,
        &other_url,
        false,
        &body
    ));

    let mut standalone = bridge_no_ct;
    standalone.from_bridge = false;
    assert!(should_compress_zstd(
        &standalone,
        &Method::POST,
        &url,
        false,
        &body
    ));
}

#[tokio::test]
async fn guarded_dns_resolver_separates_proxy_from_target_ssrf_and_handles_ipv6_brackets() {
    assert_eq!(
        extract_private_proxy_domain_host(Some("socks5://127.0.0.1:1080"), true),
        None
    );
    assert_eq!(
        extract_private_proxy_domain_host(Some("socks5://[::1]:1080"), true),
        None
    );
    assert_eq!(
        extract_private_proxy_domain_host(Some("http://Warp-Proxy.Internal.:8080"), true),
        Some("warp-proxy.internal".to_string())
    );
    assert_eq!(
        extract_private_proxy_domain_host(Some("http://warp-proxy.internal:8080"), false),
        None
    );

    let resolver = GuardedDnsResolver {
        allow_private_upstream: false,
        allowed_private_proxy_host: Some("localhost".to_string()),
    };

    let pub_v6: Vec<_> = resolver
        .resolve("[2606:4700:4700::1111]".parse().unwrap())
        .await
        .unwrap()
        .collect();
    assert_eq!(pub_v6.len(), 1);
    assert_eq!(
        pub_v6[0].ip(),
        "2606:4700:4700::1111".parse::<IpAddr>().unwrap()
    );

    assert!(resolver.resolve("[::1]".parse().unwrap()).await.is_err());

    assert!(resolver
        .resolve("localhost.".parse().unwrap())
        .await
        .is_ok());
    assert!(resolver
        .resolve("api.localhost".parse().unwrap())
        .await
        .is_err());

    let priv_resolver = GuardedDnsResolver {
        allow_private_upstream: true,
        allowed_private_proxy_host: None,
    };
    let loop_v6: Vec<_> = priv_resolver
        .resolve("[::1]".parse().unwrap())
        .await
        .unwrap()
        .collect();
    assert_eq!(loop_v6[0].ip(), "::1".parse::<IpAddr>().unwrap());
}

#[test]
fn preserves_socks5_and_socks5h_and_rejects_bad_proxy_schemes() {
    assert_eq!(
        normalize_proxy_url("socks5://user:pass@127.0.0.1:1080", false, true).unwrap(),
        "socks5://user:pass@127.0.0.1:1080"
    );
    assert_eq!(
        normalize_proxy_url("SOCKS5://[::1]:1080", false, true).unwrap(),
        "socks5://[::1]:1080"
    );
    assert_eq!(
        normalize_proxy_url("SOCKS5H://user:pass@127.0.0.1:1080", false, true).unwrap(),
        "socks5h://user:pass@127.0.0.1:1080"
    );
    assert!(normalize_proxy_url("socks5://127.0.0.1:1080", false, false).is_err());
    assert!(normalize_proxy_url("socks4://1.1.1.1:1080", true, true).is_err());
    assert!(normalize_proxy_url("ftp://1.1.1.1:21", true, true).is_err());
}

#[test]
fn response_headers_vec_strips_hop_by_hop_and_preserves_content_length() {
    let mut hm = HeaderMap::new();
    hm.insert(header::CONTENT_LENGTH, HeaderValue::from_static("42"));
    hm.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/json"),
    );
    for h in [
        "transfer-encoding",
        "connection",
        "keep-alive",
        "proxy-authenticate",
        "proxy-authorization",
        "te",
        "trailers",
        "upgrade",
    ] {
        hm.insert(
            HeaderName::from_bytes(h.as_bytes()).unwrap(),
            HeaderValue::from_static("drop"),
        );
    }
    let pairs = response_headers_vec(&hm);
    assert!(pairs
        .iter()
        .any(|(k, v)| k == "content-length" && v == "42"));
    assert!(pairs
        .iter()
        .any(|(k, v)| k == "content-type" && v == "application/json"));
    assert_eq!(pairs.len(), 2);
}

#[tokio::test]
async fn format_reqwest_error_prefixes_connect_failed_and_includes_source_chain() {
    let tmp_listener = std::net::TcpListener::bind("127.0.0.1:0").unwrap();
    let closed_addr = tmp_listener.local_addr().unwrap();
    drop(tmp_listener);

    let pool = CodexHttpPool::new();
    let spec = HttpRequestSpec {
        method: "GET".to_string(),
        url: format!("http://{closed_addr}/healthz"),
        allow_private: true,
        ..Default::default()
    };
    let err = pool.execute(&spec, Bytes::new()).await.unwrap_err();
    assert!(
        err.starts_with("connect failed: "),
        "expected 'connect failed: ' prefix, got: {err}"
    );
    assert!(
        err.matches(": ").count() >= 2,
        "expected causal chain in error, got: {err}"
    );
}

#[test]
fn codex_http_headers_follow_the_official_insertion_order() {
    let shuffled = [
        ("cookie", "__cf_bm=1"),
        ("user-agent", "codex_cli_rs/0.179.0"),
        ("thread-id", "th"),
        ("authorization", "Bearer t"),
        ("content-type", "application/json"),
        ("accept-encoding", "zstd,gzip"),
        ("x-codex-turn-state", "ts"),
        ("x-codex-installation-id", "inst-1"),
        ("originator", "codex_cli_rs"),
        ("session-id", "se"),
        ("x-custom", "1"),
        ("accept", "text/event-stream"),
        ("content-encoding", "zstd"),
        ("version", "0.179.0"),
        ("chatgpt-account-id", "acct"),
        ("x-client-request-id", "th"),
        ("x-codex-window-id", "th:0"),
        ("x-codex-turn-metadata", "{}"),
        ("x-codex-exclude", "tools,usage.attribution"),
        ("x-codex-beta-features", "remote_compaction_v2"),
        ("x-codex-routing-hint", "model=gpt-6"),
        ("x-codex-exclude-stream-fields", "delta.sequence_number"),
    ];
    let mut map = HeaderMap::new();
    for (k, v) in shuffled {
        map.append(HeaderName::from_static(k), HeaderValue::from_static(v));
    }
    let ordered = order_codex_http_headers(map);
    let names: Vec<&str> = ordered.keys().map(HeaderName::as_str).collect();
    assert_eq!(
        names,
        [
            "version",
            "x-codex-exclude-stream-fields",
            "x-codex-exclude",
            "x-codex-beta-features",
            "x-codex-turn-state",
            "x-codex-window-id",
            "x-codex-turn-metadata",
            "x-codex-routing-hint",
            "x-codex-installation-id",
            "x-client-request-id",
            "session-id",
            "thread-id",
            "x-custom",
            "accept",
            "content-encoding",
            "content-type",
            "authorization",
            "chatgpt-account-id",
            "originator",
            "user-agent",
            "accept-encoding",
            "cookie",
        ]
    );
}

async fn capture_one_request(
    spec_headers: Vec<(String, String)>,
    body: Vec<u8>,
    compress_zstd: bool,
) -> (Vec<String>, String, Vec<u8>) {
    capture_request(
        "POST",
        "/backend-api/codex/responses",
        spec_headers,
        body,
        compress_zstd,
    )
    .await
}

async fn capture_request(
    method: &str,
    path: &str,
    spec_headers: Vec<(String, String)>,
    body: Vec<u8>,
    compress_zstd: bool,
) -> (Vec<String>, String, Vec<u8>) {
    use tokio::io::{AsyncReadExt, AsyncWriteExt};
    let l = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = l.local_addr().unwrap();
    let server = tokio::spawn(async move {
        let (mut s, _) = l.accept().await.unwrap();
        let mut buf = Vec::new();
        let mut chunk = [0u8; 4096];
        let head_end = loop {
            let n = s.read(&mut chunk).await.unwrap();
            buf.extend_from_slice(&chunk[..n]);
            if let Some(p) = buf.windows(4).position(|w| w == b"\r\n\r\n") {
                break p + 4;
            }
        };
        let head = String::from_utf8(buf[..head_end].to_vec()).unwrap();
        let len: usize = head
            .lines()
            .find_map(|l| l.strip_prefix("content-length: "))
            .map_or(0, |v| v.trim().parse().unwrap());
        while buf.len() < head_end + len {
            let n = s.read(&mut chunk).await.unwrap();
            buf.extend_from_slice(&chunk[..n]);
        }
        s.write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 0\r\n\r\n")
            .await
            .unwrap();
        (head, buf[head_end..head_end + len].to_vec())
    });
    let spec = HttpRequestSpec {
        method: method.into(),
        url: format!("http://{addr}{path}"),
        headers: spec_headers,
        allow_private: true,
        compress_zstd,
        from_bridge: true,
        ..HttpRequestSpec::default()
    };
    let pool = CodexHttpPool::new();
    let resp = pool.execute(&spec, Bytes::from(body)).await.unwrap();
    assert_eq!(resp.status(), 200);
    let (head, body) = server.await.unwrap();
    let names = head
        .lines()
        .skip(1)
        .filter(|l| !l.is_empty())
        .map(|l| l.split(':').next().unwrap().to_string())
        .collect();
    (names, head, body)
}

#[tokio::test]
async fn bridge_passes_precompressed_zstd_zero_copy_and_compresses_plain_when_requested() {
    let plain = br#"{"model":"gpt-6","stream":true,"input":[{"type":"message","role":"user","content":[{"type":"input_text","text":"hello hello hello hello"}]}]}"#.to_vec();
    let mut enc = zstd::stream::Encoder::new(Vec::new(), 19).unwrap();
    enc.include_checksum(true).unwrap();
    std::io::Write::write_all(&mut enc, &plain).unwrap();
    let precompressed = enc.finish().unwrap();
    let official = zstd::stream::encode_all(Cursor::new(&plain), 3).unwrap();
    assert_ne!(precompressed, official);

    let headers = vec![
        ("authorization".to_string(), "Bearer t".to_string()),
        ("content-encoding".to_string(), "zstd".to_string()),
        ("content-type".to_string(), "application/json".to_string()),
        ("accept-encoding".to_string(), "gzip, zstd".to_string()),
        ("thread-id".to_string(), "th".to_string()),
        ("version".to_string(), "0.179.0".to_string()),
        (
            "x-sub2api-codex-obs-ctx".to_string(),
            r#"{"account_id":42,"proxy_fp":"direct"}"#.to_string(),
        ),
        ("X-Sub2Api-Custom-Internal".to_string(), "drop".to_string()),
        ("cookie".to_string(), "__cf_bm=a".to_string()),
        ("cookie".to_string(), "__oailb=b".to_string()),
    ];
    let (names, head, body) = capture_one_request(headers, precompressed.clone(), false).await;
    assert_eq!(
        body, precompressed,
        "pre-compressed zstd body must be sent zero-copy"
    );
    assert!(
        !head.to_ascii_lowercase().contains("x-sub2api-"),
        "x-sub2api-* headers must never leak upstream: {head}"
    );
    assert!(
        head.contains("\r\ncookie: __cf_bm=a; __oailb=b\r\n"),
        "multiple cookie headers must be merged into one at the end: {head}"
    );
    assert!(
        head.contains("\r\naccept-encoding: gzip, zstd\r\n"),
        "{head}"
    );
    assert!(head.contains("\r\ncontent-encoding: zstd\r\n"));
    let pos = |n: &str| names.iter().position(|x| x == n).unwrap();
    assert!(pos("version") < pos("thread-id"));
    assert!(pos("thread-id") < pos("content-encoding"));
    assert!(pos("content-encoding") < pos("content-type"));
    assert!(pos("content-type") < pos("authorization"));
    assert!(pos("authorization") < pos("accept-encoding"));
    assert!(pos("accept-encoding") < pos("cookie"));

    let headers = vec![("thread-id".to_string(), "th".to_string())];
    let (_, head, body) = capture_one_request(headers, plain.clone(), true).await;
    assert_eq!(body, official);
    assert!(
        head.contains("\r\naccept-encoding: zstd,gzip\r\n"),
        "{head}"
    );

    let with_cm = br#"{"model":"gpt-6","stream":true,"input":[],"client_metadata":{"a":"1","b":"2","__sub2api_obs_ctx":"{\"turn_id\":\"t1\"}"}}"#.to_vec();
    let (_, head_cm, body_cm) = capture_one_request(
        vec![("content-type".to_string(), "application/json".to_string())],
        with_cm,
        false,
    )
    .await;
    assert!(
        head_cm.contains("\r\ncontent-encoding: zstd\r\n"),
        "{head_cm}"
    );
    let decoded_cm = zstd::stream::decode_all(Cursor::new(&body_cm)).unwrap();
    let parsed_cm: serde_json::Value = serde_json::from_slice(&decoded_cm).unwrap();
    assert_eq!(parsed_cm["client_metadata"]["a"], "1");
    assert_eq!(parsed_cm["client_metadata"]["b"], "2");
    assert!(parsed_cm["client_metadata"]
        .get("__sub2api_obs_ctx")
        .is_none());
}

#[tokio::test]
async fn analytics_models_otlp_and_statsig_endpoints_match_official_wire_fingerprints() {
    let analytics_shuffled = vec![
        ("cookie".into(), "__cf_bm=bm1".into()),
        ("accept".into(), "*/*".into()),
        ("chatgpt-account-id".into(), "acct-1".into()),
        ("authorization".into(), "Bearer tok".into()),
        ("content-type".into(), "application/json".into()),
        ("x-openai-product-sku".into(), "codex".into()),
        ("user-agent".into(), "codex-tui/0.179.0".into()),
        ("originator".into(), "codex-tui".into()),
        ("x-openai-fedramp".into(), "true".into()),
        ("x-openai-internal-codex-residency".into(), "us".into()),
        (
            "x-sub2api-codex-obs-ctx".into(),
            r#"{"account_id":1}"#.into(),
        ),
        ("x-claude-code-session-id".into(), "must-strip".into()),
        ("anthropic-beta".into(), "must-strip".into()),
        ("x-stainless-os".into(), "must-strip".into()),
        ("x-goog-api-client".into(), "must-strip".into()),
    ];
    let (names, head, body) = capture_request(
        "POST",
        "/backend-api/codex/analytics-events/events",
        analytics_shuffled,
        br#"{"events":[]}"#.to_vec(),
        false,
    )
    .await;
    assert_eq!(body, br#"{"events":[]}"#);
    assert!(!head.to_ascii_lowercase().contains("x-sub2api-"));
    assert!(!head.to_ascii_lowercase().contains("x-claude-"));
    assert!(!head.to_ascii_lowercase().contains("anthropic-"));
    assert!(!head.to_ascii_lowercase().contains("x-stainless-"));
    assert!(!head.to_ascii_lowercase().contains("x-goog-"));
    assert_eq!(
        names,
        [
            "authorization",
            "chatgpt-account-id",
            "x-openai-fedramp",
            "content-type",
            "x-openai-product-sku",
            "originator",
            "user-agent",
            "x-openai-internal-codex-residency",
            "accept",
            "accept-encoding",
            "cookie",
            "host",
            "content-length",
        ],
        "{head}"
    );

    let models_shuffled = vec![
        ("cookie".into(), "__cf_bm=bm1".into()),
        ("accept".into(), "*/*".into()),
        ("user-agent".into(), "codex-tui/0.179.0".into()),
        ("originator".into(), "codex-tui".into()),
        ("chatgpt-account-id".into(), "acct-1".into()),
        ("authorization".into(), "Bearer tok".into()),
        ("x-sub2api-any".into(), "secret".into()),
    ];
    let (names, head, _) = capture_request(
        "GET",
        "/backend-api/codex/models?client_version=0.179.0",
        models_shuffled,
        Vec::new(),
        false,
    )
    .await;
    assert!(!head.to_ascii_lowercase().contains("version:"));
    assert!(!head.to_ascii_lowercase().contains("x-sub2api-"));
    assert_eq!(
        names,
        [
            "authorization",
            "chatgpt-account-id",
            "originator",
            "user-agent",
            "accept",
            "accept-encoding",
            "cookie",
            "host",
        ],
        "{head}"
    );

    let otlp_plain = br#"{"resourceMetrics":[{"scopeMetrics":[]}]}"#.to_vec();
    let expected_otlp_zstd = zstd::bulk::compress(&otlp_plain, 0).unwrap();
    let streaming_zstd = zstd::stream::encode_all(Cursor::new(&otlp_plain), 3).unwrap();
    assert_eq!(streaming_zstd[4], 0x00);
    assert_ne!(
        expected_otlp_zstd[4] & 0x20,
        0,
        "zstd::bulk::compress must set Single_Segment_Flag"
    );
    let otlp_shuffled = vec![
        ("accept".into(), "*/*".into()),
        ("user-agent".into(), "OTel-OTLP-Exporter-Rust/0.31.0".into()),
        ("content-type".into(), "application/json".into()),
        ("statsig-api-key".into(), "client-key".into()),
        ("content-length".into(), "99999".into()),
        ("X-SUB2API-INTERNAL".into(), "never".into()),
    ];
    let (names, head, body) =
        capture_request("POST", "/otlp/v1/metrics", otlp_shuffled, otlp_plain, false).await;
    assert_eq!(body, expected_otlp_zstd);
    assert_eq!(body[4], expected_otlp_zstd[4]);
    assert_ne!(body[4], 0x00);
    assert!(!head.to_ascii_lowercase().contains("x-sub2api-"));
    assert!(
        !head.contains("99999"),
        "stale content-length must be stripped: {head}"
    );
    assert_eq!(
        names,
        [
            "statsig-api-key",
            "content-encoding",
            "content-type",
            "user-agent",
            "accept",
            "accept-encoding",
            "host",
            "content-length",
        ],
        "{head}"
    );
    assert!(head.contains("\r\ncontent-encoding: zstd\r\n"), "{head}");
    assert!(
        head.contains("\r\naccept-encoding: zstd,gzip\r\n"),
        "{head}"
    );
}

#[tokio::test]
async fn models_analytics_and_accounts_check_use_fresh_connections_while_wham_reuses_keep_alive() {
    use std::sync::atomic::{AtomicUsize, Ordering};
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let accepted = Arc::new(AtomicUsize::new(0));
    let accepted_srv = accepted.clone();

    tokio::spawn(async move {
        while let Ok((mut sock, _)) = listener.accept().await {
            accepted_srv.fetch_add(1, Ordering::SeqCst);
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
                    let head = String::from_utf8_lossy(&buf[..head_end]);
                    let len: usize = head
                        .lines()
                        .find_map(|l| {
                            let (k, v) = l.split_once(':')?;
                            k.trim()
                                .eq_ignore_ascii_case("content-length")
                                .then(|| v.trim().parse().ok())
                                .flatten()
                        })
                        .unwrap_or(0);
                    while buf.len() < head_end + len {
                        match sock.read(&mut tmp).await {
                            Ok(0) | Err(_) => return,
                            Ok(n) => buf.extend_from_slice(&tmp[..n]),
                        }
                    }
                    buf.drain(..head_end + len);
                    if sock
                        .write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 2\r\n\r\n{}")
                        .await
                        .is_err()
                    {
                        break;
                    }
                }
            });
        }
    });

    let pool = CodexHttpPool::new();
    let mk_spec =
        |method: &str, path: &str, extra_headers: Vec<(String, String)>| HttpRequestSpec {
            method: method.into(),
            url: format!("http://{addr}{path}"),
            headers: extra_headers,
            allow_private: true,
            cookie_scope: Some("account:1".into()),
            from_bridge: true,
            ..Default::default()
        };

    for _ in 0..2 {
        let r = pool
            .execute(
                &mk_spec("GET", "/backend-api/wham/usage", vec![]),
                Bytes::new(),
            )
            .await
            .unwrap();
        assert_eq!(r.bytes().await.unwrap().as_ref(), b"{}");
    }
    assert_eq!(accepted.load(Ordering::SeqCst), 1);

    for (idx, (method, path, body)) in [
        (
            "GET",
            "/backend-api/codex/models?client_version=0.179.0",
            &b""[..],
        ),
        (
            "GET",
            "/backend-api/codex/models?client_version=0.179.0",
            &b""[..],
        ),
        (
            "POST",
            "/backend-api/codex/analytics-events/events",
            &b"{\"events\":[]}"[..],
        ),
        (
            "POST",
            "/backend-api/codex/analytics-events/events",
            &b"{\"events\":[]}"[..],
        ),
        ("GET", ACCOUNTS_CHECK_PATH, &b""[..]),
    ]
    .into_iter()
    .enumerate()
    {
        let r = pool
            .execute(&mk_spec(method, path, vec![]), Bytes::from_static(body))
            .await
            .unwrap();
        assert_eq!(r.bytes().await.unwrap().as_ref(), b"{}");
        assert_eq!(
            accepted.load(Ordering::SeqCst),
            2 + idx,
            "expected fresh connection on {method} {path}"
        );
    }

    let r = pool
        .execute(
            &mk_spec(
                "POST",
                "/backend-api/codex/responses",
                vec![
                    ("content-type".into(), "text/plain".into()),
                    ("content-length".into(), "999999".into()),
                ],
            ),
            Bytes::from_static(
                br#"{"model":"gpt-6","input":[],"client_metadata":{"a":"1","__sub2api_obs_ctx":"{}"}}"#,
            ),
        )
        .await
        .unwrap();
    assert_eq!(r.bytes().await.unwrap().as_ref(), b"{}");
}

#[tokio::test]
async fn wham_requests_have_the_official_header_order() {
    let shuffled = vec![
        ("accept".to_string(), "*/*".to_string()),
        ("x-openai-codex-luna-reserve".to_string(), "1".to_string()),
        ("chatgpt-account-id".to_string(), "acct".to_string()),
        ("authorization".to_string(), "Bearer t".to_string()),
        ("user-agent".to_string(), "codex-tui/0.179.0".to_string()),
    ];
    let (names, head, body) = capture_request(
        "GET",
        "/backend-api/wham/usage",
        shuffled.clone(),
        Vec::new(),
        false,
    )
    .await;
    assert!(body.is_empty());
    assert!(
        head.starts_with("GET /backend-api/wham/usage HTTP/1.1\r\n"),
        "{head}"
    );
    assert_eq!(
        names,
        [
            "user-agent",
            "authorization",
            "chatgpt-account-id",
            "x-openai-codex-luna-reserve",
            "accept",
            "accept-encoding",
            "host",
        ],
        "{head}"
    );
    assert!(head.contains("\r\naccept: */*\r\n"), "{head}");
    assert!(
        head.contains("\r\naccept-encoding: zstd,gzip\r\n"),
        "{head}"
    );
    let list: Vec<_> = shuffled
        .iter()
        .filter(|(k, _)| k != "x-openai-codex-luna-reserve")
        .cloned()
        .collect();
    let (names, _, _) = capture_request(
        "GET",
        "/backend-api/wham/rate-limit-reset-credits",
        list.clone(),
        Vec::new(),
        false,
    )
    .await;
    assert_eq!(
        names,
        [
            "user-agent",
            "authorization",
            "chatgpt-account-id",
            "accept",
            "accept-encoding",
            "host",
        ]
    );
    let mut consume = list.clone();
    consume.insert(
        0,
        ("content-type".to_string(), "application/json".to_string()),
    );
    let (names, _, body) = capture_request(
        "POST",
        "/backend-api/wham/rate-limit-reset-credits/consume",
        consume,
        br#"{"redeem_request_id":"x"}"#.to_vec(),
        false,
    )
    .await;
    assert_eq!(body, br#"{"redeem_request_id":"x"}"#);
    assert_eq!(
        &names[..6],
        [
            "user-agent",
            "authorization",
            "chatgpt-account-id",
            "content-type",
            "accept",
            "accept-encoding",
        ],
        "{names:?}"
    );
    let (names, _, _) = capture_request("GET", "/backend-api/other", list, Vec::new(), false).await;
    assert_eq!(names[0], "accept", "{names:?}");

    let auth_shuffled = vec![
        ("user-agent".into(), "codex-tui/0.179.0".into()),
        ("accept".into(), "application/json".into()),
        ("originator".into(), "codex-tui".into()),
        ("content-type".into(), "application/json".into()),
    ];
    let (auth_names, _, _) = capture_request(
        "POST",
        "/oauth/token",
        auth_shuffled,
        br#"{"grant_type":"refresh_token"}"#.to_vec(),
        false,
    )
    .await;
    assert_eq!(
        auth_names,
        [
            "content-type",
            "originator",
            "user-agent",
            "accept",
            "accept-encoding",
            "host",
            "content-length",
        ]
    );
}

#[tokio::test]
async fn bridge_pool_uses_fresh_auth_conns_and_blocks_same_host_private_target() {
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let pool = CodexHttpPool::new_bridge();
    assert_eq!(
        std::mem::size_of::<CodexHttpPool>(),
        std::mem::size_of::<(
            RwLock<HashMap<PoolKey, reqwest::Client>>,
            Cache<(PoolKey, String), reqwest::Client>,
        )>(),
        "CodexHttpPool must hold only pure stateless transport client caches"
    );

    let same_host_localhost = HttpRequestSpec {
        method: "GET".into(),
        url: "http://localhost:9000/admin".into(),
        proxy: Some("http://localhost:8080".into()),
        allow_private: false,
        allow_private_proxy: true,
        from_bridge: true,
        ..Default::default()
    };
    let err_lh = pool
        .execute(&same_host_localhost, Bytes::new())
        .await
        .unwrap_err();
    assert!(
        err_lh.contains("private or non-public upstream address is not allowed"),
        "{err_lh}"
    );

    let same_host_ip = HttpRequestSpec {
        method: "GET".into(),
        url: "http://127.0.0.1:9000/admin".into(),
        proxy: Some("socks5://127.0.0.1:1080".into()),
        allow_private: false,
        allow_private_proxy: true,
        from_bridge: true,
        ..Default::default()
    };
    let err_ip = pool.execute(&same_host_ip, Bytes::new()).await.unwrap_err();
    assert!(
        err_ip.contains("private or non-public upstream address is not allowed"),
        "{err_ip}"
    );
    assert!(ensure_public_resolved_host("localhost").await.is_err());
    assert!(ensure_public_resolved_host("127.0.0.1").await.is_err());

    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        for _ in 0..2 {
            let (mut sock, _) = listener.accept().await.unwrap();
            let mut buf = [0u8; 2048];
            let _ = sock.read(&mut buf).await;
            sock.write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 2\r\n\r\n{}")
                .await
                .unwrap();
        }
    });

    let auth_spec = HttpRequestSpec {
        method: "POST".into(),
        url: format!("http://{addr}/oauth/token"),
        headers: vec![("content-type".into(), "application/json".into())],
        allow_private: true,
        cookie_scope: Some("acct:42".into()),
        from_bridge: true,
        ..Default::default()
    };
    let auth_resp = pool
        .execute(&auth_spec, Bytes::from_static(b"{}"))
        .await
        .unwrap();
    assert_eq!(auth_resp.status().as_u16(), 200);
    assert_eq!(
        pool.clients.read().unwrap().len(),
        0,
        "auth/oauth requests must use fresh_connection and never cache in pool.clients"
    );

    let wham_spec = HttpRequestSpec {
        method: "GET".into(),
        url: format!("http://{addr}/backend-api/wham/usage"),
        headers: vec![("authorization".into(), "Bearer tok".into())],
        allow_private: true,
        cookie_scope: Some("acct:42".into()),
        from_bridge: true,
        ..Default::default()
    };
    let wham_resp = pool.execute(&wham_spec, Bytes::new()).await.unwrap();
    assert_eq!(wham_resp.status().as_u16(), 200);
    assert_eq!(
        pool.clients.read().unwrap().len(),
        1,
        "authenticated /wham/usage should remain cached per account scope"
    );
}

#[tokio::test]
async fn responses_post_reuses_turn_scoped_client_within_same_turn_and_isolates_across_turns() {
    use std::sync::atomic::{AtomicUsize, Ordering};
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr = listener.local_addr().unwrap();
    let accepted = Arc::new(AtomicUsize::new(0));
    let accepted_srv = accepted.clone();

    tokio::spawn(async move {
        while let Ok((mut sock, _)) = listener.accept().await {
            accepted_srv.fetch_add(1, Ordering::SeqCst);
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
                    let head = String::from_utf8_lossy(&buf[..head_end]);
                    let len: usize = head
                        .lines()
                        .find_map(|l| {
                            let (k, v) = l.split_once(':')?;
                            k.trim()
                                .eq_ignore_ascii_case("content-length")
                                .then(|| v.trim().parse().ok())
                                .flatten()
                        })
                        .unwrap_or(0);
                    while buf.len() < head_end + len {
                        match sock.read(&mut tmp).await {
                            Ok(0) | Err(_) => return,
                            Ok(n) => buf.extend_from_slice(&tmp[..n]),
                        }
                    }
                    buf.drain(..head_end + len);
                    if sock
                        .write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 2\r\n\r\n{}")
                        .await
                        .is_err()
                    {
                        break;
                    }
                }
            });
        }
    });

    let pool = CodexHttpPool::new();
    let mk_responses = |headers: Vec<(String, String)>, ephemeral: bool| HttpRequestSpec {
        method: "POST".into(),
        url: format!("http://{addr}/backend-api/codex/responses"),
        headers,
        allow_private: true,
        cookie_scope: Some("acct:7".into()),
        ephemeral,
        from_bridge: true,
        ..Default::default()
    };

    let ca = cached_custom_ca().unwrap();
    let key = PoolKey {
        scope: resolve_account_scope(Some("acct:7"), None, &[]),
        proxy: None,
        tls: CodexHttpPool::select_tls_backend(!ca.is_empty()),
        custom_ca_hash: ca.hash,
        follow_redirects: false,
        allow_private: true,
        allow_private_proxy: false,
    };

    // Multi-step tool calls within the same turn_id (via x-codex-turn-metadata) reuse one TCP keep-alive socket.
    for _ in 0..3 {
        let r = pool
            .execute(
                &mk_responses(
                    vec![(
                        "x-codex-turn-metadata".into(),
                        r#"{"turn_id":"turn-alpha","request_kind":"turn"}"#.into(),
                    )],
                    false,
                ),
                Bytes::from_static(b"{}"),
            )
            .await
            .unwrap();
        assert_eq!(r.bytes().await.unwrap().as_ref(), b"{}");
    }
    assert_eq!(
        accepted.load(Ordering::SeqCst),
        1,
        "same turn_id must reuse the cached turn_clients reqwest::Client and TCP keep-alive socket"
    );
    assert_eq!(
        pool.clients.read().unwrap().len(),
        0,
        "/codex/responses must never enter the global 90s pool"
    );
    assert!(pool
        .turn_clients
        .get(&(key.clone(), "turn-alpha".into()))
        .is_some());

    // A different turn_id gets a strictly isolated reqwest::Client and fresh TCP connection.
    for _ in 0..2 {
        let r = pool
            .execute(
                &mk_responses(vec![("turn_id".into(), "turn-beta".into())], false),
                Bytes::from_static(b"{}"),
            )
            .await
            .unwrap();
        assert_eq!(r.bytes().await.unwrap().as_ref(), b"{}");
    }
    assert_eq!(
        accepted.load(Ordering::SeqCst),
        2,
        "different turn_id must be isolated on its own client while reusing within turn-beta"
    );
    assert!(pool
        .turn_clients
        .get(&(key.clone(), "turn-beta".into()))
        .is_some());

    // Missing/empty turn_id or ephemeral=true falls back to one-shot fresh connections.
    for (headers, ephemeral) in [
        (vec![], false),
        (
            vec![(
                "x-codex-turn-metadata".into(),
                r#"{"turn_id":"","request_kind":"prewarm"}"#.into(),
            )],
            false,
        ),
        (vec![("turn_id".into(), "turn-ephemeral".into())], true),
    ] {
        let before = accepted.load(Ordering::SeqCst);
        let r = pool
            .execute(&mk_responses(headers, ephemeral), Bytes::from_static(b"{}"))
            .await
            .unwrap();
        assert_eq!(r.bytes().await.unwrap().as_ref(), b"{}");
        assert_eq!(accepted.load(Ordering::SeqCst), before + 1);
    }
    assert!(pool
        .turn_clients
        .get(&(key, "turn-ephemeral".into()))
        .is_none());
}

#[tokio::test]
async fn public_socks5_proxy_auto_upgrades_to_socks5h_remote_dns_preserving_account_scope() {
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    assert_eq!(
        effective_reqwest_proxy_url("socks5://user:pass@127.0.0.1:1080", false),
        "socks5h://user:pass@127.0.0.1:1080"
    );
    assert_eq!(
        effective_reqwest_proxy_url("SOCKS5://proxy.example.com:1080", false),
        "socks5h://proxy.example.com:1080"
    );
    assert_eq!(
        effective_reqwest_proxy_url("socks5h://127.0.0.1:1080", false),
        "socks5h://127.0.0.1:1080"
    );
    assert_eq!(
        effective_reqwest_proxy_url("http://127.0.0.1:8080", false),
        "http://127.0.0.1:8080"
    );
    assert_eq!(
        effective_reqwest_proxy_url("socks5://127.0.0.1:1080", true),
        "socks5://127.0.0.1:1080"
    );

    // Account scope hashing must continue using the raw `socks5://` string so
    // existing Redis cookie jar scopes stay 100% unchanged.
    let auth_headers = vec![("authorization".to_string(), "Bearer tok-123".to_string())];
    let raw_socks5 = normalize_proxy_url("SOCKS5://user:pass@127.0.0.1:1080", false, true).unwrap();
    assert_eq!(raw_socks5, "socks5://user:pass@127.0.0.1:1080");
    let scope_socks5 = resolve_account_scope(None, Some(&raw_socks5), &auth_headers);
    let scope_socks5h = resolve_account_scope(
        None,
        Some("socks5h://user:pass@127.0.0.1:1080"),
        &auth_headers,
    );
    assert_ne!(scope_socks5, scope_socks5h);

    // Mock SOCKS5 proxy verifying that public outbound `socks5://` sends
    // ATYP=DOMAIN (0x03) without attempting local DNS resolution on the unresolvable target host.
    let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
    let proxy_addr = listener.local_addr().unwrap();
    let proxy_task = tokio::spawn(async move {
        let (mut sock, _) = listener.accept().await.unwrap();
        let mut greeting = [0u8; 2];
        sock.read_exact(&mut greeting).await.unwrap();
        assert_eq!(greeting[0], 0x05);
        let mut methods = vec![0u8; greeting[1] as usize];
        sock.read_exact(&mut methods).await.unwrap();
        assert!(methods.contains(&0x00));
        sock.write_all(&[0x05, 0x00]).await.unwrap();

        let mut req_head = [0u8; 4];
        sock.read_exact(&mut req_head).await.unwrap();
        assert_eq!(
            req_head,
            [0x05, 0x01, 0x00, 0x03],
            "expected SOCKS5 CONNECT with ATYP=DOMAIN (0x03)"
        );
        let mut domain_len = [0u8; 1];
        sock.read_exact(&mut domain_len).await.unwrap();
        let mut domain = vec![0u8; domain_len[0] as usize];
        sock.read_exact(&mut domain).await.unwrap();
        let mut port_bytes = [0u8; 2];
        sock.read_exact(&mut port_bytes).await.unwrap();

        sock.write_all(&[0x05, 0x00, 0x00, 0x01, 127, 0, 0, 1, 0x00, 0x00])
            .await
            .unwrap();

        let mut http_buf = Vec::new();
        let mut tmp = [0u8; 1024];
        while !http_buf.windows(4).any(|w| w == b"\r\n\r\n") {
            let n = sock.read(&mut tmp).await.unwrap();
            if n == 0 {
                break;
            }
            http_buf.extend_from_slice(&tmp[..n]);
        }
        sock.write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 2\r\n\r\nok")
            .await
            .unwrap();

        (
            String::from_utf8(domain).unwrap(),
            u16::from_be_bytes(port_bytes),
        )
    });

    let pool = CodexHttpPool::new();
    let spec = HttpRequestSpec {
        method: "GET".into(),
        url: "http://remote-dns-only.chatgpt.example/backend-api/wham/usage".into(),
        headers: auth_headers.clone(),
        proxy: Some(format!("socks5://{proxy_addr}")),
        allow_private: false,
        allow_private_proxy: true,
        from_bridge: true,
        ..Default::default()
    };
    let resp = pool.execute(&spec, Bytes::new()).await.unwrap();
    assert_eq!(resp.status().as_u16(), 200);
    assert_eq!(resp.bytes().await.unwrap().as_ref(), b"ok");

    let (got_domain, got_port) = proxy_task.await.unwrap();
    assert_eq!(got_domain, "remote-dns-only.chatgpt.example");
    assert_eq!(got_port, 80);

    let expected_mock_scope =
        resolve_account_scope(None, Some(&format!("socks5://{proxy_addr}")), &auth_headers);
    let keys: Vec<PoolKey> = pool.clients.read().unwrap().keys().cloned().collect();
    assert_eq!(keys.len(), 1);
    assert_eq!(keys[0].scope, expected_mock_scope);
    assert_eq!(
        keys[0].proxy.as_deref(),
        Some(format!("socks5://{proxy_addr}")).as_deref()
    );
}
