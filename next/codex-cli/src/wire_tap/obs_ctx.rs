//! Loopback correlation context (`x-sub2api-codex-obs-ctx` and `__sub2api_obs_ctx`).

use serde::{Deserialize, Serialize};
use serde_json::{Map, Value};

use crate::client_metadata_shuffle::OBS_CTX_METADATA_KEY;
use crate::header_order::{find_pair_header_ci, OBS_CTX_HEADER};
use crate::http_client::HttpRequestSpec;
use crate::scope::{parse_account_id_from_scope, proxy_fingerprint};

const OBS_CTX_HEADER_ALIAS: &str = "x-sub2api-codex-obs";

fn clean_opt_str(opt: Option<String>) -> Option<String> {
    opt.map(|s| s.trim().to_string()).filter(|s| !s.is_empty())
}

#[derive(Debug, Clone, Default, Serialize, Deserialize, PartialEq, Eq)]
pub struct ObsCtx {
    #[serde(default)]
    pub account_id: i64,
    #[serde(default)]
    pub proxy_fp: String,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub thread_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub logical_thread_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub turn_id: Option<String>,
    #[serde(default, skip_serializing_if = "Option::is_none")]
    pub request_kind: Option<String>,
    #[serde(default, skip_serializing_if = "String::is_empty")]
    pub ws_pending_key: String,
    #[serde(skip)]
    pub has_obs_header: bool,
}

#[derive(Debug, Default, Deserialize)]
struct FrameObsOverride {
    #[serde(default)]
    thread_id: Option<String>,
    #[serde(default)]
    logical_thread_id: Option<String>,
    #[serde(default)]
    turn_id: Option<String>,
    #[serde(default)]
    request_kind: Option<String>,
}

impl ObsCtx {
    /// Extracts observation correlation metadata from `x-sub2api-codex-obs-ctx`
    /// (or `x-sub2api-codex-obs`), falling back to `spec.cookie_scope`
    /// (`"account:<id>"`) and `spec.proxy` fingerprint when the header is omitted or partial.
    pub fn from_spec(spec: &HttpRequestSpec) -> Self {
        let parsed_header = find_pair_header_ci(&spec.headers, OBS_CTX_HEADER)
            .or_else(|| find_pair_header_ci(&spec.headers, OBS_CTX_HEADER_ALIAS))
            .and_then(|raw| serde_json::from_str::<ObsCtx>(raw).ok());
        let has_obs_header = parsed_header.is_some();
        let mut ctx = parsed_header.unwrap_or_default();
        ctx.has_obs_header = has_obs_header;

        if ctx.account_id <= 0 {
            if let Some(id) = parse_account_id_from_scope(spec.cookie_scope.as_deref()) {
                ctx.account_id = id;
            }
        }
        ctx.proxy_fp = ctx.proxy_fp.trim().to_string();
        if ctx.proxy_fp.is_empty() {
            ctx.proxy_fp = proxy_fingerprint(spec.proxy.as_deref());
        }
        ctx.thread_id = clean_opt_str(ctx.thread_id)
            .or_else(|| find_pair_header_ci(&spec.headers, "thread-id").map(ToString::to_string));
        ctx.logical_thread_id = clean_opt_str(ctx.logical_thread_id);
        ctx.turn_id = clean_opt_str(ctx.turn_id);
        ctx.request_kind = clean_opt_str(ctx.request_kind);
        ctx.ws_pending_key = ctx.ws_pending_key.trim().to_string();
        ctx
    }

    /// True when this WebSocket request carries a valid account observation context.
    pub fn has_ws_correlation(&self) -> bool {
        self.account_id > 0
            && (self.has_obs_header
                || self.thread_id.is_some()
                || self.turn_id.is_some()
                || !self.ws_pending_key.is_empty())
    }

    /// Resolves per-frame correlation context for a WebSocket `response.create`
    /// message, overriding `(thread_id, turn_id, request_kind)` from
    /// `client_metadata["__sub2api_obs_ctx"]` when present.
    pub fn for_ws_frame(
        &self,
        client_metadata: Option<&Map<String, Value>>,
        is_first_frame: bool,
        is_prewarm: bool,
    ) -> Self {
        let cm_str = |k: &str| -> Option<String> {
            client_metadata
                .and_then(|m| m.get(k))
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(ToString::to_string)
        };
        let tm_val = client_metadata
            .and_then(|m| m.get("x-codex-turn-metadata"))
            .and_then(Value::as_str)
            .and_then(|s| serde_json::from_str::<Value>(s).ok());
        let tm_str = |k: &str| -> Option<String> {
            tm_val
                .as_ref()
                .and_then(|v| v.get(k))
                .and_then(Value::as_str)
                .map(str::trim)
                .filter(|s| !s.is_empty())
                .map(ToString::to_string)
        };

        if let Some(raw_override) = cm_str(OBS_CTX_METADATA_KEY) {
            if let Ok(ov) = serde_json::from_str::<FrameObsOverride>(&raw_override) {
                return Self {
                    account_id: self.account_id,
                    proxy_fp: self.proxy_fp.clone(),
                    thread_id: clean_opt_str(ov.thread_id)
                        .or_else(|| cm_str("thread_id"))
                        .or_else(|| tm_str("thread_id"))
                        .or_else(|| self.thread_id.clone()),
                    logical_thread_id: clean_opt_str(ov.logical_thread_id)
                        .or_else(|| self.logical_thread_id.clone()),
                    turn_id: clean_opt_str(ov.turn_id),
                    request_kind: clean_opt_str(ov.request_kind).or_else(|| {
                        if is_prewarm {
                            Some("prewarm".to_string())
                        } else {
                            None
                        }
                    }),
                    ws_pending_key: String::new(),
                    has_obs_header: self.has_obs_header,
                };
            }
        }

        let thread_id = cm_str("thread_id")
            .or_else(|| tm_str("thread_id"))
            .or_else(|| self.thread_id.clone());
        let turn_id = if is_prewarm {
            None
        } else {
            cm_str("turn_id")
                .or_else(|| tm_str("turn_id"))
                .or_else(|| is_first_frame.then(|| self.turn_id.clone()).flatten())
        };
        let request_kind = if is_prewarm {
            Some("prewarm".to_string())
        } else {
            tm_str("request_kind")
                .or_else(|| is_first_frame.then(|| self.request_kind.clone()).flatten())
                .or_else(|| Some("turn".to_string()))
        };

        Self {
            account_id: self.account_id,
            proxy_fp: self.proxy_fp.clone(),
            thread_id,
            logical_thread_id: self.logical_thread_id.clone(),
            turn_id,
            request_kind,
            ws_pending_key: String::new(),
            has_obs_header: self.has_obs_header,
        }
    }
}
