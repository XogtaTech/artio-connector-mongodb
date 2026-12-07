// SPDX-License-Identifier: Apache-2.0

//go:build artio_fakestore

package mongodb

import (
	"context"
	"os"
)

// Built with -tags artio_fakestore, the executable reads from an in-memory
// deployment described by the file ARTIO_CONNECTOR_MONGODB_FAKE names, when
// that variable is set: the out-of-process conformance test's way to run with
// no server. (The platform passes ARTIO_CONNECTOR_* variables on.) A release
// build has no such tag, and so no such door.
func init() {
	path := os.Getenv("ARTIO_CONNECTOR_MONGODB_FAKE")
	if path == "" {
		return
	}
	dial = func(ctx context.Context, o options, pw string) (store, error) {
		data, err := os.ReadFile(path)
		if err != nil {
			return nil, err
		}
		m, err := memStoreFromJSON(data)
		if err != nil {
			return nil, err
		}
		return m.login(pw)
	}
}
