// SPDX-License-Identifier: Apache-2.0

// Package mongodb reads MongoDB collections through the Artio connector
// contract, github.com/xogtatech/artio-connect.
//
// It registers itself as "mongodb". The program at the root of this module
// serves it out of process (artio-connect/process), which is how it reaches a
// released platform: build the program, drop it in the platform's connectors
// directory, and the platform reads "kind: mongodb" without being rebuilt. A
// platform that would rather compile it in imports this package instead.
//
// A collection is a table. Its columns are every top-level field name any of
// its documents has — the union, computed by the server over the whole
// collection before the first row is read — because MongoDB declares no
// schema and a sample would sooner or later miss the one document with an
// extra field, which the contract gives no way to add once rows have started.
// The cost is a second pass over the collection; see README.md.
package mongodb

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"
	"time"

	connect "github.com/xogtatech/artio-connect"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Kind is what a contract names to read MongoDB.
const Kind = "mongodb"

func init() {
	connect.Register(connect.Registration{
		Kind:     Kind,
		Describe: "MongoDB collection, over the native protocol",
		Open:     Open,
		Tables:   Tables,
		Keys:     Keys,
	})
}

// options are the connector's settings, from Config.Options.
type options struct {
	uri, database, user string
	tlsSkipVerify       bool
	tlsRootCA           string
	batchSize           int32
}

var known = map[string]bool{
	"uri": true, "database": true, "user": true,
	"tls_skip_verify": true, "tls_root_ca": true, "batch_size": true,
}

func parseOptions(cfg connect.Config) (options, error) {
	var bad []string
	for k := range cfg.Options {
		if k == "query" {
			return options{}, errors.New("mongodb: options.query is not supported; a collection is read whole")
		}
		if !known[k] {
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return options{}, fmt.Errorf("mongodb: unknown option %s; this connector takes uri, database, "+
			"user, tls_skip_verify, tls_root_ca and batch_size", strings.Join(bad, ", "))
	}
	get := func(k string) string { return strings.TrimSpace(cfg.Options[k]) }
	o := options{uri: get("uri"), database: get("database"), user: get("user"), tlsRootCA: get("tls_root_ca")}
	if o.uri == "" {
		return options{}, errors.New("mongodb: options.uri is required: host:port, or a mongodb:// URI without a password")
	}
	if !strings.HasPrefix(o.uri, "mongodb://") && !strings.HasPrefix(o.uri, "mongodb+srv://") {
		o.uri = "mongodb://" + o.uri
	}
	// The password is the credential and nothing else: a URI that carries
	// one puts it in every log line and error that echoes the URI. Refused
	// whole, and without echoing it.
	if u, err := url.Parse(o.uri); err != nil {
		return options{}, errors.New("mongodb: options.uri does not parse as a URI")
	} else if u.User != nil {
		return options{}, errors.New("mongodb: options.uri names a user; put the user in options.user " +
			"and the password in the connection's credential, never in the URI")
	}
	if v := get("tls_skip_verify"); v != "" {
		skip, err := strconv.ParseBool(v)
		if err != nil {
			return options{}, fmt.Errorf("mongodb: options.tls_skip_verify is %q; use true or false", v)
		}
		o.tlsSkipVerify = skip
	}
	if v := get("batch_size"); v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil || n <= 0 {
			return options{}, fmt.Errorf("mongodb: options.batch_size is %q; it is a number of documents, above zero", v)
		}
		o.batchSize = int32(n)
	}

	return o, nil
}

func (o options) tlsConfig() (*tls.Config, error) {
	if !o.tlsSkipVerify && o.tlsRootCA == "" {
		return nil, nil
	}
	c := &tls.Config{InsecureSkipVerify: o.tlsSkipVerify} //nolint:gosec // only when asked for by name
	if o.tlsRootCA != "" {
		pem, err := os.ReadFile(o.tlsRootCA)
		if err != nil {
			return nil, fmt.Errorf("mongodb: options.tls_root_ca: %w", err)
		}
		c.RootCAs = x509.NewCertPool()
		if !c.RootCAs.AppendCertsFromPEM(pem) {
			return nil, errors.New("mongodb: options.tls_root_ca holds no PEM certificate")
		}
	}

	return c, nil
}

