use std::convert::Infallible;
use std::io::Write;
use std::sync::{Arc, Mutex};
use std::time::Duration;

use base64::engine::general_purpose::URL_SAFE_NO_PAD;
use base64::Engine;
use bytes::Bytes;
use flate2::write::GzEncoder;
use flate2::Compression;
use futures_util::StreamExt;
use http::{header, HeaderMap, HeaderValue, Request, Response, StatusCode};
use http_body_util::{BodyExt, StreamBody};
use hyper::body::{Frame, Incoming};
use hyper::service::service_fn;
use hyper_util::rt::{TokioExecutor, TokioIo};
use hyper_util::server::conn::auto::Builder as ServerBuilder;
use serde_json::{json, Value};
use tokio::io::{AsyncReadExt, AsyncWriteExt};
use tokio::net::TcpListener;

use super::detect::{detect_encrypted_content_error, extract_named_item_id};
use super::memory::{MAX_DIGESTS_PER_ACCOUNT, MAX_TRACKED_ACCOUNTS};
use super::strip::{strip_encrypted_content, StripOutcome, StripScope};
use super::*;
use crate::http_client::{HttpRequestSpec, HttpResponseMeta};
use crate::server::{
    full_body, handle_request, BoxBody, BridgeState, HEADER_BRIDGE_META, HEADER_BRIDGE_RESP,
    HEADER_BRIDGE_TOKEN,
};
use crate::wire_tap;

const TEST_BRIDGE_TOKEN: &str = "rectify-test-bridge-token-0123456789";

const REAL_ONLINE_ERROR_MSG: &str = "The encrypted content for item amsg_0f3853c4f346afa8016b2e149d035887d0af2bde98763cf3c3 could not be verified. Reason: encrypted content hydration failed: Encrypted content could not be decrypted or parsed.";
const REAL_ONLINE_ITEM_ID: &str = "amsg_0f3853c4f346afa8016b2e149d035887d0af2bde98763cf3c3";

const FERNET_A: &str =
    "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y";
const FERNET_B: &str =
    "gAAAAABoIPOHsecondAccountCiphertextPayload0123456789abcdefghijklmnopqrstuvwxyzABCDEFGHIJ";
const FERNET_C: &str =
    "gAAAAABoIPOHthirdFreshCiphertextPayload9876543210zyxwvutsrqponmlkjihgfedcbaZYXWVUTSRQPON";

#[derive(Clone, Debug)]
struct CapturedUpstreamReq {
    headers: HeaderMap,
    decoded_body: Vec<u8>,
}

fn decode_upstream_wire_body(headers: &HeaderMap, raw: &[u8]) -> Vec<u8> {
    let ce = headers
        .get(header::CONTENT_ENCODING)
        .and_then(|v| v.to_str().ok())
        .unwrap_or("");
    if ce.eq_ignore_ascii_case("zstd") {
        zstd::stream::decode_all(std::io::Cursor::new(raw)).expect("valid zstd request body")
    } else {
        raw.to_vec()
    }
}

fn gzip_compress(data: &[u8]) -> Vec<u8> {
    let mut enc = GzEncoder::new(Vec::new(), Compression::default());
    enc.write_all(data).unwrap();
    enc.finish().unwrap()
}

fn zstd_compress(data: &[u8]) -> Vec<u8> {
    zstd::stream::encode_all(std::io::Cursor::new(data), 3).unwrap()
}

async fn spawn_bridge(state: BridgeState) -> std::net::SocketAddr {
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

fn make_responses_spec(
    upstream_addr: std::net::SocketAddr,
    account_id: i64,
    extra_headers: Vec<(&str, &str)>,
) -> HttpRequestSpec {
    let mut headers = vec![
        ("content-type".to_string(), "application/json".to_string()),
        ("authorization".to_string(), "Bearer tok-test".to_string()),
    ];
    if account_id > 0 {
        headers.push((
            "x-sub2api-codex-obs-ctx".to_string(),
            format!(
                r#"{{"account_id":{account_id},"proxy_fp":"direct","thread_id":"thr-1","turn_id":"turn-1","request_kind":"turn"}}"#
            ),
        ));
    }
    for (k, v) in extra_headers {
        headers.push((k.to_string(), v.to_string()));
    }
    HttpRequestSpec {
        method: "POST".to_string(),
        url: format!("http://{upstream_addr}/backend-api/codex/responses"),
        headers,
        allow_private: true,
        compress_zstd: true,
        cookie_scope: (account_id > 0).then(|| format!("account:{account_id}")),
        from_bridge: true,
        ..Default::default()
    }
}

fn decode_bridge_resp_meta(resp: &reqwest::Response) -> HttpResponseMeta {
    let raw = resp
        .headers()
        .get(HEADER_BRIDGE_RESP)
        .expect("missing x-sub2api-bridge-resp header")
        .to_str()
        .unwrap();
    let bytes = URL_SAFE_NO_PAD.decode(raw).unwrap();
    serde_json::from_slice(&bytes).unwrap()
}

fn json_error_response(status: u16, payload: &Value) -> Response<BoxBody> {
    let mut resp = Response::new(full_body(serde_json::to_vec(payload).unwrap()));
    *resp.status_mut() = StatusCode::from_u16(status).unwrap();
    resp.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("application/json"),
    );
    resp
}

fn sse_ok_response() -> Response<BoxBody> {
    let sse = "data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_ok\"}}\n\n\
               data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_ok\",\"usage\":{\"input_tokens\":12,\"output_tokens\":4,\"total_tokens\":16}}}\n\n";
    let mut resp = Response::new(full_body(sse));
    resp.headers_mut().insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    resp
}

#[test]
fn header_contract_accepts_only_exact_one() {
    assert!(is_rectify_enabled(&[(
        "x-sub2api-codex-rectify-encrypted".into(),
        "1".into()
    )]));
    assert!(is_rectify_enabled(&[(
        " X-Sub2api-Codex-Rectify-Encrypted ".into(),
        " 1 ".into()
    )]));
    assert!(!is_rectify_enabled(&[]));
    for invalid in ["", "0", "true", "yes", "2", "10"] {
        assert!(
            !is_rectify_enabled(&[("x-sub2api-codex-rectify-encrypted".into(), invalid.into())]),
            "value {invalid:?} must not enable rectification"
        );
    }
    assert!(!is_rectify_enabled(&[
        ("x-sub2api-codex-rectify-encrypted".into(), "1".into()),
        ("x-sub2api-codex-rectify-encrypted".into(), "0".into()),
    ]));
}

#[test]
fn detect_matches_online_verbatim_and_rejects_broad_words() {
    // 1. Exact production error message in FastAPI `detail` and OpenAI `error` envelopes.
    let detail_body = serde_json::to_vec(&json!({ "detail": REAL_ONLINE_ERROR_MSG })).unwrap();
    let d1 = detect_encrypted_content_error(400, &detail_body).expect("must match online detail");
    assert_eq!(d1.item_id.as_deref(), Some(REAL_ONLINE_ITEM_ID));

    let openai_err = serde_json::to_vec(&json!({
        "error": {
            "message": REAL_ONLINE_ERROR_MSG,
            "type": "invalid_request_error",
            "code": null
        }
    }))
    .unwrap();
    let d2 = detect_encrypted_content_error(400, &openai_err).expect("must match error.message");
    assert_eq!(d2.item_id.as_deref(), Some(REAL_ONLINE_ITEM_ID));

    // 2. Explicit error code `invalid_encrypted_content` triggers regardless of phrasing.
    let code_only = serde_json::to_vec(&json!({
        "error": {
            "code": "invalid_encrypted_content",
            "message": "Invalid ciphertext token for item 'rs_9988'."
        }
    }))
    .unwrap();
    let d3 = detect_encrypted_content_error(400, &code_only).expect("must match error code");
    assert_eq!(d3.item_id.as_deref(), Some("rs_9988"));

    // 3. `encrypted function output content` + decrypt / decode / hydration variants + quotes.
    for (msg, expected_id) in [
        (
            "The encrypted function output content for item \"fco_AbCd_01\" could not be decrypted.",
            Some("fco_AbCd_01"),
        ),
        (
            "Failed to decode encrypted content for item 'cmp_77', aborting.",
            Some("cmp_77"),
        ),
        (
            "Encrypted content hydration failed for item `fc_42`.",
            Some("fc_42"),
        ),
        ("The encrypted content could not be verified.", None),
    ] {
        let raw = serde_json::to_vec(&json!({ "error": { "message": msg } })).unwrap();
        let det = detect_encrypted_content_error(400, &raw)
            .unwrap_or_else(|| panic!("expected {msg:?} to trigger"));
        assert_eq!(det.item_id.as_deref(), expected_id, "message={msg:?}");
    }

    // 4. Non-400 status codes never trigger.
    for status in [200, 401, 403, 404, 422, 429, 500, 502, 529] {
        assert!(detect_encrypted_content_error(status, &detail_body).is_none());
    }

    // 5. Broad words MUST NOT trigger.
    for non_matching in [
        "Invalid value for 'encrypted_content': expected a string.",
        "The encrypted content exceeds maximum allowed length.",
        "encrypted content is not supported for this model.",
        "encrypted_function_args must be an array of strings.",
        "Signature could not be verified for JWT token.",
        "Session payload decryption failed.",
        "Request state hydration failed.",
        "Failed to decode JSON body at line 1 column 4.",
        "Invalid encrypted field.",
    ] {
        let raw = serde_json::to_vec(&json!({
            "error": {
                "code": "invalid_request_error",
                "message": non_matching
            }
        }))
        .unwrap();
        assert!(
            detect_encrypted_content_error(400, &raw).is_none(),
            "broad/unrelated 400 must not trigger: {non_matching:?}"
        );
    }

    assert_eq!(extract_named_item_id("failed for items in array"), None);
    assert_eq!(extract_named_item_id("for item \"\""), None);
}

