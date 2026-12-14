# Releasing artio-connector-mongodb

## Today

A release is a tag on `main` with CI passing (`ci/check.sh` and the live
job), a `CHANGELOG.md` entry, and `go.mod` requiring a **tagged**
artio-connect. No binaries are published: operators build from source and,
if their platform checks signatures, sign with their own key (README,
"Signing it, and the sandbox it runs in").

## Signed release binaries: not enabled

If Xogta publishes binaries, it signs them so that an operator can trust
one public key instead of rebuilding. **No release key exists yet, and none
is in this repository or any other.** The steps below are the plan, written
down so that enabling it is a review of a known change, not a design.

### The key

- Made offline, once, with
  `go run github.com/xogtatech/artio-connect/cmd/artio-connect-sign@<tag> keygen -out xogta-connectors-YYYY -comment "Xogta connectors YYYY"`,
  on a machine used for nothing else. The secret file and an encrypted
  backup are kept offline, in two places, by two people.
- The secret goes into a GitHub Actions secret
  `ARTIO_CONNECTOR_SIGNING_KEY` on an **environment** named `release`.
  That environment is restricted to tags `v*` and requires a reviewer's
  approval.
- The public line (`xogta-connectors-YYYY.pub`) is committed as
  `keys/xogta-connectors-YYYY.pub` and published on xogtatech.com.
  Operators put it in their `ARTIO_CONNECTORS_TRUSTED_KEYS` file.
- Rotation: publish the new public key beside the old, sign with the new,
  and drop the old after one release cycle. Revocation: say so on the
  website and in the changelog. Operators remove it from their trusted
  file, since there is no online revocation list.

### The workflow job

Add as `.github/workflows/release.yml` when the key exists. Until the secret
is configured, the signing steps skip themselves and the job publishes
nothing.

```yaml
name: release
on:
  push:
    tags: ["v*"]
permissions:
  contents: write
jobs:
  binaries:
    runs-on: ubuntu-24.04
    environment: release          # the reviewer gate, and where the secret lives
    env:
      SIGNING_KEY: ${{ secrets.ARTIO_CONNECTOR_SIGNING_KEY }}
    steps:
      - uses: actions/checkout@3d3c42e5aac5ba805825da76410c181273ba90b1 # v7.0.1
      - uses: actions/setup-go@d8cbb8045d7f43706b9177cceb36c1f91a6644d5 # v7.1.0
        with:
          go-version-file: go.mod
      - name: build
        run: |
          for target in linux/amd64 linux/arm64 darwin/arm64; do
            os=${target%/*}; arch=${target#*/}
            mkdir -p "dist/$os-$arch"
            GOOS=$os GOARCH=$arch go build -trimpath -o "dist/$os-$arch/artio-connector-mongodb" .
          done
      - name: sign (skipped until the key is configured)
        if: env.SIGNING_KEY != ''
        run: |
          umask 077
          key="$RUNNER_TEMP/release.key"
          printf '%s\n' "$SIGNING_KEY" > "$key"
          for exe in dist/*/artio-connector-mongodb; do
            go run github.com/xogtatech/artio-connect/cmd/artio-connect-sign@v1 sign \
              -key "$key" -version "${GITHUB_REF_NAME#v}" -network any "$exe"
          done
          rm -f "$key"
      - name: verify against the committed public key
        if: env.SIGNING_KEY != ''
        run: |
          go run github.com/xogtatech/artio-connect/cmd/artio-connect-sign@v1 verify \
            -keys keys/ dist/*/artio-connector-mongodb
      - name: attach to the release
        if: env.SIGNING_KEY != ''
        run: |
          for d in dist/*/; do
            tar -czf "artio-connector-mongodb-${GITHUB_REF_NAME}-$(basename "$d").tar.gz" -C "$d" .
          done
          gh release upload "$GITHUB_REF_NAME" artio-connector-mongodb-*.tar.gz
        env:
          GH_TOKEN: ${{ github.token }}
```

`-network any` because MongoDB deployments listen on many ports. A manifest
with a fixed port list would refuse every deployment on any other port.
Operators who want the network limited sign their own build with their
ports.

Before enabling it:
- pin `artio-connect-sign` to the artio-connect tag that has it, instead
  of `@v1`;
- commit the public key under `keys/`;
- run the job once on a pre-release tag and check the result with
  `artio-connect-sign verify` from a clean machine.
