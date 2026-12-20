// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"context"
	"encoding/json"
	"errors"
	"sort"
	"sync"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// memStore is a deployment held in memory, for the connector's tests: the
// conformance suite runs against it with no server, in process and — built
// with the artio_fakestore tag — out of process. Nothing else uses it.
type memStore struct {
	password   string // the one a login must give, when set
	state      *memState
	pinned     int             // a snapshot view's version; -1 reads the latest
	views      map[string]bool // "db.coll"
	collations map[string]bool // "db.coll" with a default collation
}

// memState is every version of the deployment's documents, as a replica
// set's history is: version i is cluster time {T: i+1}. Nothing is dropped.
type memState struct {
	mu       sync.RWMutex
	versions []map[string]map[string][]bson.Raw
}

// cur is the documents this store reads: its snapshot's, or the latest.
func (m *memStore) cur() map[string]map[string][]bson.Raw {
	m.state.mu.RLock()
	defer m.state.mu.RUnlock()
	if m.pinned >= 0 {
		return m.state.versions[m.pinned]
	}

	return m.state.versions[len(m.state.versions)-1]
}

// put replaces a collection's documents, as a new version: what the tests
// change a deployment with.
func (m *memStore) put(db, coll string, docs []bson.Raw) {
	m.state.mu.Lock()
	defer m.state.mu.Unlock()
	last := m.state.versions[len(m.state.versions)-1]
	next := make(map[string]map[string][]bson.Raw, len(last)+1)
	for d, colls := range last {
		next[d] = colls
	}
	colls := make(map[string][]bson.Raw, len(last[db])+1)
	for c, ds := range last[db] {
		colls[c] = ds
	}
	colls[coll] = append([]bson.Raw(nil), docs...)
	next[db] = colls
	m.state.versions = append(m.state.versions, next)
}

// snapshot is a view of one version, as a snapshot session is: at, or the
// latest when at is zero.
func (m *memStore) snapshot(ctx context.Context, at bson.Timestamp) (store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	m.state.mu.RLock()
	n := len(m.state.versions)
	m.state.mu.RUnlock()
	v := *m
	switch {
	case at.IsZero():
		v.pinned = n - 1
	case at.I != 0 || at.T < 1:
		return nil, errors.New("(SnapshotTooOld) Read timestamp is older than the oldest available timestamp.")
	case int(at.T) > n:
		return nil, errors.New("(InvalidOptions) readConcern atClusterTime value must not be greater than the current clusterTime.")
	default:
		v.pinned = int(at.T) - 1
	}

	return &v, nil
}

func (m *memStore) snapshotTime() bson.Timestamp {
	if m.pinned < 0 {
		return bson.Timestamp{}
	}

	return bson.Timestamp{T: uint32(m.pinned + 1)} // #nosec G115 -- pinned is >= 0 here and at most n-1, n the in-memory version count (checked in snapshot), so pinned+1 fits
}

func (m *memStore) login(pw string) (store, error) {
	if m.password != "" && pw != m.password {
		return nil, errors.New("mongodb: connection() error occurred during connection handshake: auth error: authentication failed")
	}
	return m, nil
}

func (m *memStore) close(context.Context) error { return nil }

func (m *memStore) describe(ctx context.Context, db, coll string) (collectionInfo, error) {
	docs, ok := m.cur()[db][coll]
	if !ok {
		return collectionInfo{}, errors.New("no such collection")
	}
	types := map[string]map[string]bool{}
	var names, first []string
	for i, d := range docs {
		elems, err := d.Elements()
		if err != nil {
			return collectionInfo{}, err
		}
		for _, e := range elems {
			if i == 0 {
				first = append(first, e.Key())
			}
			if types[e.Key()] == nil {
				types[e.Key()] = map[string]bool{}
				names = append(names, e.Key())
			}
			types[e.Key()][aliases[e.Value().Type]] = true
		}
	}
	all := make([]field, len(names))
	for i, n := range names {
		all[i].Name = n
		for t := range types[n] {
			all[i].Types = append(all[i].Types, t)
		}
	}

	return collectionInfo{fields: orderFields(first, all), view: m.views[db+"."+coll],
		collation: m.collations[db+"."+coll]}, ctx.Err()
}

