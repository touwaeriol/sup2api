//! Span-based surgical stripping of encrypted items and fragments from Codex
//! `/responses` JSON request bodies without re-serializing untouched bytes (design §5).

use std::borrow::Cow;
use std::collections::HashSet;

use crate::json_scan::{
    scan_json_array_elements, scan_json_object_members, skip_json_ws, JsonObjectMember,
};
use crate::scope::short_sha256_hex;

const COMPACTION_TYPES: &[&str] = &["compaction", "compaction_summary", "context_compaction"];

const TOOL_OUTPUT_TYPES: &[&str] = &[
    "function_call_output",
    "custom_tool_call_output",
    "mcp_tool_call_output",
    "local_shell_call_output",
    "tool_search_output",
    "computer_call_output",
    "shell_call_output",
    "apply_patch_call_output",
];

const PART_PLAINTEXT_KEYS: &[&str] = &[
    "text",
    "refusal",
    "image_url",
    "file_id",
    "file_data",
    "input_audio",
];

#[derive(Debug, Clone, Copy)]
pub(crate) enum StripScope<'a> {
    Targeted(&'a str),
    Full,
    Remembered(&'a HashSet<String>),
}

impl StripScope<'_> {
    fn allows_digest(self, digest: Option<&str>) -> bool {
        match self {
            Self::Targeted(_) | Self::Full => true,
            Self::Remembered(set) => digest.is_some_and(|d| set.contains(d)),
        }
    }
}

#[derive(Debug, PartialEq, Eq)]
pub(crate) enum StripOutcome {
    InvalidJson,
    Unchanged,
    InputBecameEmpty,
    Stripped {
        body: Vec<u8>,
        stripped_items: usize,
        digests: Vec<String>,
    },
}

enum SpanAction {
    Keep,
    Replace(Vec<u8>),
    Delete,
}

enum ItemAction {
    Unchanged,
    Delete {
        digests: Vec<String>,
    },
    Replace {
        new_bytes: Vec<u8>,
        digests: Vec<String>,
    },
}

/// Strips encrypted content from `body` according to `scope`, re-generating only
/// modified `input` items while copying all other bytes verbatim.
pub(crate) fn strip_encrypted_content(body: &[u8], scope: StripScope<'_>) -> StripOutcome {
    if serde_json::from_slice::<serde::de::IgnoredAny>(body).is_err() {
        return StripOutcome::InvalidJson;
    }
    let top_start = skip_json_ws(body, 0);
    let Some((top_end, top_members)) = scan_json_object_members(body, top_start) else {
        return StripOutcome::InvalidJson;
    };
    if skip_json_ws(body, top_end) != body.len() {
        return StripOutcome::InvalidJson;
    }

    let mut input_span: Option<(usize, usize)> = None;
    for m in &top_members {
        if m.key == "input" {
            if input_span.is_some() {
                return StripOutcome::InvalidJson;
            }
            input_span = Some(m.val_span);
        }
    }
    let Some((in_start, in_end)) = input_span else {
        return StripOutcome::Unchanged;
    };

    match body.get(in_start) {
        Some(b'[') => strip_input_array(body, in_start, in_end, scope),
        Some(b'{') => strip_single_input_object(body, in_start, in_end, scope),
        _ => StripOutcome::Unchanged,
    }
}

