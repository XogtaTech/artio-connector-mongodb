# Changelog

## Unreleased

- **A client key's password in the URI is warned about and never echoed.**
  `tlsCertificateKeyFilePassword` (or `sslClientCertificateKeyPassword`) in
  `options.uri` was kept silently. It is still taken (the driver decrypts
  the key with it), and now every connection writes a warning naming the
  option, never the value, and recommending the preferred form: an
  unencrypted key in an owner-only file named by `tlsCertificateKeyFile`.
  Its value is scrubbed from every error, with the user's password. Given
  with no value, twice, without `tlsCertificateKeyFile` or with TLS turned
  off, it is refused, naming the option.
- CONTRIBUTING says what `ci/check.sh` needs from the network.

## v0.5.0

Requires `github.com/xogtatech/artio-connect` v1.5.0, which adds the
reported transport to contract v2.

- **Every plan reports its transport through the contract.** The plan's
  `Transport` (artio-connect v1.5.0) is the transport below, every setting
  that chose it, and a note naming the hosts, in process and out of process
  over protocol 2, so a platform records it with the read's evidence rather
  than finding it only in the connection's warning. `mongodb.Transport(cfg)`
  gives the same without connecting; its constants are now artio-connect's
  `connectv2.Transport*`, with the same values. Tests: the plan's transport
  for verified TLS, `tls_skip_verify`, a URI alias, plaintext and the OCSP
  setting, agreeing with `Transport`; and out of process, verified and
  unverified across protocol 2.

- **Every MongoDB name for a weaker TLS is the connector's own setting,
  warned and reported.** `tlsInsecure`, `sslInsecure`,
  `tlsAllowInvalidCertificates`, `tlsAllowInvalidHostnames`,
  `sslAllowInvalidCertificates` and `sslAllowInvalidHostnames` now mean
  `tls_skip_verify`; `tls=false` / `ssl=false` mean `plaintext`; and
  `tlsDisableCertificateRevocationCheck` / `tlsDisableOCSPEndpointCheck` turn
  revocation checking off with the certificate still verified. Each is taken
  in the URI's query or as a connection option, in any case, is allowed (the
  source is the customer's), and is warned on every connection with the
  setting named and the resulting `transport=` (`tls-verified`,
  `tls-verified-revocation-unchecked`,
  `tls-verified-ocsp-endpoints-not-contacted`, `tls-unverified`,
  `plaintext`). `mongodb.Transport(cfg)` reports the same for a platform
  that compiles the connector in. Before, `sslInsecure` and its kin with
  `tls=true`, any alias after a `;` separator, and the revocation settings
  turned verification or revocation checking off with no warning; and
  `tls=false` and `tlsInsecure` were refused outright.
- **Malformed or contradictory TLS settings are refused.** A value other
  than `true`/`false` (exactly, in the URI), a query pair that is not
  `key=value`, and settings that disagree are refused with both named. The
  URI's query is read with the driver's own rules, and the weakening keys
  are removed from what the driver sees, so the connector alone decides
  verification. `sslCertificateAuthorityFile` is refused like `tlsCAFile`.
- Tests: every alias, spelling and separator against the driver's resulting
  configuration and the warning; a handshake against a loopback server with
  an untrusted certificate, completed only with the alias and then warned
  (it completed silently before); refusals for each malformed or conflicting
  combination.

- **TLS is the default, as it is for HANA.** A connection with no TLS option
  now uses TLS 1.2 or later with the server's certificate verified (against
  `tls_root_ca`, or the system's roots), whatever the URI says. Before, it
  was plaintext unless the URI asked for TLS or a TLS option was set.
- **Plaintext needs `plaintext: "true"`, and is warned.** It is the source
  owner's choice, so it is allowed; the connector writes
  `mongodb: WARNING: plaintext connection to HOST (options.plaintext)` to
  standard error on every connection, which the platform forwards into the
  run's log. `tls_skip_verify: "true"` is now warned the same way.
  `plaintext` with `tls_skip_verify` or `tls_root_ca` is refused as a
  contradiction, as is a value other than true or false.
- **The URI no longer sets TLS behind the options' back.** `tls=false` /
  `ssl=false` is refused unless `plaintext` is true (and `tls=true` with it);
  `tlsInsecure`, `tlsAllowInvalidCertificates`, `tlsAllowInvalidHostnames`
  and `tlsCAFile` are refused, naming `tls_skip_verify` or `tls_root_ca`.
  A TLS configuration the URI builds (a client certificate) is kept and held
  to TLS 1.2.
