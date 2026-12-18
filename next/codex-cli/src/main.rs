mod accounts_check;
mod auth;
mod cookies;
mod env_info;
mod http_client;
mod local_gateway;
mod reasoning_cache;
mod server;
mod session_pool;
mod state_backend;
mod state_stats;
mod tls;
mod turn_state;
mod wham;
mod wire;
mod ws_relay;
mod ws_upstream;
mod zstd_frame;

use std::io::{Read, Write};
use std::path::PathBuf;
use std::process::ExitCode;
use std::sync::Arc;

use bytes::Bytes;
use futures_util::StreamExt;
use http::header;
use serde_json::json;

use crate::auth::{
    load_account_from_file, load_account_from_json_str, login_device_code, mask_secret,
    prepare_browser_pkce_login, resolve_auth_file_path, save_account_to_file, try_open_browser,
    AuthSession, LoginOptions, StoredAccount, DEFAULT_ISSUER,
};
use crate::cookies::ChatGptCookieStore;
use crate::env_info::{
    build_host_user_agent, default_sandbox, detect_arch, detect_os_type_and_version,
    detect_terminal, CODEX_VERSION, DEFAULT_ORIGINATOR,
};
use crate::http_client::{read_decoded_body, response_headers_vec, CodexHttpPool, HttpRequestSpec};
use crate::local_gateway::{
    run_account_test, run_direct_responses, run_local_gateway, LocalGatewayConfig,
};
use crate::wham::{
    consume_reset_credit, fetch_quota_usage, fetch_reset_credits, format_quota_human,
    format_reset_credits_human, quota_response_json,
};
use crate::wire::DEFAULT_RESPONSES_MODEL;

const TOP_HELP: &str = "\
sub2api-codex-cli — Official OpenAI Codex CLI (0.178.0) compatible HTTP client & transport

USAGE:
  sub2api-codex-cli <subcommand> [options]
  sub2api-codex-cli help [subcommand]

SUBCOMMANDS:
  help            Show general help or detailed help for a subcommand
  version         Print version (use --verbose for detected host OS / User-Agent)
  login           Authorize ChatGPT account (browser PKCE or --device-auth) and save locally
  status          Show saved local account status, installation_id, and User-Agent
  logout          Remove saved local credentials (optionally --revoke upstream)
  test            Run official Codex 0.178.0 account test ('ping') with saved/passed credentials
  quota           Query account quota / rate-limit usage windows (alias: usage)
  reset-credits   List or consume rate-limit reset cards (aliases: resets, reset-cards)
  responses       Send a direct /responses request over HTTP/1.1 zstd
  gateway         Start local HTTP API gateway (/v1/responses, /v1/chat/completions, /v1/quota, /v1/reset-credits)
  serve           Run internal loopback transport bridge for sub2api Core
  request         Execute a raw HTTP/1.1 request with Codex TLS/zstd transport

