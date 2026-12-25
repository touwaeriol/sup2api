//! Zero-DOM single-pass JSON byte scanners shared across WebSocket relay,
//! HTTP `client_metadata` rewriting, SSE terminal detection, and wire-tap.

use std::borrow::Cow;

const JSON_OPEN_BRACE: u8 = 0x7b;
const JSON_CLOSE_BRACE: u8 = 0x7d;
const JSON_OPEN_BRACKET: u8 = 0x5b;
const JSON_CLOSE_BRACKET: u8 = 0x5d;

#[derive(Debug, Default)]
pub(crate) struct TopLevelJsonScan {
    pub type_span: Option<(usize, usize)>,
    pub previous_response_id_span: Option<(usize, usize)>,
    pub stream_id_span: Option<(usize, usize)>,
    pub response_id_span: Option<(usize, usize)>,
    pub generate_span: Option<(usize, usize)>,
    pub input_span: Option<(usize, usize)>,
    pub client_metadata_span: Option<(usize, usize)>,
    pub client_metadata_key_start: usize,
    pub client_metadata_prev_comma_pos: Option<usize>,
    pub client_metadata_after_trailing_comma: Option<usize>,
    pub insert_before_after_cm_pos: Option<usize>,
    pub close_brace_pos: usize,
    pub member_count: usize,
}

#[inline]
pub(crate) fn skip_json_ws(b: &[u8], mut i: usize) -> usize {
    while i < b.len() && matches!(b[i], b' ' | b'\t' | b'\n' | b'\r') {
        i += 1;
    }
    i
}

/// Scans a JSON string token starting at `b[start] == b'"'`, returning
/// `(end_exclusive, has_backslash_escape)` without allocating.
#[inline]
pub(crate) fn scan_json_string(b: &[u8], start: usize) -> Option<(usize, bool)> {
    if b.get(start) != Some(&b'"') {
        return None;
    }
    let mut i = start + 1;
    let mut has_escape = false;
    while i < b.len() {
        match b[i] {
            b'"' => return Some((i + 1, has_escape)),
            b'\\' => {
                has_escape = true;
                i = advance_string_escape(b, i + 1)?;
            }
            0x00..=0x1f => return None,
            _ => i += 1,
        }
    }
    None
}

#[inline]
fn advance_string_escape(b: &[u8], idx: usize) -> Option<usize> {
    match b.get(idx)? {
        b'"' | b'\\' | b'/' | b'b' | b'f' | b'n' | b'r' | b't' => Some(idx + 1),
        b'u' => {
            if idx + 4 >= b.len() || !b[idx + 1..idx + 5].iter().all(u8::is_ascii_hexdigit) {
                return None;
            }
            Some(idx + 5)
        }
        _ => None,
    }
}

fn skip_json_number(b: &[u8], start: usize) -> Option<usize> {
    let mut i = start;
    if b.get(i) == Some(&b'-') {
        i += 1;
    }
    match b.get(i)? {
        b'0' => i += 1,
        b'1'..=b'9' => {
            i += 1;
            while i < b.len() && b[i].is_ascii_digit() {
                i += 1;
            }
        }
        _ => return None,
    }
    if b.get(i) == Some(&b'.') {
        i += 1;
        if !b.get(i).is_some_and(u8::is_ascii_digit) {
            return None;
        }
        while i < b.len() && b[i].is_ascii_digit() {
            i += 1;
        }
    }
    if matches!(b.get(i), Some(b'e' | b'E')) {
        i += 1;
        if matches!(b.get(i), Some(b'+' | b'-')) {
            i += 1;
        }
        if !b.get(i).is_some_and(u8::is_ascii_digit) {
            return None;
        }
        while i < b.len() && b[i].is_ascii_digit() {
            i += 1;
        }
    }
    Some(i)
}

#[inline]
fn matching_close_delimiter(open: u8) -> u8 {
    if open == JSON_OPEN_BRACE {
        JSON_CLOSE_BRACE
    } else {
        JSON_CLOSE_BRACKET
    }
}

