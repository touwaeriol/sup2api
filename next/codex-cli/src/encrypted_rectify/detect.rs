//! Pure HTTP 400 classifier and named item ID extractor for upstream encrypted
//! content verification/hydration failures (design §4).

use serde_json::Value;

pub(crate) const INVALID_ENCRYPTED_CONTENT_CODE: &str = "invalid_encrypted_content";

const ENCRYPTED_SUBJECT_PHRASES: &[&str] =
    &["encrypted content", "encrypted function output content"];

const ENCRYPTED_FAILURE_PHRASES: &[&str] = &[
    // Cannot verify / verification failed
    "could not be verified",
    "cannot be verified",
    "can't be verified",
    "could not verify",
    "cannot verify",
    "can't verify",
    "unable to verify",
    "failed to verify",
    "verification failed",
    // Cannot decrypt / decryption failed
    "could not be decrypted",
    "cannot be decrypted",
    "can't be decrypted",
    "could not decrypt",
    "cannot decrypt",
    "can't decrypt",
    "unable to decrypt",
    "failed to decrypt",
    "decryption failed",
    "decrypt failed",
    // Cannot decode / decoding failed
    "could not be decoded",
    "cannot be decoded",
    "can't be decoded",
    "could not decode",
    "cannot decode",
    "can't decode",
    "unable to decode",
    "failed to decode",
    "decoding failed",
    "decode failed",
    // Hydration failed
    "hydration failed",
];

const MAX_EXTRACTED_ITEM_ID_LEN: usize = 256;

const NON_ID_STOPWORDS: &[&str] = &["could", "cannot", "can't", "unable", "failed", "was", "is"];

#[derive(Debug, Clone, PartialEq, Eq)]
pub(crate) struct DetectedEncryptedError {
    pub item_id: Option<String>,
}

/// Inspects a decoded HTTP response payload and returns `Some` iff `status == 400`
/// and the error matches the encrypted-content verification criteria in design §4.
pub(crate) fn detect_encrypted_content_error(
    status: u16,
    decoded_body: &[u8],
) -> Option<DetectedEncryptedError> {
    if status != 400 {
        return None;
    }
    let (code, message) = extract_error_code_and_message(decoded_body);
    let code_matches = code
        .as_deref()
        .is_some_and(|c| c.eq_ignore_ascii_case(INVALID_ENCRYPTED_CONTENT_CODE));
    let msg_matches = message
        .as_deref()
        .is_some_and(matches_encrypted_failure_message);

    if !code_matches && !msg_matches {
        return None;
    }

    let item_id = message.as_deref().and_then(extract_named_item_id);
    Some(DetectedEncryptedError { item_id })
}

fn trimmed_non_empty(v: Option<&Value>) -> Option<String> {
    v.and_then(Value::as_str)
        .map(str::trim)
        .filter(|s| !s.is_empty())
        .map(ToString::to_string)
}

fn extract_error_code_and_message(decoded_body: &[u8]) -> (Option<String>, Option<String>) {
    if let Ok(doc) = serde_json::from_slice::<Value>(decoded_body) {
        let err_obj = doc.get("error");
        let detail_obj = doc.get("detail");

        let code = err_obj
            .and_then(|e| trimmed_non_empty(e.get("code")))
            .or_else(|| detail_obj.and_then(|d| trimmed_non_empty(d.get("code"))))
            .or_else(|| trimmed_non_empty(doc.get("code")))
            .or_else(|| {
                err_obj
                    .and_then(|e| trimmed_non_empty(e.get("type")))
                    .filter(|t| t.eq_ignore_ascii_case(INVALID_ENCRYPTED_CONTENT_CODE))
            });

        let message = err_obj
            .and_then(|e| {
                trimmed_non_empty(e.get("message")).or_else(|| trimmed_non_empty(Some(e)))
            })
            .or_else(|| {
                detail_obj.and_then(|d| {
                    trimmed_non_empty(d.get("message")).or_else(|| trimmed_non_empty(Some(d)))
                })
            })
            .or_else(|| trimmed_non_empty(doc.get("message")));

        return (code, message);
    }

    let Ok(raw_text) = std::str::from_utf8(decoded_body) else {
        return (None, None);
    };
    let trimmed = raw_text.trim();
    if trimmed.is_empty()
        || trimmed.starts_with('{')
        || trimmed.starts_with('[')
        || trimmed.starts_with('<')
    {
        return (None, None);
    }
    (None, Some(trimmed.to_string()))
}

fn matches_encrypted_failure_message(message: &str) -> bool {
    let lower = message.to_ascii_lowercase();
    let has_subject = ENCRYPTED_SUBJECT_PHRASES
        .iter()
        .any(|phrase| lower.contains(phrase));
    if !has_subject {
        return false;
    }
    ENCRYPTED_FAILURE_PHRASES
        .iter()
        .any(|phrase| lower.contains(phrase))
}

/// Extracts a named item ID from patterns like `for item amsg_xxx`,
/// `for item 'amsg_xxx'`, or `for item "amsg_xxx"`.
pub(crate) fn extract_named_item_id(message: &str) -> Option<String> {
    const MARKER: &str = "for item";
    let bytes = message.as_bytes();
    let mut pos = 0usize;

    while pos + MARKER.len() < bytes.len() {
        let boundary_ok = pos == 0 || !bytes[pos - 1].is_ascii_alphanumeric();
        if boundary_ok
            && message
                .get(pos..pos + MARKER.len())
                .is_some_and(|s| s.eq_ignore_ascii_case(MARKER))
        {
            let after_marker = pos + MARKER.len();
            if bytes[after_marker].is_ascii_whitespace() {
                if let Some(id) = parse_item_id_token(&message[after_marker..]) {
                    return Some(id);
                }
            }
        }
        pos += 1;
    }
    None
}

fn parse_item_id_token(rest: &str) -> Option<String> {
    let trimmed = rest.trim_start_matches(|c: char| c.is_ascii_whitespace());
    let first = *trimmed.as_bytes().first()?;

    let candidate = if matches!(first, b'"' | b'\'' | b'`') {
        let quote = first as char;
        let inner = &trimmed[1..];
        let end = inner.find(quote)?;
        &inner[..end]
    } else {
        let end = trimmed
            .find(|c: char| {
                c.is_ascii_whitespace()
                    || matches!(c, ',' | ';' | ':' | ')' | ']' | '}' | '"' | '\'' | '`')
            })
            .unwrap_or(trimmed.len());
        trimmed[..end].trim_end_matches('.')
    };

    if candidate.is_empty()
        || candidate.len() > MAX_EXTRACTED_ITEM_ID_LEN
        || candidate
            .chars()
            .any(|c| c.is_whitespace() || c.is_control())
        || NON_ID_STOPWORDS
            .iter()
            .any(|w| candidate.eq_ignore_ascii_case(w))
    {
        return None;
    }
    Some(candidate.to_string())
}