COMMON ACCOUNT OPTIONS (supported by login, status, logout, test, quota, reset-credits, responses, gateway):
  --auth-file <PATH>          Explicit credentials JSON path (default: ~/.sub2api-codex/auth.json; reads ~/.codex/auth.json if present)
  --profile <NAME>            Named profile under ~/.sub2api-codex/accounts/<NAME>.json
  --credentials-json <JSON>   Inline credentials JSON string (in-memory, does not write disk)
  --proxy, -x <URL>           Outbound proxy URL (http://, https://, socks5://)
  --user-agent <UA>           Custom User-Agent header override
  --originator <NAME>         Custom originator header override (default: codex_cli_rs)
  --base-url <URL>            Custom ChatGPT backend root URL (default: https://chatgpt.com)
  --issuer <URL>              Custom OAuth issuer URL (default: https://auth.openai.com)
  --allow-private             Allow loopback/private upstream IPs (for local testing)

ENVIRONMENT VARIABLES:
  SUB2API_CODEX_AUTH_FILE     Default credentials file path when --auth-file / --profile is omitted
  CODEX_CA_CERTIFICATE        Custom PEM CA bundle file for TLS verification (also SSL_CERT_FILE / SSL_CERT_DIR)

EXAMPLES:
  sub2api-codex-cli login
  sub2api-codex-cli login --device-auth --profile team-seat-2 --proxy socks5://127.0.0.1:1080
  sub2api-codex-cli quota
  sub2api-codex-cli reset-credits list
  sub2api-codex-cli reset-credits use
  sub2api-codex-cli test
  sub2api-codex-cli responses \"Explain Rust ownership in one paragraph\"
  sub2api-codex-cli gateway --bind 127.0.0.1:8787 --api-key sk-local

Run `sub2api-codex-cli help <subcommand>` or `sub2api-codex-cli <subcommand> --help` for subcommand details.";

const HELP_VERSION: &str = "\
sub2api-codex-cli version — Print CLI version and host environment details

USAGE:
  sub2api-codex-cli version [--verbose | -v]

OPTIONS:
  -v, --verbose   Show detected host OS version, CPU arch, terminal token, sandbox, and default User-Agent
  -h, --help      Show this help message";

const HELP_LOGIN: &str = "\
sub2api-codex-cli login — Authorize a ChatGPT account and persist credentials + installation_id locally

USAGE:
  sub2api-codex-cli login [options]

OPTIONS:
  --device-auth               Use Codex device-code login instead of local browser PKCE callback
  --no-browser                Print authorize URL without opening the system browser
  --port <PORT>               Local callback port for browser PKCE (default: 1455, fallback: 1457)
  --installation-id <UUID>    Explicit UUID v4 installation_id (preserved if re-authorizing an existing file)
  --auth-file <PATH>          Save credentials to explicit file (default: ~/.sub2api-codex/auth.json)
  --profile <NAME>            Save credentials to ~/.sub2api-codex/accounts/<NAME>.json
  -x, --proxy <URL>           Persist and use outbound proxy (http://, https://, socks5://)
  --user-agent <UA>           Persist and use custom User-Agent override
  --originator <NAME>         Persist and use custom originator override
  --issuer <URL>              OAuth issuer URL (default: https://auth.openai.com)
  --allow-private             Allow loopback/private OAuth issuer IPs
  -h, --help                  Show this help message";

const HELP_STATUS: &str = "\
sub2api-codex-cli status — Inspect saved local credentials, installation_id, and effective client headers

USAGE:
  sub2api-codex-cli status [--json] [account options]

OPTIONS:
  --json                      Output status as formatted JSON (tokens masked)
  --auth-file <PATH>          Credentials JSON path
  --profile <NAME>            Profile name under ~/.sub2api-codex/accounts/<NAME>.json
  --credentials-json <JSON>   Inline credentials JSON
  -x, --proxy <URL>           Override proxy display
  --user-agent <UA>           Override User-Agent display
  --originator <NAME>         Override originator display
  -h, --help                  Show this help message";

const HELP_LOGOUT: &str = "\
sub2api-codex-cli logout — Remove saved local credentials file

USAGE:
  sub2api-codex-cli logout [--revoke] [account options]

OPTIONS:
  --revoke              Revoke refresh/access token upstream (`POST /oauth/revoke`) before deleting file
  --auth-file <PATH>    Credentials JSON path
  --profile <NAME>      Profile name under ~/.sub2api-codex/accounts/<NAME>.json
  -x, --proxy <URL>     Outbound proxy for `--revoke`
  -h, --help            Show this help message";

const HELP_TEST: &str = "\
sub2api-codex-cli test — Run official Codex 0.178.0 account liveness test ('ping')

USAGE:
  sub2api-codex-cli test [--model <SLUG>] [--json] [account options]

OPTIONS:
  -m, --model <SLUG>          Model to test (default: gpt-6-luna)
  --json                      Output structured JSON result including latency and quota window headers
  --auth-file <PATH>          Credentials JSON path
  --profile <NAME>            Profile name
  --credentials-json <JSON>   Inline credentials JSON
  -x, --proxy <URL>           Outbound proxy URL
  --base-url <URL>            Custom ChatGPT backend URL
  --user-agent <UA>           Custom User-Agent override
  --originator <NAME>         Custom originator override
  -h, --help                  Show this help message";

const HELP_QUOTA: &str = "\
sub2api-codex-cli quota (alias: usage) — Query ChatGPT Codex quota windows, credits, and reset card count

Calls `GET /backend-api/wham/usage` using official Codex headers, auto-refreshing tokens if needed.
Windows are keyed by duration (`300m` -> `5h`, `10080m` -> `7d`), plus code-review and feature limits.

USAGE:
  sub2api-codex-cli quota [--json | --raw] [account options]
  sub2api-codex-cli usage [--json | --raw] [account options]

OPTIONS:
  --json                      Output normalized summary + raw payload as pretty JSON
  --raw                       Output exact raw upstream JSON response from `/backend-api/wham/usage`
  --auth-file <PATH>          Credentials JSON path
  --profile <NAME>            Profile name
  --credentials-json <JSON>   Inline credentials JSON
  -x, --proxy <URL>           Outbound proxy URL
  --base-url <URL>            Custom ChatGPT backend URL
  --user-agent <UA>           Custom User-Agent override
  --originator <NAME>         Custom originator override
  -h, --help                  Show this help message";

const HELP_RESET_CREDITS: &str = "\
sub2api-codex-cli reset-credits (aliases: resets, reset-cards) — List or use rate-limit reset cards (重置卡)

SUBCOMMANDS / ACTIONS:
  list      Query available and historical reset cards (`GET /backend-api/wham/rate-limit-reset-credits`), sorted by soonest expiry (default action)
  use       Spend one reset card to immediately reset used-up quota windows (`POST /backend-api/wham/rate-limit-reset-credits/consume`; aliases: consume, spend)

USAGE:
  sub2api-codex-cli reset-credits [list] [--json | --raw] [account options]
  sub2api-codex-cli reset-credits use [--credit-id <ID>] [--request-id <UUID>] [--json] [account options]

OPTIONS FOR `list`:
  --json                      Output normalized sorted credits list as pretty JSON
  --raw                       Output exact raw upstream JSON response

OPTIONS FOR `use` / `consume`:
  --credit-id <ID>            Specific credit card ID to spend (default: upstream picks soonest expiring card)
  --request-id <UUID>         Explicit idempotency UUID (default: random UUID v4, retried once on network drop)
  -y, --yes                   Confirm consumption (accepted for scripting compatibility)
  --json                      Output structured JSON result (`outcome`: reset | already_redeemed | nothing_to_reset | no_credit)

EXAMPLES:
  sub2api-codex-cli reset-credits
  sub2api-codex-cli reset-credits list --json
  sub2api-codex-cli reset-credits use
  sub2api-codex-cli reset-credits use --credit-id rc_123456 --json";

const HELP_RESPONSES: &str = "\
sub2api-codex-cli responses — Send a direct `/backend-api/codex/responses` request over HTTP/1.1 zstd

USAGE:
  sub2api-codex-cli responses [options] [PROMPT]

OPTIONS:
  -p, --prompt <TEXT>         User prompt text (may also be passed positionally)
  -m, --model <SLUG>          Model slug (default: gpt-6-sol)
  --instructions <TEXT>       System/developer instructions (converted to input[0] developer message)
  --service-tier <TIER>       Service tier (`auto`, `default`, `flex`, `priority`, or `fast` -> `priority`)
  -d, --data <JSON>           Raw Responses JSON request object
  --stdin                     Read raw Responses JSON request object from stdin
  --raw-sse                   Print raw upstream SSE frames instead of assistant text
  --auth-file <PATH>          Credentials JSON path
  --profile <NAME>            Profile name
  --credentials-json <JSON>   Inline credentials JSON
  -x, --proxy <URL>           Outbound proxy URL
  --base-url <URL>            Custom ChatGPT backend URL
  -h, --help                  Show this help message";

const HELP_GATEWAY: &str = "\
sub2api-codex-cli gateway — Run local OpenAI-compatible HTTP forwarding server

Exposes local endpoints backed by your saved ChatGPT Codex credentials (with automatic token refresh):
  POST /v1/responses                HTTP streaming SSE & non-streaming JSON forwarding
  POST /v1/chat/completions         Chat Completions -> Codex Responses conversion (streaming & JSON)
  GET  /v1/quota (or /v1/usage)     Account quota windows & credits JSON
  GET  /v1/reset-credits            List rate-limit reset cards JSON
  POST /v1/reset-credits/consume    Spend a rate-limit reset card (`{\"credit_id\"?: \"...\"}`)
  GET  /healthz                     Health check (no auth required)

USAGE:
  sub2api-codex-cli gateway [--bind <HOST:PORT>] [--api-key <KEY>] [account options]

OPTIONS:
  --bind <HOST:PORT>          Listen address (default: 127.0.0.1:8787)
  --api-key <KEY>             Require `Authorization: Bearer <KEY>` or `x-api-key: <KEY>` from local clients
  --auth-file <PATH>          Credentials JSON path
  --profile <NAME>            Profile name
  -x, --proxy <URL>           Outbound proxy URL
  --base-url <URL>            Custom ChatGPT backend URL
  -h, --help                  Show this help message";

const HELP_SERVE: &str = "\
sub2api-codex-cli serve — Internal loopback transport bridge for sub2api Core

Endpoints: POST /http (one upstream HTTP request), GET /ws (upgrade to an
upstream Responses WebSocket dialed with the official Codex fingerprint).

USAGE:
  sub2api-codex-cli serve [--unix <socket_path> | --bind <addr>]

OPTIONS:
  --unix <socket_path>  Listen on a Unix domain socket (Unix platforms only)
  --bind <addr>         Loopback TCP listen address (default: 127.0.0.1:0)
  -h, --help            Show this help message";

const HELP_REQUEST: &str = "\
sub2api-codex-cli request — Execute a raw HTTP/1.1 request through the Codex TLS/zstd transport pool

USAGE:
  sub2api-codex-cli request --url <URL> [options]

OPTIONS:
  --url <URL>                 Target URL (may also be passed as first positional argument)
  -X, --method <METHOD>       HTTP method (default: GET, or POST when --data is set)
  -H, --header <NAME:VALUE>   Request header (repeatable)
  -d, --data <BODY>           Request body string
  --stdin                     Read request body from stdin
  -x, --proxy <URL>           Outbound proxy URL (http://, https://, socks5://)
  --cookie-scope <SCOPE>      Explicit cookie & connection-pool isolation scope
  --compress-zstd             Enable zstd level-3 request compression (for chatgpt.com or --allow-private)
  -L, --follow-redirects      Follow HTTP redirects
  --allow-private             Allow loopback/private destination IPs
  -i, --include               Include HTTP status and response headers in output
  -h, --help                  Show this help message";

pub(crate) fn help_text_for(topic: Option<&str>) -> Result<&'static str, String> {
    match topic.map(str::trim).filter(|s| !s.is_empty()) {
        None | Some("help") | Some("--help") | Some("-h") => Ok(TOP_HELP),
        Some("version") => Ok(HELP_VERSION),
        Some("login") => Ok(HELP_LOGIN),
        Some("status") => Ok(HELP_STATUS),
        Some("logout") => Ok(HELP_LOGOUT),
        Some("test") => Ok(HELP_TEST),
        Some("quota" | "usage") => Ok(HELP_QUOTA),
        Some("reset-credits" | "resets" | "reset-card" | "reset-cards") => Ok(HELP_RESET_CREDITS),
        Some("responses") => Ok(HELP_RESPONSES),
        Some("gateway") => Ok(HELP_GATEWAY),
        Some("serve") => Ok(HELP_SERVE),
        Some("request") => Ok(HELP_REQUEST),
        Some(other) => Err(format!("unknown help topic {other:?}\n\n{TOP_HELP}")),
    }
}

fn has_help_flag(args: &[String]) -> bool {
    args.iter().any(|a| a == "--help" || a == "-h")
}

fn take_flag_value(args: &[String], i: &mut usize, flag: &str) -> Result<String, String> {
    *i += 1;
    args.get(*i)
        .cloned()
        .ok_or_else(|| format!("{flag} requires a value"))
}

#[tokio::main]
async fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    let Some(cmd) = args.first().map(String::as_str) else {
        println!("{TOP_HELP}");
        return ExitCode::from(2);
    };

    let res = match cmd {
        "help" | "--help" | "-h" => run_help_cmd(&args[1..]),
        "version" | "--version" | "-V" => run_version_cmd(&args[1..]),
        "login" => run_login_cmd(&args[1..]).await,
        "status" => run_status_cmd(&args[1..]),
        "logout" => run_logout_cmd(&args[1..]).await,
        "test" => run_test_cmd(&args[1..]).await,
        "quota" | "usage" => run_quota_cmd(&args[1..]).await,
        "reset-credits" | "resets" | "reset-card" | "reset-cards" => {
            run_reset_credits_cmd(&args[1..]).await
        }
        "responses" => run_responses_cmd(&args[1..]).await,
        "gateway" => run_gateway_cmd(&args[1..]).await,
        "serve" => run_serve_cmd(&args[1..]).await,
        "request" => run_request_cmd(&args[1..]).await,
        _ => Err(format!("unknown subcommand {cmd:?}\n\n{TOP_HELP}")),
    };

    match res {
        Ok(()) => ExitCode::SUCCESS,
        Err(err) => {
            eprintln!("sub2api-codex-cli: {err}");
            ExitCode::from(1)
        }
    }
}

fn run_help_cmd(args: &[String]) -> Result<(), String> {
    let text = help_text_for(args.first().map(String::as_str))?;
    println!("{text}");
    Ok(())
}

fn run_version_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_VERSION}");
        return Ok(());
    }
    if !args.iter().any(|a| a == "--verbose" || a == "-v") {
        println!("{CODEX_VERSION}");
        return Ok(());
    }
    let (os_type, os_ver) = detect_os_type_and_version();
    println!("version: {CODEX_VERSION}");
    println!("os: {os_type} {os_ver}");
    println!("arch: {}", detect_arch());
    println!("terminal: {}", detect_terminal());
    println!("sandbox: {}", default_sandbox());
    println!("default_originator: {DEFAULT_ORIGINATOR}");
    println!(
        "default_user_agent: {}",
        build_host_user_agent(DEFAULT_ORIGINATOR)
    );
    Ok(())
}

#[derive(Default)]
struct CommonAccountFlags {
    auth_file: Option<String>,
    profile: Option<String>,
    credentials_json: Option<String>,
    issuer: Option<String>,
    base_url: Option<String>,
    proxy: Option<String>,
    originator: Option<String>,
    user_agent: Option<String>,
    allow_private: bool,
}

impl CommonAccountFlags {
    fn try_consume(&mut self, args: &[String], i: &mut usize) -> Result<bool, String> {
        match args[*i].as_str() {
            "--auth-file" => self.auth_file = Some(take_flag_value(args, i, "--auth-file")?),
            "--profile" => self.profile = Some(take_flag_value(args, i, "--profile")?),
            "--credentials-json" => {
                self.credentials_json = Some(take_flag_value(args, i, "--credentials-json")?)
            }
            "--issuer" => self.issuer = Some(take_flag_value(args, i, "--issuer")?),
            "--base-url" => self.base_url = Some(take_flag_value(args, i, "--base-url")?),
            "--proxy" | "-x" => self.proxy = Some(take_flag_value(args, i, "--proxy")?),
            "--originator" => self.originator = Some(take_flag_value(args, i, "--originator")?),
            "--user-agent" => self.user_agent = Some(take_flag_value(args, i, "--user-agent")?),
            "--allow-private" => self.allow_private = true,
            _ => return Ok(false),
        }
        Ok(true)
    }

    fn build_session(&self) -> Result<(Arc<AuthSession>, Option<PathBuf>), String> {
        let (acc, file_path) = match self.credentials_json.as_deref() {
            Some(raw_json) => (load_account_from_json_str(raw_json)?, None),
            None => {
                let path = resolve_auth_file_path(
                    self.auth_file.as_deref(),
                    self.profile.as_deref(),
                    false,
                )?;
                (load_account_from_file(&path)?, Some(path))
            }
        };
        let pool = Arc::new(CodexHttpPool::new(Arc::new(ChatGptCookieStore::new())));
        let session = Arc::new(AuthSession::new(
            acc,
            file_path.clone(),
            pool,
            self.issuer.clone(),
            self.proxy.clone(),
            self.originator.clone(),
            self.user_agent.clone(),
            self.allow_private,
        ));
        Ok((session, file_path))
    }
}

async fn run_login_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_LOGIN}");
        return Ok(());
    }
    let mut common = CommonAccountFlags::default();
    let mut device_auth = false;
    let mut no_browser = false;
    let mut port: Option<u16> = None;
    let mut installation_id: Option<String> = None;

    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--device-auth" => device_auth = true,
            "--no-browser" => no_browser = true,
            "--port" => {
                let raw = take_flag_value(args, &mut i, "--port")?;
                port = Some(
                    raw.parse::<u16>()
                        .map_err(|e| format!("invalid --port {raw:?}: {e}"))?,
                );
            }
            "--installation-id" => {
                installation_id = Some(take_flag_value(args, &mut i, "--installation-id")?);
            }
            other => return Err(format!("unknown login flag {other:?}")),
        }
        i += 1;
    }

    let save_path =
        resolve_auth_file_path(common.auth_file.as_deref(), common.profile.as_deref(), true)?;
    let existing = save_path
        .exists()
        .then(|| load_account_from_file(&save_path).ok())
        .flatten();

    let opts = LoginOptions {
        issuer: common.issuer.unwrap_or_else(|| DEFAULT_ISSUER.to_string()),
        proxy: common.proxy,
        originator: common.originator,
        user_agent: common.user_agent,
        installation_id,
        port,
        no_browser,
        allow_private: common.allow_private,
    };

    let pool = CodexHttpPool::new(Arc::new(ChatGptCookieStore::new()));
    let mut account: StoredAccount = if device_auth {
        login_device_code(&pool, existing, &opts, |url, code| {
            eprintln!(
                "Open this URL in your browser:\n  {url}\nEnter code:\n  {code}\nWaiting for approval..."
            );
        })
        .await?
    } else {
        let prepared = prepare_browser_pkce_login(&opts).await?;
        eprintln!(
            "Starting local OAuth callback on http://{} ...\nOpen this URL to sign in with Codex:\n  {}",
            prepared.callback_addr, prepared.authorize_url
        );
        if !opts.no_browser {
            try_open_browser(&prepared.authorize_url);
        }
        prepared.wait_and_exchange(&pool, existing, &opts).await?
    };

    save_account_to_file(&save_path, &mut account)?;
    println!("Saved credentials to {}", save_path.display());
    if !account.email.is_empty() {
        println!("  email:           {}", account.email);
    }
    if !account.plan_type.is_empty() {
        println!("  plan_type:       {}", account.plan_type);
    }
    if !account.chatgpt_account_id.is_empty() {
        println!("  account_id:      {}", account.chatgpt_account_id);
    }
    println!("  installation_id: {}", account.installation_id);
    Ok(())
}