#[test]
fn strip_rules_cover_all_item_categories_accurately() {
    // 1. `reasoning`: matches wiredisguise/item_replay.go for untrusted ciphertext:
    //    - empty summary & content -> deleted
    //    - non-empty summary -> id removed, encrypted_content: null
    //    - non-empty content without summary -> id removed, encrypted_content: null, summary: []
    //    - already null encrypted_content -> untouched
    let req_reasoning = json!({
        "model": "gpt-6.2-sol",
        "input": [
            {"id": "rs_drop", "type": "reasoning", "summary": [], "encrypted_content": FERNET_A},
            {"id": "rs_keep_sum", "type": "reasoning", "summary": [{"type": "summary_text", "text": "Plan A"}], "encrypted_content": FERNET_A},
            {"id": "rs_keep_cnt", "type": "reasoning", "content": [{"type": "reasoning_text", "text": "Step 1"}], "encrypted_content": FERNET_B},
            {"type": "reasoning", "summary": [{"type": "summary_text", "text": "Already clean"}], "encrypted_content": null}
        ]
    });
    let raw_reasoning = serde_json::to_vec(&req_reasoning).unwrap();
    let StripOutcome::Stripped {
        body: out_reasoning,
        stripped_items,
        digests,
    } = strip_encrypted_content(&raw_reasoning, StripScope::Full)
    else {
        panic!("expected reasoning strip");
    };
    assert_eq!(stripped_items, 3);
    assert_eq!(digests.len(), 2);
    let doc_r: Value = serde_json::from_slice(&out_reasoning).unwrap();
    let arr_r = doc_r["input"].as_array().unwrap();
    assert_eq!(arr_r.len(), 3);
    assert!(arr_r[0].get("id").is_none());
    assert_eq!(arr_r[0]["encrypted_content"], Value::Null);
    assert_eq!(arr_r[0]["summary"][0]["text"], "Plan A");
    assert!(arr_r[1].get("id").is_none());
    assert_eq!(arr_r[1]["encrypted_content"], Value::Null);
    assert_eq!(arr_r[1]["summary"], json!([]));
    assert_eq!(arr_r[1]["content"][0]["text"], "Step 1");
    assert_eq!(arr_r[2]["summary"][0]["text"], "Already clean");

    // Second full pass is a no-op (idempotent).
    assert_eq!(
        strip_encrypted_content(&out_reasoning, StripScope::Full),
        StripOutcome::Unchanged
    );

    // 2. `agent_message`: keeps plaintext envelope when present; deletes whole item when empty.
    let req_amsg = json!({
        "model": "gpt-6.2-sol",
        "input": [
            {
                "type": "agent_message",
                "id": "amsg_with_env",
                "author": "/root",
                "recipient": "/root/worker",
                "content": [
                    {"type": "input_text", "text": "Message Type: NEW_TASK\nSender: /root\nPayload:\n"},
                    {"type": "encrypted_content", "encrypted_content": FERNET_A}
                ]
            },
            {
                "type": "agent_message",
                "id": "amsg_only_enc",
                "content": [
                    {"type": "encrypted_content", "encrypted_content": FERNET_B}
                ]
            }
        ]
    });
    let StripOutcome::Stripped { body: out_amsg, .. } =
        strip_encrypted_content(&serde_json::to_vec(&req_amsg).unwrap(), StripScope::Full)
    else {
        panic!("expected agent_message strip");
    };
    let doc_amsg: Value = serde_json::from_slice(&out_amsg).unwrap();
    let arr_amsg = doc_amsg["input"].as_array().unwrap();
    assert_eq!(arr_amsg.len(), 1);
    assert_eq!(arr_amsg[0]["id"], "amsg_with_env");
    assert_eq!(arr_amsg[0]["author"], "/root");
    assert_eq!(arr_amsg[0]["content"].as_array().unwrap().len(), 1);
    assert_eq!(arr_amsg[0]["content"][0]["type"], "input_text");

    // 3. Tool outputs: never deleted; `output` becomes `""` when emptied.
    let req_tools = json!({
        "model": "gpt-6.2-sol",
        "input": [
            {
                "type": "function_call_output",
                "id": "fco_1",
                "call_id": "call_1",
                "output": [
                    {"type": "input_text", "text": "stdout line"},
                    {"type": "encrypted_content", "encrypted_content": FERNET_A}
                ]
            },
            {
                "type": "custom_tool_call_output",
                "id": "ctco_2",
                "call_id": "call_2",
                "output": [
                    {"type": "encrypted_content", "encrypted_content": FERNET_B}
                ]
            },
            {
                "type": "mcp_tool_call_output",
                "id": "mtco_3",
                "call_id": "call_3",
                "content_items": [
                    {"type": "encrypted_content", "encrypted_content": FERNET_C}
                ]
            }
        ]
    });
    let StripOutcome::Stripped {
        body: out_tools, ..
    } = strip_encrypted_content(&serde_json::to_vec(&req_tools).unwrap(), StripScope::Full)
    else {
        panic!("expected tool output strip");
    };
    let doc_tools: Value = serde_json::from_slice(&out_tools).unwrap();
    let arr_tools = doc_tools["input"].as_array().unwrap();
    assert_eq!(arr_tools.len(), 3);
    assert_eq!(
        arr_tools[0]["output"],
        json!([{"type": "input_text", "text": "stdout line"}])
    );
    assert_eq!(arr_tools[1]["call_id"], "call_2");
    assert_eq!(arr_tools[1]["output"], json!(""));
    assert_eq!(arr_tools[2]["call_id"], "call_3");
    assert_eq!(arr_tools[2]["content_items"], json!([]));
    assert_eq!(arr_tools[2]["output"], json!(""));

    // 4. `function_call`: clears only non-empty string listed params, leaves broken `arguments` untouched.
    let req_fc = json!({
        "model": "gpt-6.2-sol",
        "input": [
            {
                "type": "function_call",
                "id": "fc_good",
                "call_id": "call_good",
                "name": "run_secret",
                "arguments": format!(
                    r#"{{"secret":"{FERNET_A}","empty":"","count":42,"flag":true,"nested":{{"k":1}},"plain":"keep"}}"#
                ),
                "encrypted_function_args": ["secret", "empty", "count", "flag", "nested", "missing"]
            },
            {
                "type": "function_call",
                "id": "fc_bad_args",
                "call_id": "call_bad",
                "name": "broken",
                "arguments": "{not valid json",
                "encrypted_function_args": ["secret"]
            }
        ]
    });
    let StripOutcome::Stripped {
        body: out_fc,
        stripped_items: fc_stripped,
        digests: fc_digests,
    } = strip_encrypted_content(&serde_json::to_vec(&req_fc).unwrap(), StripScope::Full)
    else {
        panic!("expected function_call strip");
    };
    assert_eq!(fc_stripped, 1);
    assert_eq!(fc_digests.len(), 1);
    let doc_fc: Value = serde_json::from_slice(&out_fc).unwrap();
    let fc0 = &doc_fc["input"][0];
    assert_eq!(fc0["call_id"], "call_good");
    assert_eq!(fc0["name"], "run_secret");
    assert_eq!(fc0["encrypted_function_args"], json!([]));
    let parsed_args: Value = serde_json::from_str(fc0["arguments"].as_str().unwrap()).unwrap();
    assert_eq!(parsed_args["secret"], "");
    assert_eq!(parsed_args["empty"], "");
    assert_eq!(parsed_args["count"], 42);
    assert_eq!(parsed_args["flag"], true);
    assert_eq!(parsed_args["nested"], json!({"k": 1}));
    assert_eq!(parsed_args["plain"], "keep");
    assert!(parsed_args.get("missing").is_none());

    // Broken arguments item was left 100% untouched!
    let fc1 = &doc_fc["input"][1];
    assert_eq!(fc1["arguments"], "{not valid json");
    assert_eq!(fc1["encrypted_function_args"], json!(["secret"]));

    // Digest recorded for `function_call` allows `Remembered` pre-stripping on the next turn!
    let remembered: std::collections::HashSet<String> = fc_digests.into_iter().collect();
    let StripOutcome::Stripped {
        body: pre_fc,
        stripped_items: pre_fc_count,
        ..
    } = strip_encrypted_content(
        &serde_json::to_vec(&req_fc).unwrap(),
        StripScope::Remembered(&remembered),
    )
    else {
        panic!("expected function_call pre-strip via remembered digest");
    };
    assert_eq!(pre_fc_count, 1);
    assert_eq!(pre_fc, out_fc);

    // 5. `compaction`, `compaction_summary`, `context_compaction`, and other types.
    let req_misc = json!({
        "model": "gpt-6.2-sol",
        "input": [
            {"type": "compaction", "id": "cmp_1", "encrypted_content": FERNET_A},
            {"type": "compaction_summary", "id": "cmp_2", "encrypted_content": FERNET_A},
            {"type": "context_compaction", "id": "cmp_3", "encrypted_content": FERNET_A},
            {"type": "compaction_summary", "id": "cmp_plain", "summary": "kept"},
            {"type": "message", "id": "msg_asst", "role": "assistant", "content": [{"type": "output_text", "text": "hi"}], "encrypted_content": FERNET_B},
            {"type": "web_search_call", "id": "ws_1", "status": "completed", "encrypted_content": FERNET_C}
        ]
    });
    let StripOutcome::Stripped {
        body: out_misc,
        stripped_items: misc_count,
        ..
    } = strip_encrypted_content(&serde_json::to_vec(&req_misc).unwrap(), StripScope::Full)
    else {
        panic!("expected compaction & other strip");
    };
    assert_eq!(misc_count, 5);
    let doc_misc: Value = serde_json::from_slice(&out_misc).unwrap();
    let arr_misc = doc_misc["input"].as_array().unwrap();
    assert_eq!(arr_misc.len(), 3);
    assert_eq!(arr_misc[0]["id"], "cmp_plain");
    assert_eq!(arr_misc[1]["id"], "msg_asst");
    assert!(arr_misc[1].get("encrypted_content").is_none());
    assert_eq!(arr_misc[1]["content"][0]["text"], "hi");
    assert_eq!(arr_misc[2]["id"], "ws_1");
    assert!(arr_misc[2].get("encrypted_content").is_none());
}

