// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"context"
	"math/big"
	"os"
	"strings"
	"testing"

	connect "github.com/xogtatech/artio-connect"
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
		"names a user":       {"uri": "mongodb://u:secret@h:1"},
		"not supported":      {"uri": "h:1", "query": "{}"},
		"unknown option":     {"uri": "h:1", "password": "x"},
		"options.uri is":     {},
		"tls_skip_verify is": {"uri": "h:1", "tls_skip_verify": "maybe"},
		"batch_size is":      {"uri": "h:1", "batch_size": "0"},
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
	if err != nil || len(tables) != 2 || tables[1] != (connect.Table{Schema: "shop", Name: "people", Kind: "table"}) {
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