fn non_empty_or<'a>(s: &'a str, fallback: &'a str) -> &'a str {
    if s.is_empty() {
        fallback
    } else {
        s
    }
}

fn run_status_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_STATUS}");
        return Ok(());
    }
    let mut common = CommonAccountFlags::default();
    let mut json_output = false;
    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--json" => json_output = true,
            other => return Err(format!("unknown status flag {other:?}")),
        }
        i += 1;
    }

    let (acc, path_display) = match common.credentials_json.as_deref() {
        Some(raw_json) => (
            load_account_from_json_str(raw_json)?,
            "(inline --credentials-json)".to_string(),
        ),
        None => {
            let path = resolve_auth_file_path(
                common.auth_file.as_deref(),
                common.profile.as_deref(),
                false,
            )?;
            let loaded = load_account_from_file(&path)?;
            (loaded, path.display().to_string())
        }
    };
    let orig = acc.effective_originator(common.originator.as_deref());
    let ua = acc.effective_user_agent(common.user_agent.as_deref(), &orig);
    let prx = acc.effective_proxy(common.proxy.as_deref());

    if json_output {
        let out = json!({
            "auth_file": path_display,
            "email": acc.email,
            "plan_type": acc.plan_type,
            "account_id": acc.chatgpt_account_id,
            "installation_id": acc.installation_id,
            "access_token": mask_secret(&acc.access_token),
            "refresh_token": mask_secret(&acc.refresh_token),
            "expires_at": acc.expires_at,
            "originator": orig,
            "user_agent": ua,
            "proxy": prx,
        });
        println!("{}", serde_json::to_string_pretty(&out).unwrap());
        return Ok(());
    }

    println!("auth_file:       {path_display}");
    println!("email:           {}", non_empty_or(&acc.email, "(unknown)"));
    println!(
        "plan_type:       {}",
        non_empty_or(&acc.plan_type, "(unknown)")
    );
    println!(
        "account_id:      {}",
        non_empty_or(&acc.chatgpt_account_id, "(none)")
    );
    println!("installation_id: {}", acc.installation_id);
    println!("access_token:    {}", mask_secret(&acc.access_token));
    println!("refresh_token:   {}", mask_secret(&acc.refresh_token));
    println!("expires_at:      {}", acc.expires_at);
    println!("originator:      {orig}");
    println!("user_agent:      {ua}");
    if let Some(prx) = prx {
        println!("proxy:           {prx}");
    }
    Ok(())
}

