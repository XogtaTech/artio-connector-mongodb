// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"context"
	"os"
	"strings"
	"sync"
	"testing"

	"github.com/xogtatech/artio-connect/connectv2"
	"github.com/xogtatech/artio-connector-mongodb/internal/fixtures"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// ledgerStore is testdata/fake.json's deployment with shop.ledger added,
// and the change the consistency case applies to it: the updates and the
// inserts from two goroutines at once, each a new version of the store.
func ledgerStore(t *testing.T) (*memStore, func(context.Context) error) {
	t.Helper()
	data, err := os.ReadFile("../testdata/fake.json")
	if err != nil {
		t.Fatal(err)
	}
	m, err := memStoreFromJSON(data)
	if err != nil {
		t.Fatal(err)
	}
	raw := func(ds []bson.D) []bson.Raw {
		out := make([]bson.Raw, len(ds))
		for i, d := range ds {
			out[i], _ = bson.Marshal(d)
		}
		return out
	}
	m.put("shop", "ledger", raw(fixtures.LedgerDocs()))
	old := dial
	dial = func(ctx context.Context, o options, pw string) (store, error) { return m.login(pw) }
	t.Cleanup(func() { dial = old })

	var mu sync.Mutex
	apply := func(ctx context.Context) error {
		var wg sync.WaitGroup
		for _, change := range []func([]bson.Raw) []bson.Raw{
			func(docs []bson.Raw) []bson.Raw {
				out := make([]bson.Raw, len(docs))
				for i, d := range docs {
					id := d.Lookup("_id").Int64()
					if b, ok := fixtures.LedgerUpdates[id]; ok {
						d, _ = bson.Marshal(bson.D{{Key: "_id", Value: id}, {Key: "account", Value: d.Lookup("account").StringValue()},
							{Key: "balance", Value: b}})
					}
					out[i] = d
				}
				return out
			},
			func(docs []bson.Raw) []bson.Raw { return append(docs, raw(fixtures.LedgerInserts())...) },
		} {
			wg.Add(1)
			go func() {
				defer wg.Done()
				mu.Lock()
				defer mu.Unlock()
				m.put("shop", "ledger", change(append([]bson.Raw(nil), m.cur()["shop"]["ledger"]...)))
			}()
		}
		wg.Wait()
		return ctx.Err()
	}

	return m, apply
}

// The consistency case, in process: a snapshot read of shop.ledger, split
// four ways and part-read when two balances change and two accounts open,
// gives the ledger as it was; so do its splits reread and resumed, and a
// plan pinned to its snapshot, after the change.
func TestSnapshotReadUnderChange(t *testing.T) {
	_, apply := ledgerStore(t)
	connectv2.VerifyRegistration(t, Kind, fixtures.Ledger("shop", map[string]string{"uri": "127.0.0.1:1"}, apply))
}

// What a plan records: best effort unless a snapshot is asked for, and a
// snapshot that names the cluster time it reads at. A snapshot the server
// cannot serve fails the plan; it is never read as a later state.
func TestSnapshotPlans(t *testing.T) {
	ledgerStore(t)
	ctx := context.Background()
	f := fixtures.Ledger("shop", map[string]string{"uri": "127.0.0.1:1"}, nil)
	reg, err := connectv2.Lookup(Kind)
	if err != nil {
		t.Fatal(err)
	}
	r, err := connectv2.Prepare(ctx, reg, f.Config, connectv2.ReadRequest{})
	if err != nil || r.Plan.Consistency != connectv2.ConsistencyBestEffort || r.Plan.Snapshot != "" {
		t.Fatalf("a read that asks nothing: %v %q %q", err, r.Plan.Consistency, r.Plan.Snapshot)
	}
	r, err = connectv2.Prepare(ctx, reg, f.Config, connectv2.ReadRequest{Consistency: connectv2.ConsistencySnapshot})
	if err != nil || r.Plan.Consistency != connectv2.ConsistencySnapshot || r.Plan.Snapshot != "2.0" {
		t.Fatalf("a snapshot read: %v %q %q", err, r.Plan.Consistency, r.Plan.Snapshot)
	}
	if len(r.Plan.Splits) < 2 {
		t.Errorf("a snapshot read of ten documents at three a split has %d splits", len(r.Plan.Splits))
	}
	for _, c := range []struct{ snapshot, want string }{
		{"9.0", "must not be greater than the current clusterTime"},
		{"2.1", "SnapshotTooOld"},
		{"yesterday", "is not a snapshot this connector gave"},
		{"02.0", "is not a snapshot this connector gave"},
	} {
		_, err := connectv2.Prepare(ctx, reg, f.Config,
			connectv2.ReadRequest{Consistency: connectv2.ConsistencySnapshot, Snapshot: c.snapshot})
		if err == nil || !strings.Contains(err.Error(), c.want) {
			t.Errorf("a plan pinned to %q: %v, want %q", c.snapshot, err, c.want)
		}
	}
	// Open holds a snapshot read to its snapshot.
	split := r.Plan.Splits[0]
	for _, read := range []connectv2.ReadRequest{
		{Consistency: connectv2.ConsistencySnapshot},
		{Snapshot: "2.0"},
	} {
		if _, err := reg.Open(ctx, f.Config, connectv2.OpenRequest{Read: read, Split: split}); err == nil {
			t.Errorf("Open accepted %+v", read)
		}
	}
}
