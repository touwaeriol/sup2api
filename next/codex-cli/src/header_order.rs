//! Official Codex HTTP and WebSocket wire header ordering tables and endpoint classifiers.

use http::{HeaderMap, HeaderName, HeaderValue};
use url::Url;

pub const ACCOUNTS_CHECK_PATH: &str = "/backend-api/wham/accounts/check";
const WHAM_PATH_PREFIX: &str = "/backend-api/wham/";

/// What codex-rs' reqwest sends: tower-http `Decompression` with the `gzip`
/// and `zstd` features (`AcceptEncoding::to_header_value`), added only when the
/// request has no `accept-encoding`.
pub(crate) const OFFICIAL_ACCEPT_ENCODING: &str = "zstd,gzip";

/// True when `name` is an internal `x-sub2api-*` bridge/plugin header (ASCII
/// case-insensitive). Bridge requests strip every matching header before wire
/// serialization so internal metadata never leaks to any upstream host.
pub(crate) fn is_internal_sub2api_header(name: &str) -> bool {
    name.trim()
        .get(..10)
        .is_some_and(|prefix| prefix.eq_ignore_ascii_case("x-sub2api-"))
}

const FOREIGN_CLIENT_SDK_PREFIXES: &[&str] =
    &["x-claude-", "anthropic-", "x-stainless-", "x-goog-"];

const BLOCKED_TRACE_AND_CORRELATION_HEADERS: &[&str] = &[
    "traceparent",
    "tracestate",
    "baggage",
    "sentry-trace",
    "oai-device-id",
    "oai-client-session",
    "cf-ray",
    "cf-ipcountry",
    "cf-visitor",
    "cf-connecting-ip",
    "accept-language",
    "x-forwarded-for",
    "x-real-ip",
    "x-client-ip",
    "true-client-ip",
    "forwarded",
    "x-request-id",
    "x-correlation-id",
    "x-b3-traceid",
    "x-b3-spanid",
    "x-amzn-trace-id",
];

/// True when `name` is a non-Codex foreign client SDK header (`x-claude-*`,
/// `anthropic-*`, `x-stainless-*`, `x-goog-*`) or a downstream tracing,
/// reverse-proxy IP, browser-language, or client/edge-correlation header
/// (`BLOCKED_TRACE_AND_CORRELATION_HEADERS`). Bridge HTTP and WebSocket
/// requests strip these before wire serialization so cross-protocol or failover
/// sessions never leak downstream correlation headers to `chatgpt.com`.
pub(crate) fn is_foreign_client_sdk_header(name: &str) -> bool {
    let trimmed = name.trim();
    FOREIGN_CLIENT_SDK_PREFIXES.iter().any(|p| {
        trimmed
            .get(..p.len())
            .is_some_and(|prefix| prefix.eq_ignore_ascii_case(p))
    }) || BLOCKED_TRACE_AND_CORRELATION_HEADERS
        .iter()
        .any(|h| trimmed.eq_ignore_ascii_case(h))
}

/// Orders `headers` by `order`; names missing from `order` keep their relative
/// order right after `unknown_after`. Values of one name stay in input order.
pub(crate) fn order_headers(
    headers: &HeaderMap,
    order: &[&str],
    unknown_after: &str,
) -> Vec<(HeaderName, HeaderValue)> {
    let unknown_rank = order
        .iter()
        .position(|n| *n == unknown_after)
        .map_or(order.len(), |i| i + 1);
    let mut ranked: Vec<(usize, usize, HeaderName, HeaderValue)> = headers
        .iter()
        .enumerate()
        .map(|(seq, (name, value))| {
            let rank =
                order
                    .iter()
                    .position(|n| *n == name.as_str())
                    .map_or(unknown_rank * 2 + 1, |i| {
                        if i < unknown_rank {
                            i * 2
                        } else {
                            i * 2 + 2
                        }
                    });
            (rank, seq, name.clone(), value.clone())
        })
        .collect();
    ranked.sort_by_key(|(rank, seq, _, _)| (*rank, *seq));
    ranked.into_iter().map(|(_, _, n, v)| (n, v)).collect()
}

