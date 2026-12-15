mod api;
mod oauth;
mod project;

use clap::{Parser, Subcommand};
use serde_json::{Value, json};
use std::process::ExitCode;

type Result<T> = std::result::Result<T, String>;

const API: &str = "https://api.stormedo.com";
const DASHBOARD: &str = "https://app.stormedo.com";
const KEYS: &str = "https://app.stormedo.com/dashboard/api-keys";
const HANDOFF: &str = "Keep secrets out of chat and client code. Follow https://stormedo.com/SKILL.md and the official JavaScript/TypeScript, Python, Go or Rust SDK guide, otherwise use HTTP. Use the project's package manager, reuse existing integrations and verify the server loads STORMEDO_TOKEN. Ask which workflow to integrate if unclear. Ask before running test --confirm with the same CLI, which uses one request from the project allowance.";

#[derive(Parser)]
#[command(name = "stormedo", version, about)]
struct Args {
    #[arg(long, global=true, value_parser=[".env", ".env.local"])]
    env_path: Option<String>,
    #[command(subcommand)]
    command: Command,
}

#[derive(Subcommand)]
enum Command {
    /// Approve one project and configure its server API key.
    Init {
        /// Use a short code instead of opening a local browser.
        #[arg(long)]
        device: bool,
        /// Start over only after checking and revoking a pending key.
        #[arg(long)]
        reconciled: bool,
    },
    /// Check the configured key without sending a delivery.
    Check,
    /// Send one test delivery to Stormedo and wait for its result.
    Test {
        /// Confirm use of one request from the project's allowance.
        #[arg(long)]
        confirm: bool,
    },
}

fn run(args: Args) -> Result<Value> {
    if matches!(args.command, Command::Test { confirm: false }) {
        return Err("Ask before using one request. Run test --confirm only after approval.".into());
    }
    let target = args.env_path.as_deref();
    let file = project::inspect(target)?;
    let agent = api::agent();
    let mut result = json!({"source":file.path,"status":"configured"});
    if let Some(key) = &file.key {
        api::check(&agent, key)?;
        match args.command {
            Command::Check => return Ok(result),
            Command::Test { .. } => return api::test(&agent, key),
            Command::Init { .. } => {}
        }
    } else {
        let Command::Init { device, reconciled } = args.command else {
            return Err("STORMEDO_TOKEN is missing. Run init.".into());
        };
        let pending = project::Pending::lock(reconciled)?;
        let access = oauth::approve(&agent, device)?;
        if project::inspect(target)? != file {
            return Err("Server configuration changed. Run init to check the current key.".into());
        }
        pending.start()?;
        let setup = api::provision(&agent, &access, pending.id).map_err(|_| pending.recovery())?;
        result["project_id"] = json!(setup.project_id);
        result["key_id"] = json!(setup.key_id);
        if !setup.key.is_some_and(|key| file.install(&key).is_ok()) {
            result["status"] = json!("recovery_required");
            result["revoked"] = json!(setup.revoked);
            result["instruction"] = json!(pending.recovery());
            return Ok(result);
        }
        pending.clear()?;
        result["status"] = json!("installed");
    }
    result["instruction"] = json!(HANDOFF);
    result["manage_keys"] = json!(KEYS);
    Ok(result)
}

fn main() -> ExitCode {
    let args = match Args::try_parse() {
        Ok(args) => args,
        Err(err) if !err.use_stderr() => {
            print!("{err}");
            return ExitCode::SUCCESS;
        }
        Err(_) => {
            println!(
                "{}",
                json!({"status":"error","instruction":"Check arguments with stormedo --help."})
            );
            return ExitCode::FAILURE;
        }
    };
    let report =
        run(args).unwrap_or_else(|message| json!({"status":"error","instruction":message}));
    println!("{report}");
    match report["status"].as_str() {
        Some("installed" | "configured" | "succeeded") => ExitCode::SUCCESS,
        _ => ExitCode::FAILURE,
    }
}
