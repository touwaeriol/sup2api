use std::io::Write;
use std::time::Instant;

use flate2::write::GzEncoder;
use flate2::Compression;
use http::{header, HeaderMap, HeaderValue};
use serde_json::{json, Value};

use super::tool_classify::classify_named_tool_call;
use super::*;
use crate::http_client::HttpRequestSpec;
use crate::scope::proxy_fingerprint;

#[test]
fn obs_ctx_parses_header_and_falls_back_to_cookie_scope_and_proxy_fp() {
    let spec_with_hdr = HttpRequestSpec {
        method: "POST".into(),
        url: "https://chatgpt.com/backend-api/codex/responses".into(),
        headers: vec![(
            "X-Sub2api-Codex-Obs-Ctx".into(),
            r#"{"account_id":42,"proxy_fp":"0123456789abcdef","thread_id":"thr-1","turn_id":"turn-1","request_kind":"turn"}"#.into(),
        )],
        ..Default::default()
    };
    let ctx = ObsCtx::from_spec(&spec_with_hdr);
    assert_eq!(ctx.account_id, 42);
    assert_eq!(ctx.proxy_fp, "0123456789abcdef");
    assert_eq!(ctx.thread_id.as_deref(), Some("thr-1"));
    assert_eq!(ctx.turn_id.as_deref(), Some("turn-1"));
    assert_eq!(ctx.request_kind.as_deref(), Some("turn"));
    assert!(ctx.has_obs_header);
    assert!(ctx.has_ws_correlation());

    let spec_alias_hdr = HttpRequestSpec {
        method: "GET".into(),
        url: "wss://chatgpt.com/backend-api/codex/responses".into(),
        headers: vec![(
            "x-sub2api-codex-obs".into(),
            r#"{"account_id":51,"proxy_fp":"direct"}"#.into(),
        )],
        ..Default::default()
    };
    let alias_ctx = ObsCtx::from_spec(&spec_alias_hdr);
    assert_eq!(alias_ctx.account_id, 51);
    assert!(alias_ctx.has_obs_header);
    assert!(alias_ctx.has_ws_correlation());

    let spec_fallback = HttpRequestSpec {
        method: "GET".into(),
        url: "https://chatgpt.com/backend-api/wham/usage".into(),
        headers: vec![("thread-id".into(), "thr-fallback".into())],
        proxy: Some("socks5://127.0.0.1:1080".into()),
        cookie_scope: Some("account:77".into()),
        ..Default::default()
    };
    let fb = ObsCtx::from_spec(&spec_fallback);
    assert_eq!(fb.account_id, 77);
    assert_eq!(
        fb.proxy_fp,
        proxy_fingerprint(Some("socks5://127.0.0.1:1080"))
    );
    assert_eq!(fb.proxy_fp.len(), 16);
    assert_eq!(fb.thread_id.as_deref(), Some("thr-fallback"));

    let spec_direct = HttpRequestSpec {
        cookie_scope: Some("account:9".into()),
        ..Default::default()
    };
    let direct = ObsCtx::from_spec(&spec_direct);
    assert_eq!(direct.account_id, 9);
    assert_eq!(direct.proxy_fp, "direct");
}