fn rebuild_ordered_map(headers: &HeaderMap, order: &[&str], unknown_after: &str) -> HeaderMap {
    let mut out = HeaderMap::with_capacity(headers.len());
    for (name, value) in order_headers(headers, order, unknown_after) {
        out.append(name, value);
    }
    out
}

/// Insertion order of the official Responses WebSocket handshake headers
/// (`codex-rs` `rust-v0.179.0`).
pub(crate) const WS_HEADER_ORDER: &[&str] = &[
    "version",
    "openai-organization",
    "openai-project",
    "x-openai-account-routing-override",
    "x-codex-exclude-stream-fields",
    "x-codex-exclude",
    "x-codex-beta-features",
    "x-client-request-id",
    "session-id",
    "thread-id",
    "x-codex-window-id",
    "x-codex-turn-metadata",
    "x-codex-parent-thread-id",
    "x-openai-subagent",
    "x-openai-memgen-request",
    "x-codex-routing-hint",
    "x-oai-attestation",
    "openai-beta",
    "x-responsesapi-include-timing-metrics",
    "x-codex-guardian",
    "x-codex-installation-id",
    "traceparent",
    "tracestate",
    "originator",
    "user-agent",
    "x-openai-internal-codex-residency",
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
];
pub(crate) const WS_UNKNOWN_AFTER: &str = "tracestate";

/// Insertion order of an official `POST /backend-api/codex/responses` request
/// (`codex-rs` `rust-v0.179.0`).
pub(crate) const HTTP_HEADER_ORDER: &[&str] = &[
    "version",
    "openai-organization",
    "openai-project",
    "x-openai-account-routing-override",
    "x-codex-exclude-stream-fields",
    "x-codex-exclude",
    "x-codex-beta-features",
    "x-codex-turn-state",
    "x-codex-window-id",
    "x-codex-turn-metadata",
    "x-codex-parent-thread-id",
    "x-openai-subagent",
    "x-openai-memgen-request",
    "x-oai-attestation",
    "x-openai-internal-codex-responses-lite",
    "x-codex-routing-hint",
    "x-codex-guardian",
    "x-codex-installation-id",
    "traceparent",
    "tracestate",
    "x-client-request-id",
    "session-id",
    "thread-id",
    "accept",
    "content-encoding",
    "content-type",
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
    "originator",
    "user-agent",
    "x-openai-internal-codex-residency",
    "accept-encoding",
    "cookie",
];

pub(crate) fn order_codex_http_headers(headers: HeaderMap) -> HeaderMap {
    rebuild_ordered_map(&headers, HTTP_HEADER_ORDER, "thread-id")
}

/// Insertion order of the official `/backend-api/wham/*` requests.
pub(crate) const WHAM_HEADER_ORDER: &[&str] = &[
    "user-agent",
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
    "x-openai-codex-luna-reserve",
    "cache-control",
    "content-type",
    "accept",
    "accept-encoding",
    "cookie",
];

pub(crate) fn order_wham_headers(headers: HeaderMap) -> HeaderMap {
    rebuild_ordered_map(&headers, WHAM_HEADER_ORDER, "cache-control")
}

pub(crate) fn is_wham_request(url: &Url) -> bool {
    url.path().starts_with(WHAM_PATH_PREFIX)
}

/// Official insertion order for `POST /backend-api/codex/analytics-events/events`.
pub(crate) const ANALYTICS_HEADER_ORDER: &[&str] = &[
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
];

pub(crate) fn order_analytics_headers(headers: HeaderMap) -> HeaderMap {
    rebuild_ordered_map(
        &headers,
        ANALYTICS_HEADER_ORDER,
        "x-openai-internal-codex-residency",
    )
}

pub(crate) fn is_analytics_events_request(url: &Url) -> bool {
    url.path()
        .trim_end_matches('/')
        .ends_with("/codex/analytics-events/events")
}