fn strip_input_array(
    body: &[u8],
    in_start: usize,
    in_end: usize,
    scope: StripScope<'_>,
) -> StripOutcome {
    let Some((arr_end, elem_spans)) = scan_json_array_elements(body, in_start) else {
        return StripOutcome::InvalidJson;
    };
    if arr_end != in_end || elem_spans.is_empty() {
        return StripOutcome::Unchanged;
    }

    let mut actions = Vec::with_capacity(elem_spans.len());
    let mut stripped_items = 0usize;
    let mut digests = Vec::new();
    let mut kept_count = 0usize;
    let mut targeted_done = false;

    for &(es, ee) in &elem_spans {
        if targeted_done || body.get(es) != Some(&b'{') {
            actions.push(SpanAction::Keep);
            kept_count += 1;
            continue;
        }
        match strip_item_object(body, es, ee, scope) {
            ItemAction::Unchanged => {
                actions.push(SpanAction::Keep);
                kept_count += 1;
            }
            ItemAction::Delete { digests: d } => {
                stripped_items += 1;
                push_unique_digests(&mut digests, d);
                if matches!(scope, StripScope::Targeted(_)) {
                    targeted_done = true;
                }
                actions.push(SpanAction::Delete);
            }
            ItemAction::Replace {
                new_bytes,
                digests: d,
            } => {
                stripped_items += 1;
                kept_count += 1;
                push_unique_digests(&mut digests, d);
                if matches!(scope, StripScope::Targeted(_)) {
                    targeted_done = true;
                }
                actions.push(SpanAction::Replace(new_bytes));
            }
        }
    }

    if stripped_items == 0 {
        return StripOutcome::Unchanged;
    }
    if kept_count == 0 {
        return StripOutcome::InputBecameEmpty;
    }

    let rebuilt_input =
        rebuild_compound_spans(body, in_start, in_end, &elem_spans, &actions, &[], b"[]");
    let mut out = Vec::with_capacity(body.len() - (in_end - in_start) + rebuilt_input.len());
    out.extend_from_slice(&body[..in_start]);
    out.extend_from_slice(&rebuilt_input);
    out.extend_from_slice(&body[in_end..]);

    StripOutcome::Stripped {
        body: out,
        stripped_items,
        digests,
    }
}

fn strip_single_input_object(
    body: &[u8],
    in_start: usize,
    in_end: usize,
    scope: StripScope<'_>,
) -> StripOutcome {
    match strip_item_object(body, in_start, in_end, scope) {
        ItemAction::Unchanged => StripOutcome::Unchanged,
        ItemAction::Delete { .. } => StripOutcome::InputBecameEmpty,
        ItemAction::Replace { new_bytes, digests } => {
            let mut out = Vec::with_capacity(body.len() - (in_end - in_start) + new_bytes.len());
            out.extend_from_slice(&body[..in_start]);
            out.extend_from_slice(&new_bytes);
            out.extend_from_slice(&body[in_end..]);
            StripOutcome::Stripped {
                body: out,
                stripped_items: 1,
                digests,
            }
        }
    }
}

fn strip_item_object(
    body: &[u8],
    item_start: usize,
    item_end: usize,
    scope: StripScope<'_>,
) -> ItemAction {
    let Some((scanned_end, members)) = scan_json_object_members(body, item_start) else {
        return ItemAction::Unchanged;
    };
    if scanned_end != item_end {
        return ItemAction::Unchanged;
    }

    if let StripScope::Targeted(target_id) = scope {
        let item_id = find_last_member_str(body, &members, "id");
        if item_id.as_deref().map(str::trim) != Some(target_id) {
            return ItemAction::Unchanged;
        }
    }

    let raw_type = find_last_member_str(body, &members, "type");
    let item_type = raw_type.as_deref().map(str::trim).unwrap_or("");

    if item_type == "reasoning" {
        strip_reasoning_item(body, item_start, item_end, &members, scope)
    } else if item_type == "agent_message" {
        strip_agent_message_item(body, item_start, item_end, &members, scope)
    } else if TOOL_OUTPUT_TYPES.contains(&item_type) {
        strip_tool_output_item(body, item_start, item_end, &members, scope)
    } else if item_type == "function_call" {
        strip_function_call_item(body, item_start, item_end, &members, scope)
    } else if COMPACTION_TYPES.contains(&item_type) {
        strip_compaction_item(body, &members, scope)
    } else {
        strip_other_item(body, item_start, item_end, &members, scope)
    }
}

