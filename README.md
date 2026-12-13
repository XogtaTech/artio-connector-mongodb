# artio-connector-mongodb

Reads MongoDB collections into Artio, as a connector the platform runs out of
process. You add it to a **released** platform by building one executable and
copying it into a directory; artio-extract is not rebuilt, and nothing else in
the platform changes.

It is written as any third party would write a connector: this module depends
on the published SDK, [`github.com/xogtatech/artio-connect`](https://github.com/xogtatech/artio-connect),
and on MongoDB's official pure-Go driver, and on nothing of Artio's.

**Status:** v0.1.0. Passes the artio-connect conformance suite in process, out
of process, and against a real MongoDB 8.0 with authentication on (in CI on
every push). Run against MongoDB 8.0 on Linux and macOS through the Artio
platform demo; not yet against a replica set or sharded cluster in CI, Atlas,
or Windows. 0.x: the options and the column inference may still change.

## Install it into a released platform

You need Go 1.25 or newer (the MongoDB driver's floor), on any machine that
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

From then on `kind: mongodb` works everywhere a connector kind does: the
authoring API lists it, samples it, lists its collections and their keys, and
`artio-run` runs contracts that name it. To upgrade, replace the file; to
remove, delete it.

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
| `uri` | Required. `host:port`, a list of them, or a `mongodb://` / `mongodb+srv://` URI with any of its query options (`authSource`, `authMechanism`, `replicaSet`, `tls`, `readPreference`, …). **No user or password in it** — a URI that has one is refused, because a URI is echoed in logs and errors. |
| `user` | The user to sign in as. None means no authentication. |
| `database` | The database, when the location names only the collection (a collection name may contain dots; a database name may not). |
| `tls_skip_verify` | `true` for TLS without checking the server's certificate. |
| `tls_root_ca` | A PEM file of the CA that signed the server's certificate. |
| `batch_size` | Documents per round trip; the server's default otherwise. |

The credential is the user's password. It reaches the connector on stdin
only, goes to the driver as a field (never inside a URI), and is removed from
any error the driver produces.

`authSource` is a URI option rather than an option of its own because Artio
treats any option named like `auth…` as a credential and refuses it in a
contract.

A `query` option is refused: a collection is read whole. There is no
watermark either, so an incremental pipeline merges a full read on its keys.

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

**Rows** come in `_id` order (views in their natural order). Each value is
text, in the connector contract's canonical forms:

| BSON | text |
|---|---|
| string, symbol | as it is |
| int32, int64 | decimal digits |
| double | shortest round-trip digits, never an exponent; `NaN`, `Infinity`, `-Infinity` |
| decimal128 | plain notation at the value's own scale (`1234.50` stays `1234.50`) |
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

## Tests

```sh
go test -race ./...
```

runs the artio-connect conformance suite three ways over the same documents
(`testdata/fake.json`): in process and out of process against an in-memory
store, and — when a server is named — out of process against a real MongoDB:

```sh
ARTIO_MONGODB_TEST_URI='mongodb://127.0.0.1:27017/?authSource=admin' \
ARTIO_MONGODB_TEST_USER=root ARTIO_MONGODB_TEST_PASSWORD=... go test ./e2e/
```

(it creates and drops a database `shop_artio_test` and a user `tester` there).
The out-of-process tests build this program with `-tags artio_fakestore`, which
adds only the in-memory store's door; a release build has no such tag.

## What CI runs

Every push and pull request (`.github/workflows/ci.yml`):

- `ci/check.sh`: gofmt, vet, build, `go test -race` against the in-memory
  store (in process and out of process), `go mod verify` and govulncheck.
- The live job: `TestConformanceAgainstAServer` out of process against a
  MongoDB 8.0 service with authentication on. It fails if the test skips.

Not run in CI: the throughput measurements (`ARTIO_MONGODB_BENCH_*`), a
replica set or sharded cluster (the connector reads; it does not use change
streams), Atlas, and Windows.

## Licence

Apache-2.0. Security reports: security@xogtatech.com, see
[SECURITY.md](SECURITY.md).