func (m *memStore) find(ctx context.Context, db, coll string, q findQuery) (cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	docs, err := m.matching(db, coll, q.filter)
	if err != nil {
		return nil, err
	}
	if q.byID {
		sortByID(docs)
	}
	return &memCursor{docs: docs, i: -1}, nil
}

func (m *memStore) matching(db, coll string, filter bson.D) ([]bson.Raw, error) {
	all := m.cur()[db][coll]
	if filter == nil {
		return append([]bson.Raw(nil), all...), nil
	}
	f, err := bson.Marshal(filter)
	if err != nil {
		return nil, err
	}
	var out []bson.Raw
	for _, d := range all {
		ok, err := matches(d, f)
		if err != nil {
			return nil, err
		}
		if ok {
			out = append(out, d)
		}
	}
	return out, nil
}

func sortByID(docs []bson.Raw) {
	sort.SliceStable(docs, func(i, j int) bool { return sortKey(docs[i].Lookup("_id"), docs[j].Lookup("_id")) < 0 })
}

func (m *memStore) count(_ context.Context, db, coll string, filter bson.D) (int64, error) {
	docs, err := m.matching(db, coll, filter)
	return int64(len(docs)), err
}

func (m *memStore) idBounds(_ context.Context, db, coll string, n int) ([]bson.RawValue, error) {
	docs := append([]bson.Raw(nil), m.cur()[db][coll]...)
	sortByID(docs)
	var out []bson.RawValue
	for k := 0; k < n; k++ {
		if start := k * len(docs) / n; start < len(docs) && (k == 0 || start > (k-1)*len(docs)/n) {
			out = append(out, docs[start].Lookup("_id"))
		}
	}
	return out, nil
}

func (m *memStore) databases(context.Context) ([]string, error) {
	var out []string
	for db := range m.cur() {
		out = append(out, db)
	}
	sort.Strings(out)
	return out, nil
}

func (m *memStore) collections(_ context.Context, db string) ([]collection, error) {
	var out []collection
	for name := range m.cur()[db] {
		out = append(out, collection{name: name, view: m.views[db+"."+name], collation: m.collations[db+"."+name]})
	}
	sort.Slice(out, func(i, j int) bool { return out[i].name < out[j].name })
	return out, nil
}

type memCursor struct {
	docs []bson.Raw
	i    int
	err  error
}

func (c *memCursor) Next(ctx context.Context) bool {
	if c.err != nil {
		return false
	}
	if err := ctx.Err(); err != nil {
		c.err = err
		return false
	}
	c.i++
	return c.i < len(c.docs)
}
func (c *memCursor) Current() bson.Raw           { return c.docs[c.i] }
func (c *memCursor) RemainingBatchLength() int   { return max(len(c.docs)-c.i-1, 0) }
func (c *memCursor) Err() error                  { return c.err }
func (c *memCursor) Close(context.Context) error { return nil }

// memStoreFromJSON builds a memStore from
// {"password": "...", "databases": {"db": {"coll": [<extended JSON document>, ...]}}, "views": ["db.coll"],
// "collations": ["db.coll"]}, the last naming collections with a language's default collation.
func memStoreFromJSON(data []byte) (*memStore, error) {
	var raw struct {
		Password   string                                  `json:"password"`
		Databases  map[string]map[string][]json.RawMessage `json:"databases"`
		Views      []string                                `json:"views"`
		Collations []string                                `json:"collations"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	dbs := map[string]map[string][]bson.Raw{}
	m := &memStore{password: raw.Password, state: &memState{versions: []map[string]map[string][]bson.Raw{dbs}},
		pinned: -1, views: map[string]bool{}, collations: map[string]bool{}}
	for db, colls := range raw.Databases {
		dbs[db] = map[string][]bson.Raw{}
		for coll, docs := range colls {
			dbs[db][coll] = []bson.Raw{}
			for _, d := range docs {
				var doc bson.Raw
				if err := bson.UnmarshalExtJSON(d, false, &doc); err != nil {
					return nil, err
				}
				dbs[db][coll] = append(dbs[db][coll], doc)
			}
		}
	}
	for _, v := range raw.Views {
		m.views[v] = true
	}
	for _, c := range raw.Collations {
		m.collations[c] = true
	}
	return m, nil
}
