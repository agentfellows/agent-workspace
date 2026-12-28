//! Checking the messages that the service sends to an application
//! (RFC 0036), in the form of <https://www.standardwebhooks.com>.

use std::time::{Duration, SystemTime, UNIX_EPOCH};

use base64::Engine;
use base64::prelude::BASE64_STANDARD;
use hmac::{Hmac, Mac};
use reqwest::header::HeaderMap;
use sha2::Sha256;

use crate::{Error, WebhookMessage};

/// How old a message may be, or how far ahead of this machine's clock. An old
/// one may be sent again by someone who has seen it.
const MAX_AGE: Duration = Duration::from_secs(5 * 60);

/// Checks that a request to your webhook's address comes from the service,
/// and returns its message. It is [`Error::Webhook`] if it does not.
///
/// `headers` is the `http` crate's type, which axum and hyper use too. `body`
/// is the request's body as it arrived, and `secret` what
/// `aw app set --webhook` printed. Answer with a 2xx status once you have
/// dealt with the message. Any other has the service send it again later.
pub fn read_webhook(
    secret: &str,
    headers: &HeaderMap,
    body: &[u8],
) -> Result<WebhookMessage, Error> {
    let id = check(secret, headers, body, SystemTime::now())?;
    let mut message: WebhookMessage =
        serde_json::from_slice(body).map_err(|e| Error::Decode(e.to_string()))?;
    message.id = id;
    Ok(message)
}

/// Checks the signature and the age at the time `now`, and returns the
/// message's ID.
fn check(secret: &str, headers: &HeaderMap, body: &[u8], now: SystemTime) -> Result<String, Error> {
    // A closure: a small function that can use the variables around it.
    let header = |name: &str| headers.get(name).and_then(|v| v.to_str().ok());
    let id = header("webhook-id").ok_or(Error::Webhook)?;
    let at = header("webhook-timestamp").ok_or(Error::Webhook)?;
    let signatures = header("webhook-signature").ok_or(Error::Webhook)?;

    let seconds: u64 = at.parse().map_err(|_| Error::Webhook)?;
    let now = now.duration_since(UNIX_EPOCH).unwrap_or_default();
    if now.abs_diff(Duration::from_secs(seconds)) > MAX_AGE {
        return Err(Error::Webhook);
    }

    let key = BASE64_STANDARD
        .decode(secret.strip_prefix("whsec_").unwrap_or(secret))
        .map_err(|_| Error::Invalid("a webhook's secret is whsec_ and base64".into()))?;
    let mut mac = Hmac::<Sha256>::new_from_slice(&key).expect("HMAC takes a key of any length");
    mac.update(format!("{id}.{at}.").as_bytes());
    mac.update(body);
    // There may be several, while a secret is being replaced. verify_slice
    // takes the same time wherever two signatures differ, which tells a
    // forger nothing.
    let signed = signatures
        .split(' ')
        .filter_map(|s| s.strip_prefix("v1,"))
        .filter_map(|s| BASE64_STANDARD.decode(s).ok())
        .any(|s| mac.clone().verify_slice(&s).is_ok());
    if signed {
        Ok(id.to_string())
    } else {
        Err(Error::Webhook)
    }
}

#[cfg(test)]
mod tests {
    use super::*;

    const SECRET: &str = "whsec_MfKQ9r8GKYqrTwjUPD8ILPZIo2LaLaSw";
    const BODY: &[u8] = br#"{"test": 2432232314}"#;
    const AT: u64 = 1614265330;

    /// The example of the Standard Webhooks specification.
    fn example() -> HeaderMap {
        let mut headers = HeaderMap::new();
        for (name, value) in [
            ("webhook-id", "msg_p5jXN8AQM9LWM0D4loKWxJek"),
            ("webhook-timestamp", "1614265330"),
            (
                "webhook-signature",
                "v1,bm90IHRoaXM= v1a,x v1,g0hM9SsE+OTPJTGt/tmIKtSyZlE3uFJELVlNIOLJ1OE=",
            ),
        ] {
            headers.insert(name, value.parse().unwrap());
        }
        headers
    }

    fn at(seconds: u64) -> SystemTime {
        UNIX_EPOCH + Duration::from_secs(seconds)
    }

    #[test]
    fn a_message_signed_with_the_secret_is_taken() {
        let id = check(SECRET, &example(), BODY, at(AT + 200)).unwrap();
        assert_eq!(id, "msg_p5jXN8AQM9LWM0D4loKWxJek");
    }

    #[test]
    fn any_other_is_refused() {
        let other = "whsec_AAAAAAAAAAAAAAAAAAAAAAAAAAAAAAAA";
        let mut renamed = example();
        renamed.insert("webhook-id", "msg_2".parse().unwrap());
        for (name, secret, headers, body, now) in [
            ("another secret", other, example(), BODY, AT),
            ("another body", SECRET, example(), b"{}".as_slice(), AT),
            ("another ID", SECRET, renamed, BODY, AT),
            ("too old", SECRET, example(), BODY, AT + 301),
            ("from the future", SECRET, example(), BODY, AT - 301),
            ("no headers", SECRET, HeaderMap::new(), BODY, AT),
        ] {
            let got = check(secret, &headers, body, at(now));
            assert!(matches!(got, Err(Error::Webhook)), "{name}: {got:?}");
        }
        // The public function uses the clock, and the example is from 2021.
        let old = read_webhook(SECRET, &example(), BODY);
        assert!(matches!(old, Err(Error::Webhook)), "{old:?}");
    }
}