async fn run_logout_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_LOGOUT}");
        return Ok(());
    }
    let mut common = CommonAccountFlags::default();
    let mut revoke = false;
    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--revoke" => revoke = true,
            other => return Err(format!("unknown logout flag {other:?}")),
        }
        i += 1;
    }

    let path = resolve_auth_file_path(
        common.auth_file.as_deref(),
        common.profile.as_deref(),
        false,
    )?;
    if !path.exists() {
        println!("No credentials file at {}", path.display());
        return Ok(());
    }
    if revoke {
        if let Ok((session, _)) = common.build_session() {
            let _ = session.revoke().await;
        }
    }
    std::fs::remove_file(&path).map_err(|e| format!("remove {}: {e}", path.display()))?;
    println!("Removed credentials file {}", path.display());
    Ok(())
}

async fn run_test_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_TEST}");
        return Ok(());
    }
    let mut common = CommonAccountFlags::default();
    let mut model: Option<String> = None;
    let mut json_output = false;

    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--model" | "-m" => model = Some(take_flag_value(args, &mut i, "--model")?),
            "--json" => json_output = true,
            other => return Err(format!("unknown test flag {other:?}")),
        }
        i += 1;
    }

    let (session, _) = common.build_session()?;
    run_account_test(
        &session,
        common.base_url.as_deref(),
        model.as_deref(),
        json_output,
    )
    .await
}