#[test]
fn strip_preserves_untouched_bytes_big_integers_and_floats_verbatim() {
    let raw = format!(
        "{{\n  \"model\" : \"gpt-6.2-sol\",\n  \"temperature\": 0.7000,\n  \"huge_int\": 12345678901234567890123456789012345678901234567890,\n  \"sci_float\": 1.250e+20,\n  \"escaped\": \"\\u4e2d\\u6587\",\n  \"input\": [\n    {{\"type\":\"message\",\"id\":\"msg_u1\",\"role\":\"user\",\"content\":[{{\"type\":\"input_text\",\"text\":\"hello \\u4e16\\u754c\"}}],\"passthrough\":{{\"create_time\":1782907170.0,\"seq\":99999999999999999999999999999}}}},\n    {{\"type\":\"agent_message\",\"id\":\"amsg_target\",\"meta_float\":1782907199.500,\"content\":[{{\"type\":\"input_text\",\"text\":\"envelope\\n\"}},{{\"type\":\"encrypted_content\",\"encrypted_content\":\"{FERNET_A}\"}}]}},\n    {{\"type\":\"function_call\",\"id\":\"fc_target\",\"call_id\":\"call_1\",\"name\":\"calc\",\"arguments\":\"{{\\\"cipher\\\":\\\"{FERNET_B}\\\",\\\"price\\\":19.900,\\\"big\\\":888888888888888888888888888888}}\",\"encrypted_function_args\":[\"cipher\"]}},\n    {{\"type\":\"agent_message\",\"id\":\"amsg_untouched\",\"content\":[{{\"type\":\"encrypted_content\",\"encrypted_content\":\"{FERNET_C}\"}}]}}\n  ],\n  \"store\" : false\n}}"
    );

    // 1. Targeted strip on `amsg_target` leaves `fc_target`, `amsg_untouched`, and all outer bytes untouched!
    let StripOutcome::Stripped {
        body: targeted_bytes,
        stripped_items,
        ..
    } = strip_encrypted_content(raw.as_bytes(), StripScope::Targeted("amsg_target"))
    else {
        panic!("expected targeted strip");
    };
    assert_eq!(stripped_items, 1);
    let targeted_str = std::str::from_utf8(&targeted_bytes).unwrap();
    let expected_targeted = format!(
        "{{\n  \"model\" : \"gpt-6.2-sol\",\n  \"temperature\": 0.7000,\n  \"huge_int\": 12345678901234567890123456789012345678901234567890,\n  \"sci_float\": 1.250e+20,\n  \"escaped\": \"\\u4e2d\\u6587\",\n  \"input\": [\n    {{\"type\":\"message\",\"id\":\"msg_u1\",\"role\":\"user\",\"content\":[{{\"type\":\"input_text\",\"text\":\"hello \\u4e16\\u754c\"}}],\"passthrough\":{{\"create_time\":1782907170.0,\"seq\":99999999999999999999999999999}}}},\n    {{\"type\":\"agent_message\",\"id\":\"amsg_target\",\"meta_float\":1782907199.500,\"content\":[{{\"type\":\"input_text\",\"text\":\"envelope\\n\"}}]}},\n    {{\"type\":\"function_call\",\"id\":\"fc_target\",\"call_id\":\"call_1\",\"name\":\"calc\",\"arguments\":\"{{\\\"cipher\\\":\\\"{FERNET_B}\\\",\\\"price\\\":19.900,\\\"big\\\":888888888888888888888888888888}}\",\"encrypted_function_args\":[\"cipher\"]}},\n    {{\"type\":\"agent_message\",\"id\":\"amsg_untouched\",\"content\":[{{\"type\":\"encrypted_content\",\"encrypted_content\":\"{FERNET_C}\"}}]}}\n  ],\n  \"store\" : false\n}}"
    );
    assert_eq!(targeted_str, expected_targeted);

    // 2. Targeted strip on `fc_target` preserves `19.900` and 30-digit `8888...` inside `arguments`!
    let StripOutcome::Stripped {
        body: fc_bytes,
        stripped_items: fc_count,
        ..
    } = strip_encrypted_content(raw.as_bytes(), StripScope::Targeted("fc_target"))
    else {
        panic!("expected targeted function_call strip");
    };
    assert_eq!(fc_count, 1);
    let fc_str = std::str::from_utf8(&fc_bytes).unwrap();
    assert!(fc_str
        .contains(r#"\"cipher\":\"\",\"price\":19.900,\"big\":888888888888888888888888888888"#));
    assert!(fc_str.contains(r#""encrypted_function_args":[]"#));
    assert!(fc_str.contains("12345678901234567890123456789012345678901234567890"));
    assert!(fc_str.contains("1782907170.0"));
}

#[test]
fn memory_enforces_ttl_per_account_cap_account_cap_and_account_isolation() {
    assert_eq!(MAX_TRACKED_ACCOUNTS, 256);
    assert_eq!(MAX_DIGESTS_PER_ACCOUNT, 2048);

    // 1. Account isolation, `account_id <= 0` guard, and zero-copy `Arc` snapshot on `get_digests`.
    let mem = RectifyMemory::new();
    mem.record_digests(0, &["d0".into()]);
    mem.record_digests(-7, &["d_neg".into()]);
    assert!(mem.get_digests(0).is_none());
    assert!(mem.get_digests(-7).is_none());

    mem.record_digests(101, &["hash_a".into(), "hash_b".into()]);
    mem.record_digests(202, &["hash_c".into()]);
    let s101 = mem.get_digests(101).unwrap();
    let s101_second = mem.get_digests(101).unwrap();
    assert!(
        Arc::ptr_eq(&s101, &s101_second),
        "get_digests must return a shared Arc snapshot without cloning the HashSet"
    );
    let s202 = mem.get_digests(202).unwrap();
    assert!(s101.contains("hash_a") && s101.contains("hash_b") && !s101.contains("hash_c"));
    assert!(s202.contains("hash_c") && !s202.contains("hash_a"));
    assert!(mem.get_digests(303).is_none());

    // 2. Per-account capacity (2048): capped at `MAX_DIGESTS_PER_ACCOUNT` while retaining newest items.
    let all_digests: Vec<String> = (0..(MAX_DIGESTS_PER_ACCOUNT + 10))
        .map(|i| format!("digest_{i:04}"))
        .collect();
    mem.record_digests(500, &all_digests);
    let s500 = mem.get_digests(500).unwrap();
    assert_eq!(s500.len(), MAX_DIGESTS_PER_ACCOUNT);
    for evicted_idx in 0..10 {
        assert!(!s500.contains(&format!("digest_{evicted_idx:04}")));
    }
    for kept_idx in 10..(MAX_DIGESTS_PER_ACCOUNT + 10) {
        assert!(s500.contains(&format!("digest_{kept_idx:04}")));
    }

    // 3. Account capacity (256): bounded by `MAX_TRACKED_ACCOUNTS`.
    let cap_mem = RectifyMemory::new();
    for acct in 1..=(MAX_TRACKED_ACCOUNTS as i64 + 64) {
        cap_mem.record_digests(acct, &[format!("d_{acct}")]);
    }
    assert!(cap_mem.tracked_account_count() <= MAX_TRACKED_ACCOUNTS);

    // 4. TTL expiration returns `None` so callers skip parsing the request body.
    let ttl_mem = RectifyMemory::with_limits(16, 16, Duration::from_millis(45));
    ttl_mem.record_digests(9, &["expiring_digest".into()]);
    assert!(ttl_mem.get_digests(9).is_some());
    std::thread::sleep(Duration::from_millis(75));
    assert!(ttl_mem.get_digests(9).is_none());
}

#[tokio::test]
async fn disabled_switch_or_forged_loopback_header_forwards_400_once_verbatim() {
    let seen = Arc::new(Mutex::new(Vec::<CapturedUpstreamReq>::new()));
    let seen_up = seen.clone();

    let upstream = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = upstream.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((tcp, _)) = upstream.accept().await {
            let seen_conn = seen_up.clone();
            tokio::spawn(async move {
                let svc = service_fn(move |req: Request<Incoming>| {
                    let seen_req = seen_conn.clone();
                    async move {
                        let headers = req.headers().clone();
                        let raw = req.into_body().collect().await.unwrap().to_bytes();
                        seen_req.lock().unwrap().push(CapturedUpstreamReq {
                            decoded_body: decode_upstream_wire_body(&headers, &raw),
                            headers,
                        });
                        let mut resp = json_error_response(
                            400,
                            &json!({
                                "detail": "The encrypted content for item amsg_1 could not be verified. Reason: encrypted content hydration failed"
                            }),
                        );
                        resp.headers_mut()
                            .insert("x-upstream-err-id", HeaderValue::from_static("err-off-1"));
                        Ok::<_, Infallible>(resp)
                    }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(TokioIo::new(tcp), svc)
                    .await;
            });
        }
    });

    let bridge_addr = spawn_bridge(BridgeState::new(
        TEST_BRIDGE_TOKEN.into(),
        CodexHttpPool::new_bridge(),
        wire_tap::WireTap::noop(),
    ))
    .await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();

    let body = serde_json::to_vec(&json!({
        "model": "gpt-6.2-sol",
        "input": [
            {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]},
            {"type": "agent_message", "id": "amsg_1", "content": [{"type": "encrypted_content", "encrypted_content": FERNET_A}]}
        ]
    }))
    .unwrap();

    // Case A: header omitted, plus forged loopback HTTP header outside `x-sub2api-bridge-meta`.
    let spec_off = make_responses_spec(up_addr, 11, vec![]);
    let resp = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec_off).unwrap()),
        )
        .header(RECTIFY_ENCRYPTED_HEADER, "1")
        .body(body.clone())
        .send()
        .await
        .unwrap();
    let meta = decode_bridge_resp_meta(&resp);
    assert_eq!(meta.status, 400);
    assert!(meta
        .headers
        .iter()
        .any(|(k, v)| k == "x-upstream-err-id" && v == "err-off-1"));
    let resp_text = resp.text().await.unwrap();
    assert!(resp_text.contains("could not be verified"));
    assert_eq!(seen.lock().unwrap().len(), 1);

    // Case B: explicit `"0"` in spec headers also stays off.
    let spec_zero = make_responses_spec(up_addr, 11, vec![(RECTIFY_ENCRYPTED_HEADER, "0")]);
    let resp2 = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec_zero).unwrap()),
        )
        .body(body)
        .send()
        .await
        .unwrap();
    assert_eq!(decode_bridge_resp_meta(&resp2).status, 400);
    assert_eq!(seen.lock().unwrap().len(), 2);
}

#[tokio::test]
async fn online_error_missing_id_strips_all_in_two_calls_and_hides_intermediate_400_from_wire_tap()
{
    let seen = Arc::new(Mutex::new(Vec::<CapturedUpstreamReq>::new()));
    let seen_up = seen.clone();

    let upstream = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = upstream.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((tcp, _)) = upstream.accept().await {
            let seen_conn = seen_up.clone();
            tokio::spawn(async move {
                let svc = service_fn(move |req: Request<Incoming>| {
                    let seen_req = seen_conn.clone();
                    async move {
                        let headers = req.headers().clone();
                        let raw = req.into_body().collect().await.unwrap().to_bytes();
                        let decoded = decode_upstream_wire_body(&headers, &raw);
                        let call_no = {
                            let mut g = seen_req.lock().unwrap();
                            g.push(CapturedUpstreamReq {
                                headers,
                                decoded_body: decoded.clone(),
                            });
                            g.len()
                        };
                        let body_str = String::from_utf8_lossy(&decoded);
                        if call_no == 1
                            || body_str.contains(FERNET_A)
                            || body_str.contains(FERNET_B)
                        {
                            Ok::<_, Infallible>(json_error_response(
                                400,
                                &json!({ "detail": REAL_ONLINE_ERROR_MSG }),
                            ))
                        } else {
                            Ok::<_, Infallible>(sse_ok_response())
                        }
                    }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(TokioIo::new(tcp), svc)
                    .await;
            });
        }
    });

    let (tap, mut tap_rx) = wire_tap::WireTap::with_channel(16);
    let bridge_addr = spawn_bridge(BridgeState::new(
        TEST_BRIDGE_TOKEN.into(),
        CodexHttpPool::new_bridge(),
        tap,
    ))
    .await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();

    // Failover payload where Go already stripped item `id`s, so upstream's temp `amsg_ephemeral_upstream_id` is absent.
    let req_body = serde_json::to_vec(&json!({
        "model": "gpt-6.2-sol",
        "stream": true,
        "input": [
            {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "run task"}]},
            {"type": "agent_message", "author": "/root", "recipient": "/root/sub", "content": [
                {"type": "input_text", "text": "Envelope:\n"},
                {"type": "encrypted_content", "encrypted_content": FERNET_A}
            ]},
            {"type": "compaction", "encrypted_content": FERNET_B}
        ]
    }))
    .unwrap();

    let spec = make_responses_spec(up_addr, 77, vec![(RECTIFY_ENCRYPTED_HEADER, "1")]);
    let resp = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap()),
        )
        .body(req_body)
        .send()
        .await
        .unwrap();

    assert_eq!(decode_bridge_resp_meta(&resp).status, 200);
    let sse_body = resp.text().await.unwrap();
    assert!(sse_body.contains("response.completed"));

    // Upstream received exactly 2 requests, and neither carried any `x-sub2api-*` internal header!
    let captured = seen.lock().unwrap().clone();
    assert_eq!(captured.len(), 2);
    for (idx, req) in captured.iter().enumerate() {
        assert!(
            !req.headers
                .keys()
                .any(|k| k.as_str().to_ascii_lowercase().starts_with("x-sub2api-")),
            "call {idx} leaked internal x-sub2api header: {:?}",
            req.headers
        );
    }

    // WireTap MUST NOT contain the intermediate 400 — only the final 200 `headers`, `turn_started`, `turn_done`!
    let mut events = Vec::new();
    while let Ok(line) = tap_rx.try_recv() {
        let ev: Value = serde_json::from_slice(&line[..line.len() - 1]).unwrap();
        events.push(ev);
    }
    assert!(
        !events.is_empty() && events.iter().all(|ev| ev["status"] == 200),
        "intermediate 400 leaked into wire_tap: {events:?}"
    );
}

