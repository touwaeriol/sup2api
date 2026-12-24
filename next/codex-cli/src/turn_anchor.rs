//! Pure stateless Codex `/responses` user-turn anchor scanner and endpoint classifier.

use serde::de::IgnoredAny;
use serde::Deserialize;
use serde_json::Value;
use url::Url;

use crate::scope::short_sha256_hex;

pub const X_CODEX_TURN_STATE_HEADER: &str = "x-codex-turn-state";
pub const THREAD_ID_HEADER: &str = "thread-id";

const AGENTS_MD_HEADER_MARKER: &str = "# AGENTS.md instructions";
const INSTRUCTIONS_CLOSE_TAG: &str = "</INSTRUCTIONS>";

const SYNTHETIC_DELIMITED_PAIRS: &[(&str, &str)] = &[
    ("<system-reminder>", "</system-reminder>"),
    ("<context_note>", "</context_note>"),
    ("<local-command-caveat>", "</local-command-caveat>"),
    ("<environment_context>", "</environment_context>"),
    ("<time_reminder>", "</time_reminder>"),
    ("<current_time_reminder>", "</current_time_reminder>"),
    ("<current_time_unavailable>", "</current_time_unavailable>"),
    ("<permissions instructions>", "</permissions instructions>"),
    ("<collaboration_mode>", "</collaboration_mode>"),
    ("<turn_aborted>", "</turn_aborted>"),
    ("<skill>", "</skill>"),
    ("<skills_instructions>", "</skills_instructions>"),
    ("<subagent_notification>", "</subagent_notification>"),
    ("<user_shell_command>", "</user_shell_command>"),
    ("<INSTRUCTIONS>", INSTRUCTIONS_CLOSE_TAG),
];

const UNCLOSED_SYNTHETIC_PAIRS: &[(&str, &str)] = &[
    ("<environment_context>", "</environment_context>"),
    ("<time_reminder>", "</time_reminder>"),
    ("<current_time_reminder>", "</current_time_reminder>"),
    ("<current_time_unavailable>", "</current_time_unavailable>"),
    ("<permissions instructions>", "</permissions instructions>"),
    ("<collaboration_mode>", "</collaboration_mode>"),
    ("<turn_aborted>", "</turn_aborted>"),
    ("<skill>", "</skill>"),
    ("<skills_instructions>", "</skills_instructions>"),
    ("<subagent_notification>", "</subagent_notification>"),
    ("<user_shell_command>", "</user_shell_command>"),
];

#[derive(Clone, Debug, PartialEq, Eq)]
pub(crate) struct TurnScan {
    pub user_anchor: String,
    pub is_tool_continuation: bool,
}

#[derive(Deserialize)]
struct ResponsesScanEnvelope {
    #[serde(default)]
    input: Option<ScanInputField>,
}

#[derive(Deserialize)]
#[serde(untagged)]
enum ScanInputField {
    Items(Vec<ScanInputItem>),
    Other(IgnoredAny),
}

#[derive(Deserialize)]
struct ScanInputItem {
    #[serde(default, rename = "type")]
    item_type: Option<String>,
    #[serde(default)]
    role: Option<String>,
    #[serde(default)]
    id: Option<String>,
    #[serde(default)]
    content: Option<Value>,
}

pub(crate) fn is_continuation_item_type(item_type: &str) -> bool {
    let t = item_type.trim();
    t.ends_with("_output")
        || t.eq_ignore_ascii_case("mcp_approval_response")
        || t.eq_ignore_ascii_case("compaction")
        || t.eq_ignore_ascii_case("compaction_summary")
}

fn strip_delimited_span(raw: &str, open_tag: &str, close_tag: &str) -> String {
    if !raw.contains(open_tag) {
        return raw.to_string();
    }
    let mut out = String::with_capacity(raw.len());
    let mut rest = raw;
    while let Some(start) = rest.find(open_tag) {
        out.push_str(&rest[..start]);
        let after_open = &rest[start + open_tag.len()..];
        let Some(end) = after_open.find(close_tag) else {
            out.push_str(&rest[start..]);
            return out;
        };
        rest = &after_open[end + close_tag.len()..];
    }
    out.push_str(rest);
    out
}

