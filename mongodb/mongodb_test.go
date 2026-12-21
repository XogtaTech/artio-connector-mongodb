// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"context"
	"math"
	"math/big"
	"os"
	"strings"
	"testing"
	"time"

	connect "github.com/xogtatech/artio-connect"
	"github.com/xogtatech/artio-connect/connectv2"
	"github.com/xogtatech/artio-connector-mongodb/internal/fixtures"
	"go.mongodb.org/mongo-driver/v2/bson"
)

func useMemStore(t *testing.T) {
	t.Helper()
	data, err := os.ReadFile("../testdata/fake.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := memStoreFromJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	old := dial
	dial = func(ctx context.Context, o options, pw string) (store, error) { return m.login(pw) }
	t.Cleanup(func() { dial = old })
}

// The whole suite, in process, against the documents in memory.
func TestConformanceInProcess(t *testing.T) {
	useMemStore(t)
	connect.VerifyRegistration(t, Kind, fixtures.For(map[string]string{"uri": "127.0.0.1:1"})...)
}

func TestPlainDecimal(t *testing.T) {
	cases := []struct {
		coef string
		exp  int
		want string
	}{
		{"123450", -2, "1234.50"}, {"5", -3, "0.005"}, {"-5", -3, "-0.005"}, {"0", -2, "0.00"},
		{"-0", -2, "0.00"}, {"123", 40, "123" + strings.Repeat("0", 40)}, {"0", 5, "0"}, {"7", 0, "7"},
	}
	for _, c := range cases {
		n, _ := new(big.Int).SetString(c.coef, 10)
		if got := plainDecimal(n, c.exp); got != c.want {
			t.Errorf("plainDecimal(%s, %d) = %s, want %s", c.coef, c.exp, got, c.want)
		}
	}
	d, _ := bson.ParseDecimal128("1.23E+40")
	if s, _, _ := formatDecimal(d); s != "123"+strings.Repeat("0", 38) {
		t.Errorf("1.23E+40 = %s", s)
	}
	for in, want := range map[string]string{"NaN": "NaN", "Infinity": "Infinity", "-Infinity": "-Infinity", "-1.5E-3": "-0.0015"} {
		d, err := bson.ParseDecimal128(in)
		if err != nil {
			t.Fatal(err)
		}
		if s, _, _ := formatDecimal(d); s != want {
			t.Errorf("%s = %s, want %s", in, s, want)
		}
	}
}

func TestTextForms(t *testing.T) {
	doc, err := bson.Marshal(bson.D{
		{Key: "re", Value: bson.Regex{Pattern: "a", Options: "i"}},
		{Key: "ts", Value: bson.Timestamp{T: 1, I: 1}},
		{Key: "nested", Value: bson.D{{Key: "re", Value: bson.Regex{Pattern: "a"}}}},
		{Key: "nan", Value: bson.A{1.0 / zero(), -1.0 / zero()}},
		{Key: "neg", Value: -0.25},
	})
	if err != nil {
		t.Fatal(err)
	}
	raw := bson.Raw(doc)
	var scratch []byte
	for _, key := range []string{"re", "ts", "nested"} {
		if _, _, err := text(raw.Lookup(key), &scratch); err == nil {
			t.Errorf("%s has a text form; it must be an error", key)
		}
	}
	if s, _, _ := text(raw.Lookup("nan"), &scratch); s != `["Infinity","-Infinity"]` {
		t.Errorf("infinities in an array: %s", s)
	}
	if s, _, _ := text(raw.Lookup("neg"), &scratch); s != "-0.25" {
		t.Errorf("-0.25: %s", s)
	}
}

func zero() float64 { return 0 }

func TestOptions(t *testing.T) {
	bad := map[string]map[string]string{
		"names a user":                {"uri": "mongodb://u:secret@h:1"},
		"not supported":               {"uri": "h:1", "query": "{}"},
		"unknown option":              {"uri": "h:1", "password": "x"},
		"options.uri is":              {},
		"tls_skip_verify is":          {"uri": "h:1", "tls_skip_verify": "maybe"},
		"batch_size is":               {"uri": "h:1", "batch_size": "0"},
		"plaintext is":                {"uri": "h:1", "plaintext": "off"},
		"choose one":                  {"uri": "h:1", "plaintext": "true", "tls_skip_verify": "true"},
		"TLS is on unless":            {"uri": "mongodb://h:1/?tls=false"},
		"ssl=false; TLS":              {"uri": "mongodb://h:1/?ssl=false"},
		"tls=true; choose":            {"uri": "mongodb://h:1/?tls=true", "plaintext": "true"},
		"tls=\"yes\"":                 {"uri": "mongodb://h:1/?tls=yes"},
		"use options.tls_skip_verify": {"uri": "mongodb://h:1/?tlsInsecure=true"},
		"use options.tls_root_ca":     {"uri": "mongodb://h:1/?tlsCAFile=/ca.pem"},
	}
	for want, opts := range bad {
		_, err := parseOptions(connect.Config{Options: opts})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v, want %q", opts, err, want)
		}
		if err != nil && strings.Contains(err.Error(), "secret") {
			t.Errorf("an option error echoed the URI's password: %v", err)
		}
	}
	o, err := parseOptions(connect.Config{Options: map[string]string{"uri": "h1:1,h2:2"}})
	if err != nil || o.uri != "mongodb://h1:1,h2:2" {
		t.Errorf("a host list: %+v %v", o, err)
	}
}

