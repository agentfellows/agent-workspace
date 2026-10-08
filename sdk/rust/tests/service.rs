//! Contract tests: this client against the real `aw serve`, built from this
//! repository and run with `--sandbox none`, a stand-in for the harness, and
//! a stand-in for the model provider.

use std::io::{BufRead, BufReader, Read, Write};
use std::net::TcpListener;
use std::path::{Path, PathBuf};
use std::process::{Child, Command, Stdio};
use std::sync::OnceLock;
use std::time::{Duration, Instant};

use agent_workspace::{Client, CreateSessionRequest, Error, code, outcome};

const MANIFEST: &str = "version: 1\nname: api\nduration: 1m\nbudget: {cost_usd: 1}\n";

/// A stand-in for headless Claude Code, as the Go tests use: it echoes its
/// prompt, makes one model call, and sleeps if asked so it can be revoked.
const FAKE_HARNESS: &str = r#"#!/bin/sh
prompt=$(cat)
echo "got: $prompt"
curl -sf -X POST "$ANTHROPIC_BASE_URL/v1/messages" \
  -H "x-api-key: $ANTHROPIC_API_KEY" -d '{"model":"claude-haiku-4-5"}' >/dev/null || exit 1
case "$prompt" in *sleep*) sleep 30 ;; esac
"#;

/// Builds `aw` once for all the tests in this file.
fn aw_binary() -> &'static Path {
    static AW: OnceLock<PathBuf> = OnceLock::new();
    AW.get_or_init(|| {
        let repo = Path::new(env!("CARGO_MANIFEST_DIR")).join("../..");
        let out = std::env::temp_dir().join(format!("aw-rust-sdk-test-{}", std::process::id()));
        let status = Command::new("go")
            .args(["build", "-o"])
            .arg(&out)
            .arg("./cmd/aw")
            .current_dir(&repo)
            .status()
            .expect("go must be installed to build aw");
        assert!(status.success(), "go build ./cmd/aw failed");
        out
    })
}

/// A free port on this machine.
fn free_port() -> u16 {
    TcpListener::bind("127.0.0.1:0")
        .unwrap()
        .local_addr()
        .unwrap()
        .port()
}

/// A stand-in for the model provider: answers every request with one reply's usage.
fn fake_upstream() -> u16 {
    let listener = TcpListener::bind("127.0.0.1:0").unwrap();
    let port = listener.local_addr().unwrap().port();
    std::thread::spawn(move || {
        for stream in listener.incoming() {
            let Ok(mut stream) = stream else { continue };
            std::thread::spawn(move || {
                let mut reader = BufReader::new(stream.try_clone().unwrap());
                let mut length = 0;
                loop {
                    let mut line = String::new();
                    if reader.read_line(&mut line).unwrap_or(0) == 0 || line == "\r\n" {
                        break;
                    }
                    if let Some(v) = line.to_ascii_lowercase().strip_prefix("content-length:") {
                        length = v.trim().parse().unwrap_or(0);
                    }
                }
                let mut body = vec![0; length];
                let _ = reader.read_exact(&mut body);
                let reply = r#"{"model":"claude-haiku-4-5","usage":{"input_tokens":1000,"output_tokens":500}}"#;
                let _ = write!(
                    stream,
                    "HTTP/1.1 200 OK\r\nContent-Type: application/json\r\nContent-Length: {}\r\nConnection: close\r\n\r\n{reply}",
                    reply.len()
                );
            });
        }
    });
    port
}

/// A running `aw serve`, stopped when dropped.
struct Service {
    child: Child,
    client: Client,
    url: String,
    _dir: TempDir,
}

impl Drop for Service {
    fn drop(&mut self) {
        let _ = self.child.kill();
        let _ = self.child.wait();
    }
}

/// A directory removed when dropped.
struct TempDir(PathBuf);

impl Drop for TempDir {
    fn drop(&mut self) {
        let _ = std::fs::remove_dir_all(&self.0);
    }
}