/// Official insertion order for `GET /backend-api/codex/models`.
pub(crate) const MODELS_HEADER_ORDER: &[&str] = &[
    "version",
    "authorization",
    "chatgpt-account-id",
    "x-openai-fedramp",
    "originator",
    "user-agent",
    "x-openai-internal-codex-residency",
    "accept",
    "accept-encoding",
    "cookie",
];

pub(crate) fn order_models_headers(headers: HeaderMap) -> HeaderMap {
    rebuild_ordered_map(
        &headers,
        MODELS_HEADER_ORDER,
        "x-openai-internal-codex-residency",
    )
}

pub(crate) fn is_models_request(url: &Url) -> bool {
    url.path().trim_end_matches('/').ends_with("/codex/models")
}

/// Official insertion order for `POST https://ab.chatgpt.com/otlp/v1/metrics`.
pub(crate) const OTLP_METRICS_HEADER_ORDER: &[&str] = &[
    "statsig-api-key",
    "content-encoding",
    "content-type",
    "user-agent",
    "accept",
    "accept-encoding",
];

pub(crate) fn order_otlp_metrics_headers(headers: HeaderMap) -> HeaderMap {
    rebuild_ordered_map(&headers, OTLP_METRICS_HEADER_ORDER, "user-agent")
}

pub(crate) fn is_otlp_metrics_endpoint(url: &Url) -> bool {
    url.path()
        .trim_end_matches('/')
        .ends_with("/otlp/v1/metrics")
}

/// Official insertion order for `auth.openai.com` OAuth and device-auth requests.
pub(crate) const AUTH_HEADER_ORDER: &[&str] = &[
    "content-type",
    "originator",
    "user-agent",
    "x-openai-internal-codex-residency",
    "traceparent",
    "tracestate",
    "accept",
    "accept-encoding",
    "cookie",
];

pub(crate) fn order_auth_headers(headers: HeaderMap) -> HeaderMap {
    rebuild_ordered_map(&headers, AUTH_HEADER_ORDER, "tracestate")
}

pub(crate) fn is_auth_request(url: &Url) -> bool {
    if url
        .host_str()
        .is_some_and(|h| h.eq_ignore_ascii_case("auth.openai.com"))
    {
        return true;
    }
    let p = url.path().trim_end_matches('/');
    matches!(p, "/oauth/token" | "/oauth/revoke") || p.starts_with("/api/accounts/deviceauth/")
}

#[cfg(test)]
mod tests {
    use bytes::Bytes;
    use tokio::io::{AsyncReadExt, AsyncWriteExt};

    use super::*;
    use crate::http_client::{CodexHttpPool, HttpRequestSpec};
    use crate::ws_upstream::{build_handshake_headers, prepare};

    #[test]
    fn blocks_foreign_sdk_prefixes_and_trace_correlation_headers_without_touching_codex_headers() {
        for blocked in [
            "traceparent",
            "TraceParent",
            " TRACEPARENT ",
            "tracestate",
            "TraceState",
            "baggage",
            "Baggage",
            "sentry-trace",
            "Sentry-Trace",
            "oai-device-id",
            "OAI-Device-Id",
            "oai-client-session",
            "OAI-Client-Session",
            "cf-ray",
            "CF-Ray",
            "cf-ipcountry",
            "CF-IPCountry",
            "cf-visitor",
            "CF-Visitor",
            "CF-Connecting-IP",
            "Accept-Language",
            "X-Forwarded-For",
            "X-Real-IP",
            "X-Client-IP",
            "True-Client-IP",
            "Forwarded",
            "X-Request-Id",
            "X-Correlation-Id",
            "X-B3-TraceId",
            "X-B3-SpanId",
            "X-Amzn-Trace-Id",
            "x-claude-code-session-id",
            "Anthropic-Beta",
            "x-stainless-os",
            "X-Goog-Api-Client",
        ] {
            assert!(
                is_foreign_client_sdk_header(blocked),
                "expected {blocked:?} blocked"
            );
        }

        for order in [
            WS_HEADER_ORDER,
            HTTP_HEADER_ORDER,
            WHAM_HEADER_ORDER,
            ANALYTICS_HEADER_ORDER,
            MODELS_HEADER_ORDER,
            OTLP_METRICS_HEADER_ORDER,
            AUTH_HEADER_ORDER,
        ] {
            for &hdr in order {
                if matches!(hdr, "traceparent" | "tracestate") {
                    continue;
                }
                assert!(
                    !is_foreign_client_sdk_header(hdr),
                    "official Codex outbound header {hdr:?} must never be blocked"
                );
            }
        }
        assert!(!is_foreign_client_sdk_header("traceparent-custom"));
        assert!(!is_foreign_client_sdk_header("oai-device-id-extra"));
        assert!(!is_foreign_client_sdk_header("x-client-request-id"));
    }

