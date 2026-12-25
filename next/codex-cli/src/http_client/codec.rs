//! Request/response compression, zstd/gzip body decoding, error formatting, and
//! hop-by-hop header filtering for `http_client`.

use std::borrow::Cow;
use std::io::{Cursor, Read};

use flate2::read::MultiGzDecoder;
use http::{header, HeaderMap, HeaderName, Method};
use url::Url;

use super::HttpRequestSpec;
use crate::header_order::is_otlp_metrics_endpoint;
use crate::turn_anchor::is_codex_responses_endpoint;

/// Formats `reqwest::Error` with its full `std::error::Error::source` causal chain,
/// prefixing `"connect failed: "` when `err.is_connect()` so Go `clitransport`'s
/// `isPreWriteBridgeError` reliably classifies pre-write connection/proxy failures.
pub fn format_reqwest_error(err: &reqwest::Error) -> String {
    let mut out = String::new();
    if err.is_connect() {
        out.push_str("connect failed: ");
    }
    out.push_str(&err.to_string());
    let mut cur = std::error::Error::source(err);
    while let Some(src) = cur {
        let msg = src.to_string();
        if !msg.is_empty() && !out.contains(&msg) {
            out.push_str(": ");
            out.push_str(&msg);
        }
        cur = src.source();
    }
    out
}

/// Reports whether `headers` declares `Content-Encoding: gzip` or `zstd`.
pub fn has_compressed_content_encoding(headers: &HeaderMap) -> bool {
    headers
        .get(header::CONTENT_ENCODING)
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .is_some_and(|s| s.eq_ignore_ascii_case("gzip") || s.eq_ignore_ascii_case("zstd"))
}

/// Decodes a raw HTTP body buffer (`identity`, `gzip`, or `zstd`) without
/// consuming the response, enforcing `max_decoded_bytes` to prevent memory bombs.
pub(crate) fn decode_body_bounded<'a>(
    headers: &HeaderMap,
    raw: &'a [u8],
    max_decoded_bytes: usize,
) -> Option<Cow<'a, [u8]>> {
    let encoding = headers
        .get(header::CONTENT_ENCODING)
        .and_then(|v| v.to_str().ok())
        .map(str::trim)
        .filter(|s| !s.is_empty());

    match encoding {
        None => (raw.len() <= max_decoded_bytes).then_some(Cow::Borrowed(raw)),
        Some(enc) if enc.eq_ignore_ascii_case("identity") => {
            (raw.len() <= max_decoded_bytes).then_some(Cow::Borrowed(raw))
        }
        Some(enc) if enc.eq_ignore_ascii_case("zstd") => {
            let dec = zstd::stream::read::Decoder::new(Cursor::new(raw)).ok()?;
            read_bounded_stream(dec, raw.len(), max_decoded_bytes).map(Cow::Owned)
        }
        Some(enc) if enc.eq_ignore_ascii_case("gzip") || enc.eq_ignore_ascii_case("x-gzip") => {
            let dec = MultiGzDecoder::new(Cursor::new(raw));
            read_bounded_stream(dec, raw.len(), max_decoded_bytes).map(Cow::Owned)
        }
        Some(_) => None,
    }
}

fn read_bounded_stream<R: Read>(
    reader: R,
    raw_len_hint: usize,
    max_decoded_bytes: usize,
) -> Option<Vec<u8>> {
    let limit = (max_decoded_bytes as u64).saturating_add(1);
    let mut out = Vec::with_capacity(raw_len_hint.min(max_decoded_bytes).min(16 * 1024));
    reader.take(limit).read_to_end(&mut out).ok()?;
    (out.len() <= max_decoded_bytes).then_some(out)
}

/// Reads an HTTP response body, transparently decoding `Content-Encoding: zstd` or `gzip`.
pub async fn read_decoded_body(resp: reqwest::Response) -> Result<Vec<u8>, String> {
    let encoding = resp
        .headers()
        .get(header::CONTENT_ENCODING)
        .and_then(|v| v.to_str().ok())
        .map(|s| s.trim().to_ascii_lowercase());
    let raw = resp
        .bytes()
        .await
        .map_err(|e| format!("read upstream response body: {}", format_reqwest_error(&e)))?;
    match encoding.as_deref() {
        Some("zstd") => zstd::stream::decode_all(Cursor::new(raw))
            .map_err(|e| format!("zstd decode upstream response: {e}")),
        Some("gzip") => {
            let mut dec = MultiGzDecoder::new(Cursor::new(raw));
            let mut out = Vec::new();
            dec.read_to_end(&mut out)
                .map_err(|e| format!("gunzip upstream response: {e}"))?;
            Ok(out)
        }
        _ => Ok(raw.to_vec()),
    }
}

pub(crate) fn has_json_content_type(spec: &HttpRequestSpec) -> bool {
    spec.headers.iter().any(|(k, v)| {
        if !k.trim().eq_ignore_ascii_case("content-type") {
            return false;
        }
        let media = v
            .split(';')
            .next()
            .unwrap_or("")
            .trim()
            .to_ascii_lowercase();
        media == "application/json"
            || (media.starts_with("application/") && media.ends_with("+json"))
    })
}

pub(crate) fn compress_zstd_for_url(url: &Url, input: &[u8]) -> Vec<u8> {
    if is_otlp_metrics_endpoint(url) {
        zstd::bulk::compress(input, 0)
            .or_else(|_| zstd::stream::encode_all(Cursor::new(input), 0))
            .unwrap_or_else(|_| crate::zstd_frame::encode_zstd_frame(input))
    } else {
        zstd::stream::encode_all(Cursor::new(input), 3)
            .unwrap_or_else(|_| crate::zstd_frame::encode_zstd_frame(input))
    }
}

pub(crate) fn should_compress_zstd(
    spec: &HttpRequestSpec,
    method: &Method,
    url: &Url,
    has_content_encoding: bool,
    body: &[u8],
) -> bool {
    if has_content_encoding || body.is_empty() || *method != Method::POST {
        return false;
    }
    if is_otlp_metrics_endpoint(url) {
        return true;
    }
    if spec.from_bridge {
        return spec.compress_zstd
            || (is_codex_responses_endpoint(url) && has_json_content_type(spec));
    }
    spec.compress_zstd || is_codex_responses_endpoint(url)
}

fn is_hop_by_hop_header(name: &HeaderName) -> bool {
    matches!(
        name.as_str(),
        "transfer-encoding"
            | "connection"
            | "keep-alive"
            | "proxy-authenticate"
            | "proxy-authorization"
            | "te"
            | "trailers"
            | "upgrade"
    )
}

pub fn response_headers_vec(headers: &HeaderMap) -> Vec<(String, String)> {
    let mut out = Vec::with_capacity(headers.len());
    for (name, value) in headers {
        if is_hop_by_hop_header(name) {
            continue;
        }
        if let Ok(s) = value.to_str() {
            out.push((name.as_str().to_string(), s.to_string()));
        }
    }
    out
}
