//! The client: one method per call of the service API.

use std::time::Duration;

use reqwest::{Method, RequestBuilder, Response, StatusCode};
use serde::de::DeserializeOwned;

use crate::Error;
use crate::types::status;
use crate::types::{
    Capacity, CreateSessionRequest, CreateTurnRequest, ErrorBody, Event, EventPage, Session,
    SessionList, ShareToken, Upstream, UpstreamList, UsageReport, ValidateResult, Workspace,
    WorkspaceList,
};

/// The header that makes creating a session safe to repeat (RFC 0015).
const IDEMPOTENCY_KEY: &str = "Idempotency-Key";
/// The header the service sets when it answers a repeat.
const IDEMPOTENT_REPLAYED: &str = "Idempotent-Replayed";

/// A client for one Agent Workspace service. Cloning is cheap: clones share
/// one connection pool.
#[derive(Clone, Debug)]
pub struct Client {
    http: reqwest::Client,
    base_url: String,
    api_key: String,
}

impl Client {
    /// A client for the service at `base_url`, such as
    /// `http://127.0.0.1:7171`, using its API key.
    pub fn new(base_url: &str, api_key: &str) -> Client {
        Client::with_http(reqwest::Client::new(), base_url, api_key)
    }

    /// The one place a client is put together: the base URL loses its
    /// trailing slashes here.
    fn with_http(http: reqwest::Client, base_url: &str, api_key: &str) -> Client {
        Client {
            http,
            base_url: base_url.trim_end_matches('/').to_string(),
            api_key: api_key.to_string(),
        }
    }

    /// A client that trusts the certificate authority in `pem` as well as
    /// the public ones: for a service whose certificate was made inside a
    /// cluster, which no public authority signs (RFC 0025). Refuses `pem`
    /// when it holds no certificate.
    pub fn with_root_certificate(
        base_url: &str,
        api_key: &str,
        pem: &[u8],
    ) -> Result<Client, Error> {
        // reqwest takes text with no certificate in it without a word, so
        // the PEM header is looked for first.
        let has_certificate = pem
            .windows(b"-----BEGIN CERTIFICATE-----".len())
            .any(|w| w == b"-----BEGIN CERTIFICATE-----");
        if !has_certificate {
            return Err(Error::Invalid(
                "the root certificate holds no PEM certificate".into(),
            ));
        }
        let root = reqwest::Certificate::from_pem(pem)
            .map_err(|e| Error::Invalid(format!("the root certificate: {e}")))?;
        let http = reqwest::Client::builder()
            .add_root_certificate(root)
            .build()
            .map_err(Error::Http)?;
        Ok(Client::with_http(http, base_url, api_key))
    }

    /// Checks a manifest, listing every problem at once.
    pub async fn validate_manifest(&self, manifest: &str) -> Result<ValidateResult, Error> {
        let body = serde_json::json!({ "manifest": manifest });
        let req = self
            .request(Method::POST, "/v1/manifests/validate")
            .json(&body);
        json(send(req).await?).await
    }

    /// Starts a headless session. With an idempotency key, a repeat of the
    /// same request returns the session the first one created, with
    /// `replayed` set, instead of starting another.
    pub async fn create_session(&self, req: &CreateSessionRequest) -> Result<Session, Error> {
        let builder = self.request(Method::POST, "/v1/sessions").json(req);
        send_for_session(builder, req.idempotency_key.as_deref()).await
    }

    /// A session's current state.
    pub async fn session(&self, id: &str) -> Result<Session, Error> {
        let path = format!("/v1/sessions/{}", escape(id));
        json(send(self.request(Method::GET, &path)).await?).await
    }

    /// Every session, newest first.
    pub async fn sessions(&self) -> Result<Vec<Session>, Error> {
        let list: SessionList =
            json(send(self.request(Method::GET, "/v1/sessions")).await?).await?;
        Ok(list.sessions)
    }

    /// A page of a session's events with `seq` greater than `after`.
    pub async fn events(&self, id: &str, after: i64) -> Result<EventPage, Error> {
        let path = format!("/v1/sessions/{}/events?after={after}", escape(id));
        json(send(self.request(Method::GET, &path)).await?).await
    }

    /// What the harness printed to standard output. It is the agent's own
    /// account, not evidence: only the events are written by trusted
    /// components.
    pub async fn output(&self, id: &str) -> Result<Vec<u8>, Error> {
        let path = format!("/v1/sessions/{}/output", escape(id));
        let resp = send(self.request(Method::GET, &path)).await?;
        Ok(resp.bytes().await?.to_vec())
    }

