use crate::{API, Result};
use serde_json::{Value, json};
use std::{
    thread::sleep,
    time::{Duration, Instant},
};
use ureq::{Agent, Body, http::Response};
use uuid::Uuid;

const UNAVAILABLE: &str =
    "Stormedo could not confirm the request. Check your connection and try again.";
const DASHBOARD: &str = "https://app.stormedo.com/dashboard/requests";

pub fn agent() -> Agent {
    Agent::config_builder()
        .max_redirects(0)
        .http_status_as_error(false)
        .timeout_global(Some(Duration::from_secs(15)))
        .build()
        .into()
}

pub fn read(mut response: Response<Body>) -> Result<Value> {
    let body = response
        .body_mut()
        .with_config()
        .limit(2 * 1024 * 1024)
        .read_to_vec()
        .map_err(|_| UNAVAILABLE)?;
    serde_json::from_slice(&body).map_err(|_| UNAVAILABLE.into())
}

fn id(s: &str, prefix: &str) -> bool {
    s.strip_prefix(prefix).is_some_and(|tail| {
        (1..=32).contains(&tail.len()) && tail.bytes().all(|b| b.is_ascii_alphanumeric())
    })
}

fn valid_key(key: &str) -> bool {
    key.rsplit_once('_').is_some_and(|(label, secret)| {
        id(label, "sm_key_")
            && secret.len() == 64
            && secret
                .bytes()
                .all(|b| b.is_ascii_hexdigit() && !b.is_ascii_uppercase())
    })
}

pub fn check(agent: &Agent, key: &str) -> Result<()> {
    if !valid_key(key) {
        return Err("Existing STORMEDO_TOKEN looks invalid. Check server configuration.".into());
    }
    let reply = agent
        .get(format!("{API}/requests?limit=1"))
        .header("Authorization", format!("Bearer {key}"))
        .call()
        .map_err(|_| UNAVAILABLE)?;
    match reply.status().as_u16() {
        200 => Ok(()),
        401 | 403 => {
            Err("Stormedo rejected STORMEDO_TOKEN. Verify the existing key in API keys.".into())
        }
        _ => Err("Credential check unavailable. Retry later. No replacement was requested.".into()),
    }
}

// Only the two idempotent operations use retries. Never retry an OAuth exchange.
fn submit(
    agent: &Agent,
    url: &str,
    token: &str,
    body: Value,
    delivery_id: Option<Uuid>,
) -> Result<(u16, Value)> {
    let payload = body.to_string();
    for attempt in 0..3 {
        sleep(Duration::from_millis(500 * attempt));
        let mut request = agent
            .post(url)
            .header("Authorization", format!("Bearer {token}"))
            .header("Content-Type", "application/json");
        if let Some(id) = delivery_id {
            request = request.header("Idempotency-Key", id.to_string());
        }
        let Ok(response) = request.send(payload.as_bytes()) else {
            continue;
        };
        let status = response.status();
        if status.is_server_error() {
            continue;
        }
        if !status.is_success() {
            break;
        }
        if let Ok(mut value) = read(response) {
            return Ok((status.as_u16(), value["data"].take()));
        }
    }
    Err(UNAVAILABLE.into())
}

pub struct Setup {
    pub project_id: String,
    pub key_id: String,
    pub key: Option<String>,
    pub revoked: bool,
}

pub fn provision(agent: &Agent, access: &str, operation: Uuid) -> Result<Setup> {
    let (status, data) = submit(
        agent,
        &format!("{API}/cli/setup"),
        access,
        json!({"operation_id":operation.to_string()}),
        None,
    )?;
    parse_setup(status, &data)
}

fn parse_setup(status: u16, data: &Value) -> Result<Setup> {
    let project_id = data["project_id"]
        .as_str()
        .filter(|v| id(v, "prj_"))
        .ok_or(UNAVAILABLE)?;
    let key_id = data["id"]
        .as_str()
        .filter(|v| id(v, "key_"))
        .ok_or(UNAVAILABLE)?;
    let revoked = data["revoked"].as_bool().ok_or(UNAVAILABLE)?;
    let key = match status {
        200 => None,
        201 if !revoked => Some(
            data["key"]
                .as_str()
                .filter(|key| valid_key(key) && key.starts_with(&format!("sm_{key_id}_")))
                .ok_or(UNAVAILABLE)?
                .to_owned(),
        ),
        _ => return Err(UNAVAILABLE.into()),
    };
    Ok(Setup {
        project_id: project_id.into(),
        key_id: key_id.into(),
        revoked,
        key,
    })
}