/// Rule 1 (`reasoning`): matches `wiredisguise/item_replay.go` for untrusted ciphertext.
/// Drops the entire item when both `summary` and `content` have no plaintext;
/// otherwise sets `encrypted_content: null`, removes `id`, and ensures `summary` is an array.
fn strip_reasoning_item(
    body: &[u8],
    item_start: usize,
    item_end: usize,
    members: &[JsonObjectMember<'_>],
    scope: StripScope<'_>,
) -> ItemAction {
    let Some(enc_idx) = rfind_non_null_member(body, members, "encrypted_content") else {
        return ItemAction::Unchanged;
    };
    let digest = digest_json_value(body, members[enc_idx].val_span);
    if !scope.allows_digest(digest.as_deref()) {
        return ItemAction::Unchanged;
    }

    let mut digests = Vec::new();
    if let Some(d) = digest {
        digests.push(d);
    }

    if is_empty_reasoning_summary_and_content(body, members) {
        return ItemAction::Delete { digests };
    }

    let last_summary_idx = members.iter().rposition(|m| m.key == "summary");
    let has_summary_member = last_summary_idx.is_some();

    let mut actions = Vec::with_capacity(members.len());
    for (idx, m) in members.iter().enumerate() {
        if m.key == "id" {
            actions.push(SpanAction::Delete);
        } else if m.key == "encrypted_content" {
            if idx == enc_idx {
                actions.push(SpanAction::Replace(replace_member_val(body, m, b"null")));
            } else {
                actions.push(SpanAction::Delete);
            }
        } else if Some(idx) == last_summary_idx && body.get(m.val_span.0) != Some(&b'[') {
            actions.push(SpanAction::Replace(replace_member_val(body, m, b"[]")));
        } else {
            actions.push(SpanAction::Keep);
        }
    }

    let extra: &[&[u8]] = if has_summary_member {
        &[]
    } else {
        &[b"\"summary\":[]"]
    };
    let new_bytes = rebuild_object_members(body, item_start, item_end, members, &actions, extra);
    ItemAction::Replace { new_bytes, digests }
}

fn is_empty_reasoning_summary_and_content(body: &[u8], members: &[JsonObjectMember<'_>]) -> bool {
    if let Some(sum_m) = members.iter().rev().find(|m| m.key == "summary") {
        if body.get(sum_m.val_span.0) == Some(&b'[') {
            if let Some((_, elems)) = scan_json_array_elements(body, sum_m.val_span.0) {
                if !elems.is_empty() {
                    return false;
                }
            }
        }
    }

    let Some(cnt_m) = members.iter().rev().find(|m| m.key == "content") else {
        return true;
    };
    match body.get(cnt_m.val_span.0) {
        Some(b'"') => decode_json_string_bytes(body, cnt_m.val_span)
            .map(|s| s.trim().is_empty())
            .unwrap_or(true),
        Some(b'[') => {
            let Some((_, parts)) = scan_json_array_elements(body, cnt_m.val_span.0) else {
                return true;
            };
            for (ps, pe) in parts {
                match body.get(ps) {
                    Some(b'"') => {
                        if decode_json_string_bytes(body, (ps, pe))
                            .is_some_and(|s| !s.trim().is_empty())
                        {
                            return false;
                        }
                    }
                    Some(b'{') => {
                        if let Some((end, pm)) = scan_json_object_members(body, ps) {
                            if end == pe
                                && find_last_member_str(body, &pm, "text")
                                    .is_some_and(|t| !t.trim().is_empty())
                            {
                                return false;
                            }
                        }
                    }
                    _ => {}
                }
            }
            true
        }
        _ => true,
    }
}

/// Rule 2 (`agent_message`): strips encrypted fragments from `content[]`, preserving
/// plaintext envelope parts; deletes the entire item if no content parts remain.
fn strip_agent_message_item(
    body: &[u8],
    item_start: usize,
    item_end: usize,
    members: &[JsonObjectMember<'_>],
    scope: StripScope<'_>,
) -> ItemAction {
    let Some(content_idx) = members.iter().rposition(|m| m.key == "content") else {
        return ItemAction::Unchanged;
    };
    let content_span = members[content_idx].val_span;
    let Some(arr_strip) = strip_encrypted_parts_from_array(body, content_span, scope) else {
        return ItemAction::Unchanged;
    };

    if arr_strip.kept_count == 0 {
        return ItemAction::Delete {
            digests: arr_strip.digests,
        };
    }

    let mut new_bytes = Vec::with_capacity(
        (item_end - item_start) - (content_span.1 - content_span.0) + arr_strip.rebuilt_array.len(),
    );
    new_bytes.extend_from_slice(&body[item_start..content_span.0]);
    new_bytes.extend_from_slice(&arr_strip.rebuilt_array);
    new_bytes.extend_from_slice(&body[content_span.1..item_end]);

    ItemAction::Replace {
        new_bytes,
        digests: arr_strip.digests,
    }
}

/// Rule 3 (tool outputs): strips encrypted fragments from `output[]` and `content_items[]`.
/// Never deletes the item; sets `output` to `""` whenever stripping leaves no content.
fn strip_tool_output_item(
    body: &[u8],
    item_start: usize,
    item_end: usize,
    members: &[JsonObjectMember<'_>],
    scope: StripScope<'_>,
) -> ItemAction {
    let output_idx = members.iter().rposition(|m| m.key == "output");
    let ci_idx = members.iter().rposition(|m| m.key == "content_items");

    let output_strip = output_idx
        .and_then(|idx| strip_encrypted_parts_from_array(body, members[idx].val_span, scope));
    let ci_strip =
        ci_idx.and_then(|idx| strip_encrypted_parts_from_array(body, members[idx].val_span, scope));

    if output_strip.is_none() && ci_strip.is_none() {
        return ItemAction::Unchanged;
    }

    let mut digests = Vec::new();
    let mut actions: Vec<SpanAction> = (0..members.len()).map(|_| SpanAction::Keep).collect();

    if let (Some(idx), Some(res)) = (output_idx, output_strip) {
        push_unique_digests(&mut digests, res.digests);
        let replacement = if res.kept_count == 0 {
            b"\"\"".as_slice()
        } else {
            res.rebuilt_array.as_slice()
        };
        actions[idx] = SpanAction::Replace(replace_member_val(body, &members[idx], replacement));
    }

    let mut append_empty_output = false;
    if let (Some(idx), Some(res)) = (ci_idx, ci_strip) {
        push_unique_digests(&mut digests, res.digests);
        actions[idx] =
            SpanAction::Replace(replace_member_val(body, &members[idx], &res.rebuilt_array));
        if res.kept_count == 0 {
            match output_idx {
                None => append_empty_output = true,
                Some(o_idx) if matches!(actions[o_idx], SpanAction::Keep) => {
                    if is_json_value_empty_or_null(body, members[o_idx].val_span) {
                        actions[o_idx] =
                            SpanAction::Replace(replace_member_val(body, &members[o_idx], b"\"\""));
                    }
                }
                Some(_) => {}
            }
        }
    }

    let extra: &[&[u8]] = if append_empty_output {
        &[b"\"output\":\"\""]
    } else {
        &[]
    };
    let new_bytes = rebuild_object_members(body, item_start, item_end, members, &actions, extra);
    ItemAction::Replace { new_bytes, digests }
}

fn is_json_value_empty_or_null(body: &[u8], span: (usize, usize)) -> bool {
    let raw = &body[span.0..span.1];
    if raw == b"null" || raw == b"\"\"" {
        return true;
    }
    if raw.first() == Some(&b'[') {
        if let Some((_, elems)) = scan_json_array_elements(body, span.0) {
            return elems.is_empty();
        }
    }
    false
}

/// Rule 4 (`function_call`): clears non-empty string arguments listed in
/// `encrypted_function_args` and sets `encrypted_function_args` to `[]`.
/// Leaves both `arguments` and `encrypted_function_args` untouched if `arguments`
/// fails to parse as a JSON object.
fn strip_function_call_item(
    body: &[u8],
    item_start: usize,
    item_end: usize,
    members: &[JsonObjectMember<'_>],
    scope: StripScope<'_>,
) -> ItemAction {
    let Some(efa_idx) = members
        .iter()
        .rposition(|m| m.key == "encrypted_function_args")
    else {
        return ItemAction::Unchanged;
    };
    let efa_raw = &body[members[efa_idx].val_span.0..members[efa_idx].val_span.1];
    if efa_raw == b"null" {
        return ItemAction::Unchanged;
    }
    let Ok(listed_names) = serde_json::from_slice::<Vec<String>>(efa_raw) else {
        return ItemAction::Unchanged;
    };
    if listed_names.is_empty() {
        return ItemAction::Unchanged;
    }

    let Some(args_idx) = members.iter().rposition(|m| m.key == "arguments") else {
        return ItemAction::Unchanged;
    };
    let Some(args_str) = decode_json_string_bytes(body, members[args_idx].val_span) else {
        return ItemAction::Unchanged;
    };
    let args_bytes = args_str.as_bytes();
    if serde_json::from_slice::<serde::de::IgnoredAny>(args_bytes).is_err() {
        return ItemAction::Unchanged;
    }
    let args_obj_start = skip_json_ws(args_bytes, 0);
    let Some((args_obj_end, args_members)) = scan_json_object_members(args_bytes, args_obj_start)
    else {
        return ItemAction::Unchanged;
    };
    if skip_json_ws(args_bytes, args_obj_end) != args_bytes.len() {
        return ItemAction::Unchanged;
    }

    let mut args_actions = Vec::with_capacity(args_members.len());
    let mut digests = Vec::new();
    let mut any_arg_cleared = false;
    let mut remaining_encrypted_names: Vec<&str> = Vec::new();

    for m in &args_members {
        let is_listed = listed_names.iter().any(|name| name == m.key.as_ref());
        if !is_listed || args_bytes.get(m.val_span.0) != Some(&b'"') {
            args_actions.push(SpanAction::Keep);
            continue;
        }
        let Some(val_str) = decode_json_string_bytes(args_bytes, m.val_span) else {
            args_actions.push(SpanAction::Keep);
            continue;
        };
        if val_str.is_empty() {
            args_actions.push(SpanAction::Keep);
            continue;
        }

        let digest = digest_non_empty_str(&val_str);
        if scope.allows_digest(Some(&digest)) {
            any_arg_cleared = true;
            if !digests.contains(&digest) {
                digests.push(digest);
            }
            args_actions.push(SpanAction::Replace(replace_member_val(
                args_bytes, m, b"\"\"",
            )));
        } else {
            if !remaining_encrypted_names.contains(&m.key.as_ref()) {
                remaining_encrypted_names.push(m.key.as_ref());
            }
            args_actions.push(SpanAction::Keep);
        }
    }

    if matches!(scope, StripScope::Remembered(_)) && !any_arg_cleared {
        return ItemAction::Unchanged;
    }

    let new_efa_bytes = if remaining_encrypted_names.is_empty() {
        b"[]".to_vec()
    } else {
        let kept: Vec<&String> = listed_names
            .iter()
            .filter(|n| remaining_encrypted_names.contains(&n.as_str()))
            .collect();
        serde_json::to_vec(&kept).unwrap_or_else(|_| b"[]".to_vec())
    };

    let mut item_actions: Vec<SpanAction> = (0..members.len()).map(|_| SpanAction::Keep).collect();
    if any_arg_cleared {
        let rebuilt_inner = rebuild_object_members(
            args_bytes,
            args_obj_start,
            args_obj_end,
            &args_members,
            &args_actions,
            &[],
        );
        let mut full_inner = Vec::with_capacity(args_bytes.len());
        full_inner.extend_from_slice(&args_bytes[..args_obj_start]);
        full_inner.extend_from_slice(&rebuilt_inner);
        full_inner.extend_from_slice(&args_bytes[args_obj_end..]);
        let Ok(full_inner_str) = std::str::from_utf8(&full_inner) else {
            return ItemAction::Unchanged;
        };
        let Ok(encoded_args_literal) = serde_json::to_vec(full_inner_str) else {
            return ItemAction::Unchanged;
        };
        item_actions[args_idx] = SpanAction::Replace(replace_member_val(
            body,
            &members[args_idx],
            &encoded_args_literal,
        ));
    }
    item_actions[efa_idx] =
        SpanAction::Replace(replace_member_val(body, &members[efa_idx], &new_efa_bytes));

    let new_bytes = rebuild_object_members(body, item_start, item_end, members, &item_actions, &[]);
    ItemAction::Replace { new_bytes, digests }
}

/// Rule 5 (`compaction`, `compaction_summary`, `context_compaction`):
/// deletes the entire item when it carries encrypted content.
fn strip_compaction_item(
    body: &[u8],
    members: &[JsonObjectMember<'_>],
    scope: StripScope<'_>,
) -> ItemAction {
    let Some(enc_idx) = rfind_non_null_member(body, members, "encrypted_content") else {
        return ItemAction::Unchanged;
    };
    if &body[members[enc_idx].val_span.0..members[enc_idx].val_span.1] == b"\"\"" {
        return ItemAction::Unchanged;
    }
    let digest = digest_json_value(body, members[enc_idx].val_span);
    if !scope.allows_digest(digest.as_deref()) {
        return ItemAction::Unchanged;
    }
    let mut digests = Vec::new();
    if let Some(d) = digest {
        digests.push(d);
    }
    ItemAction::Delete { digests }
}

/// Rule 6 (all other types): deletes only top-level `encrypted_content`.
fn strip_other_item(
    body: &[u8],
    item_start: usize,
    item_end: usize,
    members: &[JsonObjectMember<'_>],
    scope: StripScope<'_>,
) -> ItemAction {
    let Some(enc_idx) = rfind_non_null_member(body, members, "encrypted_content") else {
        return ItemAction::Unchanged;
    };
    let digest = digest_json_value(body, members[enc_idx].val_span);
    if !scope.allows_digest(digest.as_deref()) {
        return ItemAction::Unchanged;
    }

    let mut digests = Vec::new();
    if let Some(d) = digest {
        digests.push(d);
    }
    let actions: Vec<SpanAction> = members
        .iter()
        .map(|m| {
            if m.key == "encrypted_content" {
                SpanAction::Delete
            } else {
                SpanAction::Keep
            }
        })
        .collect();
    let new_bytes = rebuild_object_members(body, item_start, item_end, members, &actions, &[]);
    ItemAction::Replace { new_bytes, digests }
}

struct PartArrayStripResult {
    rebuilt_array: Vec<u8>,
    kept_count: usize,
    digests: Vec<String>,
}

fn strip_encrypted_parts_from_array(
    body: &[u8],
    array_span: (usize, usize),
    scope: StripScope<'_>,
) -> Option<PartArrayStripResult> {
    if body.get(array_span.0) != Some(&b'[') {
        return None;
    }
    let (end, part_spans) = scan_json_array_elements(body, array_span.0)?;
    if end != array_span.1 || part_spans.is_empty() {
        return None;
    }

    let mut actions = Vec::with_capacity(part_spans.len());
    let mut kept_count = 0usize;
    let mut changed = false;
    let mut digests = Vec::new();

    for &(ps, pe) in &part_spans {
        match strip_single_content_part(body, ps, pe, scope) {
            ItemAction::Unchanged => {
                actions.push(SpanAction::Keep);
                kept_count += 1;
            }
            ItemAction::Delete { digests: d } => {
                changed = true;
                push_unique_digests(&mut digests, d);
                actions.push(SpanAction::Delete);
            }
            ItemAction::Replace {
                new_bytes,
                digests: d,
            } => {
                changed = true;
                kept_count += 1;
                push_unique_digests(&mut digests, d);
                actions.push(SpanAction::Replace(new_bytes));
            }
        }
    }

    if !changed {
        return None;
    }

    let rebuilt_array = rebuild_compound_spans(
        body,
        array_span.0,
        array_span.1,
        &part_spans,
        &actions,
        &[],
        b"[]",
    );
    Some(PartArrayStripResult {
        rebuilt_array,
        kept_count,
        digests,
    })
}

fn strip_single_content_part(
    body: &[u8],
    part_start: usize,
    part_end: usize,
    scope: StripScope<'_>,
) -> ItemAction {
    if body.get(part_start) != Some(&b'{') {
        return ItemAction::Unchanged;
    }
    let Some((end, members)) = scan_json_object_members(body, part_start) else {
        return ItemAction::Unchanged;
    };
    if end != part_end {
        return ItemAction::Unchanged;
    }

    let part_type = find_last_member_str(body, &members, "type");
    let is_enc_type = part_type
        .as_deref()
        .is_some_and(|t| t.trim() == "encrypted_content");
    let enc_idx = rfind_non_null_member(body, &members, "encrypted_content");

    if is_enc_type {
        let digest = match enc_idx {
            Some(idx) => digest_json_value(body, members[idx].val_span),
            None => Some(short_sha256_hex(&body[part_start..part_end])),
        };
        if !scope.allows_digest(digest.as_deref()) {
            return ItemAction::Unchanged;
        }
        return ItemAction::Delete {
            digests: digest.into_iter().collect(),
        };
    }

    let Some(idx) = enc_idx else {
        return ItemAction::Unchanged;
    };
    let digest = digest_json_value(body, members[idx].val_span);
    if !scope.allows_digest(digest.as_deref()) {
        return ItemAction::Unchanged;
    }

    let has_plaintext = members
        .iter()
        .any(|m| PART_PLAINTEXT_KEYS.contains(&m.key.as_ref()));
    if !has_plaintext {
        return ItemAction::Delete {
            digests: digest.into_iter().collect(),
        };
    }

    let actions: Vec<SpanAction> = members
        .iter()
        .map(|m| {
            if m.key == "encrypted_content" {
                SpanAction::Delete
            } else {
                SpanAction::Keep
            }
        })
        .collect();
    let new_bytes = rebuild_object_members(body, part_start, part_end, &members, &actions, &[]);
    ItemAction::Replace {
        new_bytes,
        digests: digest.into_iter().collect(),
    }
}

fn rfind_non_null_member(
    body: &[u8],
    members: &[JsonObjectMember<'_>],
    key: &str,
) -> Option<usize> {
    members
        .iter()
        .rposition(|m| m.key == key && &body[m.val_span.0..m.val_span.1] != b"null")
}

fn find_last_member_str<'a>(
    body: &'a [u8],
    members: &[JsonObjectMember<'_>],
    key: &str,
) -> Option<Cow<'a, str>> {
    let m = members.iter().rev().find(|m| m.key == key)?;
    decode_json_string_bytes(body, m.val_span)
}

fn decode_json_string_bytes(body: &[u8], span: (usize, usize)) -> Option<Cow<'_, str>> {
    let (s, e) = span;
    if e < s + 2 || body.get(s) != Some(&b'"') || body.get(e - 1) != Some(&b'"') {
        return None;
    }
    if !body[s + 1..e - 1].contains(&b'\\') {
        return std::str::from_utf8(&body[s + 1..e - 1])
            .ok()
            .map(Cow::Borrowed);
    }
    serde_json::from_slice::<String>(&body[s..e])
        .ok()
        .map(Cow::Owned)
}

fn digest_non_empty_str(s: &str) -> String {
    let trimmed = s.trim();
    let bytes = if trimmed.is_empty() {
        s.as_bytes()
    } else {
        trimmed.as_bytes()
    };
    short_sha256_hex(bytes)
}

fn digest_json_value(body: &[u8], span: (usize, usize)) -> Option<String> {
    let raw = &body[span.0..span.1];
    if raw.is_empty() || raw == b"null" {
        return None;
    }
    if raw.first() == Some(&b'"') {
        let decoded = decode_json_string_bytes(body, span)?;
        if decoded.is_empty() {
            return None;
        }
        return Some(digest_non_empty_str(&decoded));
    }
    Some(short_sha256_hex(raw))
}

fn push_unique_digests(dst: &mut Vec<String>, src: Vec<String>) {
    for d in src {
        if !d.is_empty() && !dst.contains(&d) {
            dst.push(d);
        }
    }
}

fn replace_member_val(body: &[u8], m: &JsonObjectMember<'_>, new_val: &[u8]) -> Vec<u8> {
    let prefix = &body[m.member_span.0..m.val_span.0];
    let mut out = Vec::with_capacity(prefix.len() + new_val.len());
    out.extend_from_slice(prefix);
    out.extend_from_slice(new_val);
    out
}

fn rebuild_object_members(
    body: &[u8],
    open_pos: usize,
    close_exclusive: usize,
    members: &[JsonObjectMember<'_>],
    actions: &[SpanAction],
    appended_members: &[&[u8]],
) -> Vec<u8> {
    let spans: Vec<(usize, usize)> = members.iter().map(|m| m.member_span).collect();
    rebuild_compound_spans(
        body,
        open_pos,
        close_exclusive,
        &spans,
        actions,
        appended_members,
        b"{}",
    )
}

fn rebuild_compound_spans(
    src: &[u8],
    open_pos: usize,
    close_exclusive: usize,
    spans: &[(usize, usize)],
    actions: &[SpanAction],
    appended_entries: &[&[u8]],
    empty_delimiters: &[u8; 2],
) -> Vec<u8> {
    if spans.is_empty() {
        if appended_entries.is_empty() {
            return src[open_pos..close_exclusive].to_vec();
        }
        return build_only_appended(appended_entries, empty_delimiters);
    }

    let kept: Vec<usize> = (0..spans.len())
        .filter(|&i| !matches!(actions[i], SpanAction::Delete))
        .collect();
    if kept.is_empty() {
        return build_only_appended(appended_entries, empty_delimiters);
    }

    let mut out = Vec::with_capacity(close_exclusive - open_pos);
    out.extend_from_slice(&src[open_pos..spans[0].0]);
    emit_span_entry(&mut out, src, spans[kept[0]], &actions[kept[0]]);

    for pair in kept.windows(2) {
        let curr = pair[1];
        out.extend_from_slice(&src[spans[curr - 1].1..spans[curr].0]);
        emit_span_entry(&mut out, src, spans[curr], &actions[curr]);
    }

    for extra in appended_entries {
        out.push(b',');
        out.extend_from_slice(extra);
    }
    out.extend_from_slice(&src[spans[spans.len() - 1].1..close_exclusive]);
    out
}

fn build_only_appended(appended_entries: &[&[u8]], empty_delimiters: &[u8; 2]) -> Vec<u8> {
    if appended_entries.is_empty() {
        return empty_delimiters.to_vec();
    }
    let mut out = Vec::new();
    out.push(empty_delimiters[0]);
    for (idx, extra) in appended_entries.iter().enumerate() {
        if idx > 0 {
            out.push(b',');
        }
        out.extend_from_slice(extra);
    }
    out.push(empty_delimiters[1]);
    out
}

fn emit_span_entry(out: &mut Vec<u8>, src: &[u8], span: (usize, usize), action: &SpanAction) {
    match action {
        SpanAction::Keep => out.extend_from_slice(&src[span.0..span.1]),
        SpanAction::Replace(rep) => out.extend_from_slice(rep),
        SpanAction::Delete => {}
    }
}