/// Skips one JSON value starting at `b[start]` without recursion or DOM
/// allocation, returning the exclusive end byte offset.
pub(crate) fn skip_json_value(b: &[u8], start: usize) -> Option<usize> {
    match *b.get(start)? {
        b'"' => scan_json_string(b, start).map(|(end, _)| end),
        b't' => (b.get(start..start + 4) == Some(b"true")).then_some(start + 4),
        b'f' => (b.get(start..start + 5) == Some(b"false")).then_some(start + 5),
        b'n' => (b.get(start..start + 4) == Some(b"null")).then_some(start + 4),
        b'-' | b'0'..=b'9' => skip_json_number(b, start),
        open if open == JSON_OPEN_BRACE || open == JSON_OPEN_BRACKET => {
            skip_json_compound(b, start, open)
        }
        _ => None,
    }
}

fn push_close_delimiter(
    inline_stack: &mut [u8; 128],
    overflow_stack: &mut Vec<u8>,
    depth: &mut usize,
    open: u8,
) {
    let expected = matching_close_delimiter(open);
    if *depth < inline_stack.len() {
        inline_stack[*depth] = expected;
    } else {
        overflow_stack.push(expected);
    }
    *depth += 1;
}

fn pop_close_delimiter(
    inline_stack: &[u8; 128],
    overflow_stack: &mut Vec<u8>,
    depth: &mut usize,
    close: u8,
) -> Option<bool> {
    *depth -= 1;
    let expected = if *depth < inline_stack.len() {
        inline_stack[*depth]
    } else {
        overflow_stack.pop()?
    };
    (close == expected).then_some(*depth == 0)
}

fn skip_json_compound(b: &[u8], start: usize, first_open: u8) -> Option<usize> {
    let mut inline_stack = [0u8; 128];
    let mut overflow_stack: Vec<u8> = Vec::new();
    let mut depth = 1usize;
    inline_stack[0] = matching_close_delimiter(first_open);

    let mut i = start + 1;
    while i < b.len() {
        match b[i] {
            b' ' | b'\t' | b'\n' | b'\r' | b',' | b':' => i += 1,
            b'"' => i = scan_json_string(b, i)?.0,
            open if open == JSON_OPEN_BRACE || open == JSON_OPEN_BRACKET => {
                push_close_delimiter(&mut inline_stack, &mut overflow_stack, &mut depth, open);
                i += 1;
            }
            close if close == JSON_CLOSE_BRACE || close == JSON_CLOSE_BRACKET => {
                let finished =
                    pop_close_delimiter(&inline_stack, &mut overflow_stack, &mut depth, close)?;
                i += 1;
                if finished {
                    return Some(i);
                }
            }
            b't' => {
                (b.get(i..i + 4) == Some(b"true")).then_some(())?;
                i += 4;
            }
            b'f' => {
                (b.get(i..i + 5) == Some(b"false")).then_some(())?;
                i += 5;
            }
            b'n' => {
                (b.get(i..i + 4) == Some(b"null")).then_some(())?;
                i += 4;
            }
            b'-' | b'0'..=b'9' => i = skip_json_number(b, i)?,
            _ => return None,
        }
    }
    None
}

fn sensitive_key_bit(key_bytes: &[u8]) -> u16 {
    match key_bytes {
        b"type" => 1 << 0,
        b"previous_response_id" => 1 << 1,
        b"stream_id" => 1 << 2,
        b"response_id" => 1 << 3,
        b"generate" => 1 << 4,
        b"input" => 1 << 5,
        b"client_metadata" => 1 << 6,
        b"access_programs" => 1 << 7,
        b"request_country" => 1 << 8,
        _ => 0,
    }
}

fn record_top_level_member_span(
    scan: &mut TopLevelJsonScan,
    b: &[u8],
    key_bytes: &[u8],
    key_start: usize,
    val_span: (usize, usize),
    prev_comma_pos: Option<usize>,
) -> Option<bool> {
    let mut is_cm_member = false;
    match key_bytes {
        b"type" => scan.type_span = Some(val_span),
        b"previous_response_id" => {
            let raw_val = &b[val_span.0..val_span.1];
            if raw_val != b"null" && raw_val.first() != Some(&b'"') {
                return None;
            }
            scan.previous_response_id_span = Some(val_span);
        }
        b"stream_id" => scan.stream_id_span = Some(val_span),
        b"response_id" => scan.response_id_span = Some(val_span),
        b"generate" => scan.generate_span = Some(val_span),
        b"input" => scan.input_span = Some(val_span),
        b"client_metadata" => {
            scan.client_metadata_span = Some(val_span);
            scan.client_metadata_key_start = key_start;
            scan.client_metadata_prev_comma_pos = prev_comma_pos;
            is_cm_member = true;
        }
        b"access_programs" | b"request_country" => {
            scan.insert_before_after_cm_pos.get_or_insert(key_start);
        }
        _ => {}
    }
    Some(is_cm_member)
}

