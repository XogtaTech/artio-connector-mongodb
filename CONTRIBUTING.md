# Contributing to artio-connector-mongodb

## Sign-off

Every contribution needs a Developer Certificate of Origin 1.1 sign-off. Read
<https://developercertificate.org/>, then commit with `git commit -s` so the
`Signed-off-by:` trailer is there. Nobody may add one on somebody else's
behalf: it is a personal attestation that you had the right to contribute the
work.

## Before you open a pull request

```
sh ci/check.sh       # gofmt, vet, race tests, mod verify, govulncheck; no MongoDB needed
```

`ci/check.sh` needs network access to the Go module proxy (the modules
`go.mod` pins) and to fetch and run govulncheck. Air-gapped: fill the module
cache first, run with `GOPROXY=off`, and set `GOVULNCHECK=skip`.

The same conformance suite runs over the wire against a real MongoDB when
the `ARTIO_MONGODB_TEST_*` variables in the README are set; run it if you
changed how values are read or how the connector talks to the server.

## What a good change looks like here

This connector holds a database password and reads every document it is
pointed at. Changes that need more than a passing test:

- **Anything that touches the credential.** It arrives on standard input and
  must never reach standard error or an error message, in any escaping.
- **Anything that changes a value's text.** Values follow artio-connect's
  canonical text forms; a different rendering of the same BSON value is a
  change in the data every user lands.
- **Anything that changes the columns.** Column inference decides the shape
  of a table downstream; say what changes for an existing collection.
