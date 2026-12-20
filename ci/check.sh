#!/bin/sh
# Everything artio-connector-mongodb claims without a server, checked in one
# command: the connector contract (artio-connect's conformance suite) in
# process and as its own program over the wire protocol, against an
# in-memory store; value formatting; credential scrubbing; and a dependency
# graph a vulnerability database has nothing against. GOVULNCHECK=skip leaves
# the last out, for a machine with no network.
#
#   ci/check.sh
set -eu

root=$(CDPATH='' cd -- "$(dirname -- "$0")/.." && pwd)
cd "$root"

# A replace is how this module was developed beside artio-connect; a
# released go.mod that points at a sibling directory builds for nobody else.
if grep -q '^replace' go.mod; then
	if [ -n "${CI:-}" ]; then
		echo "go.mod has a replace directive; it must require a tagged artio-connect" >&2
		exit 1
	fi
	echo "note: go.mod has a development replace"
fi

unformatted=$(gofmt -l .)
if [ -n "$unformatted" ]; then
	echo "gofmt would rewrite:" >&2
	echo "$unformatted" >&2
	exit 1
fi
go vet ./...
go build ./...
go test ./... -race -count=1 -timeout=300s
go mod verify
if [ "${GOVULNCHECK:-}" != skip ]; then
	go run "golang.org/x/vuln/cmd/govulncheck@${GOVULNCHECK_VERSION:-latest}" ./...
fi

cat <<'GAPS'

== passed. what this gate does not cover:

  - A real MongoDB. The suite above runs against an in-memory store; the
    same suite runs over the wire against a live server when
    ARTIO_MONGODB_TEST_* are set (see the README).
  - Windows. It builds there; the out-of-process path has been run on Linux
    and macOS only.
GAPS
