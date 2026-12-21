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
	"net/url"
	"os"
	"sort"
	"strconv"
	"strings"

	connect "github.com/xogtatech/artio-connect"
	"github.com/xogtatech/artio-connect/connectv2"
	mopts "go.mongodb.org/mongo-driver/v2/mongo/options"
)

// Kind is what a contract names to read MongoDB.
const Kind = "mongodb"

// options are the connector's settings, from Config.Options.
type options struct {
	uri, database, user string
	plaintext           bool
	tlsSkipVerify       bool
	noRevoke, noOCSP    bool     // revocation checking off, the certificate still verified
	weakBy              []string // every setting that weakened the transport, for its warning
	keyPasswordBy       string   // the URI option that carries the client key's password, if any
	keyPassword         string   // its value: scrubbed from every error, never written anywhere
	tlsRootCA           string
	batchSize           int32
	splitDocuments      int64
	watermark           string
}

var known = map[string]bool{
	"uri": true, "database": true, "user": true, "plaintext": true,
	"tls_skip_verify": true, "tls_root_ca": true, "batch_size": true,
	"split_documents": true, "watermark": true,
}

func parseOptions(cfg connect.Config) (options, error) {
	var bad []string
	for k := range cfg.Options {
		if k == "query" {
			return options{}, errors.New("mongodb: options.query is not supported; a collection is read whole")
		}
		if !known[k] && !isTLSAlias(strings.ToLower(k)) {
			bad = append(bad, k)
		}
	}
	if len(bad) > 0 {
		sort.Strings(bad)
		return options{}, fmt.Errorf("mongodb: unknown option %s; this connector takes uri, database, "+
			"user, plaintext, tls_skip_verify, tls_root_ca, batch_size, split_documents and watermark "+
			"(and MongoDB's own TLS option names, such as tls or tlsInsecure)", strings.Join(bad, ", "))
	}
	get := func(k string) string { return strings.TrimSpace(cfg.Options[k]) }
	o := options{uri: get("uri"), database: get("database"), user: get("user"), tlsRootCA: get("tls_root_ca"),
		splitDocuments: defaultSplitDocuments, watermark: get("watermark")}
	if o.uri == "" {
		return options{}, errors.New("mongodb: options.uri is required: host:port, or a mongodb:// URI without a password")
	}
	if !strings.HasPrefix(o.uri, "mongodb://") && !strings.HasPrefix(o.uri, "mongodb+srv://") {
		o.uri = "mongodb://" + o.uri
	}
	// The password is the credential and nothing else: a URI that carries
	// one puts it in every log line and error that echoes the URI. Refused
	// whole, and without echoing it.
	u, err := url.Parse(o.uri)
	if err != nil {
		return options{}, errors.New("mongodb: options.uri does not parse as a URI")
	}
	if u.User != nil {
		return options{}, errors.New("mongodb: options.uri names a user; put the user in options.user " +
			"and the password in the connection's credential, never in the URI")
	}
	if o.uri, err = decideTLS(&o, cfg.Options, o.uri); err != nil {
		return options{}, err
	}
	if v := get("batch_size"); v != "" {
		n, err := strconv.ParseInt(v, 10, 32)
		if err != nil || n <= 0 {
			return options{}, fmt.Errorf("mongodb: options.batch_size is %q; it is a number of documents, above zero", v)
		}
		o.batchSize = int32(n)
	}
	if v := get("split_documents"); v != "" {
		n, err := strconv.ParseInt(v, 10, 64)
		if err != nil || n <= 0 {
			return options{}, fmt.Errorf("mongodb: options.split_documents is %q; it is a number of documents, above zero", v)
		}
		o.splitDocuments = n
	}

	return o, nil
}

// warn tells the platform about a weak choice the connection made. It goes
// to standard error, which a platform running this connector as its own
// program forwards into its log, prefixed with the connector's name, and
// which a platform that compiles it in writes to its own. A variable for the
// tests.
var warn = func(msg string) { fmt.Fprintln(os.Stderr, "mongodb: WARNING: "+msg) }

