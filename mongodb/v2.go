// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"context"
	"errors"
	"fmt"
	"io"
	"time"

	connect "github.com/xogtatech/artio-connect"
	"github.com/xogtatech/artio-connect/connectv2"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// The contract v2 side: typed columnar batches, projection and filter
// pushdown, _id range splits and resume tokens. Registered with connectv2,
// which also registers it with package connect through connectv2.ToV1, so a
// v1 platform reads the same code as text rows; and process.Serve offers
// protocol 2 for it.
//
//   - Projection: a $project of the fields asked for (and _id, for resume
//     tokens), unless one of them cannot be named in a query.
//   - Filter: what filter.go says MongoDB evaluates as Eval does.
//   - Partitions: ranges of _id cut by $bucketAuto, one per
//     options.split_documents documents, when every _id has one BSON type of
//     an orderable kind. Not for a view.
//   - Resume: a collection (not a view) is read in _id order; each batch
//     carries the last _id read, and a split reopened at it reads the _ids
//     above it. Only when every _id has one BSON type: MongoDB's $gt does
//     not cross types.
//   - Watermark: options.watermark, a field of one BSON type that no
//     document lacks or holds null in.
//   - Snapshot: asked for one, the plan opens a snapshot session — read
//     concern "snapshot" — and describes, counts and splits the collection
//     (or view) in it; the snapshot is the cluster time the server read at,
//     "<seconds>.<increment>". Every split, every resume and every plan
//     pinned to it opens its own snapshot session at that atClusterTime, so
//     they all read one state of the collection. It needs what MongoDB's
//     snapshot reads need — a replica set or sharded cluster, 5.0 or later
//     — and every read of it to start within the server's
//     minSnapshotHistoryWindowInSeconds (300 by default) of the snapshot; a
//     read outside it fails with SnapshotTooOld rather than reading later
//     data. A read that does not ask is best effort: each split and resume
//     is its own query on the collection as it is then.

var registration = connectv2.Registration{
	Kind:     Kind,
	Describe: "MongoDB collection, over the native protocol",
	Capabilities: connectv2.Capabilities{
		Projection: true, Filter: true, Partitions: true, Resume: true, Watermark: true, Snapshot: true,
	},
	Plan:   plan,
	Open:   openV2,
	Tables: Tables,
	Keys:   Keys,
}

func init() { connectv2.Register(registration) }

const (
	defaultSplitDocuments = 1_000_000
	maxSplits             = 256
)

// splitToken is a split, opaque to the platform: the collection's fields and
// their types as the plan found them — so that opening a split does not scan
// the collection again — and a range of _id, lo inclusive and hi exclusive,
// each a document {_id: value}, absent for unbounded.
type splitToken struct {
	Fields    []field  `bson:"f"`
	View      bool     `bson:"v,omitempty"`
	Collation bool     `bson:"c,omitempty"`
	Lo        bson.Raw `bson:"lo,omitempty"`
	Hi        bson.Raw `bson:"hi,omitempty"`
}

// collectionRead is a collection as a read sees it.
type collectionRead struct {
	db, coll string
	cols     []*column
	byName   map[string]*column
	view     bool
	simple   bool // strings compare as binary
}

func newCollectionRead(db, coll string, fields []field, view, collation bool) *collectionRead {
	r := &collectionRead{db: db, coll: coll, view: view, simple: !collation, byName: map[string]*column{}}
	for _, f := range fields {
		c := typed(f)
		r.cols = append(r.cols, &c)
		r.byName[c.Name] = &c
	}

	return r
}

func (r *collectionRead) schema(cols []*column) connectv2.Schema {
	s := connectv2.Schema{Columns: make([]connectv2.Column, len(cols))}
	for i, c := range cols {
		s.Columns[i] = c.Column
	}

	return s
}

func (r *collectionRead) project(names []string) ([]*column, error) {
	if names == nil {
		return r.cols, nil
	}
	out := make([]*column, len(names))
	for i, n := range names {
		if out[i] = r.byName[n]; out[i] == nil {
			return nil, fmt.Errorf("mongodb: %s.%s has no field %q", r.db, r.coll, n)
		}
	}

	return out, nil
}