func TestColumnsFor(t *testing.T) {
	got := columnsFor([]string{"_id", "b", "a"}, []string{"z", "a", "_id", "b", "c"})
	if strings.Join(got, ",") != "_id,b,a,c,z" {
		t.Errorf("columnsFor = %v", got)
	}
	if got := columnsFor(nil, nil); strings.Join(got, ",") != "_id" {
		t.Errorf("an empty collection's columns: %v", got)
	}
}

func TestDiscoveryInMemory(t *testing.T) {
	useMemStore(t)
	cfg := connect.Config{Kind: Kind, Options: map[string]string{"uri": "h:1", "user": "tester"},
		Credential: func(context.Context) (string, error) { return fixtures.Password, nil }}
	tables, err := Tables(context.Background(), cfg, connect.TablesRequest{})
	if err != nil || len(tables) != 4 || tables[3] != (connect.Table{Schema: "shop", Name: "people", Kind: "table"}) {
		t.Fatalf("tables: %+v %v", tables, err)
	}
	keys, err := Keys(context.Background(), cfg, connect.KeysRequest{Schema: "shop", Tables: []string{"people"}})
	if err != nil || len(keys) != 1 || strings.Join(keys[0].PrimaryKey, ",") != "_id" {
		t.Fatalf("keys: %+v %v", keys, err)
	}
	cfg.Credential = nil
	if _, err := Tables(context.Background(), cfg, connect.TablesRequest{}); err == nil ||
		!strings.Contains(err.Error(), "no credential") {
		t.Errorf("a user with no password: %v", err)
	}
}

// The v2 suite, in process, against the documents in memory: types,
// projection, the filters the store's own MongoDB semantics (match.go)
// evaluate, _id ranges, resume tokens and watermarks.
func TestV2ConformanceInProcess(t *testing.T) {
	useMemStore(t)
	connectv2.VerifyRegistration(t, Kind, fixtures.V2For("shop", map[string]string{"uri": "127.0.0.1:1"})...)
}