pub fn test(agent: &Agent, key: &str) -> Result<Value> {
    let uncertain = format!(
        "Test submission could not be confirmed. Check {DASHBOARD} before sending another."
    );
    let (_, data) = submit(
        agent,
        &format!("{API}/send?url={API}/ping&max_attempts=4"),
        key,
        json!({"message":"Hello from Stormedo"}),
        Some(Uuid::new_v4()),
    )
    .map_err(|_| uncertain.clone())?;
    let request_id = data["id"]
        .as_str()
        .filter(|v| id(v, "req_"))
        .ok_or(uncertain)?;
    let deadline = Instant::now() + Duration::from_secs(30);
    let mut result = json!({"request_id":request_id,"dashboard":DASHBOARD});
    while let Some(left) = deadline.checked_duration_since(Instant::now()) {
        let response = agent
            .get(format!("{API}/requests/{request_id}"))
            .header("Authorization", format!("Bearer {key}"))
            .config()
            .timeout_global(Some(left.min(Duration::from_secs(5))))
            .build()
            .call();
        if let Ok(reply) = response
            && reply.status().is_success()
            && let Ok(data) = read(reply)
            && let Some(status @ ("succeeded" | "failed" | "cancelled")) =
                data["data"]["status"].as_str()
        {
            result["status"] = json!(status);
            return Ok(result);
        }
        sleep(Duration::from_secs(1).min(deadline.saturating_duration_since(Instant::now())));
    }
    result["status"] = json!("timeout");
    result["instruction"] = json!("Check this request before sending another delivery.");
    Ok(result)
}

#[cfg(test)]
mod tests {
    use super::*;
    use std::{
        io::{BufRead, BufReader, Read, Write},
        net::TcpListener,
        thread,
    };

    #[test]
    fn only_a_new_matching_credential_can_be_installed() {
        let key = format!(
            "sm_key_abc_{}",
            hex::encode(getrandom::u64().unwrap().to_le_bytes()).repeat(4)
        );
        let mut data = json!({"id":"key_abc","project_id":"prj_demo","revoked":false,"key":key});
        assert_eq!(parse_setup(201, &data).unwrap().key, Some(key));
        assert!(parse_setup(200, &data).unwrap().key.is_none());
        data["revoked"] = json!(true);
        assert!(parse_setup(201, &data).is_err());
        data["revoked"] = json!(false);
        data["id"] = json!("key_xyz");
        assert!(parse_setup(201, &data).is_err());
    }

    #[test]
    fn retries_keep_credentials_body_and_idempotency_key() {
        let listener = TcpListener::bind("127.0.0.1:0").unwrap();
        let url = format!("http://{}/send", listener.local_addr().unwrap());
        let token = Uuid::new_v4().to_string();
        let id = Uuid::new_v4();
        let operation = Uuid::new_v4().to_string();
        let payload = json!({"operation_id":operation});
        let expected = payload.to_string();
        let auth = format!("authorization: Bearer {token}");
        let server = thread::spawn(move || {
            for code in [0, 503, 202] {
                let (mut stream, _) = listener.accept().unwrap();
                let mut reader = BufReader::new(&stream);
                let headers: Vec<_> = Read::by_ref(&mut reader)
                    .lines()
                    .map_while(std::result::Result::ok)
                    .take_while(|l| !l.is_empty())
                    .collect();
                assert!(headers.iter().any(|h| h.eq_ignore_ascii_case(&auth)));
                assert!(
                    headers
                        .iter()
                        .any(|h| h.eq_ignore_ascii_case(&format!("idempotency-key: {id}")))
                );
                let mut body = vec![0; expected.len()];
                reader.read_exact(&mut body).unwrap();
                assert_eq!(body, expected.as_bytes());
                if code != 0 {
                    let data = r#"{"data":{"id":"req_demo"}}"#;
                    write!(stream,"HTTP/1.1 {code} Response\r\nConnection: close\r\nContent-Length: {}\r\n\r\n{data}",data.len()).unwrap();
                }
            }
        });
        let (status, reply) = submit(&agent(), &url, &token, payload, Some(id)).unwrap();
        assert_eq!(status, 202);
        assert_eq!(reply["id"], "req_demo");
        server.join().unwrap();
    }
}
