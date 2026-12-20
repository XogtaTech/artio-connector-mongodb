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
	"time"

	connect "github.com/xogtatech/artio-connect"
	"github.com/xogtatech/artio-connect/connectv2"
)

// Password is the one testdata/fake.json's store accepts. It carries the
// characters escaping changes, as the suite's own sentinel does.
const Password = "fake p@ss/w+rd%:1" // #nosec G101 -- test fixture: the in-memory fake store's password

// Columns of shop.people: _id, the first document's fields in its order,
// then the rest sorted.
var Columns = []string{"_id", "name", "age", "score", "balance", "active", "born", "oid", "blob", "tags", "addr", "note"}

func p(bs ...bool) []bool { return bs }

// People is shop.people as rows, in the v1 text forms. balance is a
// Decimal128 in every document that has it, so a decimal, written with the
// fewest digits: 1234.50 is 1234.5, and -0.00 is 0.
var People = []connect.Row{
	{
		Values: []string{"1", "Ann", "42", "1.5", "1234.5", "true", "1980-02-03T04:05:06.789Z",
			"64b7f0c2a1b2c3d4e5f60718", "deadbeef", `["a",1,null,2.5]`,
			`{"city":"Oslo","zip":"0150","at":"2020-01-01T00:00:00Z"}`, ""},
		Present: p(true, true, true, true, true, true, true, true, true, true, true, false),
	},
	{
		Values:  []string{"2", "", "", "", "", "", "", "", "", "", "", "line\nbreak \"quoted\""},
		Present: p(true, true, false, false, false, false, false, false, false, false, false, true),
	},
	{
		Values:  []string{"3", "Zoë 漢字", "-9223372036854775808", "1000000000000000000000", "0", "", "", "", "", "", "", ""},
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

// PeopleSchema is shop.people's v2 schema: a field is typed when every
// value it holds has one BSON type, and text otherwise.
var PeopleSchema = connectv2.Schema{Columns: []connectv2.Column{
	{Name: "_id", Type: connectv2.Int64, NotNull: true},
	{Name: "name", Type: connectv2.String},
	{Name: "age", Type: connectv2.Int64},
	{Name: "score", Type: connectv2.Float64},
	{Name: "balance", Type: connectv2.Decimal(0, 0)},
	{Name: "active", Type: connectv2.Bool},
	{Name: "born", Type: connectv2.TimestampTZ},
	{Name: "oid", Type: connectv2.String},
	{Name: "blob", Type: connectv2.Bytes},
	{Name: "tags", Type: connectv2.String},
	{Name: "addr", Type: connectv2.String},
	{Name: "note", Type: connectv2.String},
}}

// Events is shop.events: ObjectId keys, a date to use as a watermark, and n,
// which mixes int, string and double, so it is text.
var Events = []connect.Row{
	{Values: []string{"64b7f0c2a1b2c3d4e5f60701", "2026-09-01T10:00:00.001Z", "a", "1", "10.5"}},
	{Values: []string{"64b7f0c2a1b2c3d4e5f60702", "2026-09-02T10:00:00Z", "B", "one", "-3"}},
	{Values: []string{"64b7f0c2a1b2c3d4e5f6070a", "2026-09-03T10:00:00Z", "b", "", ""}, Present: p(true, true, true, false, false)},
	{Values: []string{"64b7f0c2a1b2c3d4e5f6070b", "2026-09-04T10:00:00.5Z", "a ", "2.5", "0.001"}},
	{Values: []string{"74b7f0c2a1b2c3d4e5f60700", "2026-09-05T10:00:00Z", "Zoë 😀", "3", "0"}},
}

// EventsSchema is shop.events' v2 schema.
var EventsSchema = connectv2.Schema{Columns: []connectv2.Column{
	{Name: "_id", Type: connectv2.String, NotNull: true},
	{Name: "at", Type: connectv2.TimestampTZ},
	{Name: "kind", Type: connectv2.String},
	{Name: "n", Type: connectv2.String},
	{Name: "amount", Type: connectv2.Decimal(0, 0)},
}}

// Collated is shop.collated, whose default collation is a language's
// (case-insensitive on the server), so string comparisons are not pushed
// down.
var Collated = []connect.Row{
	{Values: []string{"1", "Ann"}}, {Values: []string{"2", "ann"}}, {Values: []string{"3", "ANN"}},
}

// V2For returns the contract v2 fixtures: shop.people read whole, in _id
// ranges of one document with _id as watermark, and projected through the
// suite; shop.events in ranges of two, with at as the watermark; shop.empty;
// and shop.collated.
func V2For(db string, options map[string]string) []connectv2.Fixture {
	v1 := For(options)
	str := connectv2.StringValue
	at := func(d, ms int) connectv2.Value {
		return connectv2.TimestampTZValue(time.Date(2026, 9, d, 10, 0, 0, ms*int(time.Millisecond), time.UTC))
	}
	peopleFilters := [][]connectv2.Expr{
		{connectv2.Eq("name", str("Ann"))},
		{connectv2.Lt("name", str("Zo"))},
		{connectv2.Gt("balance", connectv2.DecimalValue("0"))},
		{connectv2.Eq("balance", connectv2.DecimalValue("1234.5"))},
		{connectv2.Le("score", connectv2.Float64Value(1.5))},
		{connectv2.Ne("age", connectv2.Int64Value(42))},
		{connectv2.Eq("active", connectv2.BoolValue(true))},
		{connectv2.Ge("born", connectv2.TimestampTZValue(time.Date(1980, 2, 3, 4, 5, 6, 789000000, time.UTC)))},
		{connectv2.Gt("born", connectv2.TimestampTZValue(time.Date(1980, 2, 3, 4, 5, 6, 788999999, time.UTC)))}, // below a millisecond: not pushed
		{connectv2.Eq("oid", str("64b7f0c2a1b2c3d4e5f60718"))},
		{connectv2.Eq("blob", connectv2.BytesValue([]byte{0xde, 0xad, 0xbe, 0xef}))}, // binData: not pushed
		{connectv2.Eq("tags", str(`["a",1,null,2.5]`))},                              // text: not pushed
		{connectv2.IsNull("note")},
		{connectv2.Or(connectv2.IsNotNull("note"), connectv2.Eq("_id", connectv2.Int64Value(3)))},
	}
	eventFilters := [][]connectv2.Expr{
		{connectv2.Gt("at", at(2, 0))},
		{connectv2.Eq("kind", str("a"))}, // not "a ", not "A"
		{connectv2.In("kind", str("b"), str("Zoë 😀"))},
		{connectv2.Ge("_id", str("64b7f0c2a1b2c3d4e5f6070a"))},
		{connectv2.Lt("amount", connectv2.DecimalValue("1"))},
		{connectv2.Eq("n", str("one"))}, // mixed types: not pushed
	}
	with := func(f connect.Fixture, opts map[string]string) connect.Config {
		c := f.Config
		c.Options = merge(c.Options, opts)
		return c
	}
	events := connect.Config{Kind: "mongodb", Location: db + ".events", Options: v1[0].Config.Options,
		Credential: v1[0].Config.Credential}
	collated := events
	collated.Location = db + ".collated"
	people := v1[0]
	people.Config.Location = db + ".people"

	return []connectv2.Fixture{
		{Name: "shop.people", Config: people.Config, Schema: PeopleSchema, Want: People, Filters: peopleFilters},
		{Name: "shop.people in ranges", Config: with(people, map[string]string{"split_documents": "1", "watermark": "_id"}),
			Schema: PeopleSchema, Want: People, Filters: peopleFilters},
		{Name: "shop.events in ranges", Config: with(connect.Fixture{Config: events}, map[string]string{"split_documents": "2", "watermark": "at"}),
			Schema: EventsSchema, Want: Events, Filters: eventFilters},
		{Name: "shop.empty", Config: with(v1[1], map[string]string{"database": db})},
		{Name: "shop.collated", Config: collated, Want: Collated,
			Filters: [][]connectv2.Expr{{connectv2.Eq("kind", str("ann"))}, {connectv2.Lt("kind", str("b"))}}},
	}
}