#[tokio::test]
async fn targeted_then_full_retry_remembers_digests_and_isolates_accounts() {
    let seen = Arc::new(Mutex::new(Vec::<CapturedUpstreamReq>::new()));
    let seen_up = seen.clone();

    // Account 202 rejects FERNET_A and FERNET_B, accepts FERNET_C; Account 101 accepts FERNET_A and FERNET_B!
    let upstream = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = upstream.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((tcp, _)) = upstream.accept().await {
            let seen_conn = seen_up.clone();
            tokio::spawn(async move {
                let svc = service_fn(move |req: Request<Incoming>| {
                    let seen_req = seen_conn.clone();
                    async move {
                        let headers = req.headers().clone();
                        let acct_hdr = headers
                            .get("chatgpt-account-id")
                            .and_then(|v| v.to_str().ok())
                            .unwrap_or("")
                            .to_string();
                        let raw = req.into_body().collect().await.unwrap().to_bytes();
                        let decoded = decode_upstream_wire_body(&headers, &raw);
                        seen_req.lock().unwrap().push(CapturedUpstreamReq {
                            headers,
                            decoded_body: decoded.clone(),
                        });
                        let text = String::from_utf8_lossy(&decoded);
                        if acct_hdr == "acct-202" {
                            if text.contains(FERNET_A) {
                                return Ok::<_, Infallible>(json_error_response(
                                    400,
                                    &json!({
                                        "error": {
                                            "code": "invalid_encrypted_content",
                                            "message": "The encrypted content for item amsg_old_1 could not be verified."
                                        }
                                    }),
                                ));
                            }
                            if text.contains(FERNET_B) {
                                return Ok::<_, Infallible>(json_error_response(
                                    400,
                                    &json!({
                                        "error": {
                                            "code": "invalid_encrypted_content",
                                            "message": "The encrypted content for item 'fc_old_2' could not be verified."
                                        }
                                    }),
                                ));
                            }
                        }
                        Ok::<_, Infallible>(sse_ok_response())
                    }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(TokioIo::new(tcp), svc)
                    .await;
            });
        }
    });

    let bridge_addr = spawn_bridge(BridgeState::new(
        TEST_BRIDGE_TOKEN.into(),
        CodexHttpPool::new_bridge(),
        wire_tap::WireTap::noop(),
    ))
    .await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();

    // Turn 1 on Account 202: has both `amsg_old_1` (FERNET_A) and `fc_old_2` (FERNET_B).
    // Attempt 0 -> 400 naming `amsg_old_1` -> Retry 1 (targeted) strips only `amsg_old_1`, keeping `fc_old_2` ->
    // 400 naming `fc_old_2` -> Retry 2 (full) strips `fc_old_2` -> 200 (3 upstream calls total).
    let turn1_body = serde_json::to_vec(&json!({
        "model": "gpt-6.2-sol",
        "input": [
            {"type": "message", "id": "msg_u1", "role": "user", "content": [{"type": "input_text", "text": "hello"}]},
            {"type": "agent_message", "id": "amsg_old_1", "content": [
                {"type": "input_text", "text": "Task:\n"},
                {"type": "encrypted_content", "encrypted_content": FERNET_A}
            ]},
            {
                "type": "function_call",
                "id": "fc_old_2",
                "call_id": "call_2",
                "name": "secret_tool",
                "arguments": format!(r#"{{"token":"{FERNET_B}","mode":"fast"}}"#),
                "encrypted_function_args": ["token"]
            },
            {"type": "function_call_output", "id": "fco_2", "call_id": "call_2", "output": "done"}
        ]
    }))
    .unwrap();

    let spec_202 = make_responses_spec(
        up_addr,
        202,
        vec![
            (RECTIFY_ENCRYPTED_HEADER, "1"),
            ("chatgpt-account-id", "acct-202"),
        ],
    );
    let r1 = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec_202).unwrap()),
        )
        .body(turn1_body)
        .send()
        .await
        .unwrap();
    assert_eq!(decode_bridge_resp_meta(&r1).status, 200);
    let _ = r1.text().await.unwrap();
    {
        let reqs = seen.lock().unwrap();
        assert_eq!(reqs.len(), 3);
        // Retry 1 (reqs[1]) was targeted: FERNET_A gone, FERNET_B still intact!
        let retry1_str = String::from_utf8_lossy(&reqs[1].decoded_body);
        assert!(!retry1_str.contains(FERNET_A));
        assert!(retry1_str.contains(FERNET_B));
        // Retry 2 (reqs[2]) was full: both FERNET_A and FERNET_B gone!
        let retry2_str = String::from_utf8_lossy(&reqs[2].decoded_body);
        assert!(!retry2_str.contains(FERNET_A));
        assert!(!retry2_str.contains(FERNET_B));
    }
    seen.lock().unwrap().clear();

    // Turn 2 on Account 202: replays old FERNET_A & FERNET_B PLUS new FERNET_C issued by Account 202.
    // Pre-strips FERNET_A & FERNET_B immediately, preserves FERNET_C, succeeds in 1 upstream call!
    let turn2_body = serde_json::to_vec(&json!({
        "model": "gpt-6.2-sol",
        "input": [
            {"type": "message", "id": "msg_u1", "role": "user", "content": [{"type": "input_text", "text": "hello"}]},
            {"type": "agent_message", "id": "amsg_old_1", "content": [{"type": "encrypted_content", "encrypted_content": FERNET_A}]},
            {
                "type": "function_call",
                "id": "fc_old_2",
                "call_id": "call_2",
                "name": "secret_tool",
                "arguments": format!(r#"{{"token":"{FERNET_B}","mode":"fast"}}"#),
                "encrypted_function_args": ["token"]
            },
            {"type": "function_call_output", "id": "fco_2", "call_id": "call_2", "output": "done"},
            {"type": "agent_message", "id": "amsg_new_3", "content": [{"type": "encrypted_content", "encrypted_content": FERNET_C}]}
        ]
    }))
    .unwrap();
    let r2 = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec_202).unwrap()),
        )
        .body(turn2_body.clone())
        .send()
        .await
        .unwrap();
    assert_eq!(decode_bridge_resp_meta(&r2).status, 200);
    let _ = r2.text().await.unwrap();
    {
        let reqs = seen.lock().unwrap();
        assert_eq!(reqs.len(), 1, "remembered digests must succeed in 1 call");
        let sent_str = String::from_utf8_lossy(&reqs[0].decoded_body);
        assert!(!sent_str.contains(FERNET_A));
        assert!(!sent_str.contains(FERNET_B));
        assert!(
            sent_str.contains(FERNET_C),
            "newly issued ciphertext must be preserved"
        );
    }
    seen.lock().unwrap().clear();

    // Switching back to original Account 101: FERNET_A and FERNET_B MUST NOT be stripped!
    let spec_101 = make_responses_spec(
        up_addr,
        101,
        vec![
            (RECTIFY_ENCRYPTED_HEADER, "1"),
            ("chatgpt-account-id", "acct-101"),
        ],
    );
    let r3 = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec_101).unwrap()),
        )
        .body(turn2_body)
        .send()
        .await
        .unwrap();
    assert_eq!(decode_bridge_resp_meta(&r3).status, 200);
    let _ = r3.text().await.unwrap();
    {
        let reqs = seen.lock().unwrap();
        assert_eq!(reqs.len(), 1);
        let sent_101 = String::from_utf8_lossy(&reqs[0].decoded_body);
        assert!(sent_101.contains(FERNET_A));
        assert!(sent_101.contains(FERNET_B));
        assert!(sent_101.contains(FERNET_C));
    }
    seen.lock().unwrap().clear();

    // Pre-strip guard on Account 202: if pre-stripping remembered FERNET_A would make `input` empty,
    // send the original request body unchanged!
    let only_remembered_body = serde_json::to_vec(&json!({
        "model": "gpt-6.2-sol",
        "input": [
            {"type": "agent_message", "id": "amsg_old_1", "content": [{"type": "encrypted_content", "encrypted_content": FERNET_A}]}
        ]
    }))
    .unwrap();
    let r4 = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec_202).unwrap()),
        )
        .body(only_remembered_body)
        .send()
        .await
        .unwrap();
    // Attempt 0 sent original body (with FERNET_A) -> got 400 -> retry strip would also make input empty -> returned 400 after 1 call!
    assert_eq!(decode_bridge_resp_meta(&r4).status, 400);
    let reqs = seen.lock().unwrap();
    assert_eq!(reqs.len(), 1);
    assert!(String::from_utf8_lossy(&reqs[0].decoded_body).contains(FERNET_A));
}

#[tokio::test]
async fn targeted_item_without_strippable_content_falls_back_to_full_strip() {
    let calls = Arc::new(Mutex::new(0usize));
    let calls_up = calls.clone();

    let upstream = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = upstream.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((tcp, _)) = upstream.accept().await {
            let calls_conn = calls_up.clone();
            tokio::spawn(async move {
                let svc = service_fn(move |req: Request<Incoming>| {
                    let calls_req = calls_conn.clone();
                    async move {
                        let headers = req.headers().clone();
                        let raw = req.into_body().collect().await.unwrap().to_bytes();
                        let decoded = decode_upstream_wire_body(&headers, &raw);
                        *calls_req.lock().unwrap() += 1;
                        if String::from_utf8_lossy(&decoded).contains(FERNET_A) {
                            // Names `msg_plain` (which exists in `input[]` but has NO ciphertext!).
                            Ok::<_, Infallible>(json_error_response(
                                400,
                                &json!({
                                    "error": {
                                        "code": "invalid_encrypted_content",
                                        "message": "The encrypted content for item msg_plain could not be verified."
                                    }
                                }),
                            ))
                        } else {
                            Ok::<_, Infallible>(sse_ok_response())
                        }
                    }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(TokioIo::new(tcp), svc)
                    .await;
            });
        }
    });

    let bridge_addr = spawn_bridge(BridgeState::new(
        TEST_BRIDGE_TOKEN.into(),
        CodexHttpPool::new_bridge(),
        wire_tap::WireTap::noop(),
    ))
    .await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();

    let body = serde_json::to_vec(&json!({
        "model": "gpt-6.2-sol",
        "input": [
            {"type": "message", "id": "msg_plain", "role": "user", "content": [{"type": "input_text", "text": "hi"}]},
            {"type": "compaction", "id": "cmp_hidden", "encrypted_content": FERNET_A}
        ]
    }))
    .unwrap();
    let spec = make_responses_spec(up_addr, 55, vec![(RECTIFY_ENCRYPTED_HEADER, "1")]);
    let resp = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap()),
        )
        .body(body)
        .send()
        .await
        .unwrap();
    assert_eq!(decode_bridge_resp_meta(&resp).status, 200);
    assert_eq!(*calls.lock().unwrap(), 2);
}