/// Single-pass `O(N)` zero-DOM scanner over a top-level JSON object `{ ... }`.
///
/// Returns `None` if `b` is not a valid top-level JSON object, if ANY
/// security/routing-sensitive top-level key appears more than once, or if
/// `previous_response_id` is neither a valid JSON string nor `null`, forcing
/// callers onto the deduplicating `serde_json::Value` DOM fallback.
pub(crate) fn scan_top_level_json_object(b: &[u8]) -> Option<TopLevelJsonScan> {
    let mut i = skip_json_ws(b, 0);
    if b.get(i) != Some(&JSON_OPEN_BRACE) {
        return None;
    }
    i = skip_json_ws(b, i + 1);
    let mut scan = TopLevelJsonScan::default();
    if b.get(i) == Some(&JSON_CLOSE_BRACE) {
        scan.close_brace_pos = i;
        return (skip_json_ws(b, i + 1) == b.len()).then_some(scan);
    }

    let mut seen_sensitive_mask = 0u16;
    let mut prev_comma_pos: Option<usize> = None;

    loop {
        let key_start = i;
        let (key_end, key_escaped) = scan_json_string(b, key_start)?;
        i = skip_json_ws(b, key_end);
        if b.get(i) != Some(&b':') {
            return None;
        }
        let val_start = skip_json_ws(b, i + 1);
        let val_end = skip_json_value(b, val_start)?;
        scan.member_count += 1;

        let unescaped_owned: Option<String> = if key_escaped {
            Some(serde_json::from_slice::<String>(&b[key_start..key_end]).ok()?)
        } else {
            None
        };
        let key_bytes = match unescaped_owned.as_deref() {
            Some(s) => s.as_bytes(),
            None => &b[key_start + 1..key_end - 1],
        };

        let bit = sensitive_key_bit(key_bytes);
        if bit != 0 {
            if (seen_sensitive_mask & bit) != 0 {
                return None;
            }
            seen_sensitive_mask |= bit;
        }

        let is_cm_member = record_top_level_member_span(
            &mut scan,
            b,
            key_bytes,
            key_start,
            (val_start, val_end),
            prev_comma_pos,
        )?;

        i = skip_json_ws(b, val_end);
        match *b.get(i)? {
            b',' => {
                let next_member_start = skip_json_ws(b, i + 1);
                if is_cm_member {
                    scan.client_metadata_after_trailing_comma = Some(next_member_start);
                }
                prev_comma_pos = Some(i);
                i = next_member_start;
            }
            JSON_CLOSE_BRACE => {
                scan.close_brace_pos = i;
                break;
            }
            _ => return None,
        }
    }

    (skip_json_ws(b, scan.close_brace_pos + 1) == b.len()).then_some(scan)
}

pub(crate) fn decode_json_str_span<'a>(
    text: &'a str,
    span: Option<(usize, usize)>,
) -> Option<Cow<'a, str>> {
    let (s, e) = span?;
    let bytes = text.as_bytes();
    if e < s + 2 || bytes.get(s) != Some(&b'"') || bytes.get(e - 1) != Some(&b'"') {
        return None;
    }
    if !bytes[s + 1..e - 1].contains(&b'\\') {
        return Some(Cow::Borrowed(&text[s + 1..e - 1]));
    }
    serde_json::from_str::<String>(&text[s..e])
        .ok()
        .map(Cow::Owned)
}

