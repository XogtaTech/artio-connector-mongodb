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
	// describe is a collection's fields, in column order, each with every
	// BSON type a document holds in it; whether it is a view; and whether
	// its default collation is a language's rather than binary.
	describe(ctx context.Context, db, coll string) (collectionInfo, error)
	find(ctx context.Context, db, coll string, q findQuery) (cursor, error)
	// count is the documents matching filter; with a nil filter, an
	// estimate from the collection's metadata.
	count(ctx context.Context, db, coll string, filter bson.D) (int64, error)
	// idBounds divides the collection into n runs of about equal size in
	// _id order and returns the smallest _id of each.
	idBounds(ctx context.Context, db, coll string, n int) ([]bson.RawValue, error)
	databases(ctx context.Context) ([]string, error)
	collections(ctx context.Context, db string) ([]collection, error)
	// snapshot is this store reading at one point in time — a snapshot
	// session: describe, find, count with a filter and idBounds read at
	// cluster time at, or, when at is zero, at the time the server gives
	// the first of them. It replaces the store it came from; close ends
	// both.
	snapshot(ctx context.Context, at bson.Timestamp) (store, error)
	// snapshotTime is the cluster time a snapshot store reads at: zero
	// before its first read, and for a store that is not a snapshot.
	snapshotTime() bson.Timestamp
	close(ctx context.Context) error
}

type collectionInfo struct {
	fields    []field
	view      bool
	collation bool // a default collation other than simple (binary)
}

// findQuery is a read: a query document, the fields to return (nil for
// all), whether in _id order, and documents per round trip.
type findQuery struct {
	filter     bson.D
	projection bson.D
	byID       bool
	batch      int32
}

type cursor interface {
	Next(ctx context.Context) bool
	Current() bson.Raw
	// RemainingBatchLength is how many documents Next returns before it has
	// to ask the server for more.
	RemainingBatchLength() int
	Err() error
	Close(ctx context.Context) error
}