// password resolves the credential when a user is named. A user with no
// password is a configuration mistake, said as such rather than as an
// authentication failure from the server.
func password(ctx context.Context, cfg connect.Config, o options) (string, error) {
	if o.user == "" {
		return "", nil
	}
	pw, err := cfg.ResolveCredential(ctx)
	if errors.Is(err, connect.ErrNoCredential) {
		return "", fmt.Errorf("mongodb: options.user is %s, and the connection has no credential: "+
			"give it the user's password: %w", o.user, err)
	}

	return pw, err
}

// namespace splits a location into database and collection. With
// options.database the location is the collection's whole name, dots and
// all; without it the database is everything before the first dot, as a
// database name cannot contain one.
func namespace(cfg connect.Config, o options) (string, string, error) {
	loc := strings.TrimSpace(cfg.Location)
	if loc == "" {
		return "", "", errors.New("mongodb: the location is empty; name a collection as database.collection")
	}
	if o.database != "" {
		return o.database, loc, nil
	}
	db, coll, ok := strings.Cut(loc, ".")
	if !ok || db == "" || coll == "" {
		return "", "", fmt.Errorf("mongodb: location %q names no database; write database.collection, "+
			"or set options.database", loc)
	}

	return db, coll, nil
}

// Open reads a collection whole.
//
// Config:
//
//	Location               database.collection, or the collection alone
//	                       with Options["database"]
//	Options["uri"]         host:port, a list of them, or a mongodb:// or
//	                       mongodb+srv:// URI — with any of its options,
//	                       authSource and tls among them, and without a
//	                       user or password. Required.
//	Options["database"]    the database, when Location names only the
//	                       collection.
//	Options["user"]        the user to sign in as; none means no
//	                       authentication.
//	Options["tls_skip_verify"]  "true" for TLS without checking the
//	                       server's certificate.
//	Options["tls_root_ca"] a PEM file of the CA that signed the server's
//	                       certificate.
//	Options["batch_size"]  documents per round trip; the server's default
//	                       otherwise.
//	Credential             the user's password.
func Open(ctx context.Context, cfg connect.Config) (connect.Source, error) {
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
	scrub := scrubber(pw)
	st, err := dial(ctx, o, pw)
	if err != nil {
		return nil, scrub(err)
	}
	cols, view, err := st.schema(ctx, db, coll)
	if err != nil {
		_ = st.close(context.Background())
		return nil, scrub(fmt.Errorf("mongodb: %s.%s: %w", db, coll, err))
	}
	// Ordered by _id where the collection has the index for it: the same
	// collection read twice comes back in the same order, which a person
	// comparing two runs relies on. A view has no index to use.
	cur, err := st.find(ctx, db, coll, !view, o.batchSize)
	if err != nil {
		_ = st.close(context.Background())
		return nil, scrub(fmt.Errorf("mongodb: %s.%s: %w", db, coll, err))
	}
	s := &source{ctx: ctx, st: st, cur: cur, cols: cols, scrub: scrub, name: db + "." + coll,
		index:  make(map[string]int, len(cols)),
		values: make([]string, len(cols)), present: make([]bool, len(cols))}
	for i, c := range cols {
		s.index[c] = i
	}

	return s, nil
}

