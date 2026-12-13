// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"context"
	"encoding/json"
	"errors"
	"sort"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// memStore is a deployment held in memory, for the connector's tests: the
// conformance suite runs against it with no server, in process and — built
// with the artio_fakestore tag — out of process. Nothing else uses it.
type memStore struct {
	password   string // the one a login must give, when set
	dbs        map[string]map[string][]bson.Raw
	views      map[string]bool // "db.coll"
	collations map[string]bool // "db.coll" with a default collation
}

func (m *memStore) login(pw string) (store, error) {
	if m.password != "" && pw != m.password {
		return nil, errors.New("mongodb: connection() error occurred during connection handshake: auth error: authentication failed")
	}
	return m, nil
}

func (m *memStore) close(context.Context) error { return nil }

func (m *memStore) describe(ctx context.Context, db, coll string) (collectionInfo, error) {
	docs, ok := m.dbs[db][coll]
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
	if filter == nil {
		return append([]bson.Raw(nil), m.dbs[db][coll]...), nil
	}
	f, err := bson.Marshal(filter)
	if err != nil {
		return nil, err
	}
	var out []bson.Raw
	for _, d := range m.dbs[db][coll] {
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
	docs := append([]bson.Raw(nil), m.dbs[db][coll]...)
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
	for db := range m.dbs {
		out = append(out, db)
	}
	sort.Strings(out)
	return out, nil
}

func (m *memStore) collections(_ context.Context, db string) ([]collection, error) {
	var out []collection
	for name := range m.dbs[db] {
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
	m := &memStore{password: raw.Password, dbs: map[string]map[string][]bson.Raw{}, views: map[string]bool{},
		collations: map[string]bool{}}
	for db, colls := range raw.Databases {
		m.dbs[db] = map[string][]bson.Raw{}
		for coll, docs := range colls {
			m.dbs[db][coll] = []bson.Raw{}
			for _, d := range docs {
				var doc bson.Raw
				if err := bson.UnmarshalExtJSON(d, false, &doc); err != nil {
					return nil, err
				}
				m.dbs[db][coll] = append(m.dbs[db][coll], doc)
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