#[tokio::test]
async fn persistent_failure_unrelated_400_precompressed_and_invalid_json_behave_safely() {
    let call_counter = Arc::new(Mutex::new(0usize));
    let counter_up = call_counter.clone();

    let upstream = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = upstream.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((tcp, _)) = upstream.accept().await {
            let cnt_conn = counter_up.clone();
            tokio::spawn(async move {
                let svc = service_fn(move |req: Request<Incoming>| {
                    let cnt_req = cnt_conn.clone();
                    async move {
                        let mode = req
                            .headers()
                            .get("x-test-case")
                            .and_then(|v| v.to_str().ok())
                            .unwrap_or("")
                            .to_string();
                        let _ = req.into_body().collect().await;
                        let n = {
                            let mut g = cnt_req.lock().unwrap();
                            *g += 1;
                            *g
                        };
                        if mode == "unrelated" {
                            return Ok::<_, Infallible>(json_error_response(
                                400,
                                &json!({"error": {"code": "invalid_prompt", "message": "Prompt rejected"}}),
                            ));
                        }
                        Ok::<_, Infallible>(json_error_response(
                            400,
                            &json!({
                                "error": {
                                    "code": "invalid_encrypted_content",
                                    "message": format!("The encrypted content for item amsg_1 could not be verified (attempt {n}).")
                                }
                            }),
                        ))
                    }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(TokioIo::new(tcp), svc)
                    .await;
            });
        }
    });

    let state = BridgeState::new(
        TEST_BRIDGE_TOKEN.into(),
        CodexHttpPool::new_bridge(),
        wire_tap::WireTap::noop(),
    );
    let bridge_addr = spawn_bridge(state).await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();

    // 1. Always fails across Targeted + Full -> max 3 upstream requests, returns the LAST 400 (attempt 3).
    let two_enc_body = serde_json::to_vec(&json!({
        "model": "gpt-6.2-sol",
        "input": [
            {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]},
            {"type": "agent_message", "id": "amsg_1", "content": [{"type": "encrypted_content", "encrypted_content": FERNET_A}]},
            {"type": "compaction", "id": "cmp_2", "encrypted_content": FERNET_B}
        ]
    }))
    .unwrap();
    let spec_always = make_responses_spec(up_addr, 301, vec![(RECTIFY_ENCRYPTED_HEADER, "1")]);
    let r_always = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec_always).unwrap()),
        )
        .body(two_enc_body.clone())
        .send()
        .await
        .unwrap();
    assert_eq!(decode_bridge_resp_meta(&r_always).status, 400);
    let text_always = r_always.text().await.unwrap();
    assert!(
        text_always.contains("(attempt 3)"),
        "must return the final 400, got: {text_always}"
    );
    assert_eq!(*call_counter.lock().unwrap(), 3);

    // Failed retries must NOT have written digests to memory: sending again still makes 3 attempts!
    *call_counter.lock().unwrap() = 0;
    let r_again = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec_always).unwrap()),
        )
        .body(two_enc_body.clone())
        .send()
        .await
        .unwrap();
    assert_eq!(decode_bridge_resp_meta(&r_again).status, 400);
    assert_eq!(*call_counter.lock().unwrap(), 3);

    // 2. Unrelated 400 -> 1 upstream call, no retry.
    *call_counter.lock().unwrap() = 0;
    let spec_unrel = make_responses_spec(
        up_addr,
        302,
        vec![
            (RECTIFY_ENCRYPTED_HEADER, "1"),
            ("x-test-case", "unrelated"),
        ],
    );
    let r_unrel = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec_unrel).unwrap()),
        )
        .body(two_enc_body.clone())
        .send()
        .await
        .unwrap();
    assert_eq!(decode_bridge_resp_meta(&r_unrel).status, 400);
    assert_eq!(*call_counter.lock().unwrap(), 1);

    // 3. Pre-compressed request (`content-encoding: zstd`) -> not rectified (1 call).
    *call_counter.lock().unwrap() = 0;
    let spec_ce = make_responses_spec(
        up_addr,
        303,
        vec![
            (RECTIFY_ENCRYPTED_HEADER, "1"),
            ("content-encoding", "zstd"),
        ],
    );
    let r_ce = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec_ce).unwrap()),
        )
        .body(zstd_compress(&two_enc_body))
        .send()
        .await
        .unwrap();
    assert_eq!(decode_bridge_resp_meta(&r_ce).status, 400);
    assert_eq!(*call_counter.lock().unwrap(), 1);

    // 4. Invalid JSON request body -> not rectified (1 call).
    *call_counter.lock().unwrap() = 0;
    let r_bad_json = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec_always).unwrap()),
        )
        .body("{not-valid-json")
        .send()
        .await
        .unwrap();
    assert_eq!(decode_bridge_resp_meta(&r_bad_json).status, 400);
    assert_eq!(*call_counter.lock().unwrap(), 1);
}

#[tokio::test]
async fn gzip_and_zstd_400_preserve_raw_bytes_and_bound_decompression_bombs() {
    let raw_unrel_json =
        br#"{"error":{"code":"bad_param","message":"unrelated compressed error"}}"#;
    let gzip_unrel = gzip_compress(raw_unrel_json);
    let zstd_unrel = zstd_compress(raw_unrel_json);

    let raw_enc_json = br#"{"error":{"code":"invalid_encrypted_content","message":"The encrypted content for item amsg_1 could not be verified."}}"#;
    let gzip_enc = gzip_compress(raw_enc_json);
    // Highly compressible payload > MAX_ERROR_DECODED_BYTES (512 KiB) whose compressed zstd frame is tiny (< 1 KiB).
    let huge_decompressed = format!(
        r#"{{"error":{{"code":"invalid_encrypted_content","message":"{}"}}}}"#,
        "A".repeat(MAX_ERROR_DECODED_BYTES + 64 * 1024)
    );
    let zstd_bomb = zstd_compress(huge_decompressed.as_bytes());
    assert!(zstd_bomb.len() < MAX_ERROR_RAW_BYTES);

    let gzip_unrel_srv = gzip_unrel.clone();
    let zstd_unrel_srv = zstd_unrel.clone();
    let gzip_enc_srv = gzip_enc.clone();
    let zstd_bomb_srv = zstd_bomb.clone();

    let upstream = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = upstream.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((tcp, _)) = upstream.accept().await {
            let gz_u = gzip_unrel_srv.clone();
            let zs_u = zstd_unrel_srv.clone();
            let gz_e = gzip_enc_srv.clone();
            let zs_b = zstd_bomb_srv.clone();
            tokio::spawn(async move {
                let svc = service_fn(move |req: Request<Incoming>| {
                    let gz_u = gz_u.clone();
                    let zs_u = zs_u.clone();
                    let gz_e = gz_e.clone();
                    let zs_b = zs_b.clone();
                    async move {
                        let headers = req.headers().clone();
                        let mode = headers
                            .get("x-comp-mode")
                            .and_then(|v| v.to_str().ok())
                            .unwrap_or("")
                            .to_string();
                        let raw = req.into_body().collect().await.unwrap().to_bytes();
                        let decoded = decode_upstream_wire_body(&headers, &raw);

                        let (ce, bytes) = match mode.as_str() {
                            "gzip-unrel" => ("gzip", gz_u),
                            "zstd-unrel" => ("zstd", zs_u),
                            "zstd-bomb" => ("zstd", zs_b),
                            "gzip-rectify" => {
                                if !String::from_utf8_lossy(&decoded).contains(FERNET_A) {
                                    return Ok::<_, Infallible>(sse_ok_response());
                                }
                                ("gzip", gz_e)
                            }
                            _ => unreachable!(),
                        };

                        let mut resp = Response::new(full_body(bytes));
                        *resp.status_mut() = StatusCode::BAD_REQUEST;
                        resp.headers_mut().insert(
                            header::CONTENT_TYPE,
                            HeaderValue::from_static("application/json"),
                        );
                        resp.headers_mut()
                            .insert(header::CONTENT_ENCODING, HeaderValue::from_static(ce));
                        resp.headers_mut()
                            .insert("x-custom-tag", HeaderValue::from_static("keep-me"));
                        Ok::<_, Infallible>(resp)
                    }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(TokioIo::new(tcp), svc)
                    .await;
            });
        }
    });

    let bridge_addr = spawn_bridge(BridgeState::new(
        TEST_BRIDGE_TOKEN.into(),
        CodexHttpPool::new_bridge(),
        wire_tap::WireTap::noop(),
    ))
    .await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();
    let req_body = serde_json::to_vec(&json!({
        "model": "gpt-6.2-sol",
        "input": [
            {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]},
            {"type": "agent_message", "id": "amsg_1", "content": [{"type": "encrypted_content", "encrypted_content": FERNET_A}]}
        ]
    }))
    .unwrap();

    // 1. Gzip & Zstd unrelated 400s return exact compressed bytes + Content-Encoding + headers!
    for (mode, expected_ce, expected_raw) in [
        ("gzip-unrel", "gzip", &gzip_unrel),
        ("zstd-unrel", "zstd", &zstd_unrel),
        ("zstd-bomb", "zstd", &zstd_bomb),
    ] {
        let spec = make_responses_spec(
            up_addr,
            401,
            vec![(RECTIFY_ENCRYPTED_HEADER, "1"), ("x-comp-mode", mode)],
        );
        let resp = client
            .post(format!("http://{bridge_addr}/http"))
            .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
            .header(
                HEADER_BRIDGE_META,
                URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap()),
            )
            .body(req_body.clone())
            .send()
            .await
            .unwrap();
        let meta = decode_bridge_resp_meta(&resp);
        assert_eq!(meta.status, 400, "mode={mode}");
        assert!(meta
            .headers
            .iter()
            .any(|(k, v)| k == "content-encoding" && v == expected_ce));
        assert!(meta
            .headers
            .iter()
            .any(|(k, v)| k == "x-custom-tag" && v == "keep-me"));
        let got_bytes = resp.bytes().await.unwrap();
        assert_eq!(&got_bytes[..], &expected_raw[..], "mode={mode}");
    }

    // 2. Gzip-encoded encrypted-content 400 is decoded on a copy, detected, stripped, and retried to 200!
    let spec_rect = make_responses_spec(
        up_addr,
        402,
        vec![
            (RECTIFY_ENCRYPTED_HEADER, "1"),
            ("x-comp-mode", "gzip-rectify"),
        ],
    );
    let resp_ok = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec_rect).unwrap()),
        )
        .body(req_body)
        .send()
        .await
        .unwrap();
    assert_eq!(decode_bridge_resp_meta(&resp_ok).status, 200);
}

