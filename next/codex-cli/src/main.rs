mod client_metadata_shuffle;
mod custom_ca;
mod encrypted_rectify;
mod header_order;
mod http_client;
mod json_scan;
mod net_policy;
mod scope;
mod server;
mod sse_terminal;
mod standalone;
mod stream_decode;
mod turn_anchor;
mod wire_tap;
mod ws_relay;
mod ws_upstream;
mod zstd_frame;

use std::process::ExitCode;

#[tokio::main]
async fn main() -> ExitCode {
    let args: Vec<String> = std::env::args().skip(1).collect();
    standalone::cli::run_cli(args).await
}
