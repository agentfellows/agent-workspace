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

const MANIFEST: &str = "version: 1\nname: api\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\n";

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

    let used = c.usage(None, None, Some("day")).await.unwrap();
    assert_eq!(used.groups.len(), 1);
    assert_eq!(used.total.totals.tokens, 1500);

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
    req.labels.insert("run_id".into(), "run-81".into());
    let first = c.create_session(&req).await.unwrap();
    assert_eq!(first.labels, req.labels);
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
async fn a_draining_service_takes_no_new_sessions() {
    let svc = service().await;
    let c = &svc.client;
    assert_eq!(c.capacity().await.unwrap().slots, 0, "no limit was set");
    assert!(c.set_draining(true).await.unwrap().draining);
    let err = c
        .create_session(&request("hello"))
        .await
        .expect_err("a session while draining");
    assert_eq!(err.code(), Some(code::DRAINING), "{err}");
    assert!(!c.set_draining(false).await.unwrap().draining);
    c.create_session(&request("hello")).await.unwrap();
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

/// Runs `openssl` with `args` in `dir`.
fn openssl(dir: &Path, args: &[&str]) {
    let status = Command::new("openssl")
        .args(args)
        .current_dir(dir)
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .status()
        .expect("openssl must be installed to make certificates");
    assert!(status.success(), "openssl {args:?} failed");
}

/// A certificate authority, and a certificate for 127.0.0.1 it signs with
/// its key, made with `openssl` in `dir`, as a cluster makes them. Answers
/// the authority's certificate, the server's and its key.
fn certificates(dir: &Path) -> (PathBuf, PathBuf, PathBuf) {
    let ec = [
        "-newkey",
        "ec",
        "-pkeyopt",
        "ec_paramgen_curve:P-256",
        "-nodes",
    ];
    openssl(
        dir,
        &[
            &["req", "-x509"][..],
            &ec,
            &[
                "-days",
                "1",
                "-subj",
                "/CN=test authority",
                "-keyout",
                "ca.key",
                "-out",
                "ca.pem",
            ],
        ]
        .concat(),
    );
    openssl(
        dir,
        &[
            &["req"][..],
            &ec,
            &[
                "-subj",
                "/CN=127.0.0.1",
                "-keyout",
                "key.pem",
                "-out",
                "server.csr",
            ],
        ]
        .concat(),
    );
    std::fs::write(
        dir.join("server.ext"),
        "subjectAltName=IP:127.0.0.1\nbasicConstraints=CA:FALSE\nextendedKeyUsage=serverAuth\n",
    )
    .unwrap();
    openssl(
        dir,
        &[
            "x509",
            "-req",
            "-in",
            "server.csr",
            "-CA",
            "ca.pem",
            "-CAkey",
            "ca.key",
            "-CAcreateserial",
            "-days",
            "1",
            "-extfile",
            "server.ext",
            "-out",
            "cert.pem",
        ],
    );
    (
        dir.join("ca.pem"),
        dir.join("cert.pem"),
        dir.join("key.pem"),
    )
}

/// RFC 0025: `aw serve` with a certificate serves over HTTPS, and a client
/// reaches it once it trusts the authority that signed it, and not before.
#[tokio::test(flavor = "multi_thread")]
async fn a_service_over_tls_is_reached_with_its_root_certificate() {
    let dir = TempDir(std::env::temp_dir().join(format!(
        "aw-rust-sdk-tls-{}-{}",
        std::process::id(),
        free_port()
    )));
    std::fs::create_dir_all(&dir.0).unwrap();
    let (authority, cert, key) = certificates(&dir.0);
    let port = free_port();
    let mut child = Command::new(aw_binary())
        .args([
            "serve",
            "--sandbox",
            "none",
            "--addr",
            &format!("127.0.0.1:{port}"),
        ])
        .arg("--tls-cert")
        .arg(&cert)
        .arg("--tls-key")
        .arg(&key)
        .arg("--upstream")
        .arg(format!("http://127.0.0.1:{}", fake_upstream()))
        .env("AW_HOME", dir.0.join("home"))
        .env("AW_API_KEY", "test-key")
        .env("AW_UPSTREAM_API_KEY", "sk-test")
        .stdout(Stdio::null())
        .stderr(Stdio::null())
        .spawn()
        .expect("start aw serve");
    let url = format!("https://127.0.0.1:{port}");
    let pem = std::fs::read(&authority).unwrap();
    let trusted = Client::with_root_certificate(&url, "test-key", &pem).unwrap();
    let deadline = Instant::now() + Duration::from_secs(20);
    while trusted.sessions().await.is_err() {
        assert!(
            Instant::now() < deadline,
            "aw serve over TLS did not answer"
        );
        tokio::time::sleep(Duration::from_millis(100)).await;
    }
    // Without its authority, the certificate is refused.
    let err = Client::new(&url, "test-key").sessions().await.unwrap_err();
    assert!(matches!(err, Error::Http(_)), "{err:?}");
    // Something that is no certificate is refused before any request.
    assert!(matches!(
        Client::with_root_certificate(&url, "test-key", b"not a certificate"),
        Err(Error::Invalid(_))
    ));
    let _ = child.kill();
    let _ = child.wait();
}

/// RFC 0032: a warm session takes a second turn, refuses a turn that would
/// change its sandbox, is ended by its owner while idle, and takes no turn
/// once ended.
#[tokio::test(flavor = "multi_thread")]
async fn a_warm_session_takes_turns_until_its_owner_ends_it() {
    use agent_workspace::{CreateTurnRequest, reason, status};
    const WARM: &str = "version: 1\nname: warm\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\nwarm: {quiet: 5m}\n";
    let svc = service().await;
    let c = &svc.client;
    let s = c
        .create_session(&CreateSessionRequest {
            manifest: WARM.into(),
            prompt: "first".into(),
            ..Default::default()
        })
        .await
        .unwrap();
    let idle = c.wait_turn(&s.id, 1).await.unwrap();
    assert_eq!(idle.status, status::IDLE, "{idle:?}");
    assert_eq!(idle.turns, 1);
    assert!(idle.idle_until.is_some() && idle.life_ends_at.is_some());

    let mismatch = CreateTurnRequest {
        manifest: WARM.replace("name: warm", "name: warm\nnetwork: {egress: allow}"),
        prompt: "second".into(),
        ..Default::default()
    };
    let err = c
        .create_turn(&s.id, &mismatch)
        .await
        .expect_err("a turn changing the network");
    assert_eq!(err.code(), Some(code::TURN_MISMATCH), "{err}");

    let turn = CreateTurnRequest {
        manifest: WARM.replace("cost_usd: 1", "cost_usd: 2"),
        prompt: "second".into(),
        idempotency_key: Some("run-2".into()),
    };
    let running = c.create_turn(&s.id, &turn).await.unwrap();
    assert_eq!(running.turns, 2);
    let again = c.create_turn(&s.id, &turn).await.unwrap();
    assert!(again.replayed && again.turns == 2, "{again:?}");
    let idle = c.wait_turn(&s.id, 2).await.unwrap();
    assert_eq!(idle.status, status::IDLE);
    assert_eq!(
        String::from_utf8(c.turn_output(&s.id, 2).await.unwrap())
            .unwrap()
            .trim(),
        "got: second"
    );
    assert_eq!(
        String::from_utf8(c.turn_output(&s.id, 1).await.unwrap())
            .unwrap()
            .trim(),
        "got: first"
    );

    c.end_session(&s.id).await.unwrap();
    let ended = c.wait(&s.id).await.unwrap();
    assert_eq!(ended.outcome, outcome::IDLE_ENDED);
    assert_eq!(ended.reason, reason::END);
    assert_eq!(ended.totals.requests, 2);

    let err = c.create_turn(&s.id, &turn.clone()).await;
    // The repeat of a turn the session started is still answered with it;
    // a new one is refused.
    assert!(err.is_ok_and(|s| s.replayed));
    let fresh = CreateTurnRequest {
        idempotency_key: None,
        ..turn
    };
    let err = c
        .create_turn(&s.id, &fresh)
        .await
        .expect_err("a turn on an ended session");
    assert_eq!(err.code(), Some(code::CONFLICT), "{err}");
}

/// The stand-in service has no sandbox, so it refuses to share a session;
/// what is checked here is the requests and the errors. The Go tests in
/// internal/controlplane run a shared session through.
#[tokio::test(flavor = "multi_thread")]
async fn sharing_is_refused_without_a_sandbox_or_the_setting() {
    let s = service().await;
    let shared = CreateSessionRequest {
        manifest: format!("{MANIFEST}sharing: {{join: true}}\n"),
        ..Default::default()
    };
    let err = s.client.create_session(&shared).await.unwrap_err();
    assert!(err.to_string().contains("sandbox"), "{err}");

    let plain = CreateSessionRequest {
        manifest: MANIFEST.into(),
        prompt: "sleep".into(),
        ..Default::default()
    };
    let session = s.client.create_session(&plain).await.unwrap();
    for refused in [
        s.client.create_join_token(&session.id).await,
        s.client.create_observer_token(&session.id).await,
    ] {
        let err = refused.unwrap_err();
        assert!(err.to_string().contains("not shared"), "{err}");
    }
    s.client.revoke(&session.id).await.unwrap();
    let ended = s.client.wait(&session.id).await.unwrap();
    assert_eq!(ended.outcome, outcome::REVOKED);
    assert!(s.client.recording(&session.id).await.is_err());
}

#[tokio::test(flavor = "multi_thread")]
async fn a_named_workspace_is_kept_until_it_is_deleted() {
    const NAMED: &str = "version: 1\nname: notes\nduration: 1m\nagent: {harnesses: [claude-code]}\nbudget: {cost_usd: 1}\nworkspace: {name: notes}\n";
    let svc = service().await;
    let c = &svc.client;
    let request = |warm: &str| CreateSessionRequest {
        manifest: format!("{NAMED}{warm}"),
        prompt: "hello".into(),
        ..Default::default()
    };
    let s = c
        .create_session(&request("warm: {quiet: 5m}\n"))
        .await
        .unwrap();
    c.wait_turn(&s.id, 1).await.unwrap();
    let err = c
        .delete_workspace("notes")
        .await
        .expect_err("deleting what an idle session holds");
    assert_eq!(err.code(), Some(code::CONFLICT), "{err}");

    // The next session that needs it has the idle one give way, and is not
    // its first.
    let next = c.create_session(&request("")).await.unwrap();
    c.wait(&next.id).await.unwrap();
    let kept = c.workspaces().await.unwrap();
    assert_eq!(kept.len(), 1);
    assert_eq!((kept[0].sessions, kept[0].in_use), (2, false));

    c.delete_workspace("notes").await.unwrap();
    assert!(c.workspaces().await.unwrap().is_empty());
    let err = c
        .delete_workspace("notes")
        .await
        .expect_err("deleted twice");
    assert_eq!(err.code(), Some(code::NOT_FOUND), "{err}");
}