async fn service() -> Service {
    let dir = std::env::temp_dir().join(format!(
        "aw-rust-sdk-{}-{}",
        std::process::id(),
        free_port()
    ));
    let bin = dir.join("bin");
    std::fs::create_dir_all(&bin).unwrap();
    let harness = bin.join("claude");
    std::fs::write(&harness, FAKE_HARNESS).unwrap();
    use std::os::unix::fs::PermissionsExt;
    std::fs::set_permissions(&harness, std::fs::Permissions::from_mode(0o755)).unwrap();

    let port = free_port();
    let url = format!("http://127.0.0.1:{port}");
    let path = format!(
        "{}:{}",
        bin.display(),
        std::env::var("PATH").unwrap_or_default()
    );
    let child = Command::new(aw_binary())
        .args([
            "serve",
            "--sandbox",
            "none",
            "--addr",
            &format!("127.0.0.1:{port}"),
        ])
        .arg("--upstream")
        .arg(format!("http://127.0.0.1:{}", fake_upstream()))
        .env("AW_HOME", dir.join("home"))
        .env("AW_API_KEY", "test-key")
        .env("AW_UPSTREAM_API_KEY", "sk-test")
        .env("PATH", path)
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .spawn()
        .expect("start aw serve");
    let client = Client::new(&url, "test-key");
    let deadline = Instant::now() + Duration::from_secs(20);
    while client.sessions().await.is_err() {
        assert!(Instant::now() < deadline, "aw serve did not start");
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    Service {
        child,
        client,
        url,
        _dir: TempDir(dir),
    }
}

fn request(prompt: &str) -> CreateSessionRequest {
    CreateSessionRequest {
        manifest: MANIFEST.into(),
        prompt: prompt.into(),
        ..Default::default()
    }
}

#[tokio::test(flavor = "multi_thread")]
async fn a_session_runs_and_its_record_and_output_are_read() {
    let svc = service().await;
    let c = &svc.client;
    let s = c.create_session(&request("hello")).await.unwrap();
    assert!(!s.id.is_empty() && !s.replayed, "{s:?}");

    let mut events = c.follow(&s.id, 0).await.unwrap();
    let mut kinds = Vec::new();
    let mut last = 0;
    while let Some(event) = events.next().await {
        let event = event.unwrap();
        assert_eq!(event.seq, last + 1, "events in order");
        last = event.seq;
        kinds.push(event.kind);
    }
    for want in [
        "session.created",
        "harness.started",
        "budget.consumed",
        "session.ended",
    ] {
        assert!(kinds.iter().any(|k| k == want), "missing {want}: {kinds:?}");
    }

    let ended = c.wait(&s.id).await.unwrap();
    assert_eq!(ended.outcome, outcome::COMPLETED);
    assert_eq!(ended.harness_exit_code, Some(0));
    assert_eq!(ended.totals.tokens, 1500);
    assert_eq!(
        String::from_utf8(c.output(&s.id).await.unwrap())
            .unwrap()
            .trim(),
        "got: hello"
    );

    let page = c.events(&s.id, 1).await.unwrap();
    assert_eq!(page.events.len() as i64, last - 1);
    assert_eq!(page.next, last);
    let sessions = c.sessions().await.unwrap();
    assert_eq!(sessions.len(), 1);
}

#[tokio::test(flavor = "multi_thread")]
async fn an_idempotency_key_returns_the_same_session() {
    let svc = service().await;
    let c = &svc.client;
    let mut req = request("hello");
    req.idempotency_key = Some("job-4711".into());
    let first = c.create_session(&req).await.unwrap();
    let again = c.create_session(&req).await.unwrap();
    assert_eq!(again.id, first.id);
    assert!(!first.replayed && again.replayed);

    req.prompt = "something else".into();
    let err = c.create_session(&req).await.expect_err("a reused key");
    assert_eq!(err.code(), Some(code::IDEMPOTENCY_KEY_REUSED), "{err}");

    req.idempotency_key = Some("job\u{1}".into());
    assert!(matches!(
        c.create_session(&req).await,
        Err(Error::Invalid(_))
    ));
}

#[tokio::test(flavor = "multi_thread")]
async fn a_revoked_session_ends_revoked() {
    let svc = service().await;
    let c = &svc.client;
    let s = c.create_session(&request("please sleep")).await.unwrap();
    let deadline = Instant::now() + Duration::from_secs(20);
    while c.session(&s.id).await.unwrap().status != agent_workspace::status::RUNNING {
        assert!(Instant::now() < deadline, "the session never ran");
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    c.revoke(&s.id).await.unwrap();
    let ended = c.wait(&s.id).await.unwrap();
    assert_eq!(ended.outcome, outcome::REVOKED);
}

#[tokio::test(flavor = "multi_thread")]
async fn errors_carry_the_services_code() {
    let svc = service().await;
    let err = svc
        .client
        .session("no-such-session")
        .await
        .expect_err("missing");
    assert!(err.is_not_found(), "{err}");

    let stranger = Client::new(&svc.url, "wrong-key");
    let err = stranger.sessions().await.expect_err("a wrong key");
    assert_eq!(err.code(), Some(code::UNAUTHORIZED), "{err}");

    let check = svc
        .client
        .validate_manifest("version: 1\nname: ''\n")
        .await
        .unwrap();
    assert!(!check.ok && !check.errors.is_empty(), "{check:?}");
    assert!(svc.client.validate_manifest(MANIFEST).await.unwrap().ok);
}