    /// Streams what the harness prints, as it prints it, until the session
    /// has finished. Like [`Client::output`], the agent's own account.
    pub async fn follow_output(&self, id: &str) -> Result<OutputStream, Error> {
        let path = format!("/v1/sessions/{}/output?follow=1", escape(id));
        Ok(OutputStream {
            resp: send(self.request(Method::GET, &path)).await?,
        })
    }

    /// Stops a session. It ends with outcome revoked; [`Client::wait`] to
    /// see it end.
    pub async fn revoke(&self, id: &str) -> Result<(), Error> {
        let path = format!("/v1/sessions/{}/revoke", escape(id));
        send(self.request(Method::POST, &path)).await?;
        Ok(())
    }

    /// Makes a link that lets one participant type in a shared session
    /// (RFC 0005). It works once, within 15 minutes; the browser that opened
    /// it can then reconnect until the session ends.
    pub async fn create_join_token(&self, id: &str) -> Result<ShareToken, Error> {
        let path = format!("/v1/sessions/{}/join-tokens", escape(id));
        json(send(self.request(Method::POST, &path)).await?).await
    }

    /// Makes a link to watch a shared session without being able to type. It
    /// works for anyone who has it, for an hour.
    pub async fn create_observer_token(&self, id: &str) -> Result<ShareToken, Error> {
        let path = format!("/v1/sessions/{}/observer-tokens", escape(id));
        json(send(self.request(Method::POST, &path)).await?).await
    }

    /// A shared session's terminal as an asciicast v2 file. Like
    /// [`Client::output`], the agent's own account, not evidence.
    pub async fn recording(&self, id: &str) -> Result<Vec<u8>, Error> {
        let path = format!("/v1/sessions/{}/recording", escape(id));
        let resp = send(self.request(Method::GET, &path)).await?;
        Ok(resp.bytes().await?.to_vec())
    }

    /// The named workspaces.
    pub async fn workspaces(&self) -> Result<Vec<Workspace>, Error> {
        let list: WorkspaceList =
            json(send(self.request(Method::GET, "/v1/workspaces")).await?).await?;
        Ok(list.workspaces)
    }

    /// Deletes a named workspace and its files for good. One that a session
    /// holds, an idle warm one included, is refused with
    /// [`code::CONFLICT`](crate::code::CONFLICT): end the session first.
    pub async fn delete_workspace(&self, name: &str) -> Result<(), Error> {
        let path = format!("/v1/workspaces/{}", escape(name));
        send(self.request(Method::DELETE, &path)).await?;
        Ok(())
    }

    /// The upstream profiles a session may name, and whether each has its
    /// key (RFC 0010).
    pub async fn upstreams(&self) -> Result<Vec<Upstream>, Error> {
        let list: UpstreamList =
            json(send(self.request(Method::GET, "/v1/upstreams")).await?).await?;
        Ok(list.upstreams)
    }

    /// Adds up what sessions used (RFC 0036). `from` is the first day and `to`
    /// the day after the last, such as `2026-12-31`; without them it is this
    /// month. `group_by` is `day`, `model`, `app` or `label:NAME`.
    pub async fn usage(
        &self,
        from: Option<&str>,
        to: Option<&str>,
        group_by: Option<&str>,
    ) -> Result<UsageReport, Error> {
        // A `None` is left out of the query.
        let query = [("from", from), ("to", to), ("group_by", group_by)];
        json(send(self.request(Method::GET, "/v1/usage").query(&query)).await?).await
    }

    /// How much room the service has (RFC 0035).
    pub async fn capacity(&self) -> Result<Capacity, Error> {
        json(send(self.request(Method::GET, "/v1/capacity")).await?).await
    }

    /// Has the service take no new sessions, or take them again. Those it has
    /// go on. It is forgotten when the service restarts.
    pub async fn set_draining(&self, draining: bool) -> Result<Capacity, Error> {
        let body = serde_json::json!({ "draining": draining });
        json(send(self.request(Method::PUT, "/v1/capacity").json(&body)).await?).await
    }

