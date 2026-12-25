//! Encrypted-content rectification and same-account retry orchestrator for
//! HTTP `POST /backend-api/codex/responses` requests (design §§3–6, 8–10).

mod detect;
mod json_splice;
mod memory;
mod strip;

#[cfg(test)]
mod tests;

use bytes::Bytes;
use futures_util::StreamExt;
use http::{HeaderMap, StatusCode, Version};

use detect::{detect_encrypted_content_error, DetectedEncryptedError};
use json_splice::extend_unique_digests;
pub(crate) use memory::RectifyMemory;
use strip::{strip_encrypted_content, StripOutcome, StripScope};

use crate::http_client::{decode_body_bounded, CodexHttpPool, HttpRequestSpec};

const RECTIFY_ENCRYPTED_HEADER: &str = "x-sub2api-codex-rectify-encrypted";
const RECTIFY_ENABLED_VALUE: &str = "1";

const MAX_RECTIFY_RETRIES: usize = 2;
const MAX_ERROR_RAW_BYTES: usize = 256 * 1024;
const MAX_ERROR_DECODED_BYTES: usize = 512 * 1024;

#[derive(Debug, Clone, Copy, PartialEq, Eq)]
enum RectifyStage {
    Remembered,
    Targeted,
    Full,
}

impl RectifyStage {
    const fn as_str(self) -> &'static str {
        match self {
            Self::Remembered => "remembered",
            Self::Targeted => "targeted",
            Self::Full => "full",
        }
    }
}

/// Returns `true` iff `headers` carries `x-sub2api-codex-rectify-encrypted: 1`
/// (and no conflicting non-`1` duplicate).
pub(crate) fn is_rectify_enabled(headers: &[(String, String)]) -> bool {
    let mut found = false;
    for (name, value) in headers {
        if name.trim().eq_ignore_ascii_case(RECTIFY_ENCRYPTED_HEADER) {
            if value.trim() != RECTIFY_ENABLED_VALUE {
                return false;
            }
            found = true;
        }
    }
    found
}

fn has_request_content_encoding(headers: &[(String, String)]) -> bool {
    headers
        .iter()
        .any(|(name, _)| name.trim().eq_ignore_ascii_case("content-encoding"))
}

fn log_rectify(account_id: i64, stage: RectifyStage, stripped_count: usize) {
    eprintln!(
        "sub2api-codex-cli: encrypted rectify: account_id={account_id} stage={} stripped={stripped_count}",
        stage.as_str()
    );
}

struct Captured400 {
    status: StatusCode,
    version: Version,
    headers: HeaderMap,
    raw_bytes: Bytes,
}

impl Captured400 {
    fn into_reqwest_response(self) -> reqwest::Response {
        build_reqwest_response(
            self.status,
            self.version,
            self.headers,
            reqwest::Body::from(self.raw_bytes),
        )
    }
}

fn build_reqwest_response(
    status: StatusCode,
    version: Version,
    headers: HeaderMap,
    body: reqwest::Body,
) -> reqwest::Response {
    let mut http_resp = http::Response::new(body);
    *http_resp.status_mut() = status;
    *http_resp.version_mut() = version;
    *http_resp.headers_mut() = headers;
    reqwest::Response::from(http_resp)
}

enum BadRequestInspection {
    PassThrough(reqwest::Response),
    Rectifiable {
        captured: Captured400,
        detected: DetectedEncryptedError,
    },
}

/// Executes an outbound HTTP request through `pool`, transparently pre-stripping
/// remembered bad ciphertexts and retrying up to `MAX_RECTIFY_RETRIES` times on
/// encrypted-content verification 400s when `enabled` is true.
pub(crate) async fn execute(
    pool: &CodexHttpPool,
    memory: &RectifyMemory,
    spec: &HttpRequestSpec,
    body: Bytes,
    enabled: bool,
    account_id: i64,
) -> Result<reqwest::Response, String> {
    if !enabled || has_request_content_encoding(&spec.headers) {
        return pool.execute(spec, body).await;
    }

    let mut current_body = match pre_strip_remembered(memory, account_id, body) {
        PreStripAction::Proceed(b) => b,
        PreStripAction::InvalidJson(b) => return pool.execute(spec, b).await,
    };

    let initial_resp = pool.execute(spec, current_body.clone()).await?;
    if initial_resp.status() != StatusCode::BAD_REQUEST {
        return Ok(initial_resp);
    }

    let (mut last_400, mut last_detected) = match inspect_bad_request_response(initial_resp).await {
        BadRequestInspection::PassThrough(resp) => return Ok(resp),
        BadRequestInspection::Rectifiable { captured, detected } => (captured, detected),
    };

    let mut tried_full = false;
    let mut collected_digests: Vec<String> = Vec::new();

    for retry_idx in 0..MAX_RECTIFY_RETRIES {
        if tried_full {
            break;
        }
        let target_id = (retry_idx == 0)
            .then_some(last_detected.item_id.as_deref())
            .flatten();
        let Some((stage, next_body_vec, stripped_items, digests)) =
            plan_retry_strip(&current_body, target_id)
        else {
            return Ok(last_400.into_reqwest_response());
        };

        if stage == RectifyStage::Full {
            tried_full = true;
        }
        extend_unique_digests(&mut collected_digests, digests);
        log_rectify(account_id, stage, stripped_items);
        current_body = Bytes::from(next_body_vec);

        let Ok(resp) = pool.execute(spec, current_body.clone()).await else {
            return Ok(last_400.into_reqwest_response());
        };
        if resp.status().is_success() {
            memory.record_digests(account_id, &collected_digests);
            return Ok(resp);
        }

        let no_more_retries = retry_idx + 1 >= MAX_RECTIFY_RETRIES || tried_full;
        if no_more_retries || resp.status() != StatusCode::BAD_REQUEST {
            return Ok(resp);
        }

        match inspect_bad_request_response(resp).await {
            BadRequestInspection::PassThrough(pass) => return Ok(pass),
            BadRequestInspection::Rectifiable { captured, detected } => {
                last_400 = captured;
                last_detected = detected;
            }
        }
    }

    Ok(last_400.into_reqwest_response())
}

