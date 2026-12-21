// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"context"
	"errors"
	"fmt"
	"sort"
	"strings"

	connect "github.com/xogtatech/artio-connect"
)

// Tables lists the collections a person could onboard: Schema is the
// database, Name the collection, Kind table or view. TablesRequest.Schema, or
// else options.database, narrows it to one database; with neither, every
// database but the server's own (admin, local, config). The system.*
// collections are left out.
func Tables(ctx context.Context, cfg connect.Config, req connect.TablesRequest) ([]connect.Table, error) {
	st, scrub, dbs, err := discover(ctx, cfg, req.Schema)
	if err != nil {
		return nil, err
	}
	defer st.close(context.Background())
	var out []connect.Table
	for _, db := range dbs {
		colls, err := st.collections(ctx, db)
		if err != nil {
			return nil, scrub(fmt.Errorf("mongodb: listing %s: %w", db, err))
		}
		for _, c := range colls {
			if strings.HasPrefix(c.name, "system.") {
				continue
			}
			kind := connect.KindTable
			if c.view {
				kind = connect.KindView
			}
			out = append(out, connect.Table{Schema: db, Name: c.name, Kind: kind})
		}
	}
	sort.Slice(out, func(i, j int) bool {
		if out[i].Schema != out[j].Schema {
			return out[i].Schema < out[j].Schema
		}
		return out[i].Name < out[j].Name
	})

	return out, nil
}

// Keys reports _id as every collection's primary key — MongoDB keeps it
// unique and present in every document — and as NOT NULL with the fields a
// $jsonSchema validator requires. A view has no key: it may not carry _id,
// and nothing makes it unique if it does.
func Keys(ctx context.Context, cfg connect.Config, req connect.KeysRequest) ([]connect.TableKeys, error) {
	st, scrub, dbs, err := discover(ctx, cfg, req.Schema)
	if err != nil {
		return nil, err
	}
	defer st.close(context.Background())
	if len(dbs) != 1 {
		return nil, errors.New("mongodb: keys needs a database: KeysRequest.Schema or options.database")
	}
	db := dbs[0]
	colls, err := st.collections(ctx, db)
	if err != nil {
		return nil, scrub(fmt.Errorf("mongodb: listing %s: %w", db, err))
	}
	want := map[string]bool{}
	for _, t := range req.Tables {
		want[t] = true
	}
	var out []connect.TableKeys
	for _, c := range colls {
		if strings.HasPrefix(c.name, "system.") || (len(want) > 0 && !want[c.name]) {
			continue
		}
		k := connect.TableKeys{Schema: db, Name: c.name}
		if !c.view {
			k.PrimaryKey = []string{"_id"}
			k.NotNull = []string{"_id"}
			for _, r := range c.required {
				if r != "_id" {
					k.NotNull = append(k.NotNull, r)
				}
			}
		}
		out = append(out, k)
	}
	sort.Slice(out, func(i, j int) bool { return out[i].Name < out[j].Name })

	return out, nil
}

// discover connects for Tables and Keys and says which databases to look at.
func discover(ctx context.Context, cfg connect.Config, schema string) (store, func(error) error, []string, error) {
	if err := ctx.Err(); err != nil {
		return nil, nil, nil, err
	}
	o, err := parseOptions(cfg)
	if err != nil {
		return nil, nil, nil, err
	}
	pw, err := password(ctx, cfg, o)
	if err != nil {
		return nil, nil, nil, err
	}
	scrub := scrubber(pw, o.keyPassword)
	st, err := dial(ctx, o, pw)
	if err != nil {
		return nil, nil, nil, scrub(err)
	}
	db := schema
	if db == "" {
		db = o.database
	}
	if db != "" {
		return st, scrub, []string{db}, nil
	}
	dbs, err := st.databases(ctx)
	if err != nil {
		_ = st.close(context.Background())
		return nil, nil, nil, scrub(fmt.Errorf("mongodb: listing databases: %w", err))
	}
	sort.Strings(dbs)

	return st, scrub, dbs, nil
}
