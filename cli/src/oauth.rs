use crate::{API, DASHBOARD, Result, api};
use base64::{Engine, engine::general_purpose::URL_SAFE_NO_PAD};
use serde_json::{Value, json};
use sha2::{Digest, Sha256};
use std::{
    env,
    io::{Read, Write},
    net::{TcpListener, TcpStream},
    process::{Command, Stdio},
    thread::sleep,
    time::{Duration, Instant},
};
use ureq::Agent;
use url::Url;

const CLIENT: &str = "stormedo-cli";
const SCOPE: &str = "stormedo:setup";
const RESOURCE: &str = "https://api.stormedo.com/cli/setup";
const DENIED: &str = "Setup approval failed or expired. Restart sign-in.";
const BROWSER: &str = "Cannot open local approval. Try init --device.";

pub fn approve(agent: &Agent, device: bool) -> Result<String> {
    let headless = cfg!(target_os = "linux")
        && env::var_os("DISPLAY").is_none()
        && env::var_os("WAYLAND_DISPLAY").is_none();
    if device
        || headless
        || env::var_os("SSH_CONNECTION").is_some()
        || env::var_os("WSL_DISTRO_NAME").is_some()
    {
        device_approval(agent)
    } else {
        browser(agent)
    }
}

fn form(agent: &Agent, path: &str, fields: &[(&str, &str)]) -> Result<Value> {
    let reply = agent
        .post(format!("{API}/oauth/{path}"))
        .send_form(
            [("client_id", CLIENT)]
                .into_iter()
                .chain(fields.iter().copied()),
        )
        .map_err(|_| DENIED)?;
    let status = reply.status();
    let data = api::read(reply).map_err(|_| DENIED)?;
    if status.as_u16() != 200 && !(status.as_u16() == 400 && data["error"].is_string()) {
        return Err(DENIED.into());
    }
    Ok(data)
}

fn token(data: Value) -> Result<String> {
    let access = data["access_token"].as_str().ok_or(DENIED)?;
    if !data["error"].is_null()
        || data["scope"] != SCOPE
        || data["token_type"] != "Bearer"
        || !access.strip_prefix("sm_at_").is_some_and(|s| {
            s.len() == 43
                && s.bytes()
                    .all(|b| b.is_ascii_alphanumeric() || b == b'-' || b == b'_')
        })
    {
        return Err(DENIED.into());
    }
    Ok(access.to_owned())
}

fn device_approval(agent: &Agent) -> Result<String> {
    let data = form(
        agent,
        "device_authorization",
        &[("scope", SCOPE), ("resource", RESOURCE)],
    )?;
    let code = data["device_code"].as_str().ok_or(DENIED)?;
    let user = data["user_code"].as_str().ok_or(DENIED)?;
    let uri = format!("{DASHBOARD}/oauth/device");
    if data["verification_uri"] != uri
        || !(6..=16).contains(&user.len())
        || !user
            .bytes()
            .all(|b| b.is_ascii_uppercase() || b.is_ascii_digit() || b == b'-')
    {
        return Err(DENIED.into());
    }
    let mut interval = data["interval"].as_u64().ok_or(DENIED)?.clamp(5, 300);
    let deadline =
        Instant::now() + Duration::from_secs(data["expires_in"].as_u64().ok_or(DENIED)?.min(300));
    println!(
        "{}",
        json!({"status":"approval_required","verification_uri":uri,"user_code":user,
        "instruction":"Show the developer this URL and code. Ask them to verify the code and approve their project in the browser."})
    );
    while Instant::now() + Duration::from_secs(interval) < deadline {
        sleep(Duration::from_secs(interval));
        let reply = form(
            agent,
            "token",
            &[
                ("grant_type", "urn:ietf:params:oauth:grant-type:device_code"),
                ("device_code", code),
            ],
        )?;
        match reply["error"].as_str() {
            Some("authorization_pending") => continue,
            Some("slow_down") => interval += 5,
            _ => return token(reply),
        }
    }
    Err("The device code expired. Restart sign-in.".into())
}

fn random() -> Result<String> {
    let mut bytes = [0; 32];
    getrandom::fill(&mut bytes).map_err(|_| "System randomness is unavailable.")?;
    Ok(URL_SAFE_NO_PAD.encode(bytes))
}