enum PreStripAction {
    Proceed(Bytes),
    InvalidJson(Bytes),
}

fn pre_strip_remembered(memory: &RectifyMemory, account_id: i64, body: Bytes) -> PreStripAction {
    let Some(remembered) = memory.get_digests(account_id) else {
        return PreStripAction::Proceed(body);
    };
    match strip_encrypted_content(&body, StripScope::Remembered(&remembered)) {
        StripOutcome::InvalidJson => PreStripAction::InvalidJson(body),
        StripOutcome::Unchanged | StripOutcome::InputBecameEmpty => PreStripAction::Proceed(body),
        StripOutcome::Stripped {
            body: stripped,
            stripped_items,
            ..
        } => {
            log_rectify(account_id, RectifyStage::Remembered, stripped_items);
            PreStripAction::Proceed(Bytes::from(stripped))
        }
    }
}

fn plan_retry_strip(
    current_body: &[u8],
    target_id: Option<&str>,
) -> Option<(RectifyStage, Vec<u8>, usize, Vec<String>)> {
    if let Some(id) = target_id {
        match strip_encrypted_content(current_body, StripScope::Targeted(id)) {
            StripOutcome::InvalidJson | StripOutcome::InputBecameEmpty => return None,
            StripOutcome::Stripped {
                body,
                stripped_items,
                digests,
            } => return Some((RectifyStage::Targeted, body, stripped_items, digests)),
            StripOutcome::Unchanged => {}
        }
    }
    match strip_encrypted_content(current_body, StripScope::Full) {
        StripOutcome::Stripped {
            body,
            stripped_items,
            digests,
        } => Some((RectifyStage::Full, body, stripped_items, digests)),
        StripOutcome::InvalidJson | StripOutcome::Unchanged | StripOutcome::InputBecameEmpty => {
            None
        }
    }
}

async fn inspect_bad_request_response(resp: reqwest::Response) -> BadRequestInspection {
    let status = resp.status();
    let version = resp.version();
    let headers = resp.headers().clone();
    let mut stream = Box::pin(resp.bytes_stream());

    let mut chunks: Vec<Bytes> = Vec::new();
    let mut total_raw = 0usize;

    while let Some(next) = stream.next().await {
        match next {
            Ok(chunk) => {
                if chunk.is_empty() {
                    continue;
                }
                total_raw = total_raw.saturating_add(chunk.len());
                chunks.push(chunk);
                if total_raw > MAX_ERROR_RAW_BYTES {
                    let prefix = futures_util::stream::iter(chunks.into_iter().map(Ok));
                    let combined = prefix.chain(stream);
                    return BadRequestInspection::PassThrough(build_reqwest_response(
                        status,
                        version,
                        headers,
                        reqwest::Body::wrap_stream(combined),
                    ));
                }
            }
            Err(err) => {
                let prefix = futures_util::stream::iter(chunks.into_iter().map(Ok));
                // Yield once before surfacing the stream error so hyper flushes the
                // response headers and already-read prefix bytes instead of aborting
                // an unflushed write buffer.
                let tail_err = futures_util::stream::once(async move {
                    tokio::task::yield_now().await;
                    Err(err)
                });
                return BadRequestInspection::PassThrough(build_reqwest_response(
                    status,
                    version,
                    headers,
                    reqwest::Body::wrap_stream(prefix.chain(tail_err)),
                ));
            }
        }
    }

    let raw_bytes = flatten_chunks(chunks, total_raw);
    let Some(decoded) = decode_body_bounded(&headers, &raw_bytes, MAX_ERROR_DECODED_BYTES) else {
        return BadRequestInspection::PassThrough(
            Captured400 {
                status,
                version,
                headers,
                raw_bytes,
            }
            .into_reqwest_response(),
        );
    };

    match detect_encrypted_content_error(status.as_u16(), &decoded) {
        Some(detected) => BadRequestInspection::Rectifiable {
            captured: Captured400 {
                status,
                version,
                headers,
                raw_bytes,
            },
            detected,
        },
        None => BadRequestInspection::PassThrough(
            Captured400 {
                status,
                version,
                headers,
                raw_bytes,
            }
            .into_reqwest_response(),
        ),
    }
}

fn flatten_chunks(mut chunks: Vec<Bytes>, total_len: usize) -> Bytes {
    match chunks.len() {
        0 => Bytes::new(),
        1 => chunks.pop().unwrap_or_default(),
        _ => {
            let mut buf = Vec::with_capacity(total_len);
            for chunk in chunks {
                buf.extend_from_slice(&chunk);
            }
            Bytes::from(buf)
        }
    }
}