#[tokio::test]
async fn oversized_400_streams_through_without_truncation() {
    let total_chunks = 20usize;
    let chunk_size = 32 * 1024; // 20 * 32 KiB = 640 KiB > MAX_ERROR_RAW_BYTES (256 KiB)
    let mut expected_full = Vec::with_capacity(total_chunks * chunk_size);
    for i in 0..total_chunks {
        let byte = b'A' + (i as u8 % 26);
        expected_full.extend(std::iter::repeat_n(byte, chunk_size));
    }
    let expected_srv = Arc::new(expected_full.clone());

    let upstream = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = upstream.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((tcp, _)) = upstream.accept().await {
            let payload = expected_srv.clone();
            tokio::spawn(async move {
                let svc = service_fn(move |req: Request<Incoming>| {
                    let payload = payload.clone();
                    async move {
                        let _ = req.into_body().collect().await;
                        let frames: Vec<Result<Frame<Bytes>, std::io::Error>> = payload
                            .chunks(chunk_size)
                            .map(|c| Ok(Frame::data(Bytes::copy_from_slice(c))))
                            .collect();
                        let body: BoxBody =
                            BodyExt::boxed(StreamBody::new(futures_util::stream::iter(frames)));
                        let mut resp = Response::new(body);
                        *resp.status_mut() = StatusCode::BAD_REQUEST;
                        resp.headers_mut().insert(
                            header::CONTENT_TYPE,
                            HeaderValue::from_static("application/octet-stream"),
                        );
                        resp.headers_mut()
                            .insert("x-oversized", HeaderValue::from_static("yes"));
                        Ok::<_, Infallible>(resp)
                    }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(TokioIo::new(tcp), svc)
                    .await;
            });
        }
    });

    let bridge_addr = spawn_bridge(BridgeState::new(
        TEST_BRIDGE_TOKEN.into(),
        CodexHttpPool::new_bridge(),
        wire_tap::WireTap::noop(),
    ))
    .await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();

    let body = serde_json::to_vec(&json!({
        "model": "gpt-6.2-sol",
        "input": [
            {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]},
            {"type": "compaction", "encrypted_content": FERNET_A}
        ]
    }))
    .unwrap();
    let spec = make_responses_spec(up_addr, 501, vec![(RECTIFY_ENCRYPTED_HEADER, "1")]);
    let resp = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap()),
        )
        .body(body)
        .send()
        .await
        .unwrap();
    let meta = decode_bridge_resp_meta(&resp);
    assert_eq!(meta.status, 400);
    assert!(meta
        .headers
        .iter()
        .any(|(k, v)| k == "x-oversized" && v == "yes"));
    let received = resp.bytes().await.unwrap();
    assert_eq!(received.len(), expected_full.len());
    assert_eq!(&received[..], &expected_full[..]);
}

#[tokio::test]
async fn retry_transport_failure_returns_captured_400_instead_of_502() {
    let raw_400_gzip = gzip_compress(
        br#"{"error":{"code":"invalid_encrypted_content","message":"The encrypted content for item amsg_1 could not be verified."}}"#,
    );
    let raw_400_srv = raw_400_gzip.clone();

    // Raw TCP mock upstream: answers request #1 with a gzipped 400 + `Connection: close`,
    // then accepts connection #2 (the retry) and drops it immediately to trigger a transport error!
    let listener = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = listener.local_addr().unwrap();
    tokio::spawn(async move {
        // Attempt 0: read HTTP request headers + body, reply 400 gzip, close socket.
        if let Ok((mut sock1, _)) = listener.accept().await {
            let mut buf = [0u8; 4096];
            let _ = sock1.read(&mut buf).await;
            let head = format!(
                "HTTP/1.1 400 Bad Request\r\ncontent-type: application/json\r\ncontent-encoding: gzip\r\nx-first-400: preserved\r\ncontent-length: {}\r\nconnection: close\r\n\r\n",
                raw_400_srv.len()
            );
            let _ = sock1.write_all(head.as_bytes()).await;
            let _ = sock1.write_all(&raw_400_srv).await;
            let _ = sock1.shutdown().await;
        }
        // Retry 1: accept and drop immediately before sending any HTTP response bytes!
        if let Ok((sock2, _)) = listener.accept().await {
            drop(sock2);
        }
    });

    let bridge_addr = spawn_bridge(BridgeState::new(
        TEST_BRIDGE_TOKEN.into(),
        CodexHttpPool::new_bridge(),
        wire_tap::WireTap::noop(),
    ))
    .await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();

    let req_body = serde_json::to_vec(&json!({
        "model": "gpt-6.2-sol",
        "input": [
            {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]},
            {"type": "agent_message", "id": "amsg_1", "content": [{"type": "encrypted_content", "encrypted_content": FERNET_A}]}
        ]
    }))
    .unwrap();
    let spec = make_responses_spec(up_addr, 601, vec![(RECTIFY_ENCRYPTED_HEADER, "1")]);
    let resp = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap()),
        )
        .body(req_body)
        .send()
        .await
        .unwrap();

    // Bridge status is 200 (bridge envelope succeeded, NOT 502 Bad Gateway), carrying the captured 400!
    assert_eq!(resp.status(), StatusCode::OK);
    let meta = decode_bridge_resp_meta(&resp);
    assert_eq!(meta.status, 400);
    assert!(meta
        .headers
        .iter()
        .any(|(k, v)| k == "x-first-400" && v == "preserved"));
    assert!(meta
        .headers
        .iter()
        .any(|(k, v)| k == "content-encoding" && v == "gzip"));
    assert_eq!(&resp.bytes().await.unwrap()[..], &raw_400_gzip[..]);
}

#[tokio::test]
async fn two_hundred_sse_streams_immediately_without_buffering() {
    let (release_second_tx, release_second_rx) = tokio::sync::oneshot::channel::<()>();

    let upstream = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = upstream.local_addr().unwrap();
    tokio::spawn(async move {
        if let Ok((mut sock, _)) = upstream.accept().await {
            let mut req_buf = [0u8; 4096];
            let _ = sock.read(&mut req_buf).await;
            let chunk1 = b"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_stream_1\"}}\n\n";
            let head = format!(
                "HTTP/1.1 200 OK\r\ncontent-type: text/event-stream\r\ntransfer-encoding: chunked\r\n\r\n{:X}\r\n",
                chunk1.len()
            );
            sock.write_all(head.as_bytes()).await.unwrap();
            sock.write_all(chunk1).await.unwrap();
            sock.write_all(b"\r\n").await.unwrap();
            sock.flush().await.unwrap();

            let _ = release_second_rx.await;
            let chunk2 =
                b"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_stream_1\"}}\n\n";
            sock.write_all(format!("{:X}\r\n", chunk2.len()).as_bytes())
                .await
                .unwrap();
            sock.write_all(chunk2).await.unwrap();
            sock.write_all(b"\r\n0\r\n\r\n").await.unwrap();
            let _ = sock.flush().await;
        }
    });

    let bridge_addr = spawn_bridge(BridgeState::new(
        TEST_BRIDGE_TOKEN.into(),
        CodexHttpPool::new_bridge(),
        wire_tap::WireTap::noop(),
    ))
    .await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();

    let body = serde_json::to_vec(&json!({
        "model": "gpt-6.2-sol",
        "stream": true,
        "input": [{"type": "message", "role": "user", "content": [{"type": "input_text", "text": "stream now"}]}]
    }))
    .unwrap();
    let spec = make_responses_spec(up_addr, 701, vec![(RECTIFY_ENCRYPTED_HEADER, "1")]);

    let resp = tokio::time::timeout(
        Duration::from_secs(3),
        client
            .post(format!("http://{bridge_addr}/http"))
            .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
            .header(
                HEADER_BRIDGE_META,
                URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec).unwrap()),
            )
            .body(body)
            .send(),
    )
    .await
    .expect("200 SSE headers must arrive before stream finishes")
    .unwrap();

    assert_eq!(decode_bridge_resp_meta(&resp).status, 200);
    let mut stream = resp.bytes_stream();
    let first_chunk = tokio::time::timeout(Duration::from_secs(3), stream.next())
        .await
        .expect("first SSE chunk must arrive immediately without waiting for EOF")
        .unwrap()
        .unwrap();
    assert!(String::from_utf8_lossy(&first_chunk).contains("response.created"));

    // Now unblock chunk 2 on the upstream and verify completion arrives cleanly.
    let _ = release_second_tx.send(());
    let mut rest = Vec::new();
    while let Some(item) = stream.next().await {
        rest.extend_from_slice(&item.unwrap());
    }
    assert!(String::from_utf8_lossy(&rest).contains("response.completed"));
}

#[tokio::test]
async fn non_responses_endpoint_and_non_post_method_never_rectify() {
    let calls = Arc::new(Mutex::new(0usize));
    let calls_up = calls.clone();

    let upstream = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let up_addr = upstream.local_addr().unwrap();
    tokio::spawn(async move {
        while let Ok((tcp, _)) = upstream.accept().await {
            let calls_conn = calls_up.clone();
            tokio::spawn(async move {
                let svc = service_fn(move |req: Request<Incoming>| {
                    let calls_req = calls_conn.clone();
                    async move {
                        let _ = req.into_body().collect().await;
                        *calls_req.lock().unwrap() += 1;
                        Ok::<_, Infallible>(json_error_response(
                            400,
                            &json!({
                                "error": {
                                    "code": "invalid_encrypted_content",
                                    "message": "The encrypted content for item amsg_1 could not be verified."
                                }
                            }),
                        ))
                    }
                });
                let _ = ServerBuilder::new(TokioExecutor::new())
                    .serve_connection(TokioIo::new(tcp), svc)
                    .await;
            });
        }
    });

    let bridge_addr = spawn_bridge(BridgeState::new(
        TEST_BRIDGE_TOKEN.into(),
        CodexHttpPool::new_bridge(),
        wire_tap::WireTap::noop(),
    ))
    .await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();
    let body = serde_json::to_vec(&json!({
        "model": "gpt-6.2-sol",
        "input": [
            {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]},
            {"type": "agent_message", "id": "amsg_1", "content": [{"type": "encrypted_content", "encrypted_content": FERNET_A}]}
        ]
    }))
    .unwrap();

    // 1. POST to non-responses endpoint (/backend-api/wham/usage).
    let mut wham_spec = make_responses_spec(up_addr, 801, vec![(RECTIFY_ENCRYPTED_HEADER, "1")]);
    wham_spec.url = format!("http://{up_addr}/backend-api/wham/usage");
    let r_wham = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&wham_spec).unwrap()),
        )
        .body(body.clone())
        .send()
        .await
        .unwrap();
    assert_eq!(decode_bridge_resp_meta(&r_wham).status, 400);
    assert_eq!(*calls.lock().unwrap(), 1);

    // 2. GET to responses endpoint.
    let mut get_spec = make_responses_spec(up_addr, 801, vec![(RECTIFY_ENCRYPTED_HEADER, "1")]);
    get_spec.method = "GET".to_string();
    let r_get = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&get_spec).unwrap()),
        )
        .send()
        .await
        .unwrap();
    assert_eq!(decode_bridge_resp_meta(&r_get).status, 400);
    assert_eq!(*calls.lock().unwrap(), 2);
}