// orderedID is whether _id has one BSON type MongoDB orders within, so that
// ranges and resume positions on it are exact.
func (r *collectionRead) orderedID() bool {
	id := r.byName["_id"]
	if r.view || id == nil {
		return false
	}
	switch id.bsonType {
	case "int", "long", "double", "decimal", "objectId", "date":
		return true
	case "string":
		return r.simple
	}

	return false
}

// connection is one session: options, namespace and a store.
type connection struct {
	o        options
	db, coll string
	st       store
	scrub    func(error) error
}

func connectTo(ctx context.Context, cfg connect.Config) (*connection, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	o, err := parseOptions(cfg)
	if err != nil {
		return nil, err
	}
	db, coll, err := namespace(cfg, o)
	if err != nil {
		return nil, err
	}
	pw, err := password(ctx, cfg, o)
	if err != nil {
		return nil, err
	}
	scrub := scrubber(pw, o.keyPassword)
	st, err := dial(ctx, o, pw)
	if err != nil {
		return nil, scrub(err)
	}

	return &connection{o: o, db: db, coll: coll, st: st, scrub: scrub}, nil
}

func (c *connection) fail(err error) error {
	return c.scrub(fmt.Errorf("mongodb: %s.%s: %w", c.db, c.coll, err))
}

// snapshotID is a cluster time as a Plan.Snapshot; parseSnapshot reads it
// back.
func snapshotID(t bson.Timestamp) string { return fmt.Sprintf("%d.%d", t.T, t.I) }

func parseSnapshot(id string) (bson.Timestamp, error) {
	var t bson.Timestamp
	if _, err := fmt.Sscanf(id, "%d.%d", &t.T, &t.I); err != nil || id != snapshotID(t) || t.IsZero() {
		return t, fmt.Errorf("mongodb: %q is not a snapshot this connector gave", id)
	}

	return t, nil
}

// atSnapshot moves a connection to a snapshot session: at the snapshot
// named, or at the server's next read when none is.
func (c *connection) atSnapshot(ctx context.Context, id string) error {
	var at bson.Timestamp
	if id != "" {
		t, err := parseSnapshot(id)
		if err != nil {
			return err
		}
		at = t
	}
	st, err := c.st.snapshot(ctx, at)
	if err != nil {
		return c.failSnapshot(err)
	}
	c.st = st

	return nil
}

// failSnapshot says what a snapshot read needs, with the server's reason.
func (c *connection) failSnapshot(err error) error {
	return c.scrub(fmt.Errorf("mongodb: %s.%s: a snapshot read (read concern \"snapshot\": a replica set or "+
		"sharded cluster, MongoDB 5.0 or later, read within minSnapshotHistoryWindowInSeconds of the "+
		"snapshot) failed: %w", c.db, c.coll, err))
}

func plan(ctx context.Context, cfg connect.Config, req connectv2.ReadRequest) (connectv2.Plan, error) {
	p := connectv2.Plan{Applied: make([]bool, len(req.Filter)), Consistency: connectv2.ConsistencyBestEffort}
	snapshot := req.Consistency == connectv2.ConsistencySnapshot
	if !snapshot && req.Snapshot != "" {
		return p, errors.New("mongodb: a snapshot is named and no snapshot read asked for")
	}
	c, err := connectTo(ctx, cfg)
	if err != nil {
		return p, err
	}
	defer func() { _ = c.st.close(context.Background()) }()
	p.Transport = c.o.planTransport()
	fail := c.fail
	if snapshot {
		if err := c.atSnapshot(ctx, req.Snapshot); err != nil {
			return p, err
		}
		fail = c.failSnapshot
	}
	info, err := c.st.describe(ctx, c.db, c.coll)
	if err != nil {
		return p, fail(err)
	}
	if snapshot {
		at := c.st.snapshotTime()
		if at.IsZero() {
			return p, c.failSnapshot(errors.New("the server named no atClusterTime"))
		}
		p.Consistency, p.Snapshot = connectv2.ConsistencySnapshot, snapshotID(at)
	}
	r := newCollectionRead(c.db, c.coll, info.fields, info.view, info.collation)
	out, err := r.project(req.Columns)
	if err != nil {
		return p, err
	}
	p.Schema = r.schema(out)
	full := r.schema(r.cols)
	for i, f := range req.Filter {
		if err := f.Check(full); err != nil {
			return p, fmt.Errorf("mongodb: %w", err)
		}
		_, p.Applied[i] = translate(f, r.byName, r.simple)
	}
	if w := c.o.watermark; w != "" {
		col := r.byName[w]
		switch {
		case col == nil:
			return p, fmt.Errorf("mongodb: options.watermark names %q, which no document of %s.%s has", w, c.db, c.coll)
		case col.bsonType == "" || col.Type.Kind == connectv2.KindBool || col.Type.Kind == connectv2.KindBytes:
			return p, fmt.Errorf("mongodb: options.watermark %q holds more than one BSON type, or one that "+
				"does not order (%v)", w, col.bsonType)
		}
		missing, _ := translate(connectv2.IsNull(w), r.byName, r.simple)
		n, err := c.st.count(ctx, c.db, c.coll, missing)
		if err != nil {
			return p, fail(err)
		}
		if n > 0 {
			return p, fmt.Errorf("mongodb: options.watermark %q is missing or null in %d documents; a "+
				"document with no watermark is never read incrementally", w, n)
		}
		if p.Schema.Index(w) >= 0 {
			p.Watermark = w
		}
	}
	base := splitToken{Fields: info.fields, View: info.view, Collation: info.collation}
	p.Splits, err = splits(ctx, c, r, base, req.MaxSplits)

	return p, err
}

