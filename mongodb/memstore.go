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
	password string // the one a login must give, when set
	dbs      map[string]map[string][]bson.Raw
	views    map[string]bool // "db.coll"
}

func (m *memStore) login(pw string) (store, error) {
	if m.password != "" && pw != m.password {
		return nil, errors.New("mongodb: connection() error occurred during connection handshake: auth error: authentication failed")
	}
	return m, nil
}

func (m *memStore) close(context.Context) error { return nil }

func (m *memStore) schema(ctx context.Context, db, coll string) ([]string, bool, error) {
	docs, ok := m.dbs[db][coll]
	if !ok {
		return nil, false, errors.New("no such collection")
	}
	seen := map[string]bool{}
	var all, first []string
	for i, d := range docs {
		elems, err := d.Elements()
		if err != nil {
			return nil, false, err
		}
		for _, e := range elems {
			if i == 0 {
				first = append(first, e.Key())
			}
			if !seen[e.Key()] {
				seen[e.Key()] = true
				all = append(all, e.Key())
			}
		}
	}
	return columnsFor(first, all), m.views[db+"."+coll], ctx.Err()
}

func (m *memStore) find(ctx context.Context, db, coll string, _ bool, _ int32) (cursor, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	return &memCursor{docs: m.dbs[db][coll], i: -1}, nil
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
		out = append(out, collection{name: name, view: m.views[db+"."+name]})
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
func (c *memCursor) Err() error                  { return c.err }
func (c *memCursor) Close(context.Context) error { return nil }

// memStoreFromJSON builds a memStore from
// {"password": "...", "databases": {"db": {"coll": [<extended JSON document>, ...]}}, "views": ["db.coll"]}.
func memStoreFromJSON(data []byte) (*memStore, error) {
	var raw struct {
		Password  string                                  `json:"password"`
		Databases map[string]map[string][]json.RawMessage `json:"databases"`
		Views     []string                                `json:"views"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		return nil, err
	}
	m := &memStore{password: raw.Password, dbs: map[string]map[string][]bson.Raw{}, views: map[string]bool{}}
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
	return m, nil
}
