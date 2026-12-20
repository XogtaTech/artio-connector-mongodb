// SPDX-License-Identifier: Apache-2.0

package fixtures

import (
	"context"
	"strconv"

	connect "github.com/xogtatech/artio-connect"
	"github.com/xogtatech/artio-connect/connectv2"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// The consistency case's collection, "ledger": ten accounts with a balance
// each, changed while a read of it is under way — two balances updated and
// two accounts opened — by whatever store a test runs against.

// LedgerDocs are the documents before the change, in _id order.
func LedgerDocs() []bson.D {
	out := make([]bson.D, 10)
	for i := range out {
		id := int64(i + 1)
		out[i] = bson.D{{Key: "_id", Value: id}, {Key: "account", Value: "acct-" + strconv.FormatInt(id, 10)},
			{Key: "balance", Value: int64(100)}}
	}

	return out
}

// LedgerUpdates are the balances the change sets, by _id.
var LedgerUpdates = map[int64]int64{3: 999, 9: 0}

// LedgerInserts are the documents the change adds.
func LedgerInserts() []bson.D {
	return []bson.D{
		{{Key: "_id", Value: int64(11)}, {Key: "account", Value: "acct-11"}, {Key: "balance", Value: int64(5)}},
		{{Key: "_id", Value: int64(0)}, {Key: "account", Value: "acct-0"}, {Key: "balance", Value: int64(7)}},
	}
}

// LedgerSchema is ledger's v2 schema.
var LedgerSchema = connectv2.Schema{Columns: []connectv2.Column{
	{Name: "_id", Type: connectv2.Int64, NotNull: true},
	{Name: "account", Type: connectv2.String},
	{Name: "balance", Type: connectv2.Int64},
}}

func ledgerRows(docs []bson.D) []connect.Row {
	out := make([]connect.Row, len(docs))
	for i, d := range docs {
		out[i] = connect.Row{Values: []string{strconv.FormatInt(d[0].Value.(int64), 10), d[1].Value.(string),
			strconv.FormatInt(d[2].Value.(int64), 10)}}
	}

	return out
}

// LedgerAfter is every document once the change is applied, in _id order.
func LedgerAfter() []bson.D {
	docs := LedgerDocs()
	for i := range docs {
		if b, ok := LedgerUpdates[docs[i][0].Value.(int64)]; ok {
			docs[i][2].Value = b
		}
	}
	ins := LedgerInserts()

	return append(append([]bson.D{ins[1]}, docs...), ins[0])
}

// Ledger is the consistency case over db.ledger: split into _id ranges of
// three documents and read one document per round trip, so that every
// split is open and part-read on the server when apply changes it.
func Ledger(db string, options map[string]string, apply func(ctx context.Context) error) connectv2.Fixture {
	cfg := connect.Config{Kind: "mongodb", Location: db + ".ledger",
		Options:    merge(options, map[string]string{"user": "tester", "split_documents": "3", "batch_size": "1"}),
		Credential: func(context.Context) (string, error) { return Password, nil }}

	return connectv2.Fixture{
		Name: db + ".ledger, changing", Config: cfg, Schema: LedgerSchema, Want: ledgerRows(LedgerDocs()),
		Change: &connectv2.Change{Apply: apply, After: ledgerRows(LedgerAfter())},
	}
}