fn strip_agents_md_blocks(mut s: String) -> String {
    while let Some(start) = s.find(AGENTS_MD_HEADER_MARKER) {
        let Some(rel_end) = s[start..].find(INSTRUCTIONS_CLOSE_TAG) else {
            break;
        };
        s.replace_range(start..start + rel_end + INSTRUCTIONS_CLOSE_TAG.len(), "");
    }
    s
}

fn strip_all_synthetic_spans(raw: &str) -> String {
    let mut s = raw.to_string();
    if s.contains(AGENTS_MD_HEADER_MARKER) && s.contains(INSTRUCTIONS_CLOSE_TAG) {
        s = strip_agents_md_blocks(s);
    }
    for &(open_tag, close_tag) in SYNTHETIC_DELIMITED_PAIRS {
        if s.contains(open_tag) {
            s = strip_delimited_span(&s, open_tag, close_tag);
        }
    }
    s
}

#[cfg_attr(not(test), allow(dead_code))]
pub(crate) fn is_synthetic_user_context_text(raw: &str) -> bool {
    let t = raw.trim();
    if t.is_empty() {
        return false;
    }
    if UNCLOSED_SYNTHETIC_PAIRS
        .iter()
        .any(|&(open, close)| t.starts_with(open) && !t.contains(close))
    {
        return true;
    }
    let has_marker = t.contains(AGENTS_MD_HEADER_MARKER)
        || SYNTHETIC_DELIMITED_PAIRS
            .iter()
            .any(|&(open, _)| t.contains(open));
    has_marker && strip_all_synthetic_spans(t).trim().is_empty()
}

fn part_is_synthetic_or_empty(part: &Value) -> Option<bool> {
    if let Some(t) = part.get("text").and_then(Value::as_str) {
        let trimmed = t.trim();
        if trimmed.is_empty() {
            return Some(false);
        }
        return is_synthetic_user_context_text(trimmed).then_some(true);
    }
    if let Some(pt) = part.get("type").and_then(Value::as_str) {
        if !pt.is_empty() && pt != "input_text" && pt != "text" {
            return None;
        }
    }
    Some(false)
}

fn content_is_purely_synthetic(content: Option<&Value>) -> bool {
    match content {
        Some(Value::String(s)) => is_synthetic_user_context_text(s),
        Some(Value::Array(parts)) if !parts.is_empty() => {
            let mut saw_synthetic = false;
            for part in parts {
                match part_is_synthetic_or_empty(part) {
                    Some(true) => saw_synthetic = true,
                    Some(false) => {}
                    None => return false,
                }
            }
            saw_synthetic
        }
        _ => false,
    }
}

fn extract_clean_user_anchor_digest(content: Option<&Value>) -> Option<String> {
    let cleaned = match content? {
        Value::String(s) => strip_all_synthetic_spans(s).trim().to_string(),
        Value::Array(parts) => {
            let mut buf = String::new();
            for p in parts {
                let Some(t) = p.get("text").and_then(Value::as_str) else {
                    continue;
                };
                if is_synthetic_user_context_text(t) {
                    continue;
                }
                let piece = strip_all_synthetic_spans(t);
                let trimmed = piece.trim();
                if !trimmed.is_empty() {
                    if !buf.is_empty() {
                        buf.push('\n');
                    }
                    buf.push_str(trimmed);
                }
            }
            buf
        }
        _ => String::new(),
    };
    (!cleaned.is_empty()).then(|| format!("h:{}", short_sha256_hex(cleaned.as_bytes())))
}

