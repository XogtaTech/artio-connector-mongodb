// SPDX-License-Identifier: Apache-2.0

// Package e2e runs the connector the way a platform does: as an executable
// found in a connectors directory by artio-connect/process, and nothing
// else. It deliberately does not import the connector's package, so the
// "mongodb" kind in this test process is the executable's.
package e2e

import (
	"context"
	"crypto/tls"
	"crypto/x509"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strconv"
	"strings"
	"sync"
	"testing"
	"time"

	connect "github.com/xogtatech/artio-connect"
	"github.com/xogtatech/artio-connect/connectv2"
	"github.com/xogtatech/artio-connect/process"
	"github.com/xogtatech/artio-connect/trust"
	"github.com/xogtatech/artio-connector-mongodb/internal/fixtures"
	"go.mongodb.org/mongo-driver/v2/bson"
	"go.mongodb.org/mongo-driver/v2/mongo"
	mopts "go.mongodb.org/mongo-driver/v2/mongo/options"
)

var fakePath string

func TestMain(m *testing.M) {
	dir, err := os.MkdirTemp("", "artio-connectors-")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	exe := filepath.Join(dir, "artio-connector-mongodb")
	if runtime.GOOS == "windows" {
		exe += ".exe"
	}
	// The fake-store tag adds only the door the hermetic test uses; without
	// ARTIO_CONNECTOR_MONGODB_FAKE set it is the release program.
	build := exec.Command("go", "build", "-tags", "artio_fakestore", "-o", exe, "..")
	build.Stdout, build.Stderr = os.Stderr, os.Stderr
	if err := build.Run(); err != nil {
		fmt.Fprintln(os.Stderr, "building the connector:", err)
		os.Exit(1)
	}
	fakePath, _ = filepath.Abs("../testdata/fake.json")
	// On Linux the platform runs the connector in a sandbox that reads
	// nothing outside its own directory and the system's; the hermetic
	// store's file is granted as an operator grants a TLS CA file.
	if os.Getenv(process.SandboxReadEnv) == "" {
		read := fakePath
		// The test server's CA, for a server that speaks TLS.
		if ca := os.Getenv("ARTIO_MONGODB_TEST_ROOT_CA"); ca != "" {
			read += string(os.PathListSeparator) + ca
		}
		_ = os.Setenv(process.SandboxReadEnv, read)
	}
	// ARTIO_MONGODB_TEST_SIGNED=1 runs everything as a platform that trusts
	// one key would: the program signed with a throwaway key, network
	// limited by its manifest to TCP port 27017 (or ARTIO_MONGODB_TEST_PORT).
	if os.Getenv("ARTIO_MONGODB_TEST_SIGNED") != "" {
		if err := signForTest(exe); err != nil {
			fmt.Fprintln(os.Stderr, "signing the connector:", err)
			os.Exit(1)
		}
	}
	if _, err := process.RegisterDir(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// signForTest signs exe with a key made for this run, trusts only that key,
// and declares the one TCP port the server listens on.
func signForTest(exe string) error {
	port := uint16(27017)
	if p := os.Getenv("ARTIO_MONGODB_TEST_PORT"); p != "" {
		n, err := strconv.ParseUint(p, 10, 16)
		if err != nil {
			return err
		}
		port = uint16(n)
	}
	sec, pub, err := trust.GenerateKey("throwaway e2e key")
	if err != nil {
		return err
	}
	caps := trust.Capabilities{Network: trust.NetworkTCPPorts, TCPPorts: []uint16{port}}
	if err := trust.SignFile(exe, trust.Manifest{Version: "e2e", Capabilities: caps}, sec); err != nil {
		return err
	}
	keys := filepath.Join(filepath.Dir(exe), "trusted.pub")
	if err := os.WriteFile(keys, []byte(pub.String()+"\n"), 0o644); err != nil {
		return err
	}

	return os.Setenv(process.TrustedKeysEnv, keys)
}

// The whole suite, out of process, against the documents in memory: no
// server needed, so it runs everywhere.
func TestConformanceOutOfProcess(t *testing.T) {
	t.Setenv("ARTIO_CONNECTOR_MONGODB_FAKE", fakePath)
	connect.VerifyRegistration(t, "mongodb", fixtures.For(map[string]string{"uri": "127.0.0.1:1"})...)
}

// The v2 suite, out of process: process.RegisterDir finds that the program
// offers protocol 2 for "mongodb", and typed batches, plans, splits and
// resume tokens cross the process boundary.
func TestV2ConformanceOutOfProcess(t *testing.T) {
	if !connectv2.Native("mongodb") {
		t.Fatal("the program does not offer protocol 2 for mongodb")
	}
	t.Setenv("ARTIO_CONNECTOR_MONGODB_FAKE", fakePath)
	connectv2.VerifyRegistration(t, "mongodb", fixtures.V2For("shop", map[string]string{"uri": "127.0.0.1:1"})...)
}

// The transport the program reports on its plan crosses protocol 2 with the
// setting that chose it, so a platform running it out of process records it
// with the read as one compiling it in does.
func TestTransportOutOfProcess(t *testing.T) {
	t.Setenv("ARTIO_CONNECTOR_MONGODB_FAKE", fakePath)
	reg, err := connectv2.Lookup("mongodb")
	if err != nil {
		t.Fatal(err)
	}
	for skip, want := range map[string]string{"": connectv2.TransportTLSVerified, "true": connectv2.TransportTLSUnverified} {
		opts := map[string]string{"uri": "127.0.0.1:1", "user": "tester"}
		if skip != "" {
			opts["tls_skip_verify"] = skip
		}
		cfg := connect.Config{Kind: "mongodb", Location: "shop.people", Options: opts,
			Credential: func(context.Context) (string, error) { return fixtures.Password, nil }}
		read, err := connectv2.Prepare(context.Background(), reg, cfg, connectv2.ReadRequest{})
		if err != nil {
			t.Fatal(err)
		}
		got := read.Plan.ReportedTransport()
		if got.Value != want || (skip != "") != (strings.Join(got.Settings, ",") == "options.tls_skip_verify") {
			t.Errorf("tls_skip_verify %q: the plan reports %+v, want %s", skip, got, want)
		}
	}
}

// The same suites, out of process, against a real server, when one is named:
//
//	ARTIO_MONGODB_TEST_URI=mongodb://127.0.0.1:27017/?authSource=admin
//	ARTIO_MONGODB_TEST_USER=root ARTIO_MONGODB_TEST_PASSWORD=...
//
// It makes the database "shop_artio_test" with a user "tester" whose
// password is fixtures.Password, from testdata/fake.json, and drops both after.
func TestConformanceAgainstAServer(t *testing.T) {
	uri := os.Getenv("ARTIO_MONGODB_TEST_URI")
	if uri == "" {
		t.Skip("ARTIO_MONGODB_TEST_URI is not set; no server to test against")
	}
	ctx, cancel := context.WithTimeout(context.Background(), 4*time.Minute)
	defer cancel()
	opts := mopts.Client().ApplyURI(uri)
	if ca := os.Getenv("ARTIO_MONGODB_TEST_ROOT_CA"); ca != "" {
		pem, err := os.ReadFile(ca)
		if err != nil {
			t.Fatal(err)
		}
		pool := x509.NewCertPool()
		if !pool.AppendCertsFromPEM(pem) {
			t.Fatal("ARTIO_MONGODB_TEST_ROOT_CA holds no certificate")
		}
		opts.SetTLSConfig(&tls.Config{RootCAs: pool, MinVersion: tls.VersionTLS12})
	}
	if u := os.Getenv("ARTIO_MONGODB_TEST_USER"); u != "" {
		opts.SetAuth(mopts.Credential{Username: u, Password: os.Getenv("ARTIO_MONGODB_TEST_PASSWORD"), AuthSource: "admin"})
	}
	admin, err := mongo.Connect(opts)
	if err != nil {
		t.Fatal(err)
	}
	defer admin.Disconnect(context.Background())
	const dbName = "shop_artio_test"
	seed(ctx, t, admin, dbName)
	defer func() {
		_ = admin.Database(dbName).RunCommand(context.Background(), bson.D{{Key: "dropUser", Value: "tester"}}).Err()
		_ = admin.Database(dbName).Drop(context.Background())
	}()

	// The fixtures name database "shop"; the server's copy is shop_artio_test.
	fx := fixtures.For(serverOptions(uri, dbName))
	fx[0].Config.Location = dbName + ".people"
	fx[1].Config.Options["database"] = dbName
	connect.VerifyRegistration(t, "mongodb", fx...)
	t.Run("v2", func(t *testing.T) {
		connectv2.VerifyRegistration(t, "mongodb", fixtures.V2For(dbName, serverOptions(uri, dbName))...)
	})

	t.Run("consistency", func(t *testing.T) { consistency(ctx, t, admin, dbName, uri) })

	t.Run("throughput", func(t *testing.T) { throughput(ctx, t, admin, dbName, uri) })

	reg, _ := connect.Lookup("mongodb")
	keys, err := reg.Keys(ctx, fx[0].Config, connect.KeysRequest{Schema: dbName, Tables: []string{"people"}})
	if err != nil || len(keys) != 1 || strings.Join(keys[0].NotNull, ",") != "_id,name" {
		t.Errorf("keys with a validator: %+v %v", keys, err)
	}
}

// serverOptions are the connector's options for the test server: its URI
// (serverURI), and how it is reached. TLS is the connector's default, so a
// server with TLS names its CA (ARTIO_MONGODB_TEST_ROOT_CA), and one
// without needs ARTIO_MONGODB_TEST_PLAINTEXT=true, which becomes
// options.plaintext. Extra options follow as name, value pairs.
func serverOptions(uri, db string, extra ...string) map[string]string {
	o := map[string]string{"uri": serverURI(uri, db)}
	if ca := os.Getenv("ARTIO_MONGODB_TEST_ROOT_CA"); ca != "" {
		o["tls_root_ca"] = ca
	}
	if v := os.Getenv("ARTIO_MONGODB_TEST_PLAINTEXT"); v != "" {
		o["plaintext"] = v
	}
	for i := 0; i+1 < len(extra); i += 2 {
		o[extra[i]] = extra[i+1]
	}

	return o
}

// serverURI points the fixtures' user at the test database for
// authentication: the user is made there. Other parameters of the URI
// (directConnection, replicaSet) are kept.
func serverURI(uri, db string) string {
	base, query, _ := strings.Cut(uri, "?")
	base = strings.TrimSuffix(base, "/")
	if i := strings.LastIndex(base, "/"); i > len("mongodb://") {
		base = base[:i]
	}
	keep := []string{"authSource=" + db}
	for _, kv := range strings.Split(query, "&") {
		if kv != "" && !strings.HasPrefix(kv, "authSource=") {
			keep = append(keep, kv)
		}
	}
	return base + "/?" + strings.Join(keep, "&")
}

// consistency is the consistency case against the server, out of process.
// On a replica set or sharded cluster the connector gives snapshot reads,
// and a read of db.ledger whose splits are all part-read while two balances
// change and two accounts open — from four goroutines at once — gives the
// ledger as it was, then and on every reread, resume and pinned plan after.
// On a standalone server, which has no snapshot reads, a read that requires
// one fails at planning and says what it needs.
func consistency(ctx context.Context, t *testing.T, admin *mongo.Client, dbName, uri string) {
	ledger := admin.Database(dbName).Collection("ledger")
	_ = ledger.Drop(ctx)
	for _, d := range fixtures.LedgerDocs() {
		if _, err := ledger.InsertOne(ctx, d); err != nil {
			t.Fatal(err)
		}
	}
	var hello struct {
		SetName string `bson:"setName"`
		Msg     string `bson:"msg"`
	}
	if err := admin.Database("admin").RunCommand(ctx, bson.D{{Key: "hello", Value: 1}}).Decode(&hello); err != nil {
		t.Fatal(err)
	}
	apply := func(ctx context.Context) error {
		var wg sync.WaitGroup
		errs := make(chan error, 4)
		for id, balance := range fixtures.LedgerUpdates {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := ledger.UpdateOne(ctx, bson.D{{Key: "_id", Value: id}},
					bson.D{{Key: "$set", Value: bson.D{{Key: "balance", Value: balance}}}})
				errs <- err
			}()
		}
		for _, d := range fixtures.LedgerInserts() {
			wg.Add(1)
			go func() {
				defer wg.Done()
				_, err := ledger.InsertOne(ctx, d)
				errs <- err
			}()
		}
		wg.Wait()
		close(errs)
		for err := range errs {
			if err != nil {
				return err
			}
		}
		return nil
	}
	f := fixtures.Ledger(dbName, serverOptions(uri, dbName), apply)
	if hello.SetName != "" || hello.Msg == "isdbgrid" {
		connectv2.VerifyRegistration(t, "mongodb", f)
		return
	}
	reg, err := connectv2.Lookup("mongodb")
	if err != nil {
		t.Fatal(err)
	}
	_, err = connectv2.Prepare(ctx, reg, f.Config, connectv2.ReadRequest{Consistency: connectv2.ConsistencySnapshot})
	if err == nil || !strings.Contains(err.Error(), "a snapshot read (read concern \"snapshot\": a replica set") {
		t.Errorf("a snapshot read of a standalone server: %v", err)
	}
	r, err := connectv2.Prepare(ctx, reg, f.Config, connectv2.ReadRequest{})
	if err != nil || r.Plan.Consistency != connectv2.ConsistencyBestEffort {
		t.Errorf("a best effort read of a standalone server: %v", err)
	}
	t.Log("standalone server: snapshot reads refused as they should be; the snapshot case needs a replica set")
}

func seed(ctx context.Context, t *testing.T, c *mongo.Client, dbName string) {
	t.Helper()
	data, err := os.ReadFile(fakePath)
	if err != nil {
		t.Fatal(err)
	}
	var raw struct {
		Databases map[string]map[string][]json.RawMessage `json:"databases"`
	}
	if err := json.Unmarshal(data, &raw); err != nil {
		t.Fatal(err)
	}
	db := c.Database(dbName)
	_ = db.Drop(ctx)
	_ = db.RunCommand(ctx, bson.D{{Key: "dropUser", Value: "tester"}}).Err()
	if err := db.RunCommand(ctx, bson.D{{Key: "createUser", Value: "tester"}, {Key: "pwd", Value: fixtures.Password},
		{Key: "roles", Value: bson.A{bson.D{{Key: "role", Value: "read"}, {Key: "db", Value: dbName}}}}}).Err(); err != nil {
		t.Fatal(err)
	}
	validator := bson.D{{Key: "$jsonSchema", Value: bson.D{{Key: "required", Value: bson.A{"_id", "name"}}}}}
	if err := db.CreateCollection(ctx, "people", mopts.CreateCollection().SetValidator(validator)); err != nil {
		t.Fatal(err)
	}
	// collated compares strings case-insensitively unless told otherwise:
	// a string filter pushed down there would match what Eval does not.
	if err := db.CreateCollection(ctx, "collated", mopts.CreateCollection().
		SetCollation(&mopts.Collation{Locale: "en", Strength: 2})); err != nil {
		t.Fatal(err)
	}
	for coll, docs := range raw.Databases["shop"] {
		for _, d := range docs {
			var doc bson.D
			if err := bson.UnmarshalExtJSON(d, false, &doc); err != nil {
				t.Fatal(err)
			}
			if _, err := db.Collection(coll).InsertOne(ctx, doc); err != nil {
				t.Fatal(err)
			}
		}
	}
	if err := db.CreateCollection(ctx, "empty"); err != nil {
		t.Fatal(err)
	}
}

// throughput reads one collection of 300,000 documents three ways, out of
// process, and logs rows per second: v1 text rows over protocol 1, and v2
// typed batches over protocol 2 in one split and in four _id ranges read at
// once. Logged, not asserted: a shared runner's numbers are a comparison.
func throughput(ctx context.Context, t *testing.T, admin *mongo.Client, dbName, uri string) {
	const n = 300_000
	coll := admin.Database(dbName).Collection("bench")
	batch := make([]any, 0, 10_000)
	for i := 0; i < n; i++ {
		batch = append(batch, bson.D{{Key: "_id", Value: int64(i)}, {Key: "name", Value: fmt.Sprintf("name %d", i)},
			{Key: "amount", Value: float64(i) / 100}, {Key: "at", Value: bson.NewDateTimeFromTime(time.Unix(int64(i), 0))},
			{Key: "ok", Value: i%2 == 0}})
		if len(batch) == cap(batch) {
			if _, err := coll.InsertMany(ctx, batch); err != nil {
				t.Fatal(err)
			}
			batch = batch[:0]
		}
	}
	cfg := fixtures.For(serverOptions(uri, dbName, "split_documents", fmt.Sprint(n/4)))[0].Config
	cfg.Location = dbName + ".bench"
	report := func(what string, rows int, start time.Time) {
		d := time.Since(start)
		t.Logf("%-40s %d rows in %v: %.0f rows/s", what, rows, d.Round(time.Millisecond), float64(rows)/d.Seconds())
		if rows != n {
			t.Errorf("%s read %d rows, want %d", what, rows, n)
		}
	}
	reg, _ := connect.Lookup("mongodb")
	start := time.Now()
	src, err := reg.Open(ctx, cfg)
	if err != nil {
		t.Fatal(err)
	}
	rows := 0
	for {
		if _, _, err := src.Next(); err == io.EOF {
			break
		} else if err != nil {
			t.Fatal(err)
		}
		rows++
	}
	src.Close()
	report("v1 text rows, protocol 1", rows, start)

	reg2, _ := connectv2.Lookup("mongodb")
	for _, most := range []int{1, 4} {
		start := time.Now()
		r, err := connectv2.Prepare(ctx, reg2, cfg, connectv2.ReadRequest{MaxSplits: most})
		if err != nil {
			t.Fatal(err)
		}
		counts := make([]int, len(r.Plan.Splits))
		errs := make([]error, len(r.Plan.Splits))
		var wg sync.WaitGroup
		for i := range r.Plan.Splits {
			wg.Add(1)
			go func(i int) {
				defer wg.Done()
				src, err := r.Open(ctx, i, nil)
				if err != nil {
					errs[i] = err
					return
				}
				defer src.Close()
				for {
					b, err := src.NextBatch(8192)
					if err == io.EOF {
						return
					}
					if err != nil {
						errs[i] = err
						return
					}
					counts[i] += b.Rows
				}
			}(i)
		}
		wg.Wait()
		total := 0
		for i := range counts {
			if errs[i] != nil {
				t.Fatal(errs[i])
			}
			total += counts[i]
		}
		report(fmt.Sprintf("v2 typed batches, protocol 2, %d split(s)", len(r.Plan.Splits)), total, start)
	}
}