/// Extracts the top-level `"type"` string from a JSON object payload in a single
/// zero-DOM byte pass, stopping immediately once `"type"` is located so 1 MiB+
/// delta or reasoning payloads are not scanned past `"type"`.
pub(crate) fn extract_event_type_fast(payload: &str) -> Option<Cow<'_, str>> {
    let b = payload.as_bytes();
    let mut i = skip_json_ws(b, 0);
    if b.get(i) != Some(&JSON_OPEN_BRACE) {
        return None;
    }
    i = skip_json_ws(b, i + 1);
    if b.get(i) == Some(&JSON_CLOSE_BRACE) {
        return None;
    }
    loop {
        let key_start = i;
        let (key_end, key_escaped) = scan_json_string(b, key_start)?;
        i = skip_json_ws(b, key_end);
        if b.get(i) != Some(&b':') {
            return None;
        }
        let val_start = skip_json_ws(b, i + 1);

        let is_type_key = if !key_escaped {
            &b[key_start + 1..key_end - 1] == b"type"
        } else {
            serde_json::from_slice::<String>(&b[key_start..key_end])
                .ok()
                .as_deref()
                == Some("type")
        };

        if is_type_key {
            let (val_end, val_escaped) = scan_json_string(b, val_start)?;
            return if !val_escaped {
                Some(Cow::Borrowed(&payload[val_start + 1..val_end - 1]))
            } else {
                serde_json::from_str::<String>(&payload[val_start..val_end])
                    .ok()
                    .map(Cow::Owned)
            };
        }

        let val_end = skip_json_value(b, val_start)?;
        i = skip_json_ws(b, val_end);
        match *b.get(i)? {
            b',' => i = skip_json_ws(b, i + 1),
            JSON_CLOSE_BRACE => return None,
            _ => return None,
        }
    }
}

#[derive(Debug, Clone)]
pub(crate) struct JsonObjectMember<'a> {
    pub(crate) key: Cow<'a, str>,
    pub(crate) member_span: (usize, usize),
    pub(crate) val_span: (usize, usize),
}

/// Scans a JSON object `{ ... }` starting at `b[start] == b'{'`, returning
/// `(end_exclusive, members)` without building a DOM.
pub(crate) fn scan_json_object_members(
    b: &[u8],
    start: usize,
) -> Option<(usize, Vec<JsonObjectMember<'_>>)> {
    if b.get(start) != Some(&JSON_OPEN_BRACE) {
        return None;
    }
    let mut i = skip_json_ws(b, start + 1);
    let mut members = Vec::new();
    if b.get(i) == Some(&JSON_CLOSE_BRACE) {
        return Some((i + 1, members));
    }

    loop {
        let key_start = i;
        let (key_end, key_escaped) = scan_json_string(b, key_start)?;
        i = skip_json_ws(b, key_end);
        if b.get(i) != Some(&b':') {
            return None;
        }
        let val_start = skip_json_ws(b, i + 1);
        let val_end = skip_json_value(b, val_start)?;

        let key = if key_escaped {
            Cow::Owned(serde_json::from_slice::<String>(&b[key_start..key_end]).ok()?)
        } else {
            Cow::Borrowed(std::str::from_utf8(&b[key_start + 1..key_end - 1]).ok()?)
        };
        members.push(JsonObjectMember {
            key,
            member_span: (key_start, val_end),
            val_span: (val_start, val_end),
        });

        i = skip_json_ws(b, val_end);
        match *b.get(i)? {
            b',' => i = skip_json_ws(b, i + 1),
            JSON_CLOSE_BRACE => return Some((i + 1, members)),
            _ => return None,
        }
    }
}

/// Scans a JSON array `[ ... ]` starting at `b[start] == b'['`, returning
/// `(end_exclusive, element_spans)` without building a DOM.
pub(crate) fn scan_json_array_elements(
    b: &[u8],
    start: usize,
) -> Option<(usize, Vec<(usize, usize)>)> {
    if b.get(start) != Some(&JSON_OPEN_BRACKET) {
        return None;
    }
    let mut i = skip_json_ws(b, start + 1);
    let mut elems = Vec::new();
    if b.get(i) == Some(&JSON_CLOSE_BRACKET) {
        return Some((i + 1, elems));
    }

    loop {
        let elem_start = i;
        let elem_end = skip_json_value(b, elem_start)?;
        elems.push((elem_start, elem_end));
        i = skip_json_ws(b, elem_end);
        match *b.get(i)? {
            b',' => i = skip_json_ws(b, i + 1),
            JSON_CLOSE_BRACKET => return Some((i + 1, elems)),
            _ => return None,
        }
    }
}
