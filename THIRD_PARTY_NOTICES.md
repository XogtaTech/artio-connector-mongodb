# Third-party notices

artio-connector-mongodb carries no vendored source. Everything below is a
dependency, not a derivation.

## Direct dependencies

| Module | Version | Licence | Used for |
|---|---|---|---|
| `go.mongodb.org/mongo-driver/v2` | v2.11.0 | Apache-2.0 | the MongoDB driver |
| `github.com/xogtatech/artio-connect` | v1.3.1-0.20261220145733-48e4077ca250 | Apache-2.0 | the connector contract (Xogta Technologies Limited) |

`mongo-driver` is published by MongoDB, Inc. (Copyright (C) MongoDB, Inc.
2017-present). It ships its own `THIRD-PARTY-NOTICES` file, which travels with
the module and lists the code it carries from other projects; a binary built
from this tree should carry that file too.

## Modules the driver and artio-connect bring

These are every non-standard-library module compiled into the connector
binary at the versions pinned in `go.mod` today.

| Module | Version | Licence |
|---|---|---|
| `github.com/klauspost/compress` | v1.20.3 | Apache-2.0; some packages BSD-3-Clause or MIT |
| `github.com/xdg-go/scram` | v1.4.0 | Apache-2.0 |
| `github.com/xdg-go/stringprep` | v1.0.4 | Apache-2.0 |
| `github.com/youmark/pkcs8` | v0.0.0-20240726163527-a2c0da244d78 | MIT |
| `golang.org/x/crypto` | v0.60.0 | BSD-3-Clause |
| `golang.org/x/net` | v0.64.0 | BSD-3-Clause |
| `golang.org/x/sync` | v0.25.0 | BSD-3-Clause |
| `golang.org/x/sys` | v0.50.0 | BSD-3-Clause; Linux builds only, through artio-connect's sandbox |
| `golang.org/x/text` | v0.45.0 | BSD-3-Clause |

Each module's licence text travels with the module. The MIT and BSD licences
ask that their copyright notice and licence text accompany a redistributed
binary.

## Trademarks

MongoDB is a trademark of MongoDB, Inc. Its use here names the system this
connector reads and does not imply affiliation or endorsement.

## What this file is not

A guarantee about tomorrow's versions. `go mod graph` is the authority on the
full set, and a binary distributor should run it.