async fn run_quota_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_QUOTA}");
        return Ok(());
    }
    let mut common = CommonAccountFlags::default();
    let mut json_output = false;
    let mut raw_output = false;

    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--json" => json_output = true,
            "--raw" => raw_output = true,
            other => return Err(format!("unknown quota flag {other:?}")),
        }
        i += 1;
    }

    let (session, _) = common.build_session()?;
    let (summary, raw) = fetch_quota_usage(&session, common.base_url.as_deref()).await?;
    if raw_output {
        println!("{}", serde_json::to_string_pretty(&raw).unwrap());
    } else if json_output {
        println!(
            "{}",
            serde_json::to_string_pretty(&quota_response_json(&summary, &raw)).unwrap()
        );
    } else {
        println!("{}", format_quota_human(&summary));
    }
    Ok(())
}

async fn run_reset_credits_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) || args.first().map(String::as_str) == Some("help") {
        println!("{HELP_RESET_CREDITS}");
        return Ok(());
    }

    let (action, rest) = match args.first().map(String::as_str) {
        Some("list" | "ls") => ("list", &args[1..]),
        Some("use" | "consume" | "spend") => ("use", &args[1..]),
        Some(flag) if flag.starts_with('-') => ("list", args),
        None => ("list", args),
        Some(other) => {
            return Err(format!(
                "unknown reset-credits action {other:?} (expected `list` or `use`)\n\n{HELP_RESET_CREDITS}"
            ));
        }
    };

    if has_help_flag(rest) {
        println!("{HELP_RESET_CREDITS}");
        return Ok(());
    }

    let mut common = CommonAccountFlags::default();
    let mut json_output = false;
    let mut raw_output = false;
    let mut credit_id: Option<String> = None;
    let mut request_id: Option<String> = None;

    let mut i = 0;
    while i < rest.len() {
        if common.try_consume(rest, &mut i)? {
            i += 1;
            continue;
        }
        match rest[i].as_str() {
            "--json" => json_output = true,
            "--raw" if action == "list" => raw_output = true,
            "--credit-id" | "--id" if action == "use" => {
                credit_id = Some(take_flag_value(rest, &mut i, "--credit-id")?);
            }
            "--request-id" if action == "use" => {
                request_id = Some(take_flag_value(rest, &mut i, "--request-id")?);
            }
            "-y" | "--yes" if action == "use" => {}
            other => return Err(format!("unknown reset-credits {action} flag {other:?}")),
        }
        i += 1;
    }

    let (session, _) = common.build_session()?;
    if action == "list" {
        let (list, raw) = fetch_reset_credits(&session, common.base_url.as_deref()).await?;
        if raw_output {
            println!("{}", serde_json::to_string_pretty(&raw).unwrap());
        } else if json_output {
            println!("{}", serde_json::to_string_pretty(&list).unwrap());
        } else {
            println!("{}", format_reset_credits_human(&list));
        }
        return Ok(());
    }

    let outcome = consume_reset_credit(
        &session,
        common.base_url.as_deref(),
        credit_id.as_deref(),
        request_id.as_deref(),
    )
    .await?;

    if json_output {
        println!("{}", serde_json::to_string_pretty(&outcome).unwrap());
    } else {
        println!("outcome:           {}", outcome.outcome);
        println!("windows_reset:     {}", outcome.windows_reset);
        println!("redeem_request_id: {}", outcome.redeem_request_id);
        if let Some(ref cid) = outcome.credit_id {
            println!("credit_id:         {cid}");
        }
        println!("message:           {}", outcome.message);
    }

    if outcome.is_spent_or_replayed() {
        Ok(())
    } else {
        Err(format!("{}: {}", outcome.outcome, outcome.message))
    }
}

