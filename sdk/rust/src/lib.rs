//! Rust client for Agent Workspace's service API: run headless agent
//! sessions under a manifest's rules, follow their record as it is written,
//! read their output, and revoke them.
//!
//! ```no_run
//! # async fn example() -> Result<(), agent_workspace::Error> {
//! use agent_workspace::{Client, CreateSessionRequest};
//!
//! let client = Client::new("http://127.0.0.1:7171", "aw-key-...");
//! let session = client
//!     .create_session(&CreateSessionRequest {
//!         manifest: "version: 1\nname: summary\nduration: 5m\nagent: {harnesses: [opencode], model: claude-sonnet-5}\nbudget: {cost_usd: 1}\n".into(),
//!         prompt: "Summarise the open issues".into(),
//!         ..Default::default()
//!     })
//!     .await?;
//! let ended = client.wait(&session.id).await?; // until it ends
//! let output = client.output(&session.id).await?; // what the agent printed
//! # Ok(()) }
//! ```
//!
//! The API is described in the repository's `docs/service-api.md` and
//! `docs/rfcs/0004-platform-api-and-sdks.md`. This crate mirrors the Go SDK
//! in `sdk/go`.

mod client;
mod error;
mod types;
mod webhook;

pub use client::{Client, EventStream, OutputStream};
pub use error::Error;
pub use types::{
    Capacity, CreateSessionRequest, CreateTurnRequest, Event, EventPage, Session, ShareToken,
    Totals, Upstream, Usage, UsageReport, ValidateResult, WebhookMessage, Workspace, code, outcome,
    reason, status, webhook_type,
};
pub use webhook::read_webhook;
