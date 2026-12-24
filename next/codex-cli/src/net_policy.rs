//! Outbound SSRF IP/URL validation, proxy normalization, guarded DNS resolver,
//! and redirect policy enforcement.

use std::net::{IpAddr, Ipv4Addr, SocketAddr};

use reqwest::dns::{Addrs, Name, Resolve, Resolving};
use reqwest::redirect::Policy;
use tokio::net::lookup_host;
use url::Url;

/// Checks whether an IP address is publicly routable (1:1 parity with Go `netguard`).
pub fn is_public_ip(ip: IpAddr) -> bool {
    match ip {
        IpAddr::V4(v4) => {
            let octets = v4.octets();
            if octets[0] == 0
                || v4.is_private()
                || v4.is_loopback()
                || v4.is_link_local()
                || v4.is_broadcast()
                || v4.is_documentation()
                || v4.is_unspecified()
                || v4.is_multicast()
            {
                return false;
            }
            if octets[0] == 100 && (octets[1] & 0b1100_0000) == 0b0100_0000 {
                return false;
            }
            if octets[0] == 192 && octets[1] == 0 && octets[2] == 0 {
                return false;
            }
            if octets[0] == 198 && (octets[1] == 18 || octets[1] == 19) {
                return false;
            }
            octets[0] < 224
        }
        IpAddr::V6(v6) => {
            if let Some(v4) = v6.to_ipv4_mapped() {
                return is_public_ip(IpAddr::V4(v4));
            }
            if v6.is_loopback() || v6.is_unspecified() || v6.is_multicast() {
                return false;
            }
            let s = v6.segments();
            if s[0..6] == [0, 0, 0, 0, 0, 0] {
                let v4 =
                    Ipv4Addr::new((s[6] >> 8) as u8, s[6] as u8, (s[7] >> 8) as u8, s[7] as u8);
                return is_public_ip(IpAddr::V4(v4));
            }
            if s[0] == 0x0064 && s[1] == 0xff9b && (s[2..6] == [0, 0, 0, 0] || s[2] == 0x0001) {
                return false;
            }
            if s[0] == 0x0100 && s[1..4] == [0, 0, 0] {
                return false;
            }
            if s[0] == 0x2001 && (s[1] == 0x0000 || s[1] == 0x0db8) {
                return false;
            }
            if s[0] == 0x2002 {
                let v4 =
                    Ipv4Addr::new((s[1] >> 8) as u8, s[1] as u8, (s[2] >> 8) as u8, s[2] as u8);
                return is_public_ip(IpAddr::V4(v4));
            }
            (s[0] & 0xfe00) != 0xfc00 && (s[0] & 0xffc0) != 0xfe80 && (s[0] & 0xffc0) != 0xfec0
        }
    }
}

pub fn is_blocked_hostname(clean_host: &str) -> bool {
    let lower = clean_host.trim_end_matches('.').to_ascii_lowercase();
    lower == "localhost" || lower.ends_with(".localhost")
}

fn effective_url_port(url: &Url) -> Option<u16> {
    url.port_or_known_default()
        .or_else(|| matches!(url.scheme(), "socks5" | "socks5h").then_some(1080))
        .filter(|&p| p > 0)
}

/// Validates a target or proxy URL in memory with zero DNS / network I/O.
pub fn validate_url_policy(
    url: &Url,
    allow_private: bool,
    allow_userinfo: bool,
) -> Result<(), String> {
    if !allow_userinfo && (!url.username().is_empty() || url.password().is_some()) {
        return Err("invalid URL: embedded credentials are not allowed".to_string());
    }
    let Some(host) = url.host_str() else {
        return Err("target URL has no host".to_string());
    };
    let clean_host = host
        .trim_start_matches('[')
        .trim_end_matches(']')
        .trim_end_matches('.');
    if clean_host.is_empty() {
        return Err("target URL has empty host".to_string());
    }
    if effective_url_port(url).is_none() {
        return Err("target URL has no valid port".to_string());
    }
    if !allow_private && is_blocked_hostname(clean_host) {
        return Err("private or non-public upstream address is not allowed".to_string());
    }
    if let Ok(ip) = clean_host.parse::<IpAddr>() {
        if !allow_private && !is_public_ip(ip) {
            return Err("private or non-public upstream address is not allowed".to_string());
        }
    }
    Ok(())
}

/// Validates proxy URL scheme (`http`, `https`, `socks5`, `socks5h`) and enforces
/// SSRF policy in memory while preserving `socks5` vs `socks5h` as configured.
pub(crate) fn normalize_proxy_url(
    raw: &str,
    allow_private: bool,
    allow_private_proxy: bool,
) -> Result<String, String> {
    let trimmed = raw.trim();
    let parsed = Url::parse(trimmed).map_err(|e| format!("invalid proxy URL: {e}"))?;
    match parsed.scheme() {
        "http" | "https" | "socks5" | "socks5h" => {}
        other => return Err(format!("unsupported proxy scheme {other}")),
    }
    let normalized = format!("{}{}", parsed.scheme(), &trimmed[parsed.scheme().len()..]);
    let final_url = Url::parse(&normalized).map_err(|e| format!("invalid proxy URL: {e}"))?;
    validate_url_policy(&final_url, allow_private || allow_private_proxy, true)?;
    Ok(normalized)
}

