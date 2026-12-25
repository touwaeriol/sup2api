//! Surgical JSON span decoding, ciphertext hashing, and byte-preserving
//! object/array reconstruction helpers for `encrypted_rectify`.

use std::borrow::Cow;

use crate::json_scan::JsonObjectMember;
use crate::scope::short_sha256_hex;

pub(super) enum SpanAction {
    Keep,
    Replace(Vec<u8>),
    Delete,
}

pub(super) fn extend_unique_digests(dst: &mut Vec<String>, src: impl IntoIterator<Item = String>) {
    for d in src {
        if !d.is_empty() && !dst.contains(&d) {
            dst.push(d);
        }
    }
}

pub(super) fn decode_json_string_bytes(body: &[u8], span: (usize, usize)) -> Option<Cow<'_, str>> {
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

pub(super) fn find_last_member_str<'a>(
    body: &'a [u8],
    members: &[JsonObjectMember<'_>],
    key: &str,
) -> Option<Cow<'a, str>> {
    let m = members.iter().rev().find(|m| m.key == key)?;
    decode_json_string_bytes(body, m.val_span)
}

fn digest_non_empty_str(s: &str) -> Option<String> {
    if s.is_empty() {
        return None;
    }
    let trimmed = s.trim();
    let bytes = if trimmed.is_empty() {
        s.as_bytes()
    } else {
        trimmed.as_bytes()
    };
    Some(short_sha256_hex(bytes))
}

/// Computes the 128-bit hex digest of a non-null, non-empty JSON ciphertext value.
/// Returns `None` for `null` or empty strings `""`.
pub(super) fn extract_ciphertext_digest(body: &[u8], span: (usize, usize)) -> Option<String> {
    let raw = &body[span.0..span.1];
    if raw.is_empty() || raw == b"null" {
        return None;
    }
    if raw.first() == Some(&b'"') {
        let decoded = decode_json_string_bytes(body, span)?;
        return digest_non_empty_str(&decoded);
    }
    Some(short_sha256_hex(raw))
}

pub(super) fn replace_member_val(body: &[u8], m: &JsonObjectMember<'_>, new_val: &[u8]) -> Vec<u8> {
    let prefix = &body[m.member_span.0..m.val_span.0];
    let mut out = Vec::with_capacity(prefix.len() + new_val.len());
    out.extend_from_slice(prefix);
    out.extend_from_slice(new_val);
    out
}

pub(super) fn rebuild_object_members(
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

pub(super) fn rebuild_compound_spans(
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