// applyTLS makes TLS the default. With plaintext (options.plaintext, or
// tls=false) the connection is plaintext, as the source's owner chose, and
// says so; otherwise TLS 1.2 or later is used whether or not the URI asked
// for it, with the server's certificate verified unless a setting says not
// to (options.tls_skip_verify, or one of MongoDB's names for it), which is
// also said, as is revocation checking turned off. Every such warning names
// the settings and the transport (decideTLS, transport.go). A TLS
// configuration the URI built (a client certificate) is kept and
// tightened, not replaced.
func (o options) applyTLS(opts *mopts.ClientOptions, host string) error {
	if o.plaintext {
		if opts.TLSConfig != nil {
			return fmt.Errorf("mongodb: %s turns TLS off, and options.uri turns TLS on; choose one", o.weakBy[0])
		}
		warn(o.weakness(host))
		return nil
	}
	c, err := o.tlsConfig(opts.TLSConfig)
	if err != nil {
		return err
	}
	if o.noRevoke {
		opts.SetDisableCertificateRevocationCheck(true)
	}
	if o.noOCSP {
		opts.SetDisableOCSPEndpointCheck(true)
	}
	if w := o.weakness(host); w != "" {
		warn(w)
	}
	if o.keyPasswordBy != "" {
		warn(keyPasswordWarning(o.keyPasswordBy))
	}
	opts.SetTLSConfig(c)

	return nil
}

func (o options) tlsConfig(base *tls.Config) (*tls.Config, error) {
	// Semgrep reports this whole block; the one weak line is InsecureSkipVerify below.
	// nosemgrep: problem-based-packs.insecure-transport.go-stdlib.bypass-tls-verification.bypass-tls-verification -- verification is off only when the customer sets options.tls_skip_verify or one of MongoDB's aliases for it on their own MongoDB source (a customer system: their choice, warned in applyTLS)
	c := &tls.Config{MinVersion: tls.VersionTLS12}
	if base != nil {
		c = base.Clone()
	}
	if c.MinVersion < tls.VersionTLS12 {
		c.MinVersion = tls.VersionTLS12
	}
	// Decided here and only here: whatever the driver built from the URI,
	// verification is off exactly when decideTLS said so.
	c.InsecureSkipVerify = o.tlsSkipVerify // #nosec G402 -- off only when the customer sets options.tls_skip_verify (or MongoDB's tlsInsecure and its aliases) on their own MongoDB source; their choice, warned and named in applyTLS (artio-etl docs/adr/0004-deliveries-enforce-within-artios-boundary.md)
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

// Open reads a collection whole, for a v1 platform: the v2 read as text rows.
//
// Config:
//
//	Location               database.collection, or the collection alone
//	                       with Options["database"]
//	Options["uri"]         host:port, a list of them, or a mongodb:// or
//	                       mongodb+srv:// URI — with any of its options,
//	                       authSource among them, and without a user or
//	                       password. Its TLS settings count as the options
//	                       below: tls=false (or ssl=false) as plaintext,
//	                       tlsInsecure, sslInsecure and tls/sslAllowInvalid*
//	                       as tls_skip_verify, each warned; tlsCAFile is
//	                       refused in favour of tls_root_ca. Required.
//	Options["database"]    the database, when Location names only the
//	                       collection.
//	Options["user"]        the user to sign in as; none means no
//	                       authentication.
//	Options["plaintext"]   "true" for no TLS. TLS is the default, whatever
//	                       the URI says; a plaintext connection is
//	                       warned about on every connection.
//	Options["tls_skip_verify"]  "true" for TLS without checking the
//	                       server's certificate; warned likewise. MongoDB's
//	                       own names (tls, tlsInsecure, ...) are taken here
//	                       too, in any case, and mean the same.
//	Options["tls_root_ca"] a PEM file of the CA that signed the server's
//	                       certificate.
//	Options["batch_size"]  documents per round trip; the server's default
//	                       otherwise.
//	Options["split_documents"]  documents per _id range split (contract
//	                       v2); 1000000 by default.
//	Options["watermark"]   a field to offer as the plan's watermark (contract
//	                       v2): one BSON type, never missing or null.
//	Credential             the user's password.
func Open(ctx context.Context, cfg connect.Config) (connect.Source, error) {
	return v1.Open(ctx, cfg)
}

// v1 is this connector as a v1 platform sees it: the v2 side (v2.go),
// adapted to text rows by artio-connect. One implementation, so the two
// cannot drift.
var v1 = connectv2.ToV1(registration)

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

// scrubber returns a function that removes the secrets (the password, and
// the client key's password when the URI carries one), in the forms a
// driver might echo them, from an error. The connector never builds a
// string holding the password, but the driver's messages are not ours to
// vouch for, and the key's password is in the URI the driver parses.
func scrubber(secrets ...string) func(error) error {
	var forms []string
	for _, pw := range secrets {
		if pw == "" {
			continue
		}
		userinfo := strings.TrimSuffix(strings.TrimPrefix(url.UserPassword("", pw).String(), ":"), "@")
		forms = append(forms, pw, url.QueryEscape(pw), url.PathEscape(pw), userinfo, strconv.Quote(pw)[1:len(strconv.Quote(pw))-1])
	}
	if len(forms) == 0 {
		return func(err error) error { return err }
	}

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