async fn run_responses_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_RESPONSES}");
        return Ok(());
    }
    let mut common = CommonAccountFlags::default();
    let mut model = DEFAULT_RESPONSES_MODEL.to_string();
    let mut prompt: Option<String> = None;
    let mut instructions: Option<String> = None;
    let mut service_tier: Option<String> = None;
    let mut data_json: Option<String> = None;
    let mut read_stdin = false;
    let mut raw_sse = false;

    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--model" | "-m" => model = take_flag_value(args, &mut i, "--model")?,
            "--prompt" | "-p" => prompt = Some(take_flag_value(args, &mut i, "--prompt")?),
            "--instructions" => {
                instructions = Some(take_flag_value(args, &mut i, "--instructions")?)
            }
            "--service-tier" => {
                service_tier = Some(take_flag_value(args, &mut i, "--service-tier")?)
            }
            "--data" | "-d" => data_json = Some(take_flag_value(args, &mut i, "--data")?),
            "--stdin" => read_stdin = true,
            "--raw-sse" => raw_sse = true,
            other if !other.starts_with('-') && prompt.is_none() && data_json.is_none() => {
                prompt = Some(other.to_string());
            }
            other => return Err(format!("unknown responses flag {other:?}")),
        }
        i += 1;
    }

    let raw_body = if read_stdin {
        let mut buf = Vec::new();
        std::io::stdin()
            .read_to_end(&mut buf)
            .map_err(|e| format!("read stdin: {e}"))?;
        buf
    } else if let Some(raw) = data_json {
        raw.into_bytes()
    } else if let Some(text) = prompt {
        let mut obj = json!({
            "model": model,
            "input": text,
        });
        if let Some(instr) = instructions {
            obj["instructions"] = json!(instr);
        }
        if let Some(st) = service_tier {
            obj["service_tier"] = json!(st);
        }
        serde_json::to_vec(&obj).map_err(|e| e.to_string())?
    } else {
        return Err("provide --prompt <TEXT>, --data <JSON>, or --stdin".to_string());
    };

    let (session, _) = common.build_session()?;
    run_direct_responses(&session, common.base_url.as_deref(), &raw_body, raw_sse).await
}