/// Scans an uncompressed `/backend-api/codex/responses` JSON payload, ignoring
/// synthetic context-injection `user` items (`<environment_context>`,
/// `<current_time_reminder>`, `<subagent_notification>`, `<skill>`, `<turn_aborted>`,
/// etc.), and returns the active real user-turn anchor plus whether the request
/// continues that user turn with tool outputs or compaction items.
pub(crate) fn scan_responses_turn(body: &[u8]) -> Option<TurnScan> {
    if body.is_empty() {
        return None;
    }
    let env: ResponsesScanEnvelope = serde_json::from_slice(body).ok()?;
    let ScanInputField::Items(items) = env.input? else {
        return None;
    };
    if items.is_empty() {
        return None;
    }

    let mut user_count = 0usize;
    let mut last_user_idx: Option<usize> = None;
    let mut last_user_id = String::new();

    for (idx, item) in items.iter().enumerate() {
        let typ = item.item_type.as_deref().unwrap_or("").trim();
        let is_user_msg = (typ.is_empty() || typ == "message")
            && item
                .role
                .as_deref()
                .is_some_and(|r| r.trim().eq_ignore_ascii_case("user"));
        if !is_user_msg || content_is_purely_synthetic(item.content.as_ref()) {
            continue;
        }
        user_count += 1;
        last_user_idx = Some(idx);
        last_user_id.clear();
        if let Some(id) = item.id.as_deref().map(str::trim).filter(|s| !s.is_empty()) {
            last_user_id.push_str(id);
        } else if let Some(digest) = extract_clean_user_anchor_digest(item.content.as_ref()) {
            last_user_id.push_str(&digest);
        }
    }

    let u_idx = last_user_idx?;
    let has_continuation_after_last_user = items[u_idx + 1..].iter().any(|item| {
        item.item_type
            .as_deref()
            .is_some_and(is_continuation_item_type)
    });

    Some(TurnScan {
        user_anchor: format!("{user_count}:{u_idx}:{last_user_id}"),
        is_tool_continuation: has_continuation_after_last_user,
    })
}

pub(crate) fn is_codex_responses_endpoint(url: &Url) -> bool {
    url.path()
        .trim_end_matches('/')
        .ends_with("/backend-api/codex/responses")
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn context_note_user_message_after_function_call_output_preserves_tool_continuation() {
        assert!(is_synthetic_user_context_text(
            "<context_note>CLAUDE.md reminders here</context_note>"
        ));
        assert!(!is_synthetic_user_context_text(
            "<context_note>reminder</context_note>\nNow fix the failing test"
        ));

        let step1 = br#"{
            "model":"gpt-6.3-astra",
            "input":[
                {"id":"msg_u1","type":"message","role":"user","content":[{"type":"input_text","text":"<context_note>workspace rules</context_note>\nInspect main.rs"}]}
            ]
        }"#;
        let scan1 = scan_responses_turn(step1).unwrap();
        assert_eq!(scan1.user_anchor, "1:0:msg_u1");
        assert!(!scan1.is_tool_continuation);

        let step2 = br#"{
            "model":"gpt-6.3-astra",
            "input":[
                {"id":"msg_u1","type":"message","role":"user","content":[{"type":"input_text","text":"<context_note>workspace rules</context_note>\nInspect main.rs"}]},
                {"type":"function_call","call_id":"call_1","name":"Read","arguments":"{}"},
                {"type":"function_call_output","call_id":"call_1","output":"fn main() {}"},
                {"id":"msg_note","type":"message","role":"user","content":[{"type":"input_text","text":"<context_note>Plan mode is active</context_note>"}]}
            ]
        }"#;
        let scan2 = scan_responses_turn(step2).unwrap();
        assert_eq!(scan2.user_anchor, scan1.user_anchor);
        assert!(scan2.is_tool_continuation);

        let turn2 = br#"{
            "model":"gpt-6.3-astra",
            "input":[
                {"id":"msg_u1","type":"message","role":"user","content":[{"type":"input_text","text":"<context_note>workspace rules</context_note>\nInspect main.rs"}]},
                {"type":"function_call","call_id":"call_1","name":"Read","arguments":"{}"},
                {"type":"function_call_output","call_id":"call_1","output":"fn main() {}"},
                {"id":"msg_u2","type":"message","role":"user","content":[{"type":"input_text","text":"<context_note>note</context_note>\nShip it"}]}
            ]
        }"#;
        let scan3 = scan_responses_turn(turn2).unwrap();
        assert_eq!(scan3.user_anchor, "2:3:msg_u2");
        assert!(!scan3.is_tool_continuation);
    }
}