    #[tokio::test]
    async fn http_and_ws_bridge_filters_strip_all_blocked_trace_and_correlation_headers() {
        let mut headers = vec![
            ("authorization".to_string(), "Bearer tok".to_string()),
            ("chatgpt-account-id".to_string(), "acct-1".to_string()),
            ("originator".to_string(), "codex-tui".to_string()),
            ("user-agent".to_string(), "codex-tui/0.179.0".to_string()),
            ("thread-id".to_string(), "th-1".to_string()),
        ];
        for &blocked in BLOCKED_TRACE_AND_CORRELATION_HEADERS {
            headers.push((blocked.to_ascii_uppercase(), "leak-val".to_string()));
        }

        // 1. WebSocket bridge prepare() and build_handshake_headers().
        let ws_spec = HttpRequestSpec {
            method: "GET".into(),
            url: "ws://127.0.0.1:9/backend-api/codex/responses".into(),
            headers: headers.clone(),
            allow_private: true,
            from_bridge: true,
            ..Default::default()
        };
        let prepared = prepare(&ws_spec).unwrap();
        let mut raw_map = HeaderMap::new();
        for &blocked in BLOCKED_TRACE_AND_CORRELATION_HEADERS {
            assert!(!prepared.logical_headers.contains_key(blocked));
            raw_map.insert(
                HeaderName::from_static(blocked),
                HeaderValue::from_static("leak-val"),
            );
        }
        raw_map.insert(
            HeaderName::from_static("thread-id"),
            HeaderValue::from_static("th-1"),
        );
        let hs = build_handshake_headers(&raw_map, None);
        for &blocked in BLOCKED_TRACE_AND_CORRELATION_HEADERS {
            assert!(!hs.contains_key(blocked));
        }
        assert_eq!(hs.get("thread-id").unwrap(), "th-1");

        // 2. HTTP bridge CodexHttpPool::execute().
        let listener = tokio::net::TcpListener::bind("127.0.0.1:0").await.unwrap();
        let addr = listener.local_addr().unwrap();
        let srv = tokio::spawn(async move {
            let (mut sock, _) = listener.accept().await.unwrap();
            let mut buf = Vec::new();
            let mut tmp = [0u8; 2048];
            while !buf.windows(4).any(|w| w == b"\r\n\r\n") {
                let n = sock.read(&mut tmp).await.unwrap();
                if n == 0 {
                    break;
                }
                buf.extend_from_slice(&tmp[..n]);
            }
            sock.write_all(b"HTTP/1.1 200 OK\r\ncontent-length: 0\r\n\r\n")
                .await
                .unwrap();
            String::from_utf8(buf).unwrap()
        });
        let http_spec = HttpRequestSpec {
            method: "POST".into(),
            url: format!("http://{addr}/backend-api/codex/responses"),
            headers,
            allow_private: true,
            from_bridge: true,
            ..Default::default()
        };
        let resp = CodexHttpPool::new()
            .execute(&http_spec, Bytes::from_static(b"{}"))
            .await
            .unwrap();
        assert_eq!(resp.status(), 200);
        let wire_head = srv.await.unwrap().to_ascii_lowercase();
        for &blocked in BLOCKED_TRACE_AND_CORRELATION_HEADERS {
            assert!(
                !wire_head.contains(&format!("\r\n{blocked}:")),
                "HTTP bridge leaked {blocked} on wire: {wire_head}"
            );
        }
        assert!(wire_head.contains("\r\nthread-id: th-1\r\n"));
    }
}