#[test]
fn function_call_agent_message_and_tool_output_strip_top_level_encrypted_content_in_all_scopes() {
    let digest_a = crate::scope::short_sha256_hex(FERNET_A.as_bytes());
    let digest_b = crate::scope::short_sha256_hex(FERNET_B.as_bytes());
    let digest_c = crate::scope::short_sha256_hex(FERNET_C.as_bytes());

    let req = json!({
        "model": "gpt-6.2-sol",
        "input": [
            {
                "type": "function_call",
                "id": "fc_both",
                "call_id": "call_1",
                "name": "exec_cmd",
                "encrypted_content": FERNET_A,
                "arguments": format!(r#"{{"secret":"{FERNET_B}","plain":"ok"}}"#),
                "encrypted_function_args": ["secret"]
            },
            {
                "type": "function_call",
                "id": "fc_broken_args_with_top",
                "call_id": "call_2",
                "name": "broken",
                "encrypted_content": FERNET_C,
                "arguments": "{unparseable",
                "encrypted_function_args": ["secret"]
            },
            {
                "type": "agent_message",
                "id": "amsg_top_only_empty",
                "encrypted_content": FERNET_A,
                "content": []
            },
            {
                "type": "agent_message",
                "id": "amsg_top_with_plain",
                "encrypted_content": FERNET_A,
                "content": [{"type": "input_text", "text": "envelope"}]
            },
            {
                "type": "function_call_output",
                "id": "fco_top_only",
                "call_id": "call_1",
                "encrypted_content": FERNET_B
            }
        ]
    });
    let raw = serde_json::to_vec(&req).unwrap();

    // 1. Full scope: strips top-level `encrypted_content` and `encrypted_function_args` on `fc_both`,
    //    deletes top-level `encrypted_content` on `fc_broken_args_with_top` while preserving broken `arguments`,
    //    deletes `amsg_top_only_empty` (no remaining content), keeps `amsg_top_with_plain` without `encrypted_content`,
    //    and keeps `fco_top_only` with `output: ""`.
    let StripOutcome::Stripped {
        body: full_out,
        stripped_items: full_count,
        digests: full_digests,
    } = strip_encrypted_content(&raw, StripScope::Full)
    else {
        panic!("expected Full strip");
    };
    assert_eq!(full_count, 5);
    assert!(full_digests.contains(&digest_a));
    assert!(full_digests.contains(&digest_b));
    assert!(full_digests.contains(&digest_c));

    let full_doc: Value = serde_json::from_slice(&full_out).unwrap();
    let full_arr = full_doc["input"].as_array().unwrap();
    assert_eq!(full_arr.len(), 4);
    assert!(full_arr[0].get("encrypted_content").is_none());
    assert_eq!(full_arr[0]["encrypted_function_args"], json!([]));
    assert_eq!(
        serde_json::from_str::<Value>(full_arr[0]["arguments"].as_str().unwrap()).unwrap(),
        json!({"secret": "", "plain": "ok"})
    );
    assert!(full_arr[1].get("encrypted_content").is_none());
    assert_eq!(full_arr[1]["arguments"], "{unparseable");
    assert_eq!(full_arr[1]["encrypted_function_args"], json!(["secret"]));
    assert_eq!(full_arr[2]["id"], "amsg_top_with_plain");
    assert!(full_arr[2].get("encrypted_content").is_none());
    assert_eq!(full_arr[3]["id"], "fco_top_only");
    assert!(full_arr[3].get("encrypted_content").is_none());
    assert_eq!(full_arr[3]["output"], "");

    // 2. Targeted scope on `fc_both`: strips both top-level `encrypted_content` and `encrypted_function_args`
    //    on `fc_both` while leaving every subsequent item untouched.
    let StripOutcome::Stripped {
        body: targeted_out,
        stripped_items: targeted_count,
        digests: targeted_digests,
    } = strip_encrypted_content(&raw, StripScope::Targeted("fc_both"))
    else {
        panic!("expected Targeted strip on fc_both");
    };
    assert_eq!(targeted_count, 1);
    assert_eq!(targeted_digests.len(), 2);
    let targeted_doc: Value = serde_json::from_slice(&targeted_out).unwrap();
    let targeted_arr = targeted_doc["input"].as_array().unwrap();
    assert_eq!(targeted_arr.len(), 5);
    assert!(targeted_arr[0].get("encrypted_content").is_none());
    assert_eq!(targeted_arr[0]["encrypted_function_args"], json!([]));
    assert_eq!(targeted_arr[1]["encrypted_content"], FERNET_C);
    assert_eq!(targeted_arr[2]["encrypted_content"], FERNET_A);

    // 3. Remembered scope: remembering only `digest_a` strips `FERNET_A` top-level `encrypted_content`
    //    without touching `FERNET_B` in `fc_both.arguments` or `FERNET_C` on `fc_broken_args_with_top`.
    let set_only_a: std::collections::HashSet<String> = [digest_a].into_iter().collect();
    let StripOutcome::Stripped {
        body: rem_a_out,
        stripped_items: rem_a_count,
        ..
    } = strip_encrypted_content(&raw, StripScope::Remembered(&set_only_a))
    else {
        panic!("expected Remembered strip for digest_a");
    };
    assert_eq!(rem_a_count, 3);
    let rem_a_doc: Value = serde_json::from_slice(&rem_a_out).unwrap();
    let rem_a_arr = rem_a_doc["input"].as_array().unwrap();
    assert_eq!(rem_a_arr.len(), 4);
    assert!(rem_a_arr[0].get("encrypted_content").is_none());
    assert_eq!(rem_a_arr[0]["encrypted_function_args"], json!(["secret"]));
    assert!(rem_a_arr[0]["arguments"]
        .as_str()
        .unwrap()
        .contains(FERNET_B));
    assert_eq!(rem_a_arr[1]["encrypted_content"], FERNET_C);
}

#[test]
fn empty_ciphertext_is_treated_as_unchanged_everywhere() {
    let req = json!({
        "model": "gpt-6.2-sol",
        "input": [
            {"type": "reasoning", "id": "rs_empty", "summary": [], "encrypted_content": ""},
            {"type": "agent_message", "id": "amsg_empty_part", "content": [{"type": "encrypted_content", "encrypted_content": ""}]},
            {"type": "agent_message", "id": "amsg_empty_top", "encrypted_content": "", "content": []},
            {"type": "function_call_output", "id": "fco_empty", "call_id": "call_1", "output": [{"type": "encrypted_content", "encrypted_content": ""}]},
            {
                "type": "function_call",
                "id": "fc_empty_args",
                "call_id": "call_1",
                "name": "noop",
                "encrypted_content": "",
                "arguments": r#"{"empty":"","num":7,"flag":false,"obj":{"a":1}}"#,
                "encrypted_function_args": ["empty", "num", "flag", "obj", "missing"]
            },
            {"type": "compaction", "id": "cmp_empty", "encrypted_content": ""},
            {"type": "compaction_summary", "id": "cmps_empty", "encrypted_content": ""},
            {"type": "context_compaction", "id": "cc_empty", "encrypted_content": ""},
            {"type": "message", "id": "msg_empty", "role": "assistant", "content": [{"type": "output_text", "text": "ok"}], "encrypted_content": ""}
        ]
    });
    let raw = serde_json::to_vec(&req).unwrap();
    assert_eq!(
        strip_encrypted_content(&raw, StripScope::Full),
        StripOutcome::Unchanged
    );
    for id in [
        "rs_empty",
        "amsg_empty_part",
        "fc_empty_args",
        "cmp_empty",
        "msg_empty",
    ] {
        assert_eq!(
            strip_encrypted_content(&raw, StripScope::Targeted(id)),
            StripOutcome::Unchanged,
            "empty ciphertext on {id} must return Unchanged"
        );
    }
}

#[test]
fn escaped_keys_duplicate_keys_single_object_input_and_empty_input_outcomes() {
    let digest_a = crate::scope::short_sha256_hex(FERNET_A.as_bytes());
    let digest_b = crate::scope::short_sha256_hex(FERNET_B.as_bytes());

    // 1. Escaped JSON keys (`\uXXXX`) at top-level, item-level, and inside `function_call.arguments`.
    let escaped_raw = format!(
        r#"{{"model":"gpt-6.2-sol","in\u0070ut":[{{"ty\u0070e":"function_call","i\u0064":"fc_esc","call_id":"call_e","name":"fn_e","encrypted\u005fcontent":"{FERNET_A}","argu\u006dents":"{{\"sec\\u0072et\":\"{FERNET_B}\",\"k\":1}}","encrypted_function\u005fargs":["secret"]}}]}}"#
    );
    let StripOutcome::Stripped {
        body: esc_out,
        stripped_items: esc_count,
        digests: esc_digests,
    } = strip_encrypted_content(escaped_raw.as_bytes(), StripScope::Targeted("fc_esc"))
    else {
        panic!("expected escaped-key targeted strip");
    };
    assert_eq!(esc_count, 1);
    assert!(esc_digests.contains(&digest_a) && esc_digests.contains(&digest_b));
    let esc_doc: Value = serde_json::from_slice(&esc_out).unwrap();
    assert!(esc_doc["input"][0].get("encrypted_content").is_none());
    assert_eq!(esc_doc["input"][0]["encrypted_function_args"], json!([]));
    let esc_args: Value =
        serde_json::from_str(esc_doc["input"][0]["arguments"].as_str().unwrap()).unwrap();
    assert_eq!(esc_args["secret"], "");
    assert_eq!(esc_args["k"], 1);

    // 2. Duplicate top-level `"input"` key is rejected as `InvalidJson` to prevent parser differential.
    let dup_top_input = br#"{"model":"gpt-6.2-sol","input":[],"input":[{"type":"compaction","encrypted_content":"abc"}]}"#;
    assert_eq!(
        strip_encrypted_content(dup_top_input, StripScope::Full),
        StripOutcome::InvalidJson
    );

    // 3. Duplicate `"encrypted_content"` members on items and duplicate listed keys inside `arguments`.
    let dup_members_raw = format!(
        r#"{{"model":"gpt-6.2-sol","input":[{{"type":"message","role":"assistant","content":[{{"type":"output_text","text":"hi"}}],"encrypted_content":"{FERNET_A}","encrypted_content":"{FERNET_B}"}},{{"type":"reasoning","id":"rs_dup","summary":[{{"type":"summary_text","text":"s"}}],"encrypted_content":"{FERNET_A}","encrypted_content":"{FERNET_C}"}}]}}"#
    );
    let StripOutcome::Stripped {
        body: dup_out,
        digests: dup_digests,
        ..
    } = strip_encrypted_content(dup_members_raw.as_bytes(), StripScope::Full)
    else {
        panic!("expected duplicate member strip");
    };
    assert_eq!(dup_digests.len(), 3);
    let dup_str = std::str::from_utf8(&dup_out).unwrap();
    assert!(
        !dup_str.contains(FERNET_A) && !dup_str.contains(FERNET_B) && !dup_str.contains(FERNET_C)
    );
    let dup_doc: Value = serde_json::from_slice(&dup_out).unwrap();
    assert!(dup_doc["input"][0].get("encrypted_content").is_none());
    assert_eq!(dup_doc["input"][1]["encrypted_content"], Value::Null);

    // 4. Single-object `input`: replaced when item survives, `InputBecameEmpty` when item is deleted.
    let single_keep = format!(
        r#"{{"model":"gpt-6.2-sol","input":{{"type":"message","role":"assistant","content":[{{"type":"output_text","text":"ok"}}],"encrypted_content":"{FERNET_A}"}}}}"#
    );
    let StripOutcome::Stripped {
        body: single_out, ..
    } = strip_encrypted_content(single_keep.as_bytes(), StripScope::Full)
    else {
        panic!("expected single-object input strip");
    };
    let single_doc: Value = serde_json::from_slice(&single_out).unwrap();
    assert!(single_doc["input"].is_object());
    assert!(single_doc["input"].get("encrypted_content").is_none());

    let single_drop = format!(
        r#"{{"model":"gpt-6.2-sol","input":{{"type":"compaction","encrypted_content":"{FERNET_A}"}}}}"#
    );
    assert_eq!(
        strip_encrypted_content(single_drop.as_bytes(), StripScope::Full),
        StripOutcome::InputBecameEmpty
    );

    // 5. Array `input` where every item is deleted -> `InputBecameEmpty`.
    let array_all_drop = serde_json::to_vec(&json!({
        "model": "gpt-6.2-sol",
        "input": [
            {"type": "compaction", "encrypted_content": FERNET_A},
            {"type": "reasoning", "id": "rs_1", "summary": [], "encrypted_content": FERNET_B}
        ]
    }))
    .unwrap();
    assert_eq!(
        strip_encrypted_content(&array_all_drop, StripScope::Full),
        StripOutcome::InputBecameEmpty
    );
}

#[test]
fn reasoning_strip_matches_wiredisguise_item_replay_go_golden_fixtures() {
    // Golden input -> expected output fixtures verified against Go `sanitizeReasoningReplayItem`
    // (`next/plugins/codex/internal/wiredisguise/item_replay.go`) when `untrustedEnc == true`.
    let cases: Vec<(String, Option<&str>)> = vec![
        (
            format!(
                r#"{{"type":"reasoning","id":"rs_0a11223344556677016b29c38d9b30dc9376f5406d1f4caff4","encrypted_content":"{FERNET_A}","summary":[]}}"#
            ),
            None,
        ),
        (
            format!(
                r#"{{"type":"reasoning","id":"rs_0a11223344556677016b29c38d9b30dc9376f5406d1f4caff4","encrypted_content":"{FERNET_A}"}}"#
            ),
            None,
        ),
        (
            format!(
                r#"{{"type":"reasoning","id":"rs_0a11223344556677016b29c38d9b30dc9376f5406d1f4caff4","encrypted_content":"{FERNET_A}","summary":[],"content":[{{"type":"reasoning_text","text":"   "}}]}}"#
            ),
            None,
        ),
        (
            format!(
                r#"{{"type":"reasoning","id":"rs_unknown_keep_sum","encrypted_content":"{FERNET_A}","summary":[{{"type":"summary_text","text":"Kept summary"}}]}}"#
            ),
            Some(
                r#"{"type":"reasoning","encrypted_content":null,"summary":[{"type":"summary_text","text":"Kept summary"}]}"#,
            ),
        ),
        (
            format!(
                r#"{{"type":"reasoning","id":"rs_with_content_no_sum","encrypted_content":"{FERNET_A}","content":[{{"type":"reasoning_text","text":"Plain thought"}}]}}"#
            ),
            Some(
                r#"{"type":"reasoning","encrypted_content":null,"content":[{"type":"reasoning_text","text":"Plain thought"}],"summary":[]}"#,
            ),
        ),
        (
            format!(
                r#"{{"type":"reasoning","id":"rs_null_sum","encrypted_content":"{FERNET_A}","summary":null,"content":"non-empty string"}}"#
            ),
            Some(
                r#"{"type":"reasoning","encrypted_content":null,"summary":[],"content":"non-empty string"}"#,
            ),
        ),
    ];

    for (idx, (item_json, expected_json)) in cases.into_iter().enumerate() {
        let req = format!(
            r#"{{"model":"gpt-6.2-sol","input":[{{"type":"message","role":"user","content":"hi"}},{item_json}]}}"#
        );
        let StripOutcome::Stripped { body, .. } =
            strip_encrypted_content(req.as_bytes(), StripScope::Full)
        else {
            panic!("case {idx} must strip");
        };
        let want_req = match expected_json {
            Some(kept) => format!(
                r#"{{"model":"gpt-6.2-sol","input":[{{"type":"message","role":"user","content":"hi"}},{kept}]}}"#
            ),
            None => r#"{"model":"gpt-6.2-sol","input":[{"type":"message","role":"user","content":"hi"}]}"#
                .to_string(),
        };
        assert_eq!(
            std::str::from_utf8(&body).unwrap(),
            want_req,
            "reasoning golden fixture {idx} mismatch"
        );
    }
}

#[tokio::test]
async fn mid_stream_400_disconnect_and_retry_header_preservation() {
    // Part A: Mid-stream disconnect while reading a 400 body (`Content-Length: 512`, EOF after 42 bytes).
    // Bridge must not retry (1 accept total) and must propagate the partial body + stream error cleanly.
    let listener_cut = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr_cut = listener_cut.local_addr().unwrap();
    let accepts_cut = Arc::new(Mutex::new(0usize));
    let accepts_cut_srv = accepts_cut.clone();
    tokio::spawn(async move {
        while let Ok((mut sock, _)) = listener_cut.accept().await {
            *accepts_cut_srv.lock().unwrap() += 1;
            let mut buf = [0u8; 4096];
            let _ = sock.read(&mut buf).await;
            let truncated = b"HTTP/1.1 400 Bad Request\r\ncontent-type: application/json\r\ncontent-length: 512\r\n\r\n{\"error\":{\"code\":\"invalid_encrypted_content\"";
            let _ = sock.write_all(truncated).await;
            let _ = sock.flush().await;
            drop(sock);
        }
    });

    let bridge_addr = spawn_bridge(BridgeState::new(
        TEST_BRIDGE_TOKEN.into(),
        CodexHttpPool::new_bridge(),
        wire_tap::WireTap::noop(),
    ))
    .await;
    let client = reqwest::Client::builder().no_proxy().build().unwrap();

    let req_body = serde_json::to_vec(&json!({
        "model": "gpt-6.2-sol",
        "input": [
            {"type": "message", "role": "user", "content": [{"type": "input_text", "text": "hi"}]},
            {"type": "agent_message", "id": "amsg_1", "content": [{"type": "encrypted_content", "encrypted_content": FERNET_A}]}
        ]
    }))
    .unwrap();
    let spec_cut = make_responses_spec(addr_cut, 901, vec![(RECTIFY_ENCRYPTED_HEADER, "1")]);
    let resp_cut = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec_cut).unwrap()),
        )
        .body(req_body.clone())
        .send()
        .await
        .unwrap();
    assert_eq!(decode_bridge_resp_meta(&resp_cut).status, 400);
    assert!(
        resp_cut.bytes().await.is_err(),
        "truncated 400 stream must surface incomplete body error to caller"
    );
    assert_eq!(*accepts_cut.lock().unwrap(), 1);

    // Part B: Retry outbound headers (including exact wire order) match the initial attempt
    // 100% except for `content-length`.
    type WireHeaderPairs = Vec<(String, String)>;
    let raw_wire_headers: Arc<Mutex<Vec<WireHeaderPairs>>> = Arc::new(Mutex::new(Vec::new()));
    let wire_srv = raw_wire_headers.clone();
    let listener_hdr = TcpListener::bind("127.0.0.1:0").await.unwrap();
    let addr_hdr = listener_hdr.local_addr().unwrap();
    tokio::spawn(async move {
        let mut seq = 0usize;
        while let Ok((mut sock, _)) = listener_hdr.accept().await {
            seq += 1;
            let mut raw = Vec::new();
            let mut tmp = [0u8; 4096];
            let mut header_end = None;
            while header_end.is_none() {
                let n = sock.read(&mut tmp).await.unwrap_or(0);
                if n == 0 {
                    break;
                }
                raw.extend_from_slice(&tmp[..n]);
                header_end = raw.windows(4).position(|w| w == b"\r\n\r\n");
            }
            let end = header_end.unwrap();
            let head_str = String::from_utf8_lossy(&raw[..end]);
            let mut pairs = Vec::new();
            let mut want_body_len = 0usize;
            for line in head_str.lines().skip(1) {
                if let Some((k, v)) = line.split_once(':') {
                    let key = k.trim().to_string();
                    let val = v.trim().to_string();
                    if key.eq_ignore_ascii_case("content-length") {
                        want_body_len = val.parse().unwrap_or(0);
                    } else {
                        pairs.push((key, val));
                    }
                }
            }
            let mut got_body = raw.len().saturating_sub(end + 4);
            while got_body < want_body_len {
                let n = sock.read(&mut tmp).await.unwrap_or(0);
                if n == 0 {
                    break;
                }
                got_body += n;
            }
            wire_srv.lock().unwrap().push(pairs);

            if seq == 1 {
                let err_json =
                    serde_json::to_vec(&json!({ "detail": REAL_ONLINE_ERROR_MSG })).unwrap();
                let head = format!(
                    "HTTP/1.1 400 Bad Request\r\ncontent-type: application/json\r\ncontent-length: {}\r\nconnection: close\r\n\r\n",
                    err_json.len()
                );
                let _ = sock.write_all(head.as_bytes()).await;
                let _ = sock.write_all(&err_json).await;
            } else {
                let ok_sse =
                    b"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"r1\"}}\n\n";
                let head = format!(
                    "HTTP/1.1 200 OK\r\ncontent-type: text/event-stream\r\ncontent-length: {}\r\nconnection: close\r\n\r\n",
                    ok_sse.len()
                );
                let _ = sock.write_all(head.as_bytes()).await;
                let _ = sock.write_all(ok_sse).await;
            }
            let _ = sock.shutdown().await;
        }
    });

    let spec_hdr = make_responses_spec(
        addr_hdr,
        902,
        vec![
            (RECTIFY_ENCRYPTED_HEADER, "1"),
            ("version", "0.179.0"),
            ("chatgpt-account-id", "acct-hdr-check"),
            ("originator", "codex-tui"),
            (
                "user-agent",
                "codex-tui/0.179.0 (Ubuntu 24.4.0; x86_64) xterm-256color",
            ),
            ("session-id", "019c0000-0000-7000-8000-000000000001"),
            ("thread-id", "019c0000-0000-7000-8000-000000000001"),
            (
                "x-client-request-id",
                "019c0000-0000-7000-8000-000000000001",
            ),
            (
                "x-codex-installation-id",
                "11111111-1111-4111-8111-111111111111",
            ),
            ("cookie", "__cf_bm=tok1; __oailb=lb1"),
        ],
    );
    let resp_hdr = client
        .post(format!("http://{bridge_addr}/http"))
        .header(HEADER_BRIDGE_TOKEN, TEST_BRIDGE_TOKEN)
        .header(
            HEADER_BRIDGE_META,
            URL_SAFE_NO_PAD.encode(serde_json::to_vec(&spec_hdr).unwrap()),
        )
        .body(req_body)
        .send()
        .await
        .unwrap();
    assert_eq!(decode_bridge_resp_meta(&resp_hdr).status, 200);
    let captured_hdrs = raw_wire_headers.lock().unwrap().clone();
    assert_eq!(captured_hdrs.len(), 2);
    assert_eq!(
        captured_hdrs[0], captured_hdrs[1],
        "retry wire headers (excluding content-length) must match initial attempt identically"
    );
}
