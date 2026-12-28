//! The one error type the client returns.

use std::fmt;

/// Everything that can go wrong in a call to the service.
#[derive(Debug)]
pub enum Error {
    /// The service answered with an error: a status that is not 2xx, and
    /// the code and message from its error body (see [`crate::code`]).
    Api {
        status: u16,
        code: String,
        message: String,
    },
    /// The request could not be sent, or the answer not read.
    Http(reqwest::Error),
    /// An answer that is not the expected JSON.
    Decode(String),
    /// A webhook that is not to be trusted: it is not signed with the secret
    /// it was checked with, or is too old.
    Webhook,
    /// An argument the service would refuse, caught before sending.
    Invalid(String),
}

impl Error {
    /// Whether the service said the session, or other thing asked for, does
    /// not exist.
    pub fn is_not_found(&self) -> bool {
        matches!(self, Error::Api { status: 404, .. })
    }

    /// The error code the service sent, if it answered with one.
    pub fn code(&self) -> Option<&str> {
        match self {
            Error::Api { code, .. } => Some(code),
            _ => None,
        }
    }
}

impl fmt::Display for Error {
    fn fmt(&self, f: &mut fmt::Formatter<'_>) -> fmt::Result {
        match self {
            Error::Api {
                status,
                code,
                message,
            } => write!(f, "agent-workspace: {status} {code}: {message}"),
            Error::Http(e) => write!(f, "agent-workspace: {e}"),
            Error::Decode(e) => write!(f, "agent-workspace: unexpected answer: {e}"),
            Error::Webhook => write!(
                f,
                "agent-workspace: not a webhook signed with this secret, or too old"
            ),
            Error::Invalid(e) => write!(f, "agent-workspace: {e}"),
        }
    }
}

impl std::error::Error for Error {
    fn source(&self) -> Option<&(dyn std::error::Error + 'static)> {
        match self {
            Error::Http(e) => Some(e),
            _ => None,
        }
    }
}

impl From<reqwest::Error> for Error {
    fn from(e: reqwest::Error) -> Error {
        Error::Http(e)
    }
}