func splits(ctx context.Context, c *connection, r *collectionRead, base splitToken, most int) ([]connectv2.Split, error) {
	tok, err := bson.Marshal(base)
	if err != nil {
		return nil, err
	}
	one := []connectv2.Split{{ID: "all", Token: tok}}
	if most == 0 || most > maxSplits {
		most = maxSplits
	}
	if most == 1 || !r.orderedID() {
		return one, nil
	}
	count, err := c.st.count(ctx, c.db, c.coll, nil)
	if err != nil {
		return nil, c.fail(err)
	}
	n := int(min((count+c.o.splitDocuments-1)/c.o.splitDocuments, int64(most)))
	if n <= 1 {
		return one, nil
	}
	bounds, err := c.st.idBounds(ctx, c.db, c.coll, n)
	if err != nil {
		return nil, c.fail(err)
	}
	if len(bounds) > 0 {
		bounds = bounds[1:] // the first run starts at the beginning
	}
	if len(bounds) == 0 {
		return one, nil
	}
	out := make([]connectv2.Split, 0, len(bounds)+1)
	for i := 0; i <= len(bounds); i++ {
		t := base
		if i > 0 {
			t.Lo, _ = bson.Marshal(bson.D{{Key: "_id", Value: bounds[i-1]}})
		}
		if i < len(bounds) {
			t.Hi, _ = bson.Marshal(bson.D{{Key: "_id", Value: bounds[i]}})
		}
		b, err := bson.Marshal(t)
		if err != nil {
			return nil, err
		}
		out = append(out, connectv2.Split{ID: fmt.Sprintf("id-range-%d-of-%d", i+1, len(bounds)+1), Token: b})
	}

	return out, nil
}

// idValue reads {_id: v} from a token, holding v to _id's one type.
func idValue(doc bson.Raw, id *column) (bson.RawValue, error) {
	if err := doc.Validate(); err != nil {
		return bson.RawValue{}, err
	}
	v, err := doc.LookupErr("_id")
	if err != nil || id == nil || aliases[v.Type] != id.bsonType {
		return bson.RawValue{}, errors.New("not an _id of this collection")
	}

	return v, nil
}