- Tests: the connection's first bytes are a TLS ClientHello by default and
  with `tls_skip_verify`, and a MongoDB message only with `plaintext`; each
  weak choice warns once. CI's replica-set job now requires TLS, with a CA
  made for the run, so the default path runs end to end against MongoDB 8.0;
  the standalone job reads with `plaintext` and checks the warning reaches
  the platform's log.

Requires `github.com/xogtatech/artio-connect` v1.4.0, which adds read
consistency to contract v2.

- **Snapshot reads.** The connector declares `snapshot`. A read that asks for
  one is planned in a MongoDB snapshot session, and its plan names the cluster
  time it read at; every split, resume and pinned plan reads at that
  `atClusterTime`, so the whole read is one point-in-time view however the
  collection changes meanwhile. Needs a replica set or sharded cluster
  (5.0+), and each split must start within `minSnapshotHistoryWindowInSeconds`
  of the snapshot; otherwise the read fails, never reading later data. A read
  that does not ask is labelled `best_effort`.
- Tests: the conformance suite's consistency case in process against the
  in-memory store (now versioned, as a replica set's history is) and out of
  process against a live one-member replica set in a new CI job, with
  updates and inserts from four goroutines while every split is part-read;
  the standalone live job checks a snapshot read is refused with its reason.

## v0.4.0

Requires `github.com/xogtatech/artio-connect` v1.2.0, which signs connector
executables and sandboxes them on Linux. Nothing in the connector changed.

- **On a Linux platform built with artio-connect v1.2.0 the connector runs
  sandboxed**, so a `tls_root_ca` file outside the connectors directory needs
  `ARTIO_CONNECTORS_SANDBOX_READ` (or the sandbox off); see "Signing it, and
  the sandbox it runs in" in the README.
- CI runs the live suite a second time signed, with the network limited to
  TCP port 27017, under the strict sandbox.
- `RELEASE.md`: how a release would be signed. The steps are disabled until
  a signing key exists, and none does; this release is not signed.
- `THIRD_PARTY_NOTICES.md`: artio-connect v1.2.0, and `golang.org/x/sys`,
  which it compiles into Linux builds.

## v0.3.0

Contract v2. Requires `github.com/xogtatech/artio-connect` v1.1.1 (v1.1.0
added `connectv2`, where it is experimental; v1.1.1 fixes `ToV1` handing out
buffered rows after cancellation, which is how a v1 platform reads this
connector) and Go 1.26.

### Behaviour changes — check your contracts

These apply to every reader, including a v1 platform that knows nothing of
contract v2, because `mongodb.Open` is now the v2 connector behind
`connectv2.ToV1`.

- **A Decimal128 field is written with the fewest digits**: `1234.50` is now
  `1234.5`, and `-0.00` is `0`. The value is the same; the text is the
  contract's canonical decimal. A field that mixes Decimal128 with other
  types keeps the old form.
- **A NaN or infinite Decimal128 in a decimal-only field fails the read**; it
  has no decimal value. In a mixed field it is still `NaN` / `Infinity`.
- **A document written during the read with a new type in a typed field
  fails the read**, as a new field already did.

### Added — contract v2

- **Registers through artio-connect's `connectv2`**; the program offers
  process protocol 2 for `mongodb`. A v1 platform reads the same code
  through `connectv2.ToV1`; `mongodb.Open` is that adapter.
- **Typed fields.** The schema pass records each field's BSON types; a field
  with one type is typed (int64, float64, decimal, bool, timestamptz, bytes,
  string), any other is text in the v1 forms.
- **Projection** as a `$project`; **filters** as a query document only where
  MongoDB's comparison is `Eval`'s (README, "What is pushed down").
- **Splits** on `_id` ranges from `$bucketAuto` (`split_documents` per split,
  default 1,000,000); the last `_id` as the **resume token**; an optional
  **watermark**.
- New options `split_documents` and `watermark`.

## v0.1.0

First release: MongoDB collections read through the artio-connect contract,
as a connector run as its own program (`process.Serve`).

- Tables are collections (views listed as views); keys are `_id`.
- Columns are the union of top-level fields, fixed before the first row;
  nested documents and arrays as canonical JSON text; BSON values in the
  SDK's canonical text forms.
- Options: `uri` (no password; `authSource` and `authMechanism` in its query),
  `database`, `user`, `tls_skip_verify`, `tls_root_ca`. The password is the
  credential, never an option.
- Proven against MongoDB 8.0 on Linux and macOS: 68,000 rows read and landed
  identically through the Artio platform demo.

0.x: the options and the column inference may still change.