type collection struct {
	name      string
	view      bool
	collation bool     // a default collation other than simple
	required  []string // a $jsonSchema validator's required fields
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

type server struct {
	client *mongo.Client
	sess   *mongo.Session // a snapshot session, or nil
}

func (s *server) close(ctx context.Context) error {
	if s.sess != nil {
		s.sess.EndSession(ctx)
	}

	return s.client.Disconnect(ctx)
}

// data is the context a read of documents runs in: the snapshot session's
// when there is one. Catalog reads (listCollections, listDatabases) and the
// metadata count do not take a snapshot read concern and run outside it.
func (s *server) data(ctx context.Context) context.Context {
	if s.sess == nil {
		return ctx
	}

	return mongo.NewSessionContext(ctx, s.sess)
}

func (s *server) snapshot(ctx context.Context, at bson.Timestamp) (store, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	o := mopts.Session().SetSnapshot(true)
	if !at.IsZero() {
		o.SetSnapshotTime(at)
	}
	sess, err := s.client.StartSession(o)
	if err != nil {
		return nil, err
	}

	return &server{client: s.client, sess: sess}, nil
}

func (s *server) snapshotTime() bson.Timestamp {
	if s.sess == nil {
		return bson.Timestamp{}
	}

	return s.sess.SnapshotTime()
}

// describe asks the server for every top-level field name in the
// collection and the BSON types each holds. The work happens where the data
// is: one pass, and only the names and type names cross the network.
func (s *server) describe(ctx context.Context, db, coll string) (collectionInfo, error) {
	var info collectionInfo
	colls, err := s.collections(ctx, db)
	if err != nil {
		return info, err
	}
	exists := false
	for _, c := range colls {
		if c.name == coll {
			info.view, info.collation, exists = c.view, c.collation, true
		}
	}
	if !exists {
		return info, errors.New("no such collection")
	}
	c := s.client.Database(db).Collection(coll)
	pipeline := mongo.Pipeline{
		{{Key: "$project", Value: bson.D{{Key: "_id", Value: 0},
			{Key: "k", Value: bson.D{{Key: "$map", Value: bson.D{
				{Key: "input", Value: bson.D{{Key: "$objectToArray", Value: "$$ROOT"}}},
				{Key: "in", Value: bson.D{{Key: "k", Value: "$$this.k"}, {Key: "t", Value: bson.D{{Key: "$type", Value: "$$this.v"}}}}}}}}}}}},
		{{Key: "$unwind", Value: "$k"}},
		{{Key: "$group", Value: bson.D{{Key: "_id", Value: "$k.k"}, {Key: "t", Value: bson.D{{Key: "$addToSet", Value: "$k.t"}}}}}},
	}
	cur, err := c.Aggregate(s.data(ctx), pipeline, mopts.Aggregate().SetAllowDiskUse(true))
	if err != nil {
		return info, err
	}
	defer cur.Close(context.Background())
	var all []field
	for cur.Next(ctx) {
		var got struct {
			Name  string   `bson:"_id"`
			Types []string `bson:"t"`
		}
		if err := cur.Decode(&got); err != nil {
			return info, errors.New("the field scan returned something that is not a name and its types")
		}
		all = append(all, field{Name: got.Name, Types: got.Types})
	}
	if err := cur.Err(); err != nil {
		return info, err
	}
	var first []string
	findOne := mopts.FindOne()
	if !info.view {
		findOne.SetSort(bson.D{{Key: "_id", Value: 1}})
	}
	raw, err := c.FindOne(s.data(ctx), bson.D{}, findOne).Raw()
	switch {
	case errors.Is(err, mongo.ErrNoDocuments):
	case err != nil:
		return info, err
	default:
		elems, err := raw.Elements()
		if err != nil {
			return info, err
		}
		for _, e := range elems {
			first = append(first, e.Key())
		}
	}
	info.fields = orderFields(first, all)

	return info, nil
}

func (s *server) find(ctx context.Context, db, coll string, q findQuery) (cursor, error) {
	opts := mopts.Find()
	if q.byID {
		opts.SetSort(bson.D{{Key: "_id", Value: 1}})
	}
	if q.batch > 0 {
		opts.SetBatchSize(q.batch)
	}
	if q.projection != nil {
		opts.SetProjection(q.projection)
	}
	filter := q.filter
	if filter == nil {
		filter = bson.D{}
	}
	cur, err := s.client.Database(db).Collection(coll).Find(s.data(ctx), filter, opts)
	if err != nil {
		return nil, err
	}

	return serverCursor{cur}, nil
}

func (s *server) count(ctx context.Context, db, coll string, filter bson.D) (int64, error) {
	c := s.client.Database(db).Collection(coll)
	if filter == nil {
		return c.EstimatedDocumentCount(ctx)
	}

	return c.CountDocuments(s.data(ctx), filter)
}

// idBounds is $bucketAuto over _id: the server sorts the keys and cuts them
// into n buckets of about equal size.
func (s *server) idBounds(ctx context.Context, db, coll string, n int) ([]bson.RawValue, error) {
	cur, err := s.client.Database(db).Collection(coll).Aggregate(s.data(ctx), mongo.Pipeline{
		{{Key: "$bucketAuto", Value: bson.D{{Key: "groupBy", Value: "$_id"}, {Key: "buckets", Value: n}}}},
	}, mopts.Aggregate().SetAllowDiskUse(true))
	if err != nil {
		return nil, err
	}
	defer cur.Close(context.Background())
	var out []bson.RawValue
	for cur.Next(ctx) {
		v, err := cur.Current.LookupErr("_id", "min")
		if err != nil {
			return nil, errors.New("$bucketAuto returned a bucket with no minimum")
		}
		out = append(out, bson.RawValue{Type: v.Type, Value: append([]byte(nil), v.Value...)})
	}

	return out, cur.Err()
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
			if loc, err := sp.Options.LookupErr("collation", "locale"); err == nil {
				c.collation = loc.StringValue() != "simple"
			}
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
