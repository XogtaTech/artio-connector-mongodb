// SPDX-License-Identifier: Apache-2.0

// Package e2e runs the connector the way a platform does: as an executable
// found in a connectors directory by artio-connect/process, and nothing
// else. It deliberately does not import the connector's package, so the
// "mongodb" kind in this test process is the executable's.
package e2e

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"

	connect "github.com/xogtatech/artio-connect"
	"github.com/xogtatech/artio-connect/process"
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
	if _, err := process.RegisterDir(dir); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	fakePath, _ = filepath.Abs("../testdata/fake.json")
	code := m.Run()
	_ = os.RemoveAll(dir)
	os.Exit(code)
}

// The whole suite, out of process, against the documents in memory: no
// server needed, so it runs everywhere.
func TestConformanceOutOfProcess(t *testing.T) {
	t.Setenv("ARTIO_CONNECTOR_MONGODB_FAKE", fakePath)
	connect.VerifyRegistration(t, "mongodb", fixtures.For(map[string]string{"uri": "127.0.0.1:1"})...)
}

// The same suite, out of process, against a real server, when one is named:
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
	ctx, cancel := context.WithTimeout(context.Background(), 2*time.Minute)
	defer cancel()
	opts := mopts.Client().ApplyURI(uri)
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
	fx := fixtures.For(map[string]string{"uri": serverURI(uri, dbName)})
	fx[0].Config.Location = dbName + ".people"
	fx[1].Config.Options["database"] = dbName
	connect.VerifyRegistration(t, "mongodb", fx...)

	reg, _ := connect.Lookup("mongodb")
	keys, err := reg.Keys(ctx, fx[0].Config, connect.KeysRequest{Schema: dbName, Tables: []string{"people"}})
	if err != nil || len(keys) != 1 || strings.Join(keys[0].NotNull, ",") != "_id,name" {
		t.Errorf("keys with a validator: %+v %v", keys, err)
	}
}

// serverURI points the fixtures' user at the test database for
// authentication: the user is made there.
func serverURI(uri, db string) string {
	base, _, _ := strings.Cut(uri, "?")
	base = strings.TrimSuffix(base, "/")
	if i := strings.LastIndex(base, "/"); i > len("mongodb://") {
		base = base[:i]
	}
	return base + "/?authSource=" + db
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
	if err := db.CreateCollection(ctx, "empty"); err != nil {
		t.Fatal(err)
	}
	for _, d := range raw.Databases["shop"]["people"] {
		var doc bson.D
		if err := bson.UnmarshalExtJSON(d, false, &doc); err != nil {
			t.Fatal(err)
		}
		if _, err := db.Collection("people").InsertOne(ctx, doc); err != nil {
			t.Fatal(err)
		}
	}
}