async fn run_gateway_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_GATEWAY}");
        return Ok(());
    }
    let mut common = CommonAccountFlags::default();
    let mut bind = "127.0.0.1:8787".to_string();
    let mut api_key: Option<String> = None;

    let mut i = 0;
    while i < args.len() {
        if common.try_consume(args, &mut i)? {
            i += 1;
            continue;
        }
        match args[i].as_str() {
            "--bind" => bind = take_flag_value(args, &mut i, "--bind")?,
            "--api-key" => {
                let raw = take_flag_value(args, &mut i, "--api-key")?;
                if raw.trim().is_empty() {
                    return Err("--api-key requires a non-empty value".to_string());
                }
                api_key = Some(raw);
            }
            other => return Err(format!("unknown gateway flag {other:?}")),
        }
        i += 1;
    }

    let (session, _) = common.build_session()?;
    let cfg = Arc::new(LocalGatewayConfig {
        session,
        base_url: common.base_url,
        required_api_key: api_key,
    });
    run_local_gateway(&bind, cfg).await
}

async fn run_serve_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_SERVE}");
        return Ok(());
    }
    let target = server::parse_serve_args(args)?;
    server::run_serve(target).await
}

/// One-shot raw HTTP/1.1 request invocation:
///   sub2api-codex-cli request --url <URL> [--method POST] [--header K:V]... [--proxy URL] [--compress-zstd] [--follow-redirects] [--allow-private] [--data BODY | --stdin]
async fn run_request_cmd(args: &[String]) -> Result<(), String> {
    if has_help_flag(args) {
        println!("{HELP_REQUEST}");
        return Ok(());
    }
    let mut spec = HttpRequestSpec {
        method: "GET".to_string(),
        ..Default::default()
    };
    let mut body_arg: Option<Vec<u8>> = None;
    let mut read_stdin = false;
    let mut include_headers = false;

    let mut i = 0;
    while i < args.len() {
        match args[i].as_str() {
            "--method" | "-X" => spec.method = take_flag_value(args, &mut i, "--method")?,
            "--url" => spec.url = take_flag_value(args, &mut i, "--url")?,
            "--header" | "-H" => {
                let raw = take_flag_value(args, &mut i, "--header")?;
                let (k, v) = raw
                    .split_once(':')
                    .ok_or_else(|| format!("header {raw:?} must be NAME:VALUE"))?;
                spec.headers
                    .push((k.trim().to_string(), v.trim().to_string()));
            }
            "--proxy" | "-x" => spec.proxy = Some(take_flag_value(args, &mut i, "--proxy")?),
            "--cookie-scope" => {
                spec.cookie_scope = Some(take_flag_value(args, &mut i, "--cookie-scope")?);
            }
            "--data" | "-d" => {
                let d = take_flag_value(args, &mut i, "--data")?;
                if spec.method == "GET" {
                    spec.method = "POST".to_string();
                }
                body_arg = Some(d.into_bytes());
            }
            "--stdin" => read_stdin = true,
            "--compress-zstd" => spec.compress_zstd = true,
            "--follow-redirects" | "-L" => spec.follow_redirects = true,
            "--allow-private" => spec.allow_private = true,
            "--include" | "-i" => include_headers = true,
            other if !other.starts_with('-') && spec.url.is_empty() => {
                spec.url = other.to_string();
            }
            other => return Err(format!("unknown request argument {other:?}")),
        }
        i += 1;
    }

    if spec.url.is_empty() {
        return Err("--url is required".to_string());
    }

    let body = if read_stdin {
        let mut buf = Vec::new();
        std::io::stdin()
            .read_to_end(&mut buf)
            .map_err(|e| format!("read stdin: {e}"))?;
        Bytes::from(buf)
    } else {
        Bytes::from(body_arg.unwrap_or_default())
    };

    let cookies = Arc::new(ChatGptCookieStore::new());
    let pool = CodexHttpPool::new(cookies);
    let resp = pool.execute(&spec, body).await?;

    let is_gzip = resp
        .headers()
        .get(header::CONTENT_ENCODING)
        .and_then(|v| v.to_str().ok())
        .is_some_and(|s| s.eq_ignore_ascii_case("gzip"));

    if include_headers {
        let mut stdout = std::io::stdout().lock();
        writeln!(stdout, "HTTP {}", resp.status().as_u16()).map_err(|e| e.to_string())?;
        for (k, v) in response_headers_vec(resp.headers()) {
            writeln!(stdout, "{k}: {v}").map_err(|e| e.to_string())?;
        }
        writeln!(stdout).map_err(|e| e.to_string())?;
    }

    if is_gzip {
        let decoded = read_decoded_body(resp).await?;
        let mut stdout = std::io::stdout().lock();
        stdout.write_all(&decoded).map_err(|e| e.to_string())?;
        stdout.flush().map_err(|e| e.to_string())?;
        return Ok(());
    }

    let mut stream = resp.bytes_stream();
    while let Some(chunk) = stream.next().await {
        let chunk = chunk.map_err(|e| format!("read response stream: {e}"))?;
        let mut stdout = std::io::stdout().lock();
        stdout.write_all(&chunk).map_err(|e| e.to_string())?;
        stdout.flush().map_err(|e| e.to_string())?;
    }
    Ok(())
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn help_topics_cover_all_subcommands_and_aliases() {
        let top = help_text_for(None).unwrap();
        assert!(top.contains("quota"));
        assert!(top.contains("reset-credits"));
        assert!(top.contains("help"));
        assert!(!top.contains("--ws"));

        for topic in [
            "help",
            "version",
            "login",
            "status",
            "logout",
            "test",
            "quota",
            "usage",
            "reset-credits",
            "resets",
            "reset-cards",
            "responses",
            "gateway",
            "serve",
            "request",
        ] {
            let txt = help_text_for(Some(topic)).unwrap();
            assert!(!txt.is_empty(), "empty help for {topic}");
        }
        let serve_help = help_text_for(Some("serve")).unwrap();
        assert!(serve_help.contains("[--unix <socket_path> | --bind <addr>]"));
        // The Responses WebSocket lives on the bridge (`serve`, GET /ws) only;
        // the standalone `responses` command and local gateway stay HTTP.
        assert!(serve_help.contains("GET /ws"));
        assert!(!help_text_for(Some("responses")).unwrap().contains("--ws"));
        assert!(!help_text_for(Some("gateway"))
            .unwrap()
            .contains("WebSocket"));
        assert!(help_text_for(Some("nonexistent-cmd")).is_err());
    }
}
