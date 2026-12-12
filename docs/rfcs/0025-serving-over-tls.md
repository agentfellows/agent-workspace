# RFC 0025: Serving over TLS

- **Status:** Accepted · built
- **Created:** 2026-12-12
- **Component:** `cmd/aw`, `internal/controlplane`, `sdk/rust`, `sdk/go`
- **Related:** [RFC 0004](0004-platform-api-and-sdks.md) (the platform API), [RFC 0017](0017-virtual-machine-sandbox.md)

## Summary

`aw serve` takes a certificate and its key, and with them listens on any address, over HTTPS. Without them it keeps listening on loopback only, as now. The SDKs can trust a certificate authority of the caller's own, for a certificate made inside a cluster. This lets a control plane on one machine reach `aw serve` on another without a proxy in front of it.

## Motivation

`aw serve` refuses any address but loopback: "the service listens on loopback only until it has TLS". The API key and every session's data would otherwise cross the network in clear. So an application that runs its sandboxes on machines of their own needs a proxy with TLS on each one, in front of `aw serve`.

That is fine on a machine with a public name, where a proxy gets a certificate itself. It does not work inside a Kubernetes cluster. There, the control plane reaches `aw serve` in another Pod by a Service name, and no public certificate authority signs a name like `sandboxes.default.svc`. One application found this when it ran `aw serve` in a Deployment apart from its server: the Pod could not start.

## Design

### 1. Serving

- **`--tls-cert FILE` and `--tls-key FILE`**, both PEM. Given both, `aw serve` listens on `--addr` over HTTPS, on any address. Given one without the other, it refuses to start and says which is missing.
- **Without them**, nothing changes: loopback only, over plain HTTP.
- **Plain HTTP on any other address stays refused.** There is no flag to allow it.
- **TLS 1.2 or later,** with Go's default cipher suites.
- **A renewed certificate is read again** without a restart: `aw serve` checks the files' modification time when a connection starts and loads them again when they changed. A certificate kept by cert-manager, or renewed by a script, then takes effect on its own.
- **`/v1/health` is served on the same listener,** over HTTPS, and still needs no key.

### 2. The SDKs

A certificate made inside a cluster is signed by a certificate authority of the cluster's own, which the caller must trust.

- **Rust:** `Client::with_root_certificate(base_url, api_key, pem)` trusts the certificate authority in `pem` as well as the system's. `Client::new` is unchanged.
- **Go:** an `Option` for the same, `WithRootCertificate(pem)`, beside `WithHTTPClient`, which already takes a client with TLS settings of the caller's own.

### 3. Documentation

The README and `docs/` say how to serve over TLS: with a certificate from a public certificate authority, or with one made for a cluster, such as Helm's `genCA` and `genSignedCert`, or cert-manager.

## Alternatives considered

- **A proxy with TLS in front of `aw serve`,** as now. It stays a good choice on a machine with a public name. Inside a cluster it needs a certificate made the same way as this RFC's, so this RFC removes a part and adds nothing.
- **Certificates from Let's Encrypt inside `aw serve`.** Useful on a machine with a public name, where a proxy already does it well. It does not help inside a cluster. Left out.
- **Plain HTTP with a flag that allows it.** The key and the sessions would cross the network in clear, which is why the current rule exists.

## Security considerations

- **The API key still guards every call.** TLS keeps it, and the sessions' data, from being read or changed on the way. It does not replace the key.
- **The certificate's key** is read from a file the operator chooses; `aw serve` never writes it or sends it anywhere. Its file should be readable by the service's user alone.
- **A certificate authority the caller trusts** is the caller's choice, passed in; the SDKs add it to the system's and never replace them.
- **Mutual TLS,** where the caller proves who it is with a certificate too, is not in this RFC (question 1).

## Decided

Accepted on 2026-12-12, each question as recommended:

1. **No mutual TLS now.** The API key and a firewall keep callers out; client certificates can be added later without changing this design.
2. **TLS 1.2 or later,** Go's default, so older proxies and clients still connect.

## Implementation status

Built on 2026-12-12: `--tls-cert` and `--tls-key` in `cmd/aw/tls.go`, with the certificate read again when its files change; `WithRootCertificate` in the Go SDK and `Client::with_root_certificate` in the Rust SDK, whose `reqwest` now has rustls. Tested: the listen rules, a renewed certificate taken at the next connection, and the Rust client against a real `aw serve` over HTTPS with a certificate an authority of the test's own signed.
