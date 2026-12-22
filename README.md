# artio-connector-mongodb

Reads MongoDB collections into Artio, as a connector the platform runs out of
process. You add it to a **released** platform by building one executable and
copying it into a directory; artio-extract is not rebuilt, and nothing else in
the platform changes.

It is written as any third party would write a connector: this module depends
on the published SDK, [`github.com/xogtatech/artio-connect`](https://github.com/xogtatech/artio-connect),
and on MongoDB's official pure-Go driver, and on nothing of Artio's.

**Status:** v0.6.0. Passes the artio-connect conformance suites, v1 and v2, in process, out of process, and against a real MongoDB 8.0 with authentication on (in CI on
every push). Run against MongoDB 8.0 on Linux and macOS through the Artio
platform demo, and on Windows 11 as a signed `artio-connector-mongodb.exe`
read by artio-extract (contracts v1 and v2). In CI also against a MongoDB 8.0
replica set that requires TLS, with the connector's default verified TLS; not
yet against a sharded cluster or Atlas. 0.x: the options and the column inference may still change.

## Install it into a released platform

You need Go 1.26 or newer (golang.org/x/text's floor), on any machine that
builds for the platform's OS and architecture.

```sh
# 1. Build the executable. The name matters: the platform loads only files
#    named artio-connector-<something>.
git clone https://github.com/xogtatech/artio-connector-mongodb
cd artio-connector-mongodb
go build -trimpath -o artio-connector-mongodb .
#    (or: go install github.com/xogtatech/artio-connector-mongodb@latest,
#     which names the binary correctly too)

# 2. Put it in the platform's connectors directory, executable.
#    Artio's is $ARTIO_CONNECTORS_DIR, by default ~/.artio/connectors.
mkdir -p ~/.artio/connectors
install -m 755 artio-connector-mongodb ~/.artio/connectors/

# 3. Check the platform sees it.
artio-extract connect -kinds
#    ... {"kind":"mongodb", ..., "source":"external","path":"/home/you/.artio/connectors/artio-connector-mongodb"}
```

For another machine, cross-compile: `GOOS=linux GOARCH=amd64 go build -trimpath
-o artio-connector-mongodb .` — the driver is pure Go, so there is no C
toolchain to match.

On Windows the platform considers only `.exe` files: build
`-o artio-connector-mongodb.exe`, copy it (and its `.exe.sig`, if you sign it)
into `%USERPROFILE%\.artio\connectors` or `%ARTIO_CONNECTORS_DIR%`, and sign
the `.exe` itself. There is no sandbox on Windows; signatures are what it
checks.

From then on `kind: mongodb` works everywhere a connector kind does: the
authoring API lists it, samples it, lists its collections and their keys, and
`artio-run` runs contracts that name it. To upgrade, replace the file; to
remove, delete it.

## Signing it, and the sandbox it runs in

A platform built on artio-connect (Artio's artio-extract among them) can
refuse to run a connector that is not signed by a key it trusts
(`ARTIO_CONNECTORS_TRUSTED_KEYS`), and on Linux runs every connector in a
sandbox. What that enforces, and on which OS, is in
[artio-connect's README](https://github.com/xogtatech/artio-connect#signatures-and-the-sandbox).

**Sign what you built.** No binaries of this connector are published, so the
key is yours: you build it, you review it, you sign it, and your platforms
trust your key.

```sh
go run github.com/xogtatech/artio-connect/cmd/artio-connect-sign@latest keygen -out ~/artio-signing/ops
go run github.com/xogtatech/artio-connect/cmd/artio-connect-sign@latest sign \
    -key ~/artio-signing/ops.key -version 0.3.0 \
    -network tcp-ports -tcp-port 27017 artio-connector-mongodb
install -m 755 artio-connector-mongodb ~/.artio/connectors/
install -m 644 artio-connector-mongodb.sig ~/.artio/connectors/
export ARTIO_CONNECTORS_TRUSTED_KEYS=~/artio-signing/ops.pub   # on the platform
```

List every port your servers listen on with `-tcp-port`. A `mongodb+srv://`
URI resolves its hosts over DNS, which works (DNS travels over UDP, and UDP is
not restricted). With `-network any` the network is not limited at all.

**The sandbox (Linux).** The connector reads nothing outside its own
directory and the system's, and writes only to its private temporary
directory. So a `tls_root_ca` file must be granted to it:

```sh
export ARTIO_CONNECTORS_SANDBOX_READ=/etc/artio/mongo-ca.pem
```

Without that grant the read fails with `permission denied`. Nothing else in
the connector touches the filesystem.

## A contract

```yaml
source:
  kind: mongodb
  table: emr.patients           # database.collection
  dsn_ref: vault:secret/data/mongo#password   # the password, and nothing else
  options:
    uri: mongodb://mongo-1:27017,mongo-2:27017/?replicaSet=rs0&authSource=admin
    user: artio_reader
```

| option | |
|---|---|
| `uri` | Required. `host:port`, a list of them, or a `mongodb://` / `mongodb+srv://` URI with any of its query options (`authSource`, `authMechanism`, `replicaSet`, `readPreference`, a client certificate's `tlsCertificateKeyFile`, …). **No user or password in it** — a URI that has one is refused, because a URI is echoed in logs and errors. Its TLS settings are read as the options below, never applied behind them: see **TLS settings** under this table. `tlsCAFile` / `sslCertificateAuthorityFile` are refused in favour of `tls_root_ca`. |
| `user` | The user to sign in as. None means no authentication. |
| `database` | The database, when the location names only the collection (a collection name may contain dots; a database name may not). |
| `plaintext` | `true` to connect without TLS. **TLS is the default**, as it is for the HANA connector, whether or not the URI asks for it. A plaintext connection is the source owner's choice: it is allowed, and the connector writes a warning naming the host and this option to standard error on every connection, which the platform forwards into its log. Cannot be combined with the two options below. |
| `tls_skip_verify` | `true` for TLS without checking the server's certificate. Warned in the same way. |
| `tls_root_ca` | A PEM file of the CA that signed the server's certificate (without it, the system's roots). On Linux the platform's sandbox must be told it may read it (`ARTIO_CONNECTORS_SANDBOX_READ`). |
| `batch_size` | Documents per round trip; the server's default otherwise. |
| `split_documents` | Documents per `_id` range split (contract v2); 1000000 by default. |
| `watermark` | A field to offer as the plan's watermark (contract v2): one BSON type, in every document, never null. |

**TLS settings.** MongoDB has its own names for the two TLS options above,
and the connector takes each of them, in the URI's query or as an option of
the connection, in any case, as meaning the same thing — allowed, because a
MongoDB source is the customer's system, and never silent:

| setting | is read as |
|---|---|
| `tls=false`, `ssl=false` | `plaintext: "true"` |
| `tlsInsecure`, `sslInsecure`, `tlsAllowInvalidCertificates`, `tlsAllowInvalidHostnames`, `sslAllowInvalidCertificates`, `sslAllowInvalidHostnames` (`=true`) | `tls_skip_verify: "true"` (Go's TLS cannot skip only the host name, so the certificate goes unchecked) |
| `tlsDisableCertificateRevocationCheck=true` | TLS, certificate verified, revocation not checked |
| `tlsDisableOCSPEndpointCheck=true` | TLS, certificate verified, OCSP responders not asked |

Every connection that is not verified TLS writes one warning naming the
host, each setting that chose it, and the transport, for example
`mongodb: WARNING: TLS to db1:27017 without verifying the server's
certificate (options.uri sslInsecure=true); transport=tls-unverified`. The
platform forwards it into the run's log. Every plan also reports the
transport, the settings that chose it and a note through the contract
(`connectv2.Plan.Transport`), in process or out, which the platform records
with the read; `mongodb.Transport(cfg)` gives the same without connecting.
The transport is one of `tls-verified`,
`tls-verified-revocation-unchecked`, `tls-verified-ocsp-endpoints-not-contacted`,
`tls-unverified` and `plaintext`.

**A client certificate.** Name it with `tlsCertificateKeyFile` in the URI.
The preferred form keeps no secret in the URI: the certificate and an
unencrypted key in one owner-only (`0600`) file, readable by the user the
connector runs as (on Linux, also named in `ARTIO_CONNECTORS_SANDBOX_READ`).
A URI is configuration: it is copied into contracts and connection files
and shown to whoever can read them. If the key is encrypted, its password
can be given as `tlsCertificateKeyFilePassword` (or
`sslClientCertificateKeyPassword`) in the URI, because the driver takes it
there. Then every connection writes a warning naming the option, never its
value; the value is redacted from every error the connector returns; and
artio-run writes `REDACTED` in its place in run.json's recorded argv. Given
with no value, twice, without `tlsCertificateKeyFile`, or with TLS turned
off, it is refused, naming the option and not the value.

A value other than `true` or `false` (in the URI, exactly as MongoDB spells
them) is refused, as are settings that disagree (`tls_skip_verify: "false"`
with `sslInsecure=true`, `tls=true` with `ssl=false`, plaintext with any
setting that configures TLS). The URI's query is read as the driver reads it
(`&` and `;` separators, percent-decoded names), and the settings that
weaken verification are taken out of the URI the driver sees: the connector
alone decides the TLS it gets.

The credential is the user's password. It reaches the connector on stdin
only, goes to the driver as a field (never inside a URI), and is removed from
any error the driver produces.

`authSource` is a URI option rather than an option of its own because Artio
treats any option named like `auth…` as a credential and refuses it in a
contract.

A `query` option is refused: a collection is read whole, narrowed only by
what a contract v2 platform asks for (below).

## What a collection reads as

**Columns** are every top-level field name that any document in the collection
has: `_id` first, then the fields of the first document (by `_id`) in that
document's order, then the rest sorted. They are computed by the server over
the **whole collection** before the first row — an aggregation that returns
only the names — because MongoDB declares no schema and a sample would sooner
or later miss the one document with an extra field, which the contract gives no
way to add once rows have started. That costs a second pass over the
collection on the server. If a document with a new field is written during the
read, the read fails rather than dropping the field; run it again.

**Types.** The same pass records every BSON type each field holds. A field
is **typed only when every value it holds has one BSON type** (nulls aside);
a field that mixes types — `int` and `long` included — or holds documents or
arrays is a string column in the text forms below.

| one BSON type | contract v2 type |
|---|---|
| string, symbol | `string` |
| int32 *or* int64 | `int64` |
| double | `float64` |
| decimal128 | `decimal`, canonical text with the fewest digits (`1234.50` is `1234.5`); a NaN or infinite Decimal128 fails the read |
| bool | `bool` |
| date | `timestamptz`, in UTC |
| ObjectId | `string`, 24 lowercase hex digits |
| binary | `bytes` |
| anything else, or a mixture | `string`, the text form |

`_id` is NOT NULL. A document written during the read with a value of
another type in a typed field fails the read, as a new field does.

**Rows** come in `_id` order (views in their natural order). A v1 platform
reads each value as text, in the connector contract's canonical forms:

| BSON | text |
|---|---|
| string, symbol | as it is |
| int32, int64 | decimal digits |
| double | shortest round-trip digits, never an exponent; `NaN`, `Infinity`, `-Infinity` |
| decimal128 | in a decimal field, the fewest digits (`1234.5`); in a mixed field, plain notation at the value's own scale (`1234.50`) |
| bool | `true` / `false` |
| date | RFC 3339 in UTC with `Z` — a BSON date is an instant: `2026-09-11T14:30:05.123Z` |
| ObjectId | 24 lowercase hex digits |
| binary | lowercase hex of the bytes, any subtype |
| document, array | JSON: fields in document order, numbers in the forms above, dates/ObjectIds/binary as strings — not Extended JSON |
| null, undefined, missing | absent (NULL) |
| regex, JavaScript, timestamp, MinKey, MaxKey, DBPointer | an error naming the field |

**Discovery.** Tables lists the collections of one database (the request's
schema or `options.database`) or of every database but `admin`, `local` and
`config`; views are `view`, `system.*` collections are left out. Keys reports
`_id` as each collection's primary key, NOT NULL with any fields a
`$jsonSchema` validator requires; a view has no key.

## Contract v2

The connector registers through artio-connect's `connectv2` (stable from
artio-connect v1.5.0), and the program offers process protocol 2 for it: a v2 platform gets
typed columnar batches in binary frames and can push work down; a v1 platform
reads the same code as text rows over protocol 1. One implementation, so the
two cannot disagree.

| capability | what it covers |
|---|---|
| projection | A `$project` of the fields asked for (and `_id`, for resume tokens); in the connector instead when a field's name has a dot or starts with `$`. |
| filter | The conjuncts MongoDB evaluates exactly as `connectv2.Eval` does, as a query document; the rest is reported not applied and evaluated by the platform. |
| partitions | Ranges of `_id` cut by `$bucketAuto`, one per `split_documents` documents, when every `_id` has one BSON type of an ordered kind (string only under a binary collation). Not for a view. |
| resume | A collection is read in `_id` order; each batch carries the last `_id` read, and a split reopened at it reads `{_id: {$gt: last}}`. Same conditions as partitions. |
| watermark | `options.watermark`: a typed field (not bool or binary) that the plan checks no document lacks or holds null in. |
| snapshot | Asked for a snapshot read, the plan opens a snapshot session (read concern `snapshot`) and describes, counts and splits the collection or view in it; the plan's snapshot is the cluster time the server read at (`<seconds>.<increment>`). Every split, every resume and every plan pinned to that snapshot opens its own snapshot session at that `atClusterTime`, so all of them read one state of the collection, whatever is written meanwhile. |

### Read consistency

A read that asks for a snapshot (`consistency: snapshot` in contract v2) gets
one point-in-time view across all its splits, resumes and retries, and its plan
names the cluster time, which Artio records with the run. MongoDB gives
snapshot reads on a replica set or sharded cluster, 5.0 or later; each split
must start within the server's `minSnapshotHistoryWindowInSeconds` of the
snapshot (300 by default; raise it on the server for longer reads). Outside
that, the read fails with `SnapshotTooOld` rather than reading later data. On
a standalone server a read that requires a snapshot is refused at planning,
with the reason.

A read that does not ask for one is `best_effort`: each split and each resume
is its own query of the collection as it is when it runs.

### What is pushed down

MongoDB orders values across BSON types, matches `$ne` against a missing
field, and compares strings under the collection's default collation, so a
comparison is pushed down only where none of that can show:

| field | pushed down |
|---|---|
| one BSON type: int, long, double, decimal, bool, ObjectId | every comparison and `IN` (a NaN literal is not; NaN values are excluded from `<` and `<=`, since MongoDB sorts NaN below every number) |
| one BSON type: date | every comparison, when the literal is whole milliseconds |
| one BSON type: string | every comparison, when the collection has no default collation (MongoDB's simple collation is binary, as `Eval` is) |
| binary, symbol, mixed types, documents, arrays | `IS NULL` and `IS NOT NULL` only |

`<>` is sent as `{$ne: v, $type: t}`, so a document without the field is not
matched (it is under `$ne` alone, and is not under `Eval`). Null tests treat
null, undefined and a missing field alike. `AND` and `OR` are pushed down when
every part of them is. A field whose name has a dot or starts with `$` cannot
be named in a query and is never pushed down.

### Limits

- The schema pass reads the whole collection on the server, as before; the
  plan carries its result in each split's token, so opening a split does not
  repeat it.
- A view, a collection whose `_id`s mix BSON types, or one with string `_id`s
  and a non-binary default collation is one split and gives no resume tokens:
  `$gt` does not cross types.
- A field written with a new type during the read fails it.

## Tests

```sh
go test -race ./...
```

runs the artio-connect conformance suites, v1 (`connect.Verify`) and v2
(`connectv2.Verify`, through `process.RegisterDir` and protocol 2 out of
process), three ways over the same documents (`testdata/fake.json`): in
process and out of process against an in-memory store — which evaluates the
query documents the connector writes with MongoDB's own rules
(`mongodb/match.go`) — and, when a server is named, out of process against a
real MongoDB, where it also logs v1 against v2 read throughput:

```sh
ARTIO_MONGODB_TEST_URI='mongodb://127.0.0.1:27017/?authSource=admin' \
ARTIO_MONGODB_TEST_USER=root ARTIO_MONGODB_TEST_PASSWORD=... \
ARTIO_MONGODB_TEST_PLAINTEXT=true go test ./e2e/
```

For a server with TLS, set `ARTIO_MONGODB_TEST_ROOT_CA` to its CA's PEM file
instead of `ARTIO_MONGODB_TEST_PLAINTEXT`.

(it creates and drops a database `shop_artio_test` and a user `tester` there).
The out-of-process tests build this program with `-tags artio_fakestore`, which
adds only the in-memory store's door; a release build has no such tag.

## What CI runs

Every push and pull request (`.github/workflows/ci.yml`):

- `ci/check.sh`: gofmt, vet, build, `go test -race` against the in-memory
  store (in process and out of process), `go mod verify` and govulncheck.
- The live job: `TestConformanceAgainstAServer` out of process against a
  MongoDB 8.0 service with authentication on — the v1 and v2 suites (the
  latter against a collection with a case-insensitive default collation too),
  the refusal of a snapshot read by a standalone server, and a v1-against-v2
  throughput log over 300,000 documents. It fails if the
  test skips. It then runs again with the program signed by a throwaway key,
  its manifest allowing TCP port 27017 only, under artio-connect's strict
  sandbox (`ARTIO_MONGODB_TEST_SIGNED=1`, `ARTIO_CONNECTORS_SANDBOX=strict`).
- The live job's server speaks no TLS, so it reads with `plaintext: "true"`
  (`ARTIO_MONGODB_TEST_PLAINTEXT=true`), and the signed run checks the
  plaintext warning reaches the platform's log.
- The replica-set job: the same test against a one-member MongoDB 8.0
  replica set that requires TLS, with a certificate from a CA made for the
  run (`ARTIO_MONGODB_TEST_ROOT_CA`, passed as `tls_root_ca`): the
  connector's default, verified TLS, end to end. The consistency case runs
  there as a snapshot read — every
  split part-read while four goroutines update and insert, then reread,
  resumed and replanned at the same snapshot.
- On Linux, every out-of-process test runs in artio-connect's sandbox, which
  is on by default; the tests grant it `testdata/fake.json`.

Not run in CI: the `ARTIO_MONGODB_BENCH_*` measurements against your own
data, a sharded cluster (the connector reads; it does not use change
streams), Atlas, and MongoDB on Windows. The unit and in-memory conformance
tests run natively on Windows in CI.

## Licence

Apache-2.0. Security reports: security@xogtatech.com, see
[SECURITY.md](SECURITY.md).