#[test]
fn headers_event_collects_all_set_cookies_turn_state_and_models_etag() {
    let (tap, mut rx) = WireTap::with_channel(16);
    let mut hm = HeaderMap::new();
    hm.append(
        header::SET_COOKIE,
        HeaderValue::from_static("__cf_bm=bm1; Path=/; HttpOnly"),
    );
    hm.append(
        header::SET_COOKIE,
        HeaderValue::from_static("__oailb=lb1; Path=/"),
    );
    hm.insert("x-codex-turn-state", HeaderValue::from_static("ts-abc"));
    hm.insert("x-models-etag", HeaderValue::from_static("\"etag-v1\""));

    let ctx = ObsCtx {
        account_id: 42,
        proxy_fp: "direct".into(),
        thread_id: Some("th-1".into()),
        logical_thread_id: Some("lth-1".into()),
        turn_id: Some("tu-1".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };
    tap.emit_headers(
        "http",
        "https://chatgpt.com/backend-api/codex/responses",
        200,
        &ctx,
        &hm,
    );

    let raw = rx.try_recv().expect("headers line emitted");
    assert_eq!(*raw.last().unwrap(), b'\n');
    assert_eq!(raw.iter().filter(|&&b| b == b'\n').count(), 1);
    let val: Value = serde_json::from_slice(&raw[..raw.len() - 1]).unwrap();
    assert_eq!(val["kind"], "headers");
    assert_eq!(val["transport"], "http");
    assert_eq!(val["status"], 200);
    assert_eq!(val["account_id"], 42);
    assert_eq!(val["proxy_fp"], "direct");
    assert_eq!(val["thread_id"], "th-1");
    assert_eq!(val["turn_id"], "tu-1");
    assert_eq!(val["request_kind"], "turn");
    assert_eq!(
        val["set_cookies"],
        json!(["__cf_bm=bm1; Path=/; HttpOnly", "__oailb=lb1; Path=/"])
    );
    assert_eq!(val["turn_state"], "ts-abc");
    assert_eq!(val["models_etag"], "\"etag-v1\"");
}

#[test]
fn http_turn_tap_decodes_zstd_and_gzip_sse_extracting_usage_tools_and_reasoning() {
    let fernet =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y";
    let sse = format!(
        "data: {{\"type\":\"response.created\",\"response\":{{\"id\":\"resp_z1\"}}}}\n\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"rs_1\",\"type\":\"reasoning\",\"summary\":[],\"encrypted_content\":\"{fernet}\"}}}}\n\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"call_sh1\",\"name\":\"exec_command\",\"arguments\":\"{{}}\"}}}}\n\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_2\",\"type\":\"custom_tool_call\",\"call_id\":\"call_patch1\",\"name\":\"apply_patch\",\"input\":\"***\"}}}}\n\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_3\",\"type\":\"function_call\",\"call_id\":\"call_mcp1\",\"name\":\"mcp__github__get_issue\",\"arguments\":\"{{}}\"}}}}\n\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_4\",\"type\":\"function_call\",\"call_id\":\"call_sub1\",\"namespace\":\"collaboration\",\"name\":\"spawn_agent\",\"arguments\":\"{{}}\"}}}}\n\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_5\",\"type\":\"function_call\",\"call_id\":\"call_dyn1\",\"name\":\"custom_lookup\",\"arguments\":\"{{}}\"}}}}\n\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"ws_1\",\"type\":\"web_search_call\",\"status\":\"completed\",\"action\":{{\"type\":\"search\",\"query\":\"rustlang\"}}}}}}\n\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"ig_1\",\"type\":\"image_generation_call\",\"status\":\"completed\",\"revised_prompt\":\"A rust crab\",\"result\":\"b64\"}}}}\n\n\
         data: {{\"type\":\"response.completed\",\"response\":{{\"id\":\"resp_z1\",\"usage\":{{\"input_tokens\":120,\"input_tokens_details\":{{\"cached_tokens\":64,\"cache_write_tokens\":16}},\"output_tokens\":45,\"output_tokens_details\":{{\"reasoning_tokens\":12}},\"total_tokens\":165}}}}}}\n\n"
    );

    for enc_kind in ["identity", "zstd", "gzip"] {
        let (tap, mut rx) = WireTap::with_channel(8);
        let mut hm = HeaderMap::new();
        hm.insert(
            header::CONTENT_TYPE,
            HeaderValue::from_static("text/event-stream"),
        );
        hm.insert("x-codex-turn-state", HeaderValue::from_static("ts-sse"));
        let payload = match enc_kind {
            "zstd" => {
                hm.insert(header::CONTENT_ENCODING, HeaderValue::from_static("zstd"));
                zstd::stream::encode_all(std::io::Cursor::new(sse.as_bytes()), 3).unwrap()
            }
            "gzip" => {
                hm.insert(header::CONTENT_ENCODING, HeaderValue::from_static("gzip"));
                let mut gz = GzEncoder::new(Vec::new(), Compression::default());
                gz.write_all(sse.as_bytes()).unwrap();
                gz.finish().unwrap()
            }
            _ => sse.as_bytes().to_vec(),
        };

        let ctx = ObsCtx {
            account_id: 42,
            proxy_fp: "direct".into(),
            thread_id: Some("thr-sse".into()),
            logical_thread_id: Some("lthr-sse".into()),
            turn_id: Some("turn-sse".into()),
            request_kind: Some("turn".into()),
            ..Default::default()
        };
        let now = Instant::now();
        let mut turn_tap = HttpTurnTap::new(tap, 200, ctx, now, now, 18, &hm).expect("tap enabled");
        for chunk in payload.chunks(37) {
            turn_tap.observe_chunk(chunk);
        }
        drop(turn_tap);

        let started_raw = rx.try_recv().expect("turn_started emitted");
        let started_val: Value =
            serde_json::from_slice(&started_raw[..started_raw.len() - 1]).unwrap();
        assert_eq!(started_val["kind"], "turn_started", "{enc_kind}");
        assert_eq!(started_val["transport"], "http", "{enc_kind}");
        assert_eq!(started_val["response_id"], "resp_z1");
        assert_eq!(started_val["turn_state"], "ts-sse");

        let enc_raw = rx.try_recv().expect("enc_items emitted");
        let enc_val: Value = serde_json::from_slice(&enc_raw[..enc_raw.len() - 1]).unwrap();
        assert_eq!(enc_val["kind"], "enc_items", "{enc_kind}");
        assert_eq!(enc_val["account_id"], 42, "{enc_kind}");
        assert_eq!(
            enc_val["enc_items"],
            json!([{"h": crate::scope::short_sha256_hex(fernet.as_bytes()), "id": "rs_1"}])
        );

        let raw = rx.try_recv().expect("turn_done emitted");
        let val: Value = serde_json::from_slice(&raw[..raw.len() - 1]).unwrap();
        assert_eq!(val["kind"], "turn_done", "{enc_kind}");
        assert_eq!(val["transport"], "http", "{enc_kind}");
        assert_eq!(val["status"], 200);
        assert_eq!(val["response_id"], "resp_z1");
        assert_eq!(val["turn_state"], "ts-sse");
        assert_eq!(val["completed_status"], "completed");
        assert!(val["error_code"].is_null());
        assert!(val["http_error_status"].is_null());
        assert!(val["ttft_ms"].as_u64().is_some());
        assert_eq!(val["connect_ms"], 18);
        assert_eq!(val["usage"]["input_tokens"], 120);
        assert_eq!(val["usage"]["cached_input_tokens"], 64);
        assert_eq!(val["usage"]["cache_write_input_tokens"], 16);
        assert_eq!(val["usage"]["output_tokens"], 45);
        assert_eq!(val["usage"]["reasoning_output_tokens"], 12);
        assert_eq!(val["usage"]["total_tokens"], 165);
        assert_eq!(val["tools"]["total"], 7);
        assert_eq!(val["tools"]["shell_command"], 1);
        assert_eq!(val["tools"]["file_change"], 1);
        assert_eq!(val["tools"]["mcp_tool"], 1);
        assert_eq!(val["tools"]["subagent_tool"], 1);
        assert_eq!(val["tools"]["dynamic_tool"], 1);
        assert_eq!(val["tools"]["web_search"], 1);
        assert_eq!(val["tools"]["image_generation"], 1);
        assert_eq!(val["tools"]["web_search_query_present"], true);
        assert_eq!(val["tools"]["image_revised_prompt_present"], true);
        assert_eq!(val["has_pending_tool_calls"], true);
        assert_eq!(val["web_search_ids"], json!(["ws_1"]));
        assert_eq!(
            val["web_search_calls"],
            json!([{"id": "ws_1", "action": "search", "query_count": 1}])
        );
        assert_eq!(
            val["image_gen_calls"],
            json!([{"call_id": "ig_1", "status": "completed", "revised_prompt_present": true}])
        );
        assert_eq!(val["observed_tools"].as_array().unwrap().len(), 5);
        assert_eq!(val["stream_events"]["duration_count"], 10);
        assert_eq!(
            val["stream_events"]["duration_buckets"]
                .as_array()
                .unwrap()
                .len(),
            35
        );
        assert_eq!(val["image_generation_ids"], json!(["ig_1"]));
        assert_eq!(val["logical_thread_id"], "lthr-sse");
        assert_eq!(val["reasoning_items"].as_array().unwrap().len(), 1);
        assert_eq!(val["reasoning_items"][0]["anchor_kind"], "call_id");
        assert_eq!(val["reasoning_items"][0]["anchor"], "call_sh1");
        assert_eq!(val["reasoning_items"][0]["item_id"], "rs_1");
        let rs_inner: Value =
            serde_json::from_str(val["reasoning_items"][0]["raw_json"].as_str().unwrap()).unwrap();
        assert!(rs_inner.get("id").is_none());
        assert_eq!(rs_inner["encrypted_content"], fernet);
    }
}

#[test]
fn unanchored_reasoning_emits_id_binding_without_duplicating_ciphertext() {
    let fernet =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y";
    let real_rs_id = "rs_0cb8b0d8b354524f016b29c38d9b30dc9376f5406d1f4caff4";
    let sse = format!(
        "data: {{\"type\":\"response.created\",\"response\":{{\"id\":\"resp_ws_only\"}}}}\n\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"{real_rs_id}\",\"type\":\"reasoning\",\"summary\":[],\"encrypted_content\":\"{fernet}\"}}}}\n\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"ws_1\",\"type\":\"web_search_call\",\"status\":\"completed\",\"action\":{{\"type\":\"search\",\"query\":\"codex\"}}}}}}\n\n\
         data: {{\"type\":\"response.completed\",\"response\":{{\"id\":\"resp_ws_only\"}}}}\n\n"
    );
    let (tap, mut rx) = WireTap::with_channel(8);
    let mut hm = HeaderMap::new();
    hm.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    let ctx = ObsCtx {
        account_id: 7,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-id-only".into()),
        logical_thread_id: Some("lthr-id-only".into()),
        turn_id: Some("turn-id-only".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };
    let now = Instant::now();
    let mut turn_tap = HttpTurnTap::new(tap, 200, ctx, now, now, 5, &hm).expect("tap enabled");
    turn_tap.observe_chunk(sse.as_bytes());
    drop(turn_tap);

    let _ = rx.try_recv().expect("turn_started");
    let enc_raw = rx.try_recv().expect("enc_items");
    let enc_val: Value = serde_json::from_slice(&enc_raw[..enc_raw.len() - 1]).unwrap();
    assert_eq!(enc_val["kind"], "enc_items");
    assert_eq!(enc_val["enc_items"][0]["id"], real_rs_id);
    let raw = rx.try_recv().expect("turn_done");
    let val: Value = serde_json::from_slice(&raw[..raw.len() - 1]).unwrap();
    assert_eq!(val["reasoning_items"].as_array().unwrap().len(), 1);
    assert_eq!(val["reasoning_items"][0]["anchor_kind"], "id_binding");
    assert_eq!(val["reasoning_items"][0]["item_id"], real_rs_id);
    assert_eq!(val["reasoning_items"][0]["raw_json"], "");
    assert_eq!(
        val["reasoning_items"][0]["anchor"].as_str().unwrap().len(),
        32
    );
}

#[test]
fn ws_turn_tap_extracts_websocket_timing_and_trims_oversize_reasoning_items() {
    let (tap, mut rx) = WireTap::with_channel(8);
    let ctx = ObsCtx {
        account_id: 99,
        proxy_fp: "abcdef0123456789".into(),
        thread_id: Some("thr-ws".into()),
        logical_thread_id: None,
        turn_id: Some("turn-ws".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };
    let mut ws_tap =
        WsTurnTap::new(tap.clone(), ctx, Some(33), None, Some("\"etag-ws\"".into())).unwrap();

    assert!(!ws_tap.observe_message(r#"{"type":"response.created","response":{"id":"resp_ws_1"}}"#));
    let ws_started_1: Value = {
        let raw = rx
            .try_recv()
            .expect("ws turn_started emitted immediately on response.created");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(ws_started_1["kind"], "turn_started");
    assert_eq!(ws_started_1["response_id"], "resp_ws_1");
    assert!(ws_started_1["turn_state"].is_null());

    assert!(!ws_tap.observe_message(
        r#"{"type":"response.metadata","headers":{"x-codex-turn-state":"ts-ws-1"}}"#
    ));
    let ws_started_2: Value = {
        let raw = rx
            .try_recv()
            .expect("ws turn_started update emitted immediately on response.metadata");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(ws_started_2["kind"], "turn_started");
    assert_eq!(ws_started_2["response_id"], "resp_ws_1");
    assert_eq!(ws_started_2["turn_state"], "ts-ws-1");
    assert!(!ws_tap.observe_message(r#"{"type":"response.output_text.delta","delta":"hi"}"#));
    assert!(!ws_tap.observe_message(
        r#"{"type":"responsesapi.websocket_timing","timing_metrics":{"responses_duration_excl_engine_and_client_tool_time_ms":120.4,"engine_service_total_ms":450.2,"engine_iapi_ttft_total_ms":310.0,"engine_service_ttft_total_ms":340.0,"engine_iapi_tbt_across_engine_calls_ms":2.5,"engine_service_tbt_across_engine_calls_ms":5.25}}"#
    ));

    let huge_fernet = format!("gAAAA{}", "A".repeat(40_000));
    for idx in 0..8 {
        let rs_ev = json!({
            "type": "response.output_item.done",
            "item": {
                "id": format!("rs_{idx}"),
                "type": "reasoning",
                "summary": [],
                "encrypted_content": huge_fernet,
            }
        });
        let fc_ev = json!({
            "type": "response.output_item.done",
            "item": {
                "id": format!("fc_{idx}"),
                "type": "function_call",
                "call_id": format!("call_{idx}"),
                "name": "exec_command",
                "arguments": "{}",
            }
        });
        assert!(!ws_tap.observe_message(&rs_ev.to_string()));
        let ws_enc_raw = rx
            .try_recv()
            .expect("ws enc_items emitted immediately on output_item.done");
        let ws_enc: Value = serde_json::from_slice(&ws_enc_raw[..ws_enc_raw.len() - 1]).unwrap();
        assert_eq!(ws_enc["kind"], "enc_items");
        assert_eq!(ws_enc["enc_items"][0]["id"], format!("rs_{idx}"));
        assert!(!ws_tap.observe_message(&fc_ev.to_string()));
    }

    assert!(ws_tap.observe_message(
        r#"{"type":"response.completed","response":{"id":"resp_ws_1","usage":{"input_tokens":10,"output_tokens":5,"total_tokens":15}}}"#
    ));

    let raw = rx.try_recv().expect("ws turn_done emitted");
    assert!(
        raw.len() <= SOFT_MAX_LINE_BYTES + 1,
        "NDJSON line {} exceeded SOFT_MAX_LINE_BYTES ({})",
        raw.len(),
        SOFT_MAX_LINE_BYTES
    );
    assert_eq!(*raw.last().unwrap(), b'\n');
    let val: Value = serde_json::from_slice(&raw[..raw.len() - 1]).unwrap();
    assert_eq!(val["transport"], "ws");
    assert_eq!(val["response_id"], "resp_ws_1");
    assert_eq!(val["turn_state"], "ts-ws-1");
    assert_eq!(val["models_etag"], "\"etag-ws\"");
    assert_eq!(val["connect_ms"], 33);
    assert_eq!(val["ws_timing"]["overhead_ms"], 120);
    assert_eq!(val["ws_timing"]["inference_ms"], 450);
    assert_eq!(val["ws_timing"]["engine_iapi_ttft_ms"], 310);
    assert_eq!(val["ws_timing"]["engine_service_ttft_ms"], 340);
    assert_eq!(val["ws_timing"]["engine_iapi_tbt_ms"], 2.5);
    assert_eq!(val["ws_timing"]["engine_service_tbt_ms"], 5.25);
    let kept_arr = val["reasoning_items"].as_array().unwrap();
    let kept = kept_arr.len();
    assert!(kept < 8 && kept > 0, "expected partial trim, kept {kept}");
    assert_eq!(kept_arr.last().unwrap()["anchor"], "call_7");
    assert!(kept_arr.iter().all(|it| it["anchor"] != "call_0"));

    let (small_tap, _small_rx) = WireTap::with_channel(1);
    let hm = HeaderMap::new();
    let c = ObsCtx::default();
    small_tap.emit_headers("http", "https://chatgpt.com/x", 200, &c, &hm);
    small_tap.emit_headers("http", "https://chatgpt.com/x", 200, &c, &hm);
    assert_eq!(small_tap.dropped_count(), 1);
}

#[test]
fn http_turn_tap_emits_immediately_on_terminal_sse_and_survives_33mib_oversized_line() {
    let (tap, mut rx) = WireTap::with_channel(8);
    let mut hm = HeaderMap::new();
    hm.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    hm.insert("x-codex-turn-state", HeaderValue::from_static("ts-imm"));
    let ctx = ObsCtx {
        account_id: 42,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-imm".into()),
        logical_thread_id: None,
        turn_id: Some("turn-imm".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };
    let now = Instant::now();
    let mut turn_tap = HttpTurnTap::new(tap, 200, ctx, now, now, 10, &hm).expect("tap enabled");

    let mut chunk = Vec::with_capacity((33 << 20) + 512);
    chunk.extend_from_slice(b"data: {\"type\":\"response.output_item.done\",\"b64\":\"");
    chunk.resize(33 << 20, b'Z');
    chunk.extend_from_slice(
        b"\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_imm\",\"usage\":{\"input_tokens\":9,\"output_tokens\":4,\"total_tokens\":13}}}\n\n",
    );

    turn_tap.observe_chunk(&chunk);

    let raw = rx
        .try_recv()
        .expect("turn_done must be emitted immediately on terminal SSE line");
    let val: Value = serde_json::from_slice(&raw[..raw.len() - 1]).unwrap();
    assert_eq!(val["kind"], "turn_done");
    assert_eq!(val["response_id"], "resp_imm");
    assert_eq!(val["turn_state"], "ts-imm");
    assert_eq!(val["completed_status"], "completed");
    assert_eq!(val["usage"]["total_tokens"], 13);

    turn_tap.finish(false);
    drop(turn_tap);
    assert!(rx.try_recv().is_err());
}

#[test]
fn turn_done_omits_usage_when_unseen_and_emits_transport_failure_and_ws_closed() {
    let (tap, mut rx) = WireTap::with_channel(16);
    let mut hm = HeaderMap::new();
    hm.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    let ctx = ObsCtx {
        account_id: 7,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-abort".into()),
        logical_thread_id: None,
        turn_id: Some("turn-abort".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };

    let now = Instant::now();
    let mut turn_tap =
        HttpTurnTap::new(tap.clone(), 200, ctx.clone(), now, now, 5, &hm).expect("tap enabled");
    turn_tap.observe_chunk(
        b"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_ab\"}}\n\n",
    );
    let started_raw = rx
        .try_recv()
        .expect("turn_started emitted immediately before drop");
    let started: Value = serde_json::from_slice(&started_raw[..started_raw.len() - 1]).unwrap();
    assert_eq!(started["kind"], "turn_started");
    assert_eq!(started["response_id"], "resp_ab");
    drop(turn_tap);

    let aborted_raw = rx.try_recv().expect("aborted turn_done");
    let aborted: Value = serde_json::from_slice(&aborted_raw[..aborted_raw.len() - 1]).unwrap();
    assert_eq!(aborted["completed_status"], "interrupted");
    assert!(
        aborted.get("usage").is_none(),
        "usage must be omitted when unseen: {aborted}"
    );

    tap.emit_transport_failure(
        "http",
        "https://chatgpt.com/backend-api/codex/responses",
        &ctx,
        Some(44),
        "transport_error",
    );
    let tf_raw = rx.try_recv().expect("transport failure turn_done");
    let tf: Value = serde_json::from_slice(&tf_raw[..tf_raw.len() - 1]).unwrap();
    assert_eq!(tf["kind"], "turn_done");
    assert_eq!(tf["transport"], "http");
    assert_eq!(tf["status"], 0);
    assert_eq!(tf["account_id"], 7);
    assert_eq!(tf["turn_id"], "turn-abort");
    assert_eq!(tf["completed_status"], "failed");
    assert_eq!(tf["error_code"], "transport_error");
    assert_eq!(tf["connect_ms"], 44);
    assert_eq!(tf["duration_ms"], 44);
    assert!(tf.get("usage").is_none());
    assert!(tf.get("tools").is_none());

    tap.emit_transport_failure(
        "http",
        "https://chatgpt.com/backend-api/codex/responses",
        &ObsCtx {
            account_id: 7,
            ..Default::default()
        },
        Some(1),
        "transport_error",
    );
    assert!(rx.try_recv().is_err());

    tap.emit_headers_with_ws_conn(
        "ws",
        "wss://chatgpt.com/backend-api/codex/responses",
        101,
        &ctx,
        &HeaderMap::new(),
        Some("wsc-99".to_string()),
    );
    let hdr_raw = rx.try_recv().expect("ws headers with conn id");
    let hdr: Value = serde_json::from_slice(&hdr_raw[..hdr_raw.len() - 1]).unwrap();
    assert_eq!(hdr["kind"], "headers");
    assert_eq!(hdr["ws_conn_id"], "wsc-99");

    tap.emit_ws_closed(7, "wsc-99");
    let cls_raw = rx.try_recv().expect("ws_closed event");
    let cls: Value = serde_json::from_slice(&cls_raw[..cls_raw.len() - 1]).unwrap();
    assert_eq!(
        cls,
        json!({
            "kind": "ws_closed",
            "account_id": 7,
            "ws_conn_id": "wsc-99",
        })
    );
}

#[test]
fn non_terminal_error_guard_preserves_trailing_reasoning_and_records_real_errors_at_eof() {
    let (tap, mut rx) = WireTap::with_channel(16);
    let mut hm = HeaderMap::new();
    hm.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    hm.insert("x-codex-turn-state", HeaderValue::from_static("ts-keep"));
    let ctx = ObsCtx {
        account_id: 42,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-err-guard".into()),
        logical_thread_id: None,
        turn_id: Some("turn-err-guard".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };

    let fernet =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6Y";
    let sse_ok = format!(
        "data: {{\"type\":\"response.created\",\"response\":{{\"id\":\"resp_guard_1\"}}}}\n\n\
         data: {{\"type\":\"error\",\"error\":{{}}}}\n\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"rs_1\",\"type\":\"reasoning\",\"summary\":[],\"encrypted_content\":\"{fernet}\"}}}}\n\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_1\",\"type\":\"function_call\",\"call_id\":\"call_after_err\",\"name\":\"exec_command\",\"arguments\":\"{{}}\"}}}}\n\n\
         data: {{\"type\":\"response.completed\",\"response\":{{\"id\":\"resp_guard_1\",\"usage\":{{\"input_tokens\":10,\"output_tokens\":4,\"total_tokens\":14}}}}}}\n\n"
    );
    let now = Instant::now();
    let mut turn_tap = HttpTurnTap::new(tap.clone(), 200, ctx.clone(), now, now, 5, &hm).unwrap();
    turn_tap.observe_chunk(sse_ok.as_bytes());
    drop(turn_tap);

    let started_raw = rx.try_recv().expect("turn_started");
    let started: Value = serde_json::from_slice(&started_raw[..started_raw.len() - 1]).unwrap();
    assert_eq!(started["kind"], "turn_started");

    let enc_raw = rx.try_recv().expect("enc_items");
    let enc: Value = serde_json::from_slice(&enc_raw[..enc_raw.len() - 1]).unwrap();
    assert_eq!(enc["kind"], "enc_items");

    let done_raw = rx.try_recv().expect("turn_done");
    let done: Value = serde_json::from_slice(&done_raw[..done_raw.len() - 1]).unwrap();
    assert_eq!(done["kind"], "turn_done");
    assert_eq!(done["completed_status"], "completed");
    assert!(done["error_code"].is_null(), "{done}");
    assert_eq!(done["turn_state"], "ts-keep");
    assert_eq!(done["usage"]["total_tokens"], 14);
    assert_eq!(done["reasoning_items"].as_array().unwrap().len(), 1);
    assert_eq!(done["reasoning_items"][0]["anchor"], "call_after_err");

    let now2 = Instant::now();
    let mut err_tap = HttpTurnTap::new(tap, 200, ctx, now2, now2, 5, &hm).unwrap();
    err_tap.observe_chunk(
        b"data: {\"type\":\"error\",\"error\":{\"code\":\"server_is_overloaded\",\"message\":\"try again\"}}\n\n",
    );
    assert!(rx.try_recv().is_err());
    err_tap.finish(false);

    let fail_raw = rx.try_recv().expect("failed turn_done at EOF");
    let fail: Value = serde_json::from_slice(&fail_raw[..fail_raw.len() - 1]).unwrap();
    assert_eq!(fail["completed_status"], "failed");
    assert_eq!(fail["error_code"], "server_is_overloaded");
    assert!(fail["turn_state"].is_null());
}

#[test]
fn authentic_tool_classification_observed_tools_web_search_calls_and_stream_events_histogram() {
    let (tap, mut rx) = WireTap::with_channel(8);
    let mut hm = HeaderMap::new();
    hm.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    let ctx = ObsCtx {
        account_id: 11,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-tools".into()),
        logical_thread_id: None,
        turn_id: Some("turn-tools".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };
    let now = Instant::now();
    let mut turn_tap = HttpTurnTap::new(tap, 200, ctx, now, now, 3, &hm).unwrap();

    let items = [
        json!({"type":"function_call","call_id":"c_sh","name":"exec_command","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_sh2","name":"write_stdin","arguments":"{}"}),
        json!({"type":"local_shell_call","id":"c_lsh","status":"completed"}),
        json!({"type":"custom_tool_call","call_id":"c_pa","name":"apply_patch","input":"***"}),
        json!({"type":"function_call","call_id":"c_co1","name":"spawn_agent","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_co2","name":"followup_task","arguments":"{\"target\":\"worker-a\"}"}),
        json!({"type":"function_call","call_id":"c_co3","name":"send_message","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_co4","name":"list_agents","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_co5","namespace":"multi_agent_v1","name":"wait","arguments":"{\"ids\":[\"t1\",\"t2\"]}"}),
        json!({"type":"mcp_tool_call","id":"c_mcp1","server_label":"linear","name":"list_issues"}),
        json!({"type":"function_call","call_id":"c_mcp2","name":"mcp__gh__pr","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_mcp3","namespace":"mcp__box","name":"exec_command","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_d1","name":"Bash","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_d2","name":"bash","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_d3","name":"Write","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_d4","name":"Edit","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_d5","name":"MultiEdit","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_d6","name":"write_file","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_d7","name":"Task","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_d8","name":"Agent","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_d9","name":"wait","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_d10","namespace":"skills","name":"reload","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_ctl1","name":"update_plan","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_ctl2","name":"view_image","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_ctl3","name":"sleep","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_ctl4","namespace":"clock","name":"sleep","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_ex1","name":"tool_search","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_ex2","namespace":"permissions","name":"request_permissions","arguments":"{}"}),
        json!({"type":"function_call","call_id":"c_ex3","name":"environment_info","arguments":"{}"}),
        json!({"id":"ws_multi","type":"web_search_call","action":{"type":"search","queries":["q1","q2","q3"]}}),
        json!({"id":"ws_single","type":"web_search_call","action":{"type":"search","query":"q_only"}}),
        json!({"id":"ws_empty","type":"web_search_call","action":{"type":"search"}}),
        json!({"id":"ws_open","type":"web_search_call","action":{"type":"open_page","url":"https://example.com"}}),
        json!({"id":"ws_find","type":"web_search_call","action":{"type":"find_in_page","pattern":"foo"}}),
        json!({"id":"ws_unknown","type":"web_search_call","action":{"type":"future_action"}}),
    ];

    for item in &items {
        let ev = json!({"type": "response.output_item.done", "item": item});
        turn_tap.observe_chunk(format!("data: {ev}\n\n").as_bytes());
    }
    for i in 0..70 {
        let ev = format!("data: {{\"type\":\"custom.synthetic.ev_{i}\"}}\n\n");
        turn_tap.observe_chunk(ev.as_bytes());
    }
    turn_tap.observe_chunk(
        b"data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_tools\",\"usage\":{\"input_tokens\":1,\"output_tokens\":1,\"total_tokens\":2}}}\n\n",
    );
    drop(turn_tap);

    let raw = rx.try_recv().expect("turn_done");
    let val: Value = serde_json::from_slice(&raw[..raw.len() - 1]).unwrap();
    assert_eq!(val["tools"]["shell_command"], 3);
    assert_eq!(val["tools"]["file_change"], 1);
    assert_eq!(val["tools"]["subagent_tool"], 5);
    assert_eq!(val["tools"]["mcp_tool"], 3);
    assert_eq!(val["tools"]["dynamic_tool"], 10);
    assert_eq!(val["tools"]["web_search"], 6);
    assert_eq!(val["tools"]["total"], 32);

    let obs_tools = val["observed_tools"].as_array().unwrap();
    assert_eq!(obs_tools.len(), 26);
    assert_eq!(
        obs_tools[0],
        json!({"kind": "shell", "call_id": "c_sh", "name": "exec_command"})
    );
    assert_eq!(
        obs_tools[4],
        json!({"kind": "collab", "call_id": "c_co1", "name": "spawn_agent"})
    );
    assert_eq!(
        obs_tools[5],
        json!({"kind": "collab", "call_id": "c_co2", "name": "followup_task", "receiver_thread_count": 1, "target_agent": "worker-a"})
    );
    assert_eq!(
        obs_tools[8],
        json!({"kind": "collab", "call_id": "c_co5", "namespace": "multi_agent_v1", "name": "wait_agent", "receiver_thread_count": 2})
    );
    assert_eq!(
        obs_tools[9],
        json!({"kind": "mcp", "call_id": "c_mcp1", "name": "mcp__linear__list_issues"})
    );
    assert_eq!(
        obs_tools[11],
        json!({"kind": "mcp", "call_id": "c_mcp3", "namespace": "mcp__box", "name": "mcp__box__exec_command"})
    );
    for dyn_item in &obs_tools[12..22] {
        assert_eq!(dyn_item["kind"], "dynamic", "{dyn_item}");
    }
    assert_eq!(
        obs_tools[20],
        json!({"kind": "dynamic", "call_id": "c_d9", "name": "wait"})
    );
    assert_eq!(
        obs_tools[21],
        json!({"kind": "dynamic", "call_id": "c_d10", "namespace": "skills", "name": "reload"})
    );
    assert_eq!(
        obs_tools[22],
        json!({"kind": "control", "call_id": "c_ctl1", "name": "update_plan"})
    );
    assert_eq!(
        obs_tools[25],
        json!({"kind": "control", "call_id": "c_ctl4", "namespace": "clock", "name": "clock.sleep"})
    );

    assert_eq!(
        val["web_search_calls"],
        json!([
            {"id": "ws_multi", "action": "search", "query_count": 3},
            {"id": "ws_single", "action": "search", "query_count": 1},
            {"id": "ws_empty", "action": "search"},
            {"id": "ws_open", "action": "open_page"},
            {"id": "ws_find", "action": "find_in_page"},
            {"id": "ws_unknown", "action": "other"},
        ])
    );

    let se = &val["stream_events"];
    let total_frames = (items.len() + 70 + 1) as u64;
    assert_eq!(se["duration_count"], total_frames);
    let buckets = se["duration_buckets"].as_array().unwrap();
    assert_eq!(buckets.len(), 35);
    let bucket_sum: u64 = buckets.iter().map(|v| v.as_u64().unwrap()).sum();
    assert_eq!(bucket_sum, total_frames);
    assert_eq!(se["counts"]["other"], 8);
}

#[test]
fn turn_done_with_1_2_mib_encrypted_content_evicts_oversize_reasoning_below_192_kib() {
    let (tap, mut rx) = WireTap::with_channel(8);
    let mut hm = HeaderMap::new();
    hm.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    hm.insert("x-codex-turn-state", HeaderValue::from_static("ts-12m"));
    let ctx = ObsCtx {
        account_id: 88,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-12m".into()),
        logical_thread_id: Some("lthr-12m".into()),
        turn_id: Some("turn-12m".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };

    let now = Instant::now();
    let mut turn_tap = HttpTurnTap::new(tap, 200, ctx, now, now, 12, &hm).unwrap();
    let fernet_1_2_mib = format!("gAAAA{}", "A".repeat(1_258_291));
    let sse = format!(
        "data: {{\"type\":\"response.created\",\"response\":{{\"id\":\"resp_12m\"}}}}\n\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"rs_big\",\"type\":\"reasoning\",\"summary\":[],\"encrypted_content\":\"{fernet_1_2_mib}\"}}}}\n\n\
         data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_big\",\"type\":\"function_call\",\"call_id\":\"call_big\",\"name\":\"exec_command\",\"arguments\":\"{{}}\"}}}}\n\n\
         data: {{\"type\":\"response.completed\",\"response\":{{\"id\":\"resp_12m\",\"usage\":{{\"input_tokens\":500,\"output_tokens\":100,\"total_tokens\":600}}}}}}\n\n"
    );
    turn_tap.observe_chunk(sse.as_bytes());
    drop(turn_tap);

    let _ = rx.try_recv().expect("turn_started");
    let enc_raw = rx.try_recv().expect("enc_items");
    let enc: Value = serde_json::from_slice(&enc_raw[..enc_raw.len() - 1]).unwrap();
    assert_eq!(enc["kind"], "enc_items");
    assert_eq!(enc["enc_items"][0]["id"], "rs_big");
    let done_raw = rx
        .try_recv()
        .expect("turn_done must not be dropped on 1.2 MiB encrypted_content");
    assert!(
        done_raw.len() < 192 * 1024,
        "expected turn_done < 192 KiB, got {} bytes",
        done_raw.len()
    );
    let done: Value = serde_json::from_slice(&done_raw[..done_raw.len() - 1]).unwrap();
    assert_eq!(done["kind"], "turn_done");
    assert_eq!(done["response_id"], "resp_12m");
    assert_eq!(done["turn_state"], "ts-12m");
    assert_eq!(done["usage"]["total_tokens"], 600);
    assert_eq!(done["stream_events"]["duration_count"], 4);
}

#[test]
fn tool_classifier_exhaustive_0_179_0_mcp_collab_control_extensions_and_excluded_parity() {
    for (ns, name, want_name) in [
        (Some("mcp__srv"), "exec_command", "mcp__srv__exec_command"),
        (Some("mcp__srv"), "write_stdin", "mcp__srv__write_stdin"),
        (Some("mcp__srv"), "apply_patch", "mcp__srv__apply_patch"),
        (Some("mcp__srv"), "spawn_agent", "mcp__srv__spawn_agent"),
        (Some("mcp__srv"), "update_plan", "mcp__srv__update_plan"),
        (
            Some("mcp__srv"),
            "request_permissions",
            "mcp__srv__request_permissions",
        ),
        (None, "mcp__gh__list_prs", "mcp__gh__list_prs"),
        (Some("functions"), "mcp__gh__list_prs", "mcp__gh__list_prs"),
    ] {
        let mut t = TurnTools::default();
        assert_eq!(
            classify_named_tool_call(&mut t, ns, name),
            Some(("mcp", want_name.to_string())),
            "{ns:?} {name}"
        );
        assert_eq!(t.mcp_tool, 1);
        assert_eq!(t.total, 1);
    }

    for (ns, name, want) in [
        (None, "exec_command", "exec_command"),
        (None, "write_stdin", "write_stdin"),
        (None, "shell", "shell"),
        (None, "shell_command", "shell_command"),
        (None, "local_shell", "local_shell"),
        (None, "container.exec", "container.exec"),
        (Some("container"), "exec", "container.exec"),
        (Some("functions"), "write_stdin", "write_stdin"),
    ] {
        let mut t = TurnTools::default();
        assert_eq!(
            classify_named_tool_call(&mut t, ns, name),
            Some(("shell", want.to_string()))
        );
        assert_eq!(t.shell_command, 1);
        assert_eq!(t.total, 1);
    }

    // Exact 9 `CollabAgentTool` variants (NO `"stop_agent"`, NO message-board tools).
    for (ns, name, want) in [
        (Some("multi_agent_v1"), "wait", "wait_agent"),
        (Some("agents"), "wait", "wait_agent"),
        (Some("collaboration"), "wait", "wait_agent"),
        (Some("multi_agent_v1"), "spawn_agent", "spawn_agent"),
        (Some("agents"), "send_message", "send_message"),
        (None, "spawn_agent", "spawn_agent"),
        (None, "send_input", "send_input"),
        (None, "resume_agent", "resume_agent"),
        (None, "wait_agent", "wait_agent"),
        (None, "close_agent", "close_agent"),
        (None, "send_message", "send_message"),
        (None, "list_agents", "list_agents"),
        (None, "followup_task", "followup_task"),
        (None, "interrupt_agent", "interrupt_agent"),
        (Some("functions"), "list_agents", "list_agents"),
    ] {
        let mut t = TurnTools::default();
        assert_eq!(
            classify_named_tool_call(&mut t, ns, name),
            Some(("collab", want.to_string())),
            "{ns:?} {name}"
        );
        assert_eq!(t.subagent_tool, 1);
        assert_eq!(t.total, 1);
    }

    // `"stop_agent"` MUST NOT classify as `"collab"` or `"dynamic"`.
    for ns in [
        None,
        Some("agents"),
        Some("collaboration"),
        Some("multi_agent_v1"),
    ] {
        let mut t = TurnTools::default();
        assert_eq!(classify_named_tool_call(&mut t, ns, "stop_agent"), None);
        assert_eq!(t.subagent_tool, 0);
        assert_eq!(t.dynamic_tool, 0);
        assert_eq!(t.total, 0);
    }

    // Bare `"wait"` in default / `"functions"` namespace classifies as `"dynamic"`.
    for ns in [None, Some(""), Some("functions")] {
        let mut t = TurnTools::default();
        assert_eq!(
            classify_named_tool_call(&mut t, ns, "wait"),
            Some(("dynamic", "wait".to_string()))
        );
        assert_eq!(t.subagent_tool, 0);
        assert_eq!(t.dynamic_tool, 1);
    }

    // Exact built-in control tools matching `extension_tools.rs:118-134` + core handlers.
    for (ns, name, want) in [
        (Some("clock"), "sleep", "clock.sleep"),
        (Some("clock"), "curr_time", "clock.curr_time"),
        (
            Some("notes"),
            "list_files_by_prefix",
            "notes.list_files_by_prefix",
        ),
        (Some("notes"), "read_file", "notes.read_file"),
        (Some("notes"), "search_contents", "notes.search_contents"),
        (Some("notes"), "append_to_file", "notes.append_to_file"),
        (Some("notes"), "write_file", "notes.write_file"),
        (Some("history"), "list_windows", "history.list_windows"),
        (Some("history"), "list_items", "history.list_items"),
        (Some("history"), "read_item", "history.read_item"),
        (
            Some("history"),
            "search_contents",
            "history.search_contents",
        ),
        (Some("goals"), "get_goal", "goals.get_goal"),
        (Some("goals"), "create_goal", "goals.create_goal"),
        (Some("goals"), "update_goal", "goals.update_goal"),
        (
            Some("message_user"),
            "send_message_to_user_async",
            "message_user.send_message_to_user_async",
        ),
        (
            Some("message_user"),
            "request_user_input",
            "message_user.request_user_input",
        ),
        (None, "update_plan", "update_plan"),
        (None, "view_image", "view_image"),
        (None, "sleep", "sleep"),
        (None, "curr_time", "curr_time"),
        (None, "request_user_input", "request_user_input"),
        (None, "request_user_input_async", "request_user_input_async"),
        (
            None,
            "send_message_to_user_async",
            "send_message_to_user_async",
        ),
        (None, "send_user_message_async", "send_user_message_async"),
        (Some("functions"), "update_plan", "update_plan"),
    ] {
        let mut t = TurnTools::default();
        assert_eq!(
            classify_named_tool_call(&mut t, ns, name),
            Some(("control", want.to_string())),
            "{ns:?} {name}"
        );
        assert_eq!(t.total, 1);
        assert_eq!(t.dynamic_tool, 0);
    }

    // Arbitrary non-builtin names inside `notes` / `history` / `goals` must NOT falsely match control!
    for (ns, name) in [
        (Some("notes"), "unknown_custom"),
        (Some("history"), "unknown_custom"),
        (Some("goals"), "unknown_custom"),
        (Some("custom_ext"), "sleep"),
    ] {
        let mut t = TurnTools::default();
        assert_eq!(
            classify_named_tool_call(&mut t, ns, name),
            Some(("dynamic", name.to_string())),
            "{ns:?} {name}"
        );
        assert_eq!(t.dynamic_tool, 1);
    }

    // Built-in non-control harness & extension tools -> excluded (`None`, zero fake dynamic calls).
    for (ns, name) in [
        (Some("permissions"), "request_permissions"),
        (None, "request_permissions"),
        (None, "tool_search"),
        (None, "tool_suggest"),
        (None, "multi_env_copy_file"),
        (Some("skills"), "read"),
        (Some("skills"), "list"),
        (Some("skills"), "installations"),
        (Some("memories"), "add_ad_hoc_note"),
        (Some("memories"), "list"),
        (Some("memories"), "read"),
        (Some("memories"), "search"),
        (Some("guardian_board"), "get_channel_names"),
        (Some("guardian_board"), "get_channels"),
        (Some("guardian_board"), "list_threads"),
        (Some("guardian_board"), "search_posts"),
        (Some("guardian_board"), "read_thread"),
        (Some("guardian_board"), "read_post"),
        (Some("guardian_board"), "subscribed_channels"),
        (Some("guardian_board"), "subscribe"),
        (Some("guardian_board"), "unsubscribe"),
        (None, "post"),
        (None, "subscribe"),
        (None, "unsubscribe"),
        (None, "read_board"),
        (None, "list_channels"),
        (Some("collaboration"), "post"),
        (Some("collaboration"), "read_thread"),
        (Some("agents"), "subscribe"),
        (Some("mcp_utils"), "list_mcp_resources"),
        (Some("config"), "set"),
        (None, "list_mcp_resources"),
        (None, "list_mcp_resource_templates"),
        (None, "read_mcp_resource"),
        (None, "environment_info"),
        (None, "wait_for_environment"),
        (None, "get_context_remaining"),
        (None, "new_context"),
        (None, "list_agent_models"),
        (None, "request_plugin_install"),
        (None, "list_available_plugins_to_install"),
        (None, "test_sync_tool"),
    ] {
        let mut t = TurnTools::default();
        assert_eq!(
            classify_named_tool_call(&mut t, ns, name),
            None,
            "{ns:?} {name}"
        );
        assert_eq!(t.total, 0);
        assert_eq!(t.dynamic_tool, 0);
    }
}

#[test]
fn ttfm_ms_tracks_first_assistant_message_or_delta_and_omits_on_tool_only_turns() {
    let (tap, mut rx) = WireTap::with_channel(16);
    let ctx = ObsCtx {
        account_id: 42,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-ttfm".into()),
        turn_id: Some("tu-ttfm".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };

    let mut ws_tap = WsTurnTap::new(tap.clone(), ctx.clone(), Some(5), None, None).unwrap();
    assert!(!ws_tap.observe_message(
        r#"{"type":"response.reasoning_summary_text.delta","delta":"thinking..."}"#
    ));
    std::thread::sleep(std::time::Duration::from_millis(15));
    assert!(!ws_tap.observe_message(
        r#"{"type":"response.output_item.added","item":{"id":"msg_1","type":"message","role":"assistant","content":[]}}"#
    ));
    assert!(ws_tap.observe_message(
        r#"{"type":"response.completed","response":{"id":"resp_ttfm_1","usage":{"input_tokens":5,"output_tokens":3,"total_tokens":8}}}"#
    ));
    let ev1: Value = {
        let raw = rx.try_recv().expect("ws turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    let ttft1 = ev1["ttft_ms"].as_u64().expect("ttft_ms set");
    let ttfm1 = ev1["ttfm_ms"]
        .as_u64()
        .expect("ttfm_ms set on output_item.added message");
    assert!(ttfm1 >= ttft1 + 10);

    let mut ws_tool = WsTurnTap::new(tap, ctx, None, None, None).unwrap();
    assert!(!ws_tool.observe_message(
        r#"{"type":"response.output_item.done","item":{"id":"fc_1","type":"function_call","call_id":"c1","name":"exec_command","arguments":"{}"}}"#
    ));
    assert!(
        ws_tool.observe_message(r#"{"type":"response.completed","response":{"id":"resp_ttfm_2"}}"#)
    );
    let ev2: Value = {
        let raw = rx.try_recv().expect("tool-only turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert!(ev2["ttft_ms"].as_u64().is_some());
    assert!(ev2.get("ttfm_ms").is_none());
}

#[test]
fn http_turn_tap_uses_headers_received_at_baseline_joins_multiline_data_and_records_done_frames() {
    let (tap, mut rx) = WireTap::with_channel(16);
    let mut hm = HeaderMap::new();
    hm.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    let ctx = ObsCtx {
        account_id: 42,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-ml".into()),
        turn_id: Some("tu-ml".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };

    let headers_received_at = Instant::now();
    let started_at = headers_received_at - std::time::Duration::from_millis(300);
    let mut turn_tap =
        HttpTurnTap::new(tap, 200, ctx, started_at, headers_received_at, 300, &hm).unwrap();

    let multiline_sse = concat!(
        ": keepalive comment\r\n",
        "event: response.output_text.delta\r\n",
        "data: {\"type\":\"response.output_text.delta\",\r\n",
        "data: \"delta\":\"hello world\"}\r\n\r\n",
        "data: [DONE]\r\n\n",
        "event: response.done\n",
        "data: {\"type\":\"response.done\",\n",
        "data: \"response\":{\"id\":\"resp_ml_1\",\"usage\":{\"input_tokens\":12,\"output_tokens\":6,\"total_tokens\":18}}}\n\n",
    );
    turn_tap.observe_chunk(multiline_sse.as_bytes());
    drop(turn_tap);

    let raw = rx.try_recv().expect("multiline turn_done");
    let val: Value = serde_json::from_slice(&raw[..raw.len() - 1]).unwrap();
    assert_eq!(val["completed_status"], "completed");
    assert_eq!(val["response_id"], "resp_ml_1");
    assert_eq!(val["usage"]["total_tokens"], 18);
    assert!(val["ttft_ms"].as_u64().unwrap() >= 250);
    assert!(val["ttfm_ms"].as_u64().unwrap() >= 250);
    assert!(val["stream_events"]["duration_max_ms"].as_f64().unwrap() < 150.0);
    assert_eq!(val["stream_events"]["duration_count"], 3);
    assert_eq!(
        val["stream_events"]["counts"]["response.output_text.delta"],
        1
    );
    assert_eq!(val["stream_events"]["counts"]["message"], 1);
    assert_eq!(val["stream_events"]["counts"]["response.done"], 1);
}

#[test]
fn web_run_imagegen_incomplete_reason_failed_sse_counts_and_whatwg_flush_eof_parity() {
    let (tap, mut rx) = WireTap::with_channel(16);
    let mut hm = HeaderMap::new();
    hm.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    let ctx = ObsCtx {
        account_id: 55,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-179".into()),
        turn_id: Some("turn-179".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };

    // 1. Standalone `web.run`, `image_gen.imagegen`, hosted `image_generation_call`,
    // SSE `event:` priority over JSON `"type"`, malformed JSON frame -> `failed_counts`,
    // and `response.incomplete` -> `incomplete_reason`.
    let now = Instant::now();
    let mut turn_tap = HttpTurnTap::new(tap.clone(), 200, ctx.clone(), now, now, 8, &hm).unwrap();
    let sse = concat!(
        "event: custom.sse.override\n",
        "data: {\"type\":\"generic.inner\"}\n\n",
        "event: response.output_text.delta\n",
        "data: {malformed_json_payload\n\n",
        "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"function_call\",\"call_id\":\"call_web_1\",\"namespace\":\"web\",\"name\":\"run\",\"arguments\":\"{\\\"search_query\\\":[{\\\"q\\\":\\\"rust 1.85\\\"},{\\\"q\\\":\\\"codex 0.180.0\\\"}]}\"}}\n\n",
        "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"function_call\",\"call_id\":\"call_web_2\",\"namespace\":\"web\",\"name\":\"run\",\"arguments\":\"{\\\"open\\\":[{\\\"ref_id\\\":\\\"https://openai.com\\\"}]}\"}}\n\n",
        "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"function_call\",\"call_id\":\"call_img_ext\",\"namespace\":\"image_gen\",\"name\":\"imagegen\",\"arguments\":\"{\\\"prompt\\\":\\\"draw a crab\\\"}\"}}\n\n",
        "data: {\"type\":\"response.output_item.done\",\"item\":{\"type\":\"image_generation_call\",\"id\":\"ig_hosted\",\"status\":\"failed\"}}\n\n",
        "data: {\"type\":\"response.incomplete\",\"response\":{\"id\":\"resp_inc_1\",\"incomplete_details\":{\"reason\":\"max_output_tokens\"}}}\n\n",
    );
    turn_tap.observe_chunk(sse.as_bytes());
    drop(turn_tap);

    let raw = rx.try_recv().expect("turn_done");
    let val: Value = serde_json::from_slice(&raw[..raw.len() - 1]).unwrap();
    assert_eq!(val["completed_status"], "incomplete");
    assert_eq!(val["incomplete_reason"], "max_output_tokens");
    assert_eq!(val["error_code"], "max_output_tokens");
    assert_eq!(val["tools"]["web_search"], 2);
    assert_eq!(val["tools"]["image_generation"], 2);
    assert_eq!(val["tools"]["dynamic_tool"], 0);
    assert_eq!(val["tools"]["total"], 4);
    assert_eq!(val["tools"]["web_search_query_present"], true);
    assert!(val.get("observed_tools").is_none());
    assert_eq!(
        val["web_search_calls"],
        json!([
            {"id": "call_web_1", "action": "search", "query_count": 2},
            {"id": "call_web_2", "action": "open_page"},
        ])
    );
    assert_eq!(
        val["image_gen_calls"],
        json!([
            {"call_id": "call_img_ext", "status": "completed", "revised_prompt_present": false},
            {"call_id": "ig_hosted", "status": "failed", "revised_prompt_present": false},
        ])
    );
    assert_eq!(val["stream_events"]["counts"]["custom.sse.override"], 1);
    assert!(val["stream_events"]["counts"]
        .get("generic.inner")
        .is_none());
    assert_eq!(
        val["stream_events"]["failed_counts"]["response.output_text.delta"],
        1
    );

    // 2. `response.failed` records into `failed_counts["response.failed"]` (not `counts`),
    // and WhatWG §9.2.6 drops trailing unterminated SSE blocks lacking `\n\n` at EOF.
    let now2 = Instant::now();
    let mut unclosed_tap =
        HttpTurnTap::new(tap.clone(), 200, ctx.clone(), now2, now2, 4, &hm).unwrap();
    // Trailing `response.completed` has NO `\n\n` blank line at EOF -> must be dropped!
    unclosed_tap.observe_chunk(
        b"data: {\"type\":\"response.output_text.delta\",\"delta\":\"hi\"}\n\ndata: {\"type\":\"response.completed\",\"response\":{\"id\":\"unclosed\"}}",
    );
    drop(unclosed_tap);
    let unc_raw = rx.try_recv().expect("unclosed turn_done");
    let unc: Value = serde_json::from_slice(&unc_raw[..unc_raw.len() - 1]).unwrap();
    assert_eq!(unc["completed_status"], "interrupted");
    assert!(unc["response_id"].is_null());
    assert_eq!(unc["stream_events"]["duration_count"], 1);

    let mut ws_fail = WsTurnTap::new(tap, ctx, None, None, None).unwrap();
    assert!(ws_fail.observe_message(
        r#"{"type":"response.failed","response":{"id":"resp_f1","error":{"code":"rate_limit_exceeded"}}}"#
    ));
    let fail_raw = rx.try_recv().expect("ws failed turn_done");
    let fail_val: Value = serde_json::from_slice(&fail_raw[..fail_raw.len() - 1]).unwrap();
    assert_eq!(fail_val["completed_status"], "failed");
    assert_eq!(fail_val["error_code"], "rate_limit_exceeded");
    assert_eq!(
        fail_val["stream_events"]["failed_counts"]["response.failed"],
        1
    );
    assert!(fail_val["stream_events"]["counts"]
        .get("response.failed")
        .is_none());
}

#[test]
fn headers_and_turn_done_omit_rate_limits_when_absent_or_invalid() {
    assert!(ObservedRateLimits::default().is_empty());

    let (tap, mut rx) = WireTap::with_channel(16);
    let ctx = ObsCtx {
        account_id: 42,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-no-rl".into()),
        turn_id: Some("tu-no-rl".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };

    // 1. Completely absent rate-limit headers -> zero JSON bloat (no `"rate_limits"` key).
    let plain_hm = HeaderMap::new();
    tap.emit_headers(
        "http",
        "https://chatgpt.com/backend-api/codex/responses",
        200,
        &ctx,
        &plain_hm,
    );
    let raw_plain = rx.try_recv().expect("plain headers emitted");
    let plain_val: Value = serde_json::from_slice(&raw_plain[..raw_plain.len() - 1]).unwrap();
    assert!(
        plain_val.get("rate_limits").is_none(),
        "rate_limits must be omitted when no headers present: {plain_val}"
    );

    // 2. All invalid / out-of-range values -> treated as empty and omitted.
    let mut bad_hm = HeaderMap::new();
    bad_hm.insert(
        "x-codex-primary-used-percent",
        HeaderValue::from_static("-1.5"),
    );
    bad_hm.insert(
        "x-codex-secondary-used-percent",
        HeaderValue::from_static("NaN"),
    );
    bad_hm.insert(
        "x-codex-primary-window-minutes",
        HeaderValue::from_static("0"),
    );
    bad_hm.insert(
        "x-codex-secondary-window-minutes",
        HeaderValue::from_static("-60"),
    );
    bad_hm.insert("x-codex-primary-reset-at", HeaderValue::from_static("0"));
    bad_hm.insert(
        "x-codex-secondary-reset-at",
        HeaderValue::from_static("-100"),
    );
    bad_hm.insert(
        "x-codex-credits-has-credits",
        HeaderValue::from_static("maybe"),
    );
    bad_hm.insert("x-codex-credits-unlimited", HeaderValue::from_static("2"));
    bad_hm.insert("x-codex-credits-balance", HeaderValue::from_static("   "));
    bad_hm.insert(
        "x-codex-rate-limit-reached-type",
        HeaderValue::from_static(" \t "),
    );
    assert_eq!(extract_rate_limits_from_headers(&bad_hm), None);
    tap.emit_headers(
        "http",
        "https://chatgpt.com/backend-api/codex/responses",
        200,
        &ctx,
        &bad_hm,
    );
    let raw_bad = rx.try_recv().expect("invalid-rl headers emitted");
    let bad_val: Value = serde_json::from_slice(&raw_bad[..raw_bad.len() - 1]).unwrap();
    assert!(
        bad_val.get("rate_limits").is_none(),
        "rate_limits must be omitted when all headers are invalid: {bad_val}"
    );

    // 3. Turn without valid rate_limits frames omits `"rate_limits"` on TurnDoneEvent.
    let mut ws_tap = WsTurnTap::new(tap, ctx, Some(10), None, None).unwrap();
    assert!(!ws_tap.observe_message(
        r#"{"type":"codex.rate_limits","rate_limits":{"primary":{"limit_window_seconds":30}}}"#
    ));
    assert!(
        ws_tap.observe_message(r#"{"type":"response.completed","response":{"id":"resp_no_rl"}}"#)
    );
    let raw_done = rx.try_recv().expect("turn_done emitted");
    let done_val: Value = serde_json::from_slice(&raw_done[..raw_done.len() - 1]).unwrap();
    assert!(
        done_val.get("rate_limits").is_none(),
        "rate_limits must be omitted on TurnDoneEvent when empty: {done_val}"
    );
}

#[test]
fn http_200_and_ws_429_handshake_extract_quota_and_credits_headers() {
    let (tap, mut rx) = WireTap::with_channel(16);
    let mut hm = HeaderMap::new();
    hm.insert(
        "x-codex-primary-used-percent",
        HeaderValue::from_static("42.5"),
    );
    hm.insert(
        "x-codex-primary-window-minutes",
        HeaderValue::from_static("300"),
    );
    hm.insert(
        "x-codex-primary-reset-at",
        HeaderValue::from_static("1800003600.75"),
    );
    hm.insert(
        "x-codex-secondary-used-percent",
        HeaderValue::from_static("100"),
    );
    hm.insert(
        "x-codex-secondary-window-minutes",
        HeaderValue::from_static("10080"),
    );
    hm.insert(
        "x-codex-secondary-reset-at",
        HeaderValue::from_static("1800600000000"),
    );
    hm.insert(
        "x-codex-credits-has-credits",
        HeaderValue::from_static("TRUE"),
    );
    hm.insert("x-codex-credits-unlimited", HeaderValue::from_static("0"));
    hm.insert(
        "x-codex-credits-balance",
        HeaderValue::from_static("  18.75  "),
    );
    hm.insert(
        "x-codex-rate-limit-reached-type",
        HeaderValue::from_static(" usage_limit_reached "),
    );

    let ctx = ObsCtx {
        account_id: 69,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-hdr".into()),
        turn_id: Some("tu-hdr".into()),
        request_kind: Some("turn".into()),
        ws_pending_key: "wsp-429".into(),
        ..Default::default()
    };

    let expected_rl = json!({
        "primary_used_percent": 42.5,
        "primary_window_minutes": 300,
        "primary_reset_at": 1800003600,
        "secondary_used_percent": 100.0,
        "secondary_window_minutes": 10080,
        "secondary_reset_at": 1800600000,
        "credits_has_credits": true,
        "credits_unlimited": false,
        "credits_balance": "18.75",
        "reached_type": "usage_limit_reached",
    });

    // 1. HTTP 200 headers event.
    tap.emit_headers(
        "http",
        "https://chatgpt.com/backend-api/codex/responses",
        200,
        &ctx,
        &hm,
    );
    let raw_http = rx.try_recv().expect("http 200 headers emitted");
    let http_val: Value = serde_json::from_slice(&raw_http[..raw_http.len() - 1]).unwrap();
    assert_eq!(http_val["kind"], "headers");
    assert_eq!(http_val["status"], 200);
    assert_eq!(http_val["rate_limits"], expected_rl);

    // Also verify `"1"` -> true and `"False"` -> false boolean header variants on WS 429 handshake.
    let mut ws_hm = hm.clone();
    ws_hm.insert("x-codex-credits-has-credits", HeaderValue::from_static("1"));
    ws_hm.insert(
        "x-codex-credits-unlimited",
        HeaderValue::from_static("False"),
    );

    tap.emit_headers(
        "ws",
        "wss://chatgpt.com/backend-api/codex/responses",
        429,
        &ctx,
        &ws_hm,
    );
    tap.emit_ws_handshake_rejection(
        429,
        &ctx,
        27,
        &ws_hm,
        br#"{"error":{"code":"usage_limit_reached","message":"Quota reached"}}"#,
    );

    let raw_ws_hdr = rx.try_recv().expect("ws 429 headers emitted");
    let ws_hdr_val: Value = serde_json::from_slice(&raw_ws_hdr[..raw_ws_hdr.len() - 1]).unwrap();
    assert_eq!(ws_hdr_val["kind"], "headers");
    assert_eq!(ws_hdr_val["transport"], "ws");
    assert_eq!(ws_hdr_val["status"], 429);
    assert_eq!(ws_hdr_val["ws_pending_key"], "wsp-429");
    assert_eq!(ws_hdr_val["rate_limits"], expected_rl);

    let raw_ws_done = rx.try_recv().expect("ws 429 turn_done emitted");
    let ws_done_val: Value = serde_json::from_slice(&raw_ws_done[..raw_ws_done.len() - 1]).unwrap();
    assert_eq!(ws_done_val["kind"], "turn_done");
    assert_eq!(ws_done_val["transport"], "ws");
    assert_eq!(ws_done_val["status"], 429);
    assert_eq!(ws_done_val["http_error_status"], 429);
    assert_eq!(ws_done_val["completed_status"], "failed");
    assert_eq!(ws_done_val["error_code"], "usage_limit_reached");
    assert_eq!(ws_done_val["ws_pending_key"], "wsp-429");
    assert_eq!(ws_done_val["rate_limits"], expected_rl);
}

#[test]
fn ws_and_sse_streams_merge_codex_rate_limits_and_metadata_headers_into_turn_done() {
    let (tap, mut rx) = WireTap::with_channel(16);
    let ctx = ObsCtx {
        account_id: 88,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-stream-rl".into()),
        turn_id: Some("tu-stream-rl".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };

    // 1. WebSocket turn: `response.metadata` headers + nested `codex.rate_limits` + flat update.
    let mut ws_tap = WsTurnTap::new(tap.clone(), ctx.clone(), Some(12), None, None).unwrap();
    assert!(!ws_tap.observe_message(
        r#"{"type":"response.metadata","headers":{"x-codex-turn-state":"ts-rl","X-Codex-Credits-Has-Credits":"true","x-codex-credits-unlimited":"0","x-codex-credits-balance":"50.00"}}"#
    ));
    let _ = rx.try_recv().expect("turn_started from response.metadata");

    // Nested `rate_limits` with `window_minutes`, `limit_window_seconds`, ms `reset_at`, and string reached_type.
    assert!(!ws_tap.observe_message(
        r#"{"type":"codex.rate_limits","rate_limits":{"primary":{"used_percent":35.5,"window_minutes":300,"reset_at":1800003600},"secondary":{"used_percent":88.0,"limit_window_seconds":604800,"reset_at":1800600000500},"rate_limit_reached_type":"approaching_limit"}}"#
    ));
    // Flat top-level update with `primary_window`, numeric `credits.balance`, float `reset_at`,
    // and object `rate_limit_reached_type` overriding earlier fields while keeping untouched ones.
    assert!(!ws_tap.observe_message(
        r#"{"type":"codex.rate_limits","primary_window":{"used_percent":40.25,"reset_at":1800003660.9},"credits":{"balance":49.25},"rate_limit_reached_type":{"type":" usage_limit_reached "}}"#
    ));
    assert!(ws_tap.observe_message(
        r#"{"type":"response.completed","response":{"id":"resp_ws_rl","usage":{"input_tokens":8,"output_tokens":4,"total_tokens":12}}}"#
    ));

    let ws_raw = rx.try_recv().expect("ws turn_done emitted");
    let ws_done: Value = serde_json::from_slice(&ws_raw[..ws_raw.len() - 1]).unwrap();
    assert_eq!(ws_done["completed_status"], "completed");
    assert!(
        ws_done.get("ttft_ms").and_then(Value::as_u64).is_none(),
        "codex.rate_limits must not falsely trigger ttft_ms"
    );
    assert_eq!(ws_done["stream_events"]["counts"]["codex.rate_limits"], 2);
    assert_eq!(ws_done["stream_events"]["duration_count"], 4);
    assert_eq!(
        ws_done["rate_limits"],
        json!({
            "primary_used_percent": 40.25,
            "primary_window_minutes": 300,
            "primary_reset_at": 1800003660,
            "secondary_used_percent": 88.0,
            "secondary_window_minutes": 10080,
            "secondary_reset_at": 1800600000,
            "credits_has_credits": true,
            "credits_unlimited": false,
            "credits_balance": "49.25",
            "reached_type": "usage_limit_reached",
        })
    );

    // 2. HTTP SSE turn: `codex.response.metadata`, `window_minutes` precedence over `limit_window_seconds`,
    // `secondary_window` via `limit_window_seconds`, string `credits.balance`, and top-level reached_type fallback.
    let mut hm = HeaderMap::new();
    hm.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    let now = Instant::now();
    let mut sse_tap = HttpTurnTap::new(tap, 200, ctx, now, now, 9, &hm).unwrap();
    let sse = concat!(
        "data: {\"type\":\"codex.response.metadata\",\"headers\":{\"x-codex-primary-used-percent\":\"10\"}}\n\n",
        "data: {\"type\":\"codex.rate_limits\",\"rate_limits\":{\"primary\":{\"used_percent\":12.5,\"window_minutes\":300,\"limit_window_seconds\":3600,\"reset_at\":1800018000},\"secondary_window\":{\"used_percent\":100.0,\"limit_window_seconds\":18000,\"reset_at\":1800020000},\"credits\":{\"has_credits\":false,\"unlimited\":true,\"balance\":\" 0.00 \"}},\"rate_limit_reached_type\":\"weekly_limit\"}\n\n",
        "data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_sse_rl\"}}\n\n",
    );
    sse_tap.observe_chunk(sse.as_bytes());
    drop(sse_tap);

    let sse_raw = rx.try_recv().expect("sse turn_done emitted");
    let sse_done: Value = serde_json::from_slice(&sse_raw[..sse_raw.len() - 1]).unwrap();
    assert_eq!(sse_done["completed_status"], "completed");
    assert_eq!(sse_done["stream_events"]["counts"]["codex.rate_limits"], 1);
    assert_eq!(
        sse_done["rate_limits"],
        json!({
            "primary_used_percent": 12.5,
            "primary_window_minutes": 300,
            "primary_reset_at": 1800018000,
            "secondary_used_percent": 100.0,
            "secondary_window_minutes": 300,
            "secondary_reset_at": 1800020000,
            "credits_has_credits": false,
            "credits_unlimited": true,
            "credits_balance": "0.00",
            "reached_type": "weekly_limit",
        })
    );
}

#[test]
fn stream_events_recorder_isolates_per_kind_and_failed_kind_histograms() {
    use super::stream_recorder::StreamEventsRecorder;

    let mut rec = StreamEventsRecorder::default();
    rec.record("response.created", true, 800.0);
    rec.record("response.output_text.delta", true, 5.0);
    rec.record("response.output_text.delta", true, 2.0);

    let ok_only = rec.into_summary().expect("non-empty summary");
    let ok_json = serde_json::to_value(&ok_only).unwrap();
    assert!(
        ok_json.get("failed_kind_durations").is_none(),
        "empty failed_kind_durations must be omitted on wire: {ok_json}"
    );
    assert_eq!(ok_only.duration_count, 3);
    assert_eq!(ok_only.duration_sum_ms, 807.0);
    assert_eq!(ok_only.duration_min_ms, 2.0);
    assert_eq!(ok_only.duration_max_ms, 800.0);

    let created = &ok_only.kind_durations["response.created"];
    assert_eq!(created.count, 1);
    assert_eq!(created.sum_ms, 800.0);
    assert_eq!(created.min_ms, 800.0);
    assert_eq!(created.max_ms, 800.0);
    assert_eq!(created.buckets.len(), 35);
    // 800.0ms falls into (750.0, 1000.0] -> bucket index 10.
    assert_eq!(created.buckets[10], 1);
    assert_eq!(created.buckets.iter().sum::<u64>(), 1);

    let delta = &ok_only.kind_durations["response.output_text.delta"];
    assert_eq!(delta.count, 2);
    assert_eq!(delta.sum_ms, 7.0);
    assert_eq!(delta.min_ms, 2.0);
    assert_eq!(delta.max_ms, 5.0);
    assert_eq!(delta.buckets.len(), 35);
    // Both 2.0ms and 5.0ms fall into (0.0, 5.0] -> bucket index 1.
    assert_eq!(delta.buckets[1], 2);
    assert_eq!(delta.buckets.iter().sum::<u64>(), 2);

    let mut rec_with_fail = StreamEventsRecorder::default();
    rec_with_fail.record("response.created", true, 600.0);
    rec_with_fail.record("response.failed", false, 1200.0);
    let mixed = rec_with_fail.into_summary().unwrap();
    assert_eq!(mixed.counts["response.created"], 1);
    assert_eq!(mixed.failed_counts["response.failed"], 1);
    assert_eq!(mixed.kind_durations["response.created"].max_ms, 600.0);
    let failed_hist = &mixed.failed_kind_durations["response.failed"];
    assert_eq!(failed_hist.count, 1);
    assert_eq!(failed_hist.min_ms, 1200.0);
    assert_eq!(failed_hist.max_ms, 1200.0);
    // 1200.0ms falls into (1000.0, 1250.0] -> bucket index 11.
    assert_eq!(failed_hist.buckets[11], 1);
}

#[test]
fn ws_conn_id_propagates_to_ws_turn_started_and_turn_done_and_omitted_on_http() {
    let (tap, mut rx) = WireTap::with_channel(16);
    let ctx = ObsCtx {
        account_id: 77,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-wsc".into()),
        logical_thread_id: Some("lthr-wsc".into()),
        turn_id: Some("tu-wsc".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };

    // 1. Upgraded WS turn carries `ws_conn_id` on both `turn_started` and `turn_done`.
    let mut ws_tap = WsTurnTap::new(tap.clone(), ctx.clone(), Some(8), None, None)
        .unwrap()
        .with_ws_conn_id(Some("wsc-4242".into()));
    assert!(
        !ws_tap.observe_message(r#"{"type":"response.created","response":{"id":"resp_wsc_1"}}"#)
    );
    let started: Value = {
        let raw = rx.try_recv().expect("ws turn_started");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(started["kind"], "turn_started");
    assert_eq!(started["ws_conn_id"], "wsc-4242");

    assert!(ws_tap.observe_message(
        r#"{"type":"response.completed","response":{"id":"resp_wsc_1","usage":{"input_tokens":4,"output_tokens":2,"total_tokens":6}}}"#
    ));
    let done: Value = {
        let raw = rx.try_recv().expect("ws turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(done["kind"], "turn_done");
    assert_eq!(done["ws_conn_id"], "wsc-4242");

    // 2. Aborted WS turn also preserves `ws_conn_id` on `turn_done`.
    let mut ws_aborted = WsTurnTap::new(tap.clone(), ctx.clone(), None, None, None)
        .unwrap()
        .with_ws_conn_id(Some("wsc-abort".into()));
    ws_aborted.finish_aborted(true);
    let aborted_done: Value = {
        let raw = rx.try_recv().expect("aborted ws turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(aborted_done["kind"], "turn_done");
    assert_eq!(aborted_done["completed_status"], "failed");
    assert_eq!(aborted_done["ws_conn_id"], "wsc-abort");

    // 3. HTTP turn omits `ws_conn_id` on both `turn_started` and `turn_done`.
    let mut hm = HeaderMap::new();
    hm.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    let now = Instant::now();
    let mut http_tap = HttpTurnTap::new(tap, 200, ctx, now, now, 4, &hm).unwrap();
    http_tap.observe_chunk(
        b"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_http_1\"}}\n\n\
          data: {\"type\":\"response.completed\",\"response\":{\"id\":\"resp_http_1\"}}\n\n",
    );
    let http_started: Value = {
        let raw = rx.try_recv().expect("http turn_started");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert!(http_started.get("ws_conn_id").is_none());
    let http_done: Value = {
        let raw = rx.try_recv().expect("http turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert!(http_done.get("ws_conn_id").is_none());
}

#[test]
fn non_reasoning_encrypted_items_emit_id_binding_with_enc_hash_and_minimal_raw_json() {
    use crate::scope::short_sha256_hex;

    let fernet_cmp =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6A";
    let fernet_no_id =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6B";
    let fernet_msg_part =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6C";
    let fernet_rs =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6D";
    let fernet_fc_arg =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq6E";

    let sse = format!(
        concat!(
            "data: {{\"type\":\"response.created\",\"response\":{{\"id\":\"resp_cmp_1\"}}}}\n\n",
            "data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"cmp_acct_01\",\"type\":\"compaction\",\"encrypted_content\":\"{fernet_cmp}\"}}}}\n\n",
            "data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"   \",\"type\":\"compaction_summary\",\"encrypted_content\":\"{fernet_no_id}\"}}}}\n\n",
            "data: {{\"type\":\"response.output_item.done\",\"item\":{{\"type\":\"context_compaction\",\"encrypted_content\":\"{fernet_no_id}\"}}}}\n\n",
            "data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"amsg_01\",\"type\":\"agent_message\",\"content\":[{{\"type\":\"encrypted_content\",\"encrypted_content\":\"{fernet_msg_part}\"}}]}}}}\n\n",
            "data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"rs_0cb8b0d8b354524f016b29c38d9b30dc9376f5406d1f4caff4\",\"type\":\"reasoning\",\"summary\":[],\"encrypted_content\":\"{fernet_rs}\"}}}}\n\n",
            "data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"fc_enc_01\",\"type\":\"function_call\",\"call_id\":\"call_enc_01\",\"name\":\"secret_op\",\"arguments\":\"{{\\\"secret\\\":\\\"{fernet_fc_arg}\\\",\\\"plain\\\":\\\"keep_out_of_kv\\\"}}\",\"encrypted_function_args\":[\"secret\",\"plain\"]}}}}\n\n",
            "data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"cmp_bad\",\"type\":\"compaction\",\"encrypted_content\":\"not_a_fernet_token\"}}}}\n\n",
            "data: {{\"type\":\"response.completed\",\"response\":{{\"id\":\"resp_cmp_1\"}}}}\n\n"
        ),
        fernet_cmp = fernet_cmp,
        fernet_no_id = fernet_no_id,
        fernet_msg_part = fernet_msg_part,
        fernet_rs = fernet_rs,
        fernet_fc_arg = fernet_fc_arg,
    );

    let (tap, mut rx) = WireTap::with_channel(16);
    let mut hm = HeaderMap::new();
    hm.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    let ctx = ObsCtx {
        account_id: 19,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-cmp".into()),
        logical_thread_id: Some("lthr-cmp".into()),
        turn_id: Some("tu-cmp".into()),
        request_kind: Some("compaction".into()),
        ..Default::default()
    };
    let now = Instant::now();
    let mut turn_tap = HttpTurnTap::new(tap, 200, ctx, now, now, 3, &hm).unwrap();
    turn_tap.observe_chunk(sse.as_bytes());
    drop(turn_tap);

    let _ = rx.try_recv().expect("turn_started");
    let mut incremental_enc = Vec::new();
    for _ in 0..5 {
        let enc_raw = rx.try_recv().expect("incremental enc_items");
        let ev: Value = serde_json::from_slice(&enc_raw[..enc_raw.len() - 1]).unwrap();
        assert_eq!(ev["kind"], "enc_items");
        assert_eq!(ev["account_id"], 19);
        incremental_enc.push(ev["enc_items"].clone());
    }
    assert_eq!(
        incremental_enc,
        vec![
            json!([{"h": short_sha256_hex(fernet_cmp.as_bytes())}]),
            json!([{"h": short_sha256_hex(fernet_no_id.as_bytes())}]),
            json!([{"h": short_sha256_hex(fernet_msg_part.as_bytes())}]),
            json!([{
                "h": short_sha256_hex(fernet_rs.as_bytes()),
                "id": "rs_0cb8b0d8b354524f016b29c38d9b30dc9376f5406d1f4caff4"
            }]),
            json!([{"h": short_sha256_hex(fernet_fc_arg.as_bytes())}]),
        ]
    );
    let raw = rx.try_recv().expect("turn_done");
    let done: Value = serde_json::from_slice(&raw[..raw.len() - 1]).unwrap();
    assert_eq!(done["compaction_completed"], true);

    let items = done["reasoning_items"].as_array().expect("reasoning_items");
    // Expected 5 items:
    //   [0] compaction id_binding ("cmp_acct_01")
    //   [1] compaction_summary id_binding (fallback "1", deduplicated across context_compaction)
    //   [2] agent_message content[] id_binding ("amsg_01")
    //   [3] function_call encrypted_function_args id_binding ("fc_enc_01")
    //   [4] preceding reasoning -> function_call call_id binding ("call_enc_01")
    assert_eq!(items.len(), 5, "unexpected reasoning_items: {items:?}");

    let check_id_binding = |entry: &Value, want_enc: &str, want_id: &str| {
        assert_eq!(entry["anchor_kind"], "id_binding");
        assert_eq!(entry["item_id"], want_id);
        assert_eq!(entry["anchor"], short_sha256_hex(want_enc.as_bytes()));
        let raw_inner: Value = serde_json::from_str(entry["raw_json"].as_str().unwrap()).unwrap();
        assert_eq!(raw_inner, json!({ "encrypted_content": want_enc }));
    };

    check_id_binding(&items[0], fernet_cmp, "cmp_acct_01");
    check_id_binding(&items[1], fernet_no_id, "1");
    check_id_binding(&items[2], fernet_msg_part, "amsg_01");
    check_id_binding(&items[3], fernet_fc_arg, "fc_enc_01");
    assert!(
        !items[3]["raw_json"]
            .as_str()
            .unwrap()
            .contains("keep_out_of_kv"),
        "raw_json must contain only minimal encrypted_content: {}",
        items[3]["raw_json"]
    );

    assert_eq!(items[4]["anchor_kind"], "call_id");
    assert_eq!(items[4]["anchor"], "call_enc_01");
}

#[test]
fn enc_items_emitted_immediately_on_output_item_done_before_response_completed_http_and_ws() {
    use crate::scope::short_sha256_hex;

    let fernet_spawn_msg =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq7A";
    let fernet_direct_efa =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq7B";
    let fernet_obj_efa =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq7C";
    let fernet_rs =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq7D";
    let rs_id = "rs_0cb8b0d8b354524f016b29c38d9b30dc9376f5406d1f4caff9";

    let spawn_item = json!({
        "id": "fc_spawn_01",
        "type": "function_call",
        "call_id": "call_spawn_01",
        "namespace": "collaboration",
        "name": "spawn_agent",
        "arguments": json!({"target": "worker-1", "message": fernet_spawn_msg}).to_string(),
        "encrypted_function_args": ["message"]
    });

    // 1. HTTP SSE: `enc_items` MUST be emitted as soon as `response.output_item.done` arrives,
    //    BEFORE any subsequent tool deltas or `response.completed`.
    let (tap, mut rx) = WireTap::with_channel(16);
    let mut hm = HeaderMap::new();
    hm.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    let ctx = ObsCtx {
        account_id: 301,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-parent".into()),
        logical_thread_id: Some("lthr-parent".into()),
        turn_id: Some("tu-parent".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };
    let now = Instant::now();
    let mut http_tap = HttpTurnTap::new(tap.clone(), 200, ctx.clone(), now, now, 4, &hm).unwrap();

    http_tap.observe_chunk(
        b"data: {\"type\":\"response.created\",\"response\":{\"id\":\"resp_stream_1\"}}\n\n",
    );
    let started: Value = {
        let raw = rx.try_recv().expect("http turn_started");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(started["kind"], "turn_started");

    let sse_spawn_done = format!(
        "data: {}\n\n",
        json!({"type": "response.output_item.done", "item": spawn_item})
    );
    http_tap.observe_chunk(sse_spawn_done.as_bytes());

    // Stream is STILL open (no `response.completed` yet), and `enc_items` is already queued!
    let http_enc: Value = {
        let raw = rx
            .try_recv()
            .expect("http enc_items must emit immediately before response.completed");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(
        http_enc,
        json!({
            "kind": "enc_items",
            "account_id": 301,
            "enc_items": [{"h": short_sha256_hex(fernet_spawn_msg.as_bytes())}]
        }),
        "non-rs_* function_call ID must be omitted from enc_items"
    );
    assert!(
        rx.try_recv().is_err(),
        "turn_done must not have emitted yet"
    );

    // Duplicate `output_item.done` carrying the same `(h, None)` within the turn is deduplicated,
    // while direct-string and object-form `encrypted_function_args` plus `rs_*` reasoning emit once.
    let extra_sse = format!(
        "data: {}\n\ndata: {}\n\ndata: {}\n\ndata: {}\n\n",
        json!({"type": "response.output_item.done", "item": spawn_item}),
        json!({
            "type": "response.output_item.done",
            "item": {
                "id": "fc_direct_efa",
                "type": "function_call",
                "call_id": "call_direct_efa",
                "name": "send_message",
                "arguments": "{}",
                "encrypted_function_args": fernet_direct_efa
            }
        }),
        json!({
            "type": "response.output_item.done",
            "item": {
                "id": "fc_obj_efa",
                "type": "function_call",
                "call_id": "call_obj_efa",
                "name": "followup_task",
                "arguments": "{}",
                "encrypted_function_args": {"prompt": fernet_obj_efa}
            }
        }),
        json!({
            "type": "response.output_item.done",
            "item": {
                "id": rs_id,
                "type": "reasoning",
                "summary": [],
                "encrypted_content": fernet_rs
            }
        }),
    );
    http_tap.observe_chunk(extra_sse.as_bytes());

    let enc_direct: Value = {
        let raw = rx.try_recv().expect("direct string efa enc_items");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(
        enc_direct["enc_items"],
        json!([{"h": short_sha256_hex(fernet_direct_efa.as_bytes())}])
    );
    let enc_obj: Value = {
        let raw = rx.try_recv().expect("object efa enc_items");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(
        enc_obj["enc_items"],
        json!([{"h": short_sha256_hex(fernet_obj_efa.as_bytes())}])
    );
    let enc_rs: Value = {
        let raw = rx.try_recv().expect("reasoning enc_items");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(
        enc_rs["enc_items"],
        json!([{"h": short_sha256_hex(fernet_rs.as_bytes()), "id": rs_id}])
    );
    assert!(rx.try_recv().is_err());

    // Now finish the HTTP stream; `response.completed` carries `output` fallback array, which must NOT
    // re-emit `enc_items` because `saw_output_item_done` is already true.
    let completed_sse = format!(
        "data: {}\n\n",
        json!({
            "type": "response.completed",
            "response": {"id": "resp_stream_1", "output": [spawn_item]}
        })
    );
    http_tap.observe_chunk(completed_sse.as_bytes());
    let http_done: Value = {
        let raw = rx.try_recv().expect("http turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(http_done["kind"], "turn_done");
    assert!(rx.try_recv().is_err());

    // 2. WebSocket: `observe_message` on `response.output_item.done` immediately emits `enc_items`
    //    BEFORE `response.completed` arrives!
    let mut ws_tap = WsTurnTap::new(tap, ctx, Some(5), None, None).unwrap();
    assert!(!ws_tap
        .observe_message(r#"{"type":"response.created","response":{"id":"resp_ws_stream_1"}}"#));
    let _ = rx.try_recv().expect("ws turn_started");

    assert!(!ws_tap.observe_message(
        &json!({"type": "response.output_item.done", "item": spawn_item}).to_string()
    ));
    let ws_enc: Value = {
        let raw = rx
            .try_recv()
            .expect("ws enc_items must emit immediately before response.completed");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(
        ws_enc,
        json!({
            "kind": "enc_items",
            "account_id": 301,
            "enc_items": [{"h": short_sha256_hex(fernet_spawn_msg.as_bytes())}]
        })
    );
    assert!(rx.try_recv().is_err(), "ws turn_done must not emit early");

    assert!(ws_tap
        .observe_message(r#"{"type":"response.completed","response":{"id":"resp_ws_stream_1"}}"#));
    let ws_done: Value = {
        let raw = rx.try_recv().expect("ws turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(ws_done["kind"], "turn_done");
    assert!(rx.try_recv().is_err());
}

#[test]
fn unanchored_reasoning_without_rs_id_is_preserved_in_into_items() {
    use crate::scope::short_sha256_hex;

    let fernet_no_id =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq8A";
    let fernet_short_rs =
        "gAAAAABoIPOHuJ0yzmX7oYaXjo2r8x0ZuGSiSMqoN6ZkdjjSC7MSHNBDO5BMUI1KrIAr2E-yEsigBlwXF0rhgq8B";

    let sse = format!(
        concat!(
            "data: {{\"type\":\"response.created\",\"response\":{{\"id\":\"resp_unanch_noid\"}}}}\n\n",
            "data: {{\"type\":\"response.output_item.done\",\"item\":{{\"type\":\"reasoning\",\"summary\":[],\"encrypted_content\":\"{fernet_no_id}\"}}}}\n\n",
            "data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"rs_\",\"type\":\"reasoning\",\"summary\":[],\"encrypted_content\":\"{fernet_short_rs}\"}}}}\n\n",
            "data: {{\"type\":\"response.output_item.done\",\"item\":{{\"id\":\"ws_search_1\",\"type\":\"web_search_call\",\"status\":\"completed\",\"action\":{{\"type\":\"search\",\"query\":\"parity\"}}}}}}\n\n",
            "data: {{\"type\":\"response.incomplete\",\"response\":{{\"id\":\"resp_unanch_noid\",\"incomplete_details\":{{\"reason\":\"max_output_tokens\"}}}}}}\n\n"
        ),
        fernet_no_id = fernet_no_id,
        fernet_short_rs = fernet_short_rs,
    );

    let (tap, mut rx) = WireTap::with_channel(16);
    let mut hm = HeaderMap::new();
    hm.insert(
        header::CONTENT_TYPE,
        HeaderValue::from_static("text/event-stream"),
    );
    let ctx = ObsCtx {
        account_id: 55,
        proxy_fp: "direct".into(),
        thread_id: Some("thr-p2-4".into()),
        logical_thread_id: Some("lthr-p2-4".into()),
        turn_id: Some("tu-p2-4".into()),
        request_kind: Some("turn".into()),
        ..Default::default()
    };
    let now = Instant::now();
    let mut turn_tap = HttpTurnTap::new(tap, 200, ctx, now, now, 3, &hm).unwrap();
    turn_tap.observe_chunk(sse.as_bytes());
    drop(turn_tap);

    let _ = rx.try_recv().expect("turn_started");
    let enc1: Value = {
        let raw = rx.try_recv().expect("enc_items 1");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(
        enc1["enc_items"],
        json!([{"h": short_sha256_hex(fernet_no_id.as_bytes())}])
    );
    let enc2: Value = {
        let raw = rx.try_recv().expect("enc_items 2");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(
        enc2["enc_items"],
        json!([{"h": short_sha256_hex(fernet_short_rs.as_bytes())}])
    );

    let done: Value = {
        let raw = rx.try_recv().expect("turn_done");
        serde_json::from_slice(&raw[..raw.len() - 1]).unwrap()
    };
    assert_eq!(done["completed_status"], "incomplete");
    let items = done["reasoning_items"].as_array().expect("reasoning_items");
    assert_eq!(
        items.len(),
        2,
        "un-anchored reasoning hashes must not be dropped: {items:?}"
    );
    assert_eq!(
        items[0],
        json!({
            "anchor_kind": "id_binding",
            "anchor": short_sha256_hex(fernet_no_id.as_bytes()),
            "raw_json": ""
        })
    );
    assert_eq!(
        items[1],
        json!({
            "anchor_kind": "id_binding",
            "anchor": short_sha256_hex(fernet_short_rs.as_bytes()),
            "raw_json": ""
        })
    );
}

#[test]
fn observe_error_event_accepts_status_code_429_aliases_across_nesting() {
    let cases = [
        r#"{"type":"error","status_code":429,"code":"rate_limit_exceeded","message":"Slow down"}"#,
        r#"{"type":"error","error":{"status_code":429,"code":"usage_limit_reached","message":"Quota reached"}}"#,
        r#"{"type":"error","response":{"error":{"status_code":429,"code":"too_many_requests"}}}"#,
        r#"{"type":"response.failed","response":{"id":"resp_429","error":{"status_code":429,"code":"rate_limit_exceeded"}}}"#,
    ];

    for (idx, payload) in cases.into_iter().enumerate() {
        let (tap, mut rx) = WireTap::with_channel(8);
        let mut hm = HeaderMap::new();
        hm.insert(
            header::CONTENT_TYPE,
            HeaderValue::from_static("text/event-stream"),
        );
        let ctx = ObsCtx {
            account_id: 91,
            proxy_fp: "direct".into(),
            thread_id: Some(format!("thr-sc-{idx}")),
            turn_id: Some(format!("tu-sc-{idx}")),
            ..Default::default()
        };
        let now = Instant::now();
        let mut turn_tap = HttpTurnTap::new(tap, 200, ctx, now, now, 2, &hm).unwrap();
        let frame = format!("data: {payload}\n\n");
        turn_tap.observe_chunk(frame.as_bytes());
        turn_tap.finish(turn_tap.is_sse());

        let raw = rx.try_recv().expect("turn_done");
        let done: Value = serde_json::from_slice(&raw[..raw.len() - 1]).unwrap();
        assert_eq!(done["kind"], "turn_done", "case {idx}: {done}");
        assert_eq!(done["completed_status"], "failed", "case {idx}: {done}");
        assert_eq!(done["http_error_status"], 429, "case {idx}: {done}");
        assert!(
            done["error_code"].as_str().is_some_and(|s| !s.is_empty()),
            "case {idx}: {done}"
        );
    }
}

#[test]
fn ws_handshake_rejection_emits_turn_done_for_426_and_502_with_exact_fields() {
    let (tap, mut rx) = WireTap::with_channel(16);
    let hm = HeaderMap::new();
    let header_only_ctx = ObsCtx::from_spec(&HttpRequestSpec {
        method: "GET".into(),
        url: "wss://chatgpt.com/backend-api/codex/responses".into(),
        headers: vec![(
            "x-sub2api-codex-obs-ctx".into(),
            r#"{"account_id":64,"proxy_fp":"direct","request_kind":"prewarm"}"#.into(),
        )],
        ..Default::default()
    });

    // 1. 426 Upgrade Required with plain-text body emits exactly 1 failed ws turn_done.
    tap.emit_ws_handshake_rejection(426, &header_only_ctx, 19, &hm, b"Upgrade Required");
    let raw_426 = rx.try_recv().expect("ws 426 turn_done emitted");
    let ev_426: Value = serde_json::from_slice(&raw_426[..raw_426.len() - 1]).unwrap();
    assert_eq!(ev_426["kind"], "turn_done");
    assert_eq!(ev_426["transport"], "ws");
    assert_eq!(ev_426["status"], 426);
    assert_eq!(ev_426["http_error_status"], 426);
    assert_eq!(ev_426["account_id"], 64);
    assert_eq!(ev_426["request_kind"], "prewarm");
    assert_eq!(ev_426["completed_status"], "failed");
    assert_eq!(ev_426["error_code"], "upgrade_required");
    assert_eq!(ev_426["connect_ms"], 19);
    assert_eq!(ev_426["duration_ms"], 19);
    assert!(rx.try_recv().is_err());

    // 2. 502 Bad Gateway with HTML body falls back to deterministic `http_502` summary.
    tap.emit_ws_handshake_rejection(502, &header_only_ctx, 31, &hm, b"<html>Bad Gateway</html>");
    let raw_502 = rx.try_recv().expect("ws 502 turn_done emitted");
    let ev_502: Value = serde_json::from_slice(&raw_502[..raw_502.len() - 1]).unwrap();
    assert_eq!(ev_502["transport"], "ws");
    assert_eq!(ev_502["status"], 502);
    assert_eq!(ev_502["http_error_status"], 502);
    assert_eq!(ev_502["error_code"], "http_502");
    assert_eq!(ev_502["duration_ms"], 31);
    assert!(rx.try_recv().is_err());

    // 3. Pure WS connect failure on header-only obs context emits status=0 transport_error.
    tap.emit_transport_failure(
        "ws",
        "wss://chatgpt.com/backend-api/codex/responses",
        &header_only_ctx,
        Some(14),
        "transport_error",
    );
    let raw_conn = rx.try_recv().expect("ws connect failure turn_done");
    let ev_conn: Value = serde_json::from_slice(&raw_conn[..raw_conn.len() - 1]).unwrap();
    assert_eq!(ev_conn["transport"], "ws");
    assert_eq!(ev_conn["status"], 0);
    assert!(ev_conn["http_error_status"].is_null());
    assert_eq!(ev_conn["error_code"], "transport_error");
    assert_eq!(ev_conn["duration_ms"], 14);
    assert!(rx.try_recv().is_err());

    // 4. 101 Switching Protocols never emits a handshake rejection event.
    tap.emit_ws_handshake_rejection(101, &header_only_ctx, 5, &hm, b"");
    assert!(rx.try_recv().is_err());
}