fn browser(agent: &Agent) -> Result<String> {
    let verifier = random()?;
    let state = random()?;
    let challenge = URL_SAFE_NO_PAD.encode(Sha256::digest(verifier.as_bytes()));
    let listener = TcpListener::bind("127.0.0.1:0").map_err(|_| BROWSER)?;
    listener.set_nonblocking(true).map_err(|_| BROWSER)?;
    let host = listener.local_addr().map_err(|_| BROWSER)?.to_string();
    let redirect = format!("http://{host}/callback");
    let mut url = Url::parse(&format!("{API}/oauth/authorize")).map_err(|_| BROWSER)?;
    url.query_pairs_mut().extend_pairs([
        ("response_type", "code"),
        ("client_id", CLIENT),
        ("resource", RESOURCE),
        ("scope", SCOPE),
        ("state", &state),
        ("redirect_uri", &redirect),
        ("code_challenge_method", "S256"),
        ("code_challenge", &challenge),
    ]);
    println!(
        "{}",
        json!({"status":"approval_required","instruction":"Approve setup in the browser. If the browser is unreachable, cancel and run init --device."})
    );
    #[cfg(windows)]
    let mut opener = {
        let mut c = Command::new("rundll32.exe");
        c.arg("url.dll,FileProtocolHandler");
        c
    };
    #[cfg(not(windows))]
    let mut opener = Command::new(if cfg!(target_os = "macos") {
        "open"
    } else {
        "xdg-open"
    });
    let mut child = opener
        .arg(url.as_str())
        .stdin(Stdio::null())
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .spawn()
        .map_err(|_| BROWSER)?;
    let deadline = Instant::now() + Duration::from_secs(600);
    let code = loop {
        if Instant::now() >= deadline {
            return Err("Approval timed out. Try init --device.".into());
        }
        if child
            .try_wait()
            .map_err(|_| BROWSER)?
            .is_some_and(|s| !s.success())
        {
            return Err(BROWSER.into());
        }
        let (mut stream, _) = match listener.accept() {
            Ok(pair) => pair,
            Err(e) if e.kind() == std::io::ErrorKind::WouldBlock => {
                sleep(Duration::from_millis(50));
                continue;
            }
            Err(_) => return Err(BROWSER.into()),
        };
        let callback = read_callback(&mut stream, &host, &state);
        let (status, text) = if callback.is_some() {
            (
                "200 OK",
                "Return to your terminal to finish Stormedo setup.",
            )
        } else {
            ("400 Bad Request", "Invalid callback.")
        };
        let _ = write!(
            stream,
            "HTTP/1.1 {status}\r\nContent-Type: text/plain\r\nCache-Control: no-store\r\nReferrer-Policy: no-referrer\r\nConnection: close\r\n\r\n{text}"
        );
        if let Some(response) = callback {
            break response?;
        }
    };
    drop(listener);
    token(form(
        agent,
        "token",
        &[
            ("grant_type", "authorization_code"),
            ("code", &code),
            ("code_verifier", &verifier),
            ("redirect_uri", &redirect),
            ("resource", RESOURCE),
        ],
    )?)
}

fn read_callback(stream: &mut TcpStream, host: &str, state: &str) -> Option<Result<String>> {
    let mut buffer = [0; 8192];
    let mut used = 0;
    let deadline = Instant::now() + Duration::from_secs(2);
    loop {
        stream
            .set_read_timeout(Some(deadline.checked_duration_since(Instant::now())?))
            .ok()?;
        let count = stream.read(&mut buffer[used..]).ok()?;
        if count == 0 {
            return None;
        }
        used += count;
        let mut headers = [httparse::EMPTY_HEADER; 48];
        let mut request = httparse::Request::new(&mut headers);
        if request.parse(&buffer[..used]).ok()?.is_complete() {
            return callback(&request, host, state);
        }
    }
}

fn callback(
    request: &httparse::Request<'_, '_>,
    host: &str,
    state: &str,
) -> Option<Result<String>> {
    let mut hosts = request
        .headers
        .iter()
        .filter(|h| h.name.eq_ignore_ascii_case("host"));
    if request.method != Some("GET")
        || hosts.next()?.value != host.as_bytes()
        || hosts.next().is_some()
    {
        return None;
    }
    let query = request.path?.strip_prefix("/callback?")?;
    let mut params = std::collections::HashMap::new();
    for (k, v) in url::form_urlencoded::parse(query.as_bytes()) {
        if params.insert(k, v).is_some() {
            return None;
        }
    }
    if params.get("state")? != state || params.get("iss")? != API {
        return None;
    }
    if params.contains_key("error") {
        return Some(Err(DENIED.into()));
    }
    Some(
        params
            .get("code")
            .filter(|s| !s.is_empty())
            .map(|s| s.to_string())
            .ok_or_else(|| DENIED.into()),
    )
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn callback_rejects_misdirected_and_ambiguous_replies() {
        let host = "127.0.0.1:41111";
        let query = format!("state=ours&iss={API}&code=abc");
        let check = |target: &str, query: &str| {
            let raw = format!("GET /callback?{query} HTTP/1.1\r\nHost: {target}\r\n\r\n");
            let mut headers = [httparse::EMPTY_HEADER; 5];
            let mut req = httparse::Request::new(&mut headers);
            assert!(req.parse(raw.as_bytes()).unwrap().is_complete());
            callback(&req, host, "ours")
        };
        assert_eq!(check(host, &query), Some(Ok("abc".into())));
        assert!(check("localhost:41111", &query).is_none());
        assert!(check(host, &query.replace("ours", "other")).is_none());
        assert!(check(host, &query.replace(API, "https://example.test")).is_none());
        assert!(check(host, &format!("{query}&code=other")).is_none());
        assert!(
            check(host, &format!("{query}&error=access_denied"))
                .unwrap()
                .is_err()
        );
    }
}
