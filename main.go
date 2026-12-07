// SPDX-License-Identifier: Apache-2.0

// Command artio-connector-mongodb is the MongoDB connector as a program of
// its own, for a platform that runs connectors out of process: install it in
// the platform's connectors directory and the platform reads "kind: mongodb"
// without being rebuilt. See README.md.
package main

import (
	"github.com/xogtatech/artio-connect/process"

	_ "github.com/xogtatech/artio-connector-mongodb/mongodb" // registers "mongodb"
)

func main() { process.Serve() }