func openV2(ctx context.Context, cfg connect.Config, req connectv2.OpenRequest) (connectv2.Source, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	var tok splitToken
	if err := bson.Unmarshal(req.Split.Token, &tok); err != nil || len(tok.Fields) == 0 {
		return nil, fmt.Errorf("mongodb: split %q is not one a plan of this connector gave", req.Split.ID)
	}
	snapshot := req.Read.Consistency == connectv2.ConsistencySnapshot
	if snapshot && req.Read.Snapshot == "" {
		return nil, errors.New("mongodb: a snapshot read opened without its plan's snapshot")
	}
	if !snapshot && req.Read.Snapshot != "" {
		return nil, errors.New("mongodb: a snapshot is named and no snapshot read asked for")
	}
	c, err := connectTo(ctx, cfg)
	if err != nil {
		return nil, err
	}
	fail := func(err error) (connectv2.Source, error) {
		_ = c.st.close(context.Background())
		return nil, err
	}
	failRead := c.fail
	if snapshot {
		if err := c.atSnapshot(ctx, req.Read.Snapshot); err != nil {
			return fail(err)
		}
		failRead = c.failSnapshot
	}
	r := newCollectionRead(c.db, c.coll, tok.Fields, tok.View, tok.Collation)
	out, err := r.project(req.Read.Columns)
	if err != nil {
		return fail(err)
	}
	full := r.schema(r.cols)
	var and bson.A
	for _, f := range req.Read.Filter {
		if err := f.Check(full); err != nil {
			return fail(fmt.Errorf("mongodb: %w", err))
		}
		if d, ok := translate(f, r.byName, r.simple); ok {
			and = append(and, d)
		}
	}
	id := r.byName["_id"]
	for _, b := range []struct {
		doc bson.Raw
		op  string
	}{{tok.Lo, "$gte"}, {tok.Hi, "$lt"}} {
		if b.doc == nil {
			continue
		}
		v, err := idValue(b.doc, id)
		if err != nil || !r.orderedID() {
			return fail(fmt.Errorf("mongodb: split %q: not a range of this collection's _id", req.Split.ID))
		}
		and = append(and, bson.D{{Key: "_id", Value: bson.D{{Key: b.op, Value: v}}}})
	}
	resumable := r.orderedID()
	if req.Resume != nil {
		v, err := idValue(req.Resume, id)
		if err != nil || !resumable {
			return fail(fmt.Errorf("mongodb: the resume token for split %q is not a position in %s.%s",
				req.Split.ID, c.db, c.coll))
		}
		and = append(and, bson.D{{Key: "_id", Value: bson.D{{Key: "$gt", Value: v}}}})
	}
	q := findQuery{byID: !r.view, batch: c.o.batchSize}
	if len(and) > 0 {
		q.filter = bson.D{{Key: "$and", Value: and}}
	}
	if req.Read.Columns != nil {
		proj := bson.D{}
		for _, col := range out {
			if !addressable(col.Name) {
				proj = nil
				break
			}
			if col.Name != "_id" {
				proj = append(proj, bson.E{Key: col.Name, Value: 1})
			}
		}
		if proj != nil {
			q.projection = proj // _id comes too, as a projection gives it unless told not to
		}
	}
	cur, err := c.st.find(ctx, c.db, c.coll, q)
	if err != nil {
		return fail(failRead(err))
	}
	s := &source{ctx: ctx, c: c, cur: cur, name: c.db + "." + c.coll, cols: out, resumable: resumable,
		at: make(map[string]int, len(r.cols)), slots: make([]bson.RawValue, len(out)), have: make([]bool, len(out))}
	for _, col := range r.cols {
		s.at[col.Name] = -1
	}
	for i, col := range out {
		s.at[col.Name] = i
	}
	s.batch = connectv2.NewBatch(r.schema(out), 0)

	return s, nil
}

type source struct {
	ctx       context.Context
	c         *connection
	cur       cursor
	name      string
	cols      []*column
	at        map[string]int // field name: its position in the batch, or -1 when not asked for
	resumable bool

	batch   *connectv2.Batch
	slots   []bson.RawValue
	have    []bool
	idType  bson.Type // the last document's _id, for the token
	idValue []byte
	scratch []byte

	err     error
	pending error
	done    bool
	closed  bool
}

func (s *source) Schema() connectv2.Schema {
	out := connectv2.Schema{Columns: make([]connectv2.Column, len(s.cols))}
	for i, c := range s.cols {
		out.Columns[i] = c.Column
	}

	return out
}

