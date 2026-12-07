// SPDX-License-Identifier: Apache-2.0

// Package fixtures is the conformance fixtures the connector's tests share:
// the documents in testdata/fake.json, and the rows they must read as. The
// same fixtures run in process against an in-memory store, out of process
// against the same store, and out of process against a real server seeded
// with the same documents — so a difference between the three is the
// connector's, not the test's.
package fixtures

import (
	"context"

	connect "github.com/xogtatech/artio-connect"
)

// Password is the one testdata/fake.json's store accepts. It carries the
// characters escaping changes, as the suite's own sentinel does.
const Password = "fake p@ss/w+rd%:1"

// Columns of shop.people: _id, the first document's fields in its order,
// then the rest sorted.
var Columns = []string{"_id", "name", "age", "score", "balance", "active", "born", "oid", "blob", "tags", "addr", "note"}

func p(bs ...bool) []bool { return bs }

// People is shop.people as rows.
var People = []connect.Row{
	{
		Values: []string{"1", "Ann", "42", "1.5", "1234.50", "true", "1980-02-03T04:05:06.789Z",
			"64b7f0c2a1b2c3d4e5f60718", "deadbeef", `["a",1,null,2.5]`,
			`{"city":"Oslo","zip":"0150","at":"2020-01-01T00:00:00Z"}`, ""},
		Present: p(true, true, true, true, true, true, true, true, true, true, true, false),
	},
	{
		Values:  []string{"2", "", "", "", "", "", "", "", "", "", "", "line\nbreak \"quoted\""},
		Present: p(true, true, false, false, false, false, false, false, false, false, false, true),
	},
	{
		Values:  []string{"3", "Zoë 漢字", "-9223372036854775808", "1000000000000000000000", "0.00", "", "", "", "", "", "", ""},
		Present: p(true, true, true, true, true, false, false, false, false, false, false, false),
	},
}

// For returns the fixtures with the connection options given: shop.people
// with a password, and shop.empty.
func For(options map[string]string) []connect.Fixture {
	withUser := map[string]string{"user": "tester"}
	for k, v := range options {
		withUser[k] = v
	}
	cred := func(context.Context) (string, error) { return Password, nil }
	return []connect.Fixture{
		{Name: "shop.people", Config: connect.Config{Kind: "mongodb", Location: "shop.people",
			Options: withUser, Credential: cred}, Want: People},
		{Name: "shop.empty", Config: connect.Config{Kind: "mongodb", Location: "empty",
			Options: merge(withUser, map[string]string{"database": "shop"}), Credential: cred}},
	}
}

func merge(a, b map[string]string) map[string]string {
	out := map[string]string{}
	for k, v := range a {
		out[k] = v
	}
	for k, v := range b {
		out[k] = v
	}
	return out
}