/// Upgrades `socks5://` (ASCII case-insensitive) to `socks5h://` for public
/// outbound targets (`!allow_private`) so `reqwest` delegates target hostname
/// DNS resolution to the SOCKS5 proxy (`ATYP=DOMAIN` `0x03`), matching
/// `ws_upstream/dialer.rs` while leaving `allow_private == true` local test
/// harnesses and account scope hashing untouched.
pub(crate) fn effective_reqwest_proxy_url(proxy_url: &str, allow_private: bool) -> String {
    let trimmed = proxy_url.trim();
    if !allow_private {
        let prefix_len = "socks5://".len();
        if trimmed
            .get(..prefix_len)
            .is_some_and(|p| p.eq_ignore_ascii_case("socks5://"))
        {
            return format!("socks5h://{}", &trimmed[prefix_len..]);
        }
    }
    trimmed.to_string()
}

pub(crate) fn extract_private_proxy_domain_host(
    proxy_url: Option<&str>,
    allow_private_proxy: bool,
) -> Option<String> {
    if !allow_private_proxy {
        return None;
    }
    let parsed = Url::parse(proxy_url?).ok()?;
    let host = parsed
        .host_str()?
        .trim_start_matches('[')
        .trim_end_matches(']')
        .trim_end_matches('.');
    if host.is_empty() || host.parse::<IpAddr>().is_ok() {
        return None;
    }
    Some(host.to_ascii_lowercase())
}

pub(crate) struct GuardedDnsResolver {
    pub allow_private_upstream: bool,
    pub allowed_private_proxy_host: Option<String>,
}

impl Resolve for GuardedDnsResolver {
    fn resolve(&self, name: Name) -> Resolving {
        let host = name
            .as_str()
            .trim_start_matches('[')
            .trim_end_matches(']')
            .trim_end_matches('.')
            .to_string();
        let host_lower = host.to_ascii_lowercase();
        let allow_private = self.allow_private_upstream
            || self.allowed_private_proxy_host.as_deref() == Some(host_lower.as_str());
        Box::pin(async move {
            if let Ok(ip) = host.parse::<IpAddr>() {
                if !allow_private && !is_public_ip(ip) {
                    return Err(Box::new(std::io::Error::new(
                        std::io::ErrorKind::PermissionDenied,
                        "private or non-public upstream address is not allowed",
                    ))
                        as Box<dyn std::error::Error + Send + Sync>);
                }
                let iter: Addrs = Box::new(std::iter::once(SocketAddr::new(ip, 0)));
                return Ok(iter);
            }
            if !allow_private && is_blocked_hostname(&host_lower) {
                return Err(Box::new(std::io::Error::new(
                    std::io::ErrorKind::PermissionDenied,
                    "private or non-public upstream address is not allowed",
                ))
                    as Box<dyn std::error::Error + Send + Sync>);
            }
            let addrs: Vec<_> = lookup_host((host.as_str(), 0)).await?.collect();
            if addrs.is_empty() {
                return Err(Box::new(std::io::Error::other(format!(
                    "resolve {host}: no addresses"
                ))));
            }
            if !allow_private && addrs.iter().any(|sa| !is_public_ip(sa.ip())) {
                return Err(Box::new(std::io::Error::new(
                    std::io::ErrorKind::PermissionDenied,
                    "private or non-public upstream address is not allowed",
                )));
            }
            let iter: Addrs = Box::new(addrs.into_iter());
            Ok(iter)
        })
    }
}

pub(crate) async fn ensure_public_resolved_host(clean_host: &str) -> Result<(), String> {
    if let Ok(ip) = clean_host.parse::<IpAddr>() {
        if !is_public_ip(ip) {
            return Err("private or non-public upstream address is not allowed".to_string());
        }
        return Ok(());
    }
    if is_blocked_hostname(clean_host) {
        return Err("private or non-public upstream address is not allowed".to_string());
    }
    let addrs: Vec<_> = lookup_host((clean_host, 0))
        .await
        .map_err(|e| format!("connect failed: resolve {clean_host}: {e}"))?
        .collect();
    if addrs.is_empty() {
        return Err(format!(
            "connect failed: resolve {clean_host}: no addresses"
        ));
    }
    if addrs.iter().any(|sa| !is_public_ip(sa.ip())) {
        return Err("private or non-public upstream address is not allowed".to_string());
    }
    Ok(())
}

pub(crate) fn build_redirect_policy(
    follow_redirects: bool,
    allow_private: bool,
    allowed_private_proxy_host: Option<String>,
) -> Policy {
    if !follow_redirects {
        return Policy::none();
    }
    Policy::custom(move |attempt| {
        if attempt.previous().len() >= 10 {
            return attempt.error("too many redirects");
        }
        let u = attempt.url();
        if !matches!(u.scheme(), "http" | "https") {
            return attempt.error("unsupported redirect scheme");
        }
        if !u.username().is_empty() || u.password().is_some() {
            return attempt.error("invalid URL: embedded credentials are not allowed");
        }
        if !allow_private {
            let host = u
                .host_str()
                .unwrap_or_default()
                .trim_start_matches('[')
                .trim_end_matches(']')
                .trim_end_matches('.');
            if is_blocked_hostname(host)
                || host.parse::<IpAddr>().is_ok_and(|ip| !is_public_ip(ip))
                || allowed_private_proxy_host
                    .as_deref()
                    .is_some_and(|ph| host.eq_ignore_ascii_case(ph))
            {
                return attempt.error("private or non-public upstream address is not allowed");
            }
        }
        attempt.follow()
    })
}
