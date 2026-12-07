// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"context"
	"errors"
	"fmt"
	"net/url"
	"time"

	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	mopts "go.mongodb.org/mongo-driver/v2/mongo/options"
)

// store is what the connector needs from a MongoDB deployment. An interface
// so that the connector's own tests can run the whole conformance suite
// against documents in memory, as well as against a server when one is
// available.
type store interface {
	// schema is a collection's columns, and whether it is a view.
	schema(ctx context.Context, db, coll string) (cols []string, view bool, err error)
	find(ctx context.Context, db, coll string, byID bool, batch int32) (cursor, error)
	databases(ctx context.Context) ([]string, error)
	collections(ctx context.Context, db string) ([]collection, error)
	close(ctx context.Context) error
}

type cursor interface {
	Next(ctx context.Context) bool
	Current() bson.Raw
	Err() error
	Close(ctx context.Context) error
}

type collection struct {
	name     string
	view     bool
	required []string // a $jsonSchema validator's required fields
}

// dial connects. A variable for the tests' in-memory store.
var dial = dialServer

func dialServer(ctx context.Context, o options, pw string) (store, error) {
	opts := mopts.Client().ApplyURI(o.uri).SetAppName("artio-connector-mongodb").
		// Long enough for a replica set to elect; short enough that a wrong
		// host is an error in seconds rather than the driver's thirty.
		SetServerSelectionTimeout(15 * time.Second)
	if o.user != "" {
		// The password goes to the driver as a field, never inside a URI:
		// there is no string holding it for an error to echo.
		cred := mopts.Credential{Username: o.user, Password: pw, PasswordSet: true}
		if opts.Auth != nil {
			cred.AuthSource = opts.Auth.AuthSource
			cred.AuthMechanism = opts.Auth.AuthMechanism
			cred.AuthMechanismProperties = opts.Auth.AuthMechanismProperties
		}
		// The driver reads authSource and authMechanism from a URI only
		// when the URI names a user, which this connector's never does; read
		// them here, or a user made outside admin could never sign in.
		if q, err := url.Parse(o.uri); err == nil {
			if v := q.Query().Get("authSource"); v != "" && cred.AuthSource == "" {
				cred.AuthSource = v
			}
			if v := q.Query().Get("authMechanism"); v != "" && cred.AuthMechanism == "" {
				cred.AuthMechanism = v
			}
		}
		opts.SetAuth(cred)
	}
	tc, err := o.tlsConfig()
	if err != nil {
		return nil, err
	}
	if tc != nil {
		opts.SetTLSConfig(tc)
	}
	if err := opts.Validate(); err != nil {
		return nil, fmt.Errorf("mongodb: options.uri: %w", err)
	}
	client, err := mongo.Connect(opts)
	if err != nil {
		return nil, fmt.Errorf("mongodb: %w", err)
	}

	return &server{client: client}, nil
}

type server struct{ client *mongo.Client }

func (s *server) close(ctx context.Context) error { return s.client.Disconnect(ctx) }

// schema asks the server for every top-level field name in the collection.
// The work happens where the data is: one pass, and only the names cross
// the network.
func (s *server) schema(ctx context.Context, db, coll string) ([]string, bool, error) {
	colls, err := s.collections(ctx, db)
	if err != nil {
		return nil, false, err
	}
	view, exists := false, false
	for _, c := range colls {
		if c.name == coll {
			view, exists = c.view, true
		}
	}
	if !exists {
		return nil, false, errors.New("no such collection")
	}
	c := s.client.Database(db).Collection(coll)
	pipeline := mongo.Pipeline{
		{{Key: "$project", Value: bson.D{{Key: "_id", Value: 0},
			{Key: "k", Value: bson.D{{Key: "$map", Value: bson.D{
				{Key: "input", Value: bson.D{{Key: "$objectToArray", Value: "$$ROOT"}}},
				{Key: "in", Value: "$$this.k"}}}}}}}},
		{{Key: "$unwind", Value: "$k"}},
		{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$k"}}}},
	}
	cur, err := c.Aggregate(ctx, pipeline, mopts.Aggregate().SetAllowDiskUse(true))
	if err != nil {
		return nil, false, err
	}
	defer cur.Close(context.Background())
	var all []string
	for cur.Next(ctx) {
		name, ok := cur.Current.Lookup("_id").StringValueOK()
		if !ok {
			return nil, false, errors.New("the field-name scan returned something that is not a name")
		}
		all = append(all, name)
	}
	if err := cur.Err(); err != nil {
		return nil, false, err
	}
	var first []string
	findOne := mopts.FindOne()
	if !view {
		findOne.SetSort(bson.D{{Key: "_id", Value: 1}})
	}
	raw, err := c.FindOne(ctx, bson.D{}, findOne).Raw()
	switch {
	case errors.Is(err, mongo.ErrNoDocuments):
	case err != nil:
		return nil, false, err
	default:
		elems, err := raw.Elements()
		if err != nil {
			return nil, false, err
		}
		for _, e := range elems {
			first = append(first, e.Key())
		}
	}

	return columnsFor(first, all), view, nil
}

func (s *server) find(ctx context.Context, db, coll string, byID bool, batch int32) (cursor, error) {
	opts := mopts.Find()
	if byID {
		opts.SetSort(bson.D{{Key: "_id", Value: 1}})
	}
	if batch > 0 {
		opts.SetBatchSize(batch)
	}
	cur, err := s.client.Database(db).Collection(coll).Find(ctx, bson.D{}, opts)
	if err != nil {
		return nil, err
	}

	return serverCursor{cur}, nil
}

type serverCursor struct{ *mongo.Cursor }

func (c serverCursor) Current() bson.Raw { return c.Cursor.Current }

func (s *server) databases(ctx context.Context) ([]string, error) {
	names, err := s.client.ListDatabaseNames(ctx, bson.D{})
	if err != nil {
		return nil, err
	}
	var out []string
	for _, n := range names {
		switch n {
		case "admin", "local", "config": // the server's own
		default:
			out = append(out, n)
		}
	}

	return out, nil
}

func (s *server) collections(ctx context.Context, db string) ([]collection, error) {
	specs, err := s.client.Database(db).ListCollectionSpecifications(ctx, bson.D{})
	if err != nil {
		return nil, err
	}
	out := make([]collection, 0, len(specs))
	for _, sp := range specs {
		c := collection{name: sp.Name, view: sp.Type == "view"}
		if sp.Options != nil {
			if req, err := sp.Options.LookupErr("validator", "$jsonSchema", "required"); err == nil {
				if arr, ok := req.ArrayOK(); ok {
					vals, _ := arr.Values()
					for _, v := range vals {
						if name, ok := v.StringValueOK(); ok {
							c.required = append(c.required, name)
						}
					}
				}
			}
		}
		out = append(out, c)
	}

	return out, nil
}
