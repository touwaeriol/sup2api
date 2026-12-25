//! Item-level encrypted content stripping rules for Codex `/responses` requests
//! built on zero-DOM `json_scan` spans (design §5).

use std::collections::HashSet;

use super::json_splice::{
    decode_json_string_bytes, extend_unique_digests, extract_ciphertext_digest,
    find_last_member_str, rebuild_compound_spans, rebuild_object_members, replace_member_val,
    SpanAction,
};
use crate::json_scan::{
    scan_json_array_elements, scan_json_object_members, skip_json_ws, JsonObjectMember,
};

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

#[derive(Debug, Clone, Copy)]
pub(super) enum StripScope<'a> {
    Targeted(&'a str),
    Full,
    Remembered(&'a HashSet<String>),
}

impl StripScope<'_> {
    fn allows_digest(self, digest: &str) -> bool {
        match self {
            Self::Targeted(_) | Self::Full => true,
            Self::Remembered(set) => set.contains(digest),
        }
    }
}

#[derive(Debug, PartialEq, Eq)]
pub(super) enum StripOutcome {
    InvalidJson,
    Unchanged,
    InputBecameEmpty,
    Stripped {
        body: Vec<u8>,
        stripped_items: usize,
        digests: Vec<String>,
    },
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
pub(super) fn strip_encrypted_content(body: &[u8], scope: StripScope<'_>) -> StripOutcome {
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
                extend_unique_digests(&mut digests, d);
                targeted_done = matches!(scope, StripScope::Targeted(_));
                actions.push(SpanAction::Delete);
            }
            ItemAction::Replace {
                new_bytes,
                digests: d,
            } => {
                stripped_items += 1;
                kept_count += 1;
                extend_unique_digests(&mut digests, d);
                targeted_done = matches!(scope, StripScope::Targeted(_));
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
        if find_last_member_str(body, &members, "id")
            .as_deref()
            .map(str::trim)
            != Some(target_id)
        {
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

struct ItemEditPlan {
    actions: Vec<SpanAction>,
    digests: Vec<String>,
}

impl ItemEditPlan {
    fn new(member_count: usize) -> Self {
        Self {
            actions: (0..member_count).map(|_| SpanAction::Keep).collect(),
            digests: Vec::new(),
        }
    }

    /// Marks every top-level `encrypted_content` member carrying a non-empty
    /// ciphertext allowed by `scope` for deletion and records its digest.
    fn strip_top_level_encrypted_content(
        &mut self,
        body: &[u8],
        members: &[JsonObjectMember<'_>],
        scope: StripScope<'_>,
    ) -> bool {
        let mut stripped = false;
        for (idx, m) in members.iter().enumerate() {
            if m.key == "encrypted_content" {
                if let Some(d) = match_strippable_ciphertext(body, m.val_span, scope) {
                    self.actions[idx] = SpanAction::Delete;
                    extend_unique_digests(&mut self.digests, [d]);
                    stripped = true;
                }
            }
        }
        stripped
    }

    fn strip_part_array_member(
        &mut self,
        body: &[u8],
        idx: usize,
        m: &JsonObjectMember<'_>,
        scope: StripScope<'_>,
        empty_replacement: &[u8],
    ) -> (bool, bool) {
        if let Some(res) = strip_encrypted_parts_from_array(body, m.val_span, scope) {
            extend_unique_digests(&mut self.digests, res.digests);
            let (rep, has_remaining) = if res.kept_count > 0 {
                (res.rebuilt_array.as_slice(), true)
            } else {
                (empty_replacement, false)
            };
            self.actions[idx] = SpanAction::Replace(replace_member_val(body, m, rep));
            (true, has_remaining)
        } else {
            (false, !is_json_value_empty_or_null(body, m.val_span))
        }
    }

    fn finish_replace(
        self,
        body: &[u8],
        item_start: usize,
        item_end: usize,
        members: &[JsonObjectMember<'_>],
        extra_members: &[&[u8]],
    ) -> ItemAction {
        let new_bytes = rebuild_object_members(
            body,
            item_start,
            item_end,
            members,
            &self.actions,
            extra_members,
        );
        ItemAction::Replace {
            new_bytes,
            digests: self.digests,
        }
    }
}

fn match_strippable_ciphertext(
    body: &[u8],
    val_span: (usize, usize),
    scope: StripScope<'_>,
) -> Option<String> {
    let digest = extract_ciphertext_digest(body, val_span)?;
    scope.allows_digest(&digest).then_some(digest)
}

/// Rule 1 (`reasoning`): matches `wiredisguise/item_replay.go` for untrusted ciphertext.
fn strip_reasoning_item(
    body: &[u8],
    item_start: usize,
    item_end: usize,
    members: &[JsonObjectMember<'_>],
    scope: StripScope<'_>,
) -> ItemAction {
    let mut digests = Vec::new();
    let mut matched_enc_indices = Vec::new();
    let mut has_unstripped_enc = false;

    for (idx, m) in members.iter().enumerate() {
        if m.key == "encrypted_content" {
            if let Some(d) = extract_ciphertext_digest(body, m.val_span) {
                if scope.allows_digest(&d) {
                    matched_enc_indices.push(idx);
                    extend_unique_digests(&mut digests, [d]);
                } else {
                    has_unstripped_enc = true;
                }
            }
        }
    }
    if matched_enc_indices.is_empty() {
        return ItemAction::Unchanged;
    }

    if has_unstripped_enc {
        let mut actions: Vec<SpanAction> = (0..members.len()).map(|_| SpanAction::Keep).collect();
        for idx in matched_enc_indices {
            actions[idx] = SpanAction::Delete;
        }
        let new_bytes = rebuild_object_members(body, item_start, item_end, members, &actions, &[]);
        return ItemAction::Replace { new_bytes, digests };
    }

    if is_empty_reasoning_summary_and_content(body, members) {
        return ItemAction::Delete { digests };
    }

    let last_enc_idx = members.iter().rposition(|m| m.key == "encrypted_content");
    let last_summary_idx = members.iter().rposition(|m| m.key == "summary");

    let mut actions = Vec::with_capacity(members.len());
    for (idx, m) in members.iter().enumerate() {
        if m.key == "id" {
            actions.push(SpanAction::Delete);
        } else if m.key == "encrypted_content" {
            if Some(idx) == last_enc_idx {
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

    let extra: &[&[u8]] = if last_summary_idx.is_some() {
        &[]
    } else {
        &[b"\"summary\":[]"]
    };
    let new_bytes = rebuild_object_members(body, item_start, item_end, members, &actions, extra);
    ItemAction::Replace { new_bytes, digests }
}

fn is_empty_reasoning_summary_and_content(body: &[u8], members: &[JsonObjectMember<'_>]) -> bool {
    if let Some(sum_m) = members.iter().rev().find(|m| m.key == "summary") {
        if body.get(sum_m.val_span.0) == Some(&b'[')
            && scan_json_array_elements(body, sum_m.val_span.0)
                .is_some_and(|(_, elems)| !elems.is_empty())
        {
            return false;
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
            !parts.into_iter().any(|(ps, pe)| match body.get(ps) {
                Some(b'"') => {
                    decode_json_string_bytes(body, (ps, pe)).is_some_and(|s| !s.trim().is_empty())
                }
                Some(b'{') => scan_json_object_members(body, ps).is_some_and(|(end, pm)| {
                    end == pe
                        && find_last_member_str(body, &pm, "text")
                            .is_some_and(|t| !t.trim().is_empty())
                }),
                _ => false,
            })
        }
        _ => true,
    }
}

/// Rule 2 (`agent_message`): strips top-level `encrypted_content` and encrypted
/// fragments inside `content[]`; deletes the entire item when no content remains.
fn strip_agent_message_item(
    body: &[u8],
    item_start: usize,
    item_end: usize,
    members: &[JsonObjectMember<'_>],
    scope: StripScope<'_>,
) -> ItemAction {
    let mut plan = ItemEditPlan::new(members.len());
    let stripped_top = plan.strip_top_level_encrypted_content(body, members, scope);

    let mut stripped_parts = false;
    let mut has_remaining_content = false;
    for (idx, m) in members.iter().enumerate() {
        if m.key == "content" {
            let (s, r) = plan.strip_part_array_member(body, idx, m, scope, b"[]");
            stripped_parts |= s;
            has_remaining_content |= r;
        }
    }

    if !stripped_top && !stripped_parts {
        return ItemAction::Unchanged;
    }
    if !has_remaining_content {
        return ItemAction::Delete {
            digests: plan.digests,
        };
    }
    plan.finish_replace(body, item_start, item_end, members, &[])
}

/// Rule 3 (tool outputs): strips top-level `encrypted_content` and encrypted fragments
/// in `output[]` and `content_items[]`; always keeps the item, setting `output` to `""`
/// when emptied.
fn strip_tool_output_item(
    body: &[u8],
    item_start: usize,
    item_end: usize,
    members: &[JsonObjectMember<'_>],
    scope: StripScope<'_>,
) -> ItemAction {
    let mut plan = ItemEditPlan::new(members.len());
    let stripped_top = plan.strip_top_level_encrypted_content(body, members, scope);

    let mut stripped_parts = false;
    let mut has_remaining_payload = false;
    let mut last_output_idx: Option<usize> = None;

    for (idx, m) in members.iter().enumerate() {
        if m.key == "output" {
            last_output_idx = Some(idx);
            let (s, r) = plan.strip_part_array_member(body, idx, m, scope, b"\"\"");
            stripped_parts |= s;
            has_remaining_payload |= r;
        } else if m.key == "content_items" {
            let (s, r) = plan.strip_part_array_member(body, idx, m, scope, b"[]");
            stripped_parts |= s;
            has_remaining_payload |= r;
        }
    }

    if !stripped_top && !stripped_parts {
        return ItemAction::Unchanged;
    }

    let mut append_empty_output = false;
    if !has_remaining_payload {
        match last_output_idx {
            Some(o_idx) if matches!(plan.actions[o_idx], SpanAction::Keep) => {
                plan.actions[o_idx] =
                    SpanAction::Replace(replace_member_val(body, &members[o_idx], b"\"\""));
            }
            None => append_empty_output = true,
            Some(_) => {}
        }
    }

    let extra: &[&[u8]] = if append_empty_output {
        &[b"\"output\":\"\""]
    } else {
        &[]
    };
    plan.finish_replace(body, item_start, item_end, members, extra)
}

/// Rule 4 (`function_call`): strips top-level `encrypted_content` and clears non-empty
/// string arguments listed in `encrypted_function_args`. If `arguments` fails to parse,
/// keeps `arguments` and `encrypted_function_args` untouched while still deleting top-level
/// `encrypted_content`.
fn strip_function_call_item(
    body: &[u8],
    item_start: usize,
    item_end: usize,
    members: &[JsonObjectMember<'_>],
    scope: StripScope<'_>,
) -> ItemAction {
    let mut plan = ItemEditPlan::new(members.len());
    let stripped_top = plan.strip_top_level_encrypted_content(body, members, scope);
    let stripped_args = mark_function_call_encrypted_args(body, members, scope, &mut plan);

    if !stripped_top && !stripped_args {
        return ItemAction::Unchanged;
    }
    plan.finish_replace(body, item_start, item_end, members, &[])
}

fn mark_function_call_encrypted_args(
    body: &[u8],
    members: &[JsonObjectMember<'_>],
    scope: StripScope<'_>,
    plan: &mut ItemEditPlan,
) -> bool {
    let Some(efa_idx) = members
        .iter()
        .rposition(|m| m.key == "encrypted_function_args")
    else {
        return false;
    };
    let efa_raw = &body[members[efa_idx].val_span.0..members[efa_idx].val_span.1];
    let Ok(listed_names) = serde_json::from_slice::<Vec<String>>(efa_raw) else {
        return false;
    };
    if listed_names.is_empty() {
        return false;
    }

    let Some(args_idx) = members.iter().rposition(|m| m.key == "arguments") else {
        return false;
    };
    let Some(args_str) = decode_json_string_bytes(body, members[args_idx].val_span) else {
        return false;
    };
    let Some((encoded_args, new_efa, arg_digests)) =
        clear_listed_encrypted_args(&args_str, &listed_names, scope)
    else {
        return false;
    };

    plan.actions[args_idx] =
        SpanAction::Replace(replace_member_val(body, &members[args_idx], &encoded_args));
    plan.actions[efa_idx] =
        SpanAction::Replace(replace_member_val(body, &members[efa_idx], &new_efa));
    extend_unique_digests(&mut plan.digests, arg_digests);
    true
}

fn clear_listed_encrypted_args(
    args_str: &str,
    listed_names: &[String],
    scope: StripScope<'_>,
) -> Option<(Vec<u8>, Vec<u8>, Vec<String>)> {
    let args_bytes = args_str.as_bytes();
    serde_json::from_slice::<serde::de::IgnoredAny>(args_bytes).ok()?;
    let obj_start = skip_json_ws(args_bytes, 0);
    let (obj_end, args_members) = scan_json_object_members(args_bytes, obj_start)?;
    if skip_json_ws(args_bytes, obj_end) != args_bytes.len() {
        return None;
    }

    let mut args_actions = Vec::with_capacity(args_members.len());
    let mut digests = Vec::new();
    let mut remaining_names: Vec<&str> = Vec::new();

    for m in &args_members {
        let is_listed = listed_names.iter().any(|name| name == m.key.as_ref());
        let str_digest = (is_listed && args_bytes.get(m.val_span.0) == Some(&b'"'))
            .then(|| extract_ciphertext_digest(args_bytes, m.val_span))
            .flatten();

        match str_digest {
            Some(digest) if scope.allows_digest(&digest) => {
                extend_unique_digests(&mut digests, [digest]);
                args_actions.push(SpanAction::Replace(replace_member_val(
                    args_bytes, m, b"\"\"",
                )));
            }
            Some(_) => {
                if !remaining_names.contains(&m.key.as_ref()) {
                    remaining_names.push(m.key.as_ref());
                }
                args_actions.push(SpanAction::Keep);
            }
            None => args_actions.push(SpanAction::Keep),
        }
    }

    if digests.is_empty() {
        return None;
    }

    let rebuilt_obj = rebuild_object_members(
        args_bytes,
        obj_start,
        obj_end,
        &args_members,
        &args_actions,
        &[],
    );
    let mut full_inner = Vec::with_capacity(args_bytes.len());
    full_inner.extend_from_slice(&args_bytes[..obj_start]);
    full_inner.extend_from_slice(&rebuilt_obj);
    full_inner.extend_from_slice(&args_bytes[obj_end..]);

    let encoded_args = serde_json::to_vec(std::str::from_utf8(&full_inner).ok()?).ok()?;
    let new_efa = if remaining_names.is_empty() {
        b"[]".to_vec()
    } else {
        let kept: Vec<&String> = listed_names
            .iter()
            .filter(|n| remaining_names.contains(&n.as_str()))
            .collect();
        serde_json::to_vec(&kept).unwrap_or_else(|_| b"[]".to_vec())
    };
    Some((encoded_args, new_efa, digests))
}

/// Rule 5 (`compaction`, `compaction_summary`, `context_compaction`):
/// deletes the entire item when it carries non-empty encrypted content.
fn strip_compaction_item(
    body: &[u8],
    members: &[JsonObjectMember<'_>],
    scope: StripScope<'_>,
) -> ItemAction {
    let mut plan = ItemEditPlan::new(members.len());
    if plan.strip_top_level_encrypted_content(body, members, scope) {
        ItemAction::Delete {
            digests: plan.digests,
        }
    } else {
        ItemAction::Unchanged
    }
}

/// Rule 6 (all other types): deletes only non-empty top-level `encrypted_content`.
fn strip_other_item(
    body: &[u8],
    item_start: usize,
    item_end: usize,
    members: &[JsonObjectMember<'_>],
    scope: StripScope<'_>,
) -> ItemAction {
    let mut plan = ItemEditPlan::new(members.len());
    if !plan.strip_top_level_encrypted_content(body, members, scope) {
        return ItemAction::Unchanged;
    }
    plan.finish_replace(body, item_start, item_end, members, &[])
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
        let part_digests = match_encrypted_array_part(body, ps, pe, scope);
        if part_digests.is_empty() {
            actions.push(SpanAction::Keep);
            kept_count += 1;
        } else {
            changed = true;
            extend_unique_digests(&mut digests, part_digests);
            actions.push(SpanAction::Delete);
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

fn match_encrypted_array_part(
    body: &[u8],
    part_start: usize,
    part_end: usize,
    scope: StripScope<'_>,
) -> Vec<String> {
    if body.get(part_start) != Some(&b'{') {
        return Vec::new();
    }
    let Some((end, members)) = scan_json_object_members(body, part_start) else {
        return Vec::new();
    };
    if end != part_end {
        return Vec::new();
    }
    let mut digests = Vec::new();
    for m in &members {
        if m.key == "encrypted_content" {
            if let Some(d) = match_strippable_ciphertext(body, m.val_span, scope) {
                extend_unique_digests(&mut digests, [d]);
            }
        }
    }
    digests
}

fn is_json_value_empty_or_null(body: &[u8], span: (usize, usize)) -> bool {
    let raw = &body[span.0..span.1];
    if raw == b"null" || raw == b"\"\"" {
        return true;
    }
    raw.first() == Some(&b'[')
        && scan_json_array_elements(body, span.0).is_some_and(|(_, elems)| elems.is_empty())
}