    /// Follows a session's events as they are written, starting after
    /// `after` (0 for all of them). The stream ends when the session has
    /// ended and every event has been sent.
    ///
    /// ```no_run
    /// # async fn example(client: agent_workspace::Client) -> Result<(), agent_workspace::Error> {
    /// let mut events = client.follow("session-id", 0).await?;
    /// while let Some(event) = events.next().await {
    ///     println!("{}", event?.kind);
    /// }
    /// # Ok(()) }
    /// ```
    pub async fn follow(&self, id: &str, after: i64) -> Result<EventStream, Error> {
        let path = format!("/v1/sessions/{}/events?follow=1&after={after}", escape(id));
        self.open_event_stream(&path).await
    }

    /// Gives an idle warm session its next turn (RFC 0032) and returns the
    /// session running it. With an idempotency key, a repeated request
    /// returns the session with the turn the first one started, `replayed`
    /// set. [`Client::wait_turn`] to see the turn through.
    pub async fn create_turn(&self, id: &str, req: &CreateTurnRequest) -> Result<Session, Error> {
        let path = format!("/v1/sessions/{}/turns", escape(id));
        let builder = self.request(Method::POST, &path).json(req);
        send_for_session(builder, req.idempotency_key.as_deref()).await
    }

    /// Ends an idle warm session (RFC 0032). It ends with outcome
    /// `idle_ended`; [`Client::wait`] to see it end. A running session is
    /// revoked instead.
    pub async fn end_session(&self, id: &str) -> Result<(), Error> {
        let path = format!("/v1/sessions/{}/end", escape(id));
        send(self.request(Method::POST, &path)).await?;
        Ok(())
    }

    /// What the harness printed in one turn of a warm session, the first
    /// turn being 1 (RFC 0032). The agent's own account, as
    /// [`Client::output`] is.
    pub async fn turn_output(&self, id: &str, turn: i64) -> Result<Vec<u8>, Error> {
        let path = format!("/v1/sessions/{}/output?turn={turn}", escape(id));
        let resp = send(self.request(Method::GET, &path)).await?;
        Ok(resp.bytes().await?.to_vec())
    }

    /// Follows one turn's events, starting after `after`. The stream ends
    /// when the session is idle after the turn, or has ended (RFC 0032).
    pub async fn follow_turn(&self, id: &str, turn: i64, after: i64) -> Result<EventStream, Error> {
        let path = format!(
            "/v1/sessions/{}/events?follow=1&turn={turn}&after={after}",
            escape(id)
        );
        self.open_event_stream(&path).await
    }

    /// Follows one turn until it has ended, and returns the session then:
    /// idle and waiting for the next turn, or ended (RFC 0032).
    pub async fn wait_turn(&self, id: &str, turn: i64) -> Result<Session, Error> {
        let mut events = self.follow_turn(id, turn, 0).await?;
        while let Some(event) = events.next().await {
            event?;
        }
        loop {
            let session = self.session(id).await?;
            if session.ended() || session.status == status::IDLE && session.turns >= turn {
                return Ok(session);
            }
            tokio::time::sleep(Duration::from_millis(200)).await;
        }
    }

    /// Follows a session until it has ended, and returns its final state.
    pub async fn wait(&self, id: &str) -> Result<Session, Error> {
        let mut events = self.follow(id, 0).await?;
        while let Some(event) = events.next().await {
            event?;
        }
        // The stream ends after the last event, so the state is final by
        // then; a short retry covers a stream that was cut before the end.
        loop {
            let session = self.session(id).await?;
            if session.ended() {
                return Ok(session);
            }
            tokio::time::sleep(Duration::from_millis(500)).await;
        }
    }

    /// Opens the server-sent event stream at `path`.
    async fn open_event_stream(&self, path: &str) -> Result<EventStream, Error> {
        let req = self
            .request(Method::GET, path)
            .header("Accept", "text/event-stream");
        Ok(EventStream {
            resp: send(req).await?,
            pending: Vec::new(),
        })
    }

    fn request(&self, method: Method, path: &str) -> RequestBuilder {
        self.http
            .request(method, format!("{}{path}", self.base_url))
            .bearer_auth(&self.api_key)
    }
}

/// Sends a request that starts a session or a turn, with its idempotency
/// key if it has one, and reads the session it answers with, `replayed`
/// set from the response header.
async fn send_for_session(
    mut builder: RequestBuilder,
    key: Option<&str>,
) -> Result<Session, Error> {
    if let Some(key) = key {
        if !valid_idempotency_key(key) {
            return Err(Error::Invalid(
                "an idempotency key must be 1 to 255 printable ASCII characters".into(),
            ));
        }
        builder = builder.header(IDEMPOTENCY_KEY, key);
    }
    let resp = send(builder).await?;
    let replayed = resp
        .headers()
        .get(IDEMPOTENT_REPLAYED)
        .is_some_and(|v| v == "true");
    let mut session: Session = json(resp).await?;
    session.replayed = replayed;
    Ok(session)
}