func (s *source) NextBatch(max int) (*connectv2.Batch, error) {
	switch {
	case s.closed:
		return nil, errors.New("mongodb: NextBatch after Close")
	case s.err != nil:
		return nil, s.err
	case s.pending != nil:
		s.err = s.pending
		return nil, s.err
	case s.done:
		return nil, io.EOF
	}
	b := s.batch
	b.Reset()
	for b.Rows < max {
		if err := s.ctx.Err(); err != nil {
			return s.failed(fmt.Errorf("mongodb: %s: %w", s.name, err))
		}
		// What the cursor holds is handed over before the next round trip:
		// a batch is not held back waiting for the server.
		if b.Rows > 0 && s.cur.RemainingBatchLength() == 0 {
			break
		}
		if !s.cur.Next(s.ctx) {
			if err := s.cur.Err(); err != nil {
				return s.failed(s.c.scrub(fmt.Errorf("mongodb: %s: %w", s.name, err)))
			}
			if err := s.ctx.Err(); err != nil {
				return s.failed(fmt.Errorf("mongodb: %s: %w", s.name, err))
			}
			s.done = true
			break
		}
		if err := s.row(b, s.cur.Current()); err != nil {
			return s.failed(fmt.Errorf("mongodb: %s: %w", s.name, err))
		}
	}
	if b.Rows == 0 {
		return nil, io.EOF
	}
	s.token(b)

	return b, nil
}

// token puts the last _id read on the batch, as {_id: v}.
func (s *source) token(b *connectv2.Batch) {
	if !s.resumable || s.idType == 0 {
		return
	}
	tok, err := bson.Marshal(bson.D{{Key: "_id", Value: bson.RawValue{Type: s.idType, Value: s.idValue}}})
	if err == nil {
		b.Resume = tok
	}
}

// failed ends the read with err, after handing over the rows already read.
func (s *source) failed(err error) (*connectv2.Batch, error) {
	if s.batch.Rows > 0 && s.pending == nil {
		s.pending = err
		s.token(s.batch)
		return s.batch, nil
	}
	s.err = err

	return nil, err
}

// row appends one document. Nothing is appended unless the whole document
// converts, so a failure leaves the batch whole.
func (s *source) row(b *connectv2.Batch, doc bson.Raw) error {
	for i := range s.have {
		s.have[i] = false
	}
	elems, err := doc.Elements()
	if err != nil {
		return fmt.Errorf("a document does not parse: %w", err)
	}
	var id bson.RawValue
	for _, e := range elems {
		key := e.Key()
		i, known := s.at[key]
		if !known {
			// The schema was the whole collection's when the read was
			// planned; a field nobody had then was written since. Dropping
			// it would lose data without a word, and the columns cannot grow.
			return fmt.Errorf("field %q appeared after the columns were computed (the collection "+
				"changed during the read); read it again", key)
		}
		if key == "_id" {
			id = e.Value()
		}
		if i < 0 {
			continue
		}
		if s.have[i] {
			return fmt.Errorf("a document has the field %q twice", key)
		}
		s.slots[i], s.have[i] = e.Value(), true
	}
	for i, col := range s.cols {
		v := s.slots[i]
		if s.have[i] && col.bsonType != "" && v.Type != bson.TypeNull && v.Type != bson.TypeUndefined &&
			aliases[v.Type] != col.bsonType {
			return fmt.Errorf("field %q: a %s value in a field whose every value was %s when the read was "+
				"planned (the collection changed during the read); read it again", col.Name, aliases[v.Type], col.bsonType)
		}
		if s.have[i] && col.bsonType == "" {
			if _, _, err := text(v, &s.scratch); err != nil {
				return fmt.Errorf("field %q: %w", col.Name, err)
			}
		}
		if s.have[i] && col.bsonType == "decimal" && v.Type == bson.TypeDecimal128 {
			if _, err := canonicalDecimal(v.Decimal128()); err != nil {
				return fmt.Errorf("field %q: %w", col.Name, err)
			}
		}
	}
	for i, col := range s.cols {
		if err := appendValue(&b.Columns[i], b.Rows, col, s.slots[i], s.have[i], &s.scratch); err != nil {
			return fmt.Errorf("field %q: %w", col.Name, err)
		}
	}
	b.Rows++
	if s.resumable && id.Type != 0 {
		s.idType, s.idValue = id.Type, append(s.idValue[:0], id.Value...)
	}

	return nil
}

func (s *source) Close() error {
	if s.closed {
		return nil
	}
	s.closed = true
	// Bounded and detached from the read's context, which may be the
	// reason for closing: the server should still hear that the cursor is
	// finished with, or it holds it for ten minutes.
	ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
	defer cancel()
	_ = s.cur.Close(ctx)
	_ = s.c.st.close(ctx)

	return nil
}