// columnsFor orders a collection's field names: _id, then the fields of its
// first document in that document's order, then every other name sorted.
// A person reading the table sees the fields roughly as the application
// writes them, and the order is the same on every read of the same data.
func columnsFor(first []string, all []string) []string {
	if len(all) == 0 {
		return []string{"_id"} // an empty collection: the one field every document has
	}
	seen := make(map[string]bool, len(all))
	var out []string
	add := func(name string) {
		if !seen[name] {
			seen[name] = true
			out = append(out, name)
		}
	}
	inAll := make(map[string]bool, len(all))
	for _, n := range all {
		inAll[n] = true
	}
	if inAll["_id"] {
		add("_id")
	}
	for _, n := range first {
		if inAll[n] {
			add(n)
		}
	}
	rest := append([]string(nil), all...)
	sort.Strings(rest)
	for _, n := range rest {
		add(n)
	}

	return out
}

type source struct {
	ctx   context.Context
	st    store
	cur   cursor
	name  string
	cols  []string
	index map[string]int
	scrub func(error) error

	values  []string
	present []bool
	scratch []byte
	err     error
	closed  bool
}

func (s *source) Columns() []string { return s.cols }

func (s *source) Next() ([]string, []bool, error) {
	switch {
	case s.closed:
		return nil, nil, errors.New("mongodb: Next after Close")
	case s.err != nil:
		return nil, nil, s.err
	case s.ctx.Err() != nil:
		s.err = fmt.Errorf("mongodb: %s: %w", s.name, s.ctx.Err())
		return nil, nil, s.err
	}
	if !s.cur.Next(s.ctx) {
		if err := s.cur.Err(); err != nil {
			s.err = s.scrub(fmt.Errorf("mongodb: %s: %w", s.name, err))
			return nil, nil, s.err
		}
		if err := s.ctx.Err(); err != nil {
			s.err = fmt.Errorf("mongodb: %s: %w", s.name, err)
			return nil, nil, s.err
		}
		s.err = io.EOF
		return nil, nil, io.EOF
	}
	if err := s.row(s.cur.Current()); err != nil {
		s.err = fmt.Errorf("mongodb: %s: %w", s.name, err)
		return nil, nil, s.err
	}

	return s.values, s.present, nil
}

// row fills values and present from one document.
func (s *source) row(doc bson.Raw) error {
	for i := range s.present {
		s.values[i], s.present[i] = "", false
	}
	elems, err := doc.Elements()
	if err != nil {
		return fmt.Errorf("a document does not parse: %w", err)
	}
	for _, e := range elems {
		key := e.Key()
		i, ok := s.index[key]
		if !ok {
			// The schema was the whole collection's a moment ago; a field
			// nobody had then was written during the read. Dropping it would
			// lose data without a word, and the columns cannot grow.
			return fmt.Errorf("field %q appeared after the columns were computed (the collection "+
				"changed during the read); read it again", key)
		}
		if s.present[i] {
			return fmt.Errorf("a document has the field %q twice", key)
		}
		v, ok, err := text(e.Value(), &s.scratch)
		if err != nil {
			return fmt.Errorf("field %q: %w", key, err)
		}
		s.values[i], s.present[i] = v, ok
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
	_ = s.st.close(ctx)

	return nil
}

// scrubber returns a function that removes the password, in the forms a
// driver might echo it, from an error. The connector never builds a string
// holding it, but the driver's messages are not ours to vouch for.
func scrubber(pw string) func(error) error {
	if pw == "" {
		return func(err error) error { return err }
	}
	userinfo := strings.TrimSuffix(strings.TrimPrefix(url.UserPassword("", pw).String(), ":"), "@")
	forms := []string{pw, url.QueryEscape(pw), url.PathEscape(pw), userinfo, strconv.Quote(pw)[1 : len(strconv.Quote(pw))-1]}

	return func(err error) error {
		if err == nil {
			return nil
		}
		msg := err.Error()
		changed := false
		for _, f := range forms {
			if f != "" && strings.Contains(msg, f) {
				msg = strings.ReplaceAll(msg, f, "[redacted]")
				changed = true
			}
		}
		if !changed {
			return err
		}
		return errors.New(msg)
	}
}