/// Sends a request, turning any answer that is not 2xx into [`Error::Api`].
async fn send(req: RequestBuilder) -> Result<Response, Error> {
    let resp = req.send().await?;
    let status = resp.status();
    if status.is_success() {
        return Ok(resp);
    }
    let text = resp.text().await.unwrap_or_default();
    let (code, message) = match serde_json::from_str::<ErrorBody>(&text) {
        Ok(body) => (body.error.code, body.error.message),
        Err(_) => (
            crate::code::INTERNAL.to_string(),
            status_text(status, &text),
        ),
    };
    Err(Error::Api {
        status: status.as_u16(),
        code,
        message,
    })
}

fn status_text(status: StatusCode, body: &str) -> String {
    let reason = status.canonical_reason().unwrap_or("");
    if body.trim().is_empty() {
        reason.to_string()
    } else {
        format!("{reason}: {}", body.trim())
    }
}

/// Reads an answer's JSON body.
async fn json<T: DeserializeOwned>(resp: Response) -> Result<T, Error> {
    let bytes = resp.bytes().await?;
    serde_json::from_slice(&bytes).map_err(|e| Error::Decode(e.to_string()))
}

/// A session's events as the service sends them, one at a time.
pub struct EventStream {
    resp: Response,
    /// Bytes received but not yet ended by a newline.
    pending: Vec<u8>,
}

impl EventStream {
    /// The next event, or `None` when the stream has ended.
    pub async fn next(&mut self) -> Option<Result<Event, Error>> {
        loop {
            // A complete line already received?
            if let Some(end) = self.pending.iter().position(|&b| b == b'\n') {
                let line: Vec<u8> = self.pending.drain(..=end).collect();
                let line = String::from_utf8_lossy(&line);
                // Server-sent events: only `data:` lines carry an event;
                // names, ids, comments and blank separators are skipped.
                if let Some(data) = line.trim_end().strip_prefix("data: ") {
                    return Some(
                        serde_json::from_str::<Event>(data)
                            .map_err(|e| Error::Decode(format!("a bad event in the stream: {e}"))),
                    );
                }
                continue;
            }
            match self.resp.chunk().await {
                Ok(Some(chunk)) => self.pending.extend_from_slice(&chunk),
                Ok(None) => return None,
                Err(e) => return Some(Err(Error::Http(e))),
            }
        }
    }
}

/// What a harness prints, as it prints it.
pub struct OutputStream {
    resp: Response,
}

impl OutputStream {
    /// The next piece of output, or `None` when the session has finished.
    pub async fn next(&mut self) -> Option<Result<Vec<u8>, Error>> {
        match self.resp.chunk().await {
            Ok(Some(chunk)) => Some(Ok(chunk.to_vec())),
            Ok(None) => None,
            Err(e) => Some(Err(Error::Http(e))),
        }
    }
}

/// Whether a key is 1 to 255 printable ASCII characters, as the service
/// requires.
fn valid_idempotency_key(key: &str) -> bool {
    (1..=255).contains(&key.len()) && key.bytes().all(|b| (0x20..=0x7e).contains(&b))
}

/// Escapes a path segment: everything but letters, digits and `-._~`.
fn escape(segment: &str) -> String {
    let mut out = String::new();
    for b in segment.bytes() {
        if b.is_ascii_alphanumeric() || b"-._~".contains(&b) {
            out.push(b as char);
        } else {
            out.push_str(&format!("%{b:02X}"));
        }
    }
    out
}

#[cfg(test)]
mod tests {
    use super::*;

    #[test]
    fn keys_are_checked_like_the_service_does() {
        assert!(valid_idempotency_key("job-4711/attempt-1"));
        assert!(!valid_idempotency_key(""));
        assert!(!valid_idempotency_key(&"k".repeat(256)));
        assert!(!valid_idempotency_key("job\u{1}"));
        assert!(!valid_idempotency_key("jöb"));
    }

    #[test]
    fn path_segments_are_escaped() {
        assert_eq!(escape("sess-01J9"), "sess-01J9");
        assert_eq!(escape("a/b c"), "a%2Fb%20c");
    }
}