// What a plan reports pushed down: strings only under a binary collation,
// never on a field of mixed types, binData, or below a millisecond.
func TestPushdownIsReported(t *testing.T) {
	useMemStore(t)
	cfg := func(loc string) connect.Config {
		return connect.Config{Kind: Kind, Location: loc, Options: map[string]string{"uri": "h:1", "user": "tester"},
			Credential: func(context.Context) (string, error) { return fixtures.Password, nil }}
	}
	str := connectv2.StringValue
	for _, tc := range []struct {
		loc    string
		filter connectv2.Expr
		want   bool
	}{
		{"shop.people", connectv2.Eq("name", str("Ann")), true},
		{"shop.people", connectv2.Lt("name", str("Ann")), true},
		{"shop.collated", connectv2.Eq("kind", str("ann")), false},
		{"shop.collated", connectv2.IsNull("kind"), true},
		{"shop.events", connectv2.Eq("n", str("one")), false},
		{"shop.people", connectv2.Eq("blob", connectv2.BytesValue([]byte{1})), false},
		{"shop.people", connectv2.Gt("born", connectv2.TimestampTZValue(time.Unix(0, 1))), false},
		{"shop.people", connectv2.Gt("born", connectv2.TimestampTZValue(time.Unix(0, 1e6))), true},
		{"shop.people", connectv2.Lt("score", connectv2.Float64Value(math.NaN())), false},
		{"shop.events", connectv2.Eq("_id", str("not hex")), false},
		{"shop.events", connectv2.Or(connectv2.Eq("kind", str("a")), connectv2.Eq("n", str("1"))), false},
	} {
		p, err := plan(context.Background(), cfg(tc.loc), connectv2.ReadRequest{Filter: []connectv2.Expr{tc.filter}})
		if err != nil {
			t.Fatal(err)
		}
		if p.Applied[0] != tc.want {
			t.Errorf("%s %s: applied %v, want %v", tc.loc, tc.filter, p.Applied[0], tc.want)
		}
	}
}

// A watermark is a field of one type that no document lacks.
func TestAWatermarkMustBeEverywhere(t *testing.T) {
	useMemStore(t)
	for field, want := range map[string]string{"age": "missing or null", "n": "more than one", "nope": "no document"} {
		loc := "shop.people"
		if field == "n" {
			loc = "shop.events"
		}
		c := connect.Config{Kind: Kind, Location: loc, Options: map[string]string{"uri": "h:1", "user": "tester", "watermark": field},
			Credential: func(context.Context) (string, error) { return fixtures.Password, nil }}
		_, err := plan(context.Background(), c, connectv2.ReadRequest{})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%s: %v", field, err)
		}
	}
}

// The store's MongoDB semantics, where they differ from Eval's: across
// types, NaN, and $ne on a missing field.
func TestTheStoreMatchesAsMongoDBDoes(t *testing.T) {
	doc, _ := bson.Marshal(bson.D{{Key: "a", Value: int32(5)}, {Key: "s", Value: "x"}, {Key: "f", Value: math.NaN()}})
	for _, tc := range []struct {
		filter bson.D
		want   bool
	}{
		{bson.D{{Key: "a", Value: bson.D{{Key: "$lt", Value: int64(6)}}}}, true},
		{bson.D{{Key: "a", Value: bson.D{{Key: "$eq", Value: 5.0}}}}, true},
		{bson.D{{Key: "a", Value: bson.D{{Key: "$lt", Value: "z"}}}}, false},
		{bson.D{{Key: "f", Value: bson.D{{Key: "$lt", Value: 0.0}}}}, true},
		{bson.D{{Key: "f", Value: bson.D{{Key: "$eq", Value: math.NaN()}}}}, true},
		{bson.D{{Key: "missing", Value: bson.D{{Key: "$ne", Value: 1}}}}, true},
		{bson.D{{Key: "missing", Value: bson.D{{Key: "$ne", Value: 1}, {Key: "$type", Value: "int"}}}}, false},
		{bson.D{{Key: "s", Value: bson.D{{Key: "$exists", Value: true}, {Key: "$not", Value: bson.D{{Key: "$type", Value: bson.A{int32(10)}}}}}}}, true},
	} {
		f, _ := bson.Marshal(tc.filter)
		got, err := matches(doc, f)
		if err != nil || got != tc.want {
			t.Errorf("%v: %v %v, want %v", tc.filter, got, err, tc.want)
		}
	}
}
