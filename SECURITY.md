# Security Policy

## Supported versions

| Version | Status |
|---|---|
| `main` | Security fixes land here first |
| Latest 0.x release | Supported until the next release |
| Anything older | Unsupported |

artio-connector-mongodb is 0.x: options and column inference may still
change (`CHANGELOG.md`).

## Reporting a vulnerability

**Email: security@xogtatech.com**

Please do not open a public issue for anything exploitable. We aim to
acknowledge within 3 business days and to publish a fix within 90 days,
sooner for something being exploited. Reporters are credited unless they ask
not to be.

There is no bug bounty.

## What counts here

This connector runs as its own process, holds one credential — the MongoDB
password, which reaches it on standard input only — and reads whatever that
user can read. In scope:

- **Credential disclosure.** The password must never be written anywhere: not
  to standard error, not into an error message, not into a URI the driver
  might echo. A way to make it appear in any of those is a vulnerability. (The
  platform also fails any read whose log contains it.)
- **A credential accepted where it must be refused.** A `uri` carrying a
  password, or an option the connector does not know, is refused; a way past
  that check is in scope.
- **TLS downgrade.** TLS is on by default, and the server's certificate is
  verified, unless the connection says `plaintext: "true"` or
  `tls_skip_verify: "true"` — or one of MongoDB's own names for them
  (`tls=false`, `tlsInsecure`, `sslInsecure`, `tls`/`sslAllowInvalid*`, and
  `tlsDisable*` for revocation checking), in the URI or the options, in any
  case — each of which is warned on every connection with the setting named
  and the resulting `transport=`. A way to reach the server without TLS,
  without verification or without revocation checking that is not warned —
  a URI parameter or separator included — is a vulnerability.
- **Reading other than what the contract named**: a different database or
  collection than the location, or a query the connector was not asked to run.
- **Unbounded resource use from server data**: a document or column set that
  makes the connector allocate without bound or hang rather than fail.

Out of scope: vulnerabilities in the MongoDB Go driver or in MongoDB itself —
report those to MongoDB, and we will take the fixed version — and in
artio-connect, which has its own `SECURITY.md`. Give the connector's user
read access to exactly the collections pipelines need; nothing here can limit
what its credentials reach.
