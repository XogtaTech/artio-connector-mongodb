// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"context"
	"io"
	"os"
	"testing"
	"time"

	connect "github.com/xogtatech/artio-connect"
)

// TestThroughputAgainstAServer reads one collection whole and reports rows
// per second, in process. With the same variable set for both packages
// the two numbers are the protocol's cost on real data:
//
//	ARTIO_MONGODB_BENCH_URI=mongodb://127.0.0.1:27017/?authSource=admin
//	ARTIO_MONGODB_BENCH_USER=root ARTIO_MONGODB_BENCH_PASSWORD=...
//	ARTIO_MONGODB_BENCH_LOCATION=db.collection go test -run Throughput -v ./...
func TestThroughputAgainstAServer(t *testing.T) {
	loc := os.Getenv("ARTIO_MONGODB_BENCH_LOCATION")
	if loc == "" {
		t.Skip("ARTIO_MONGODB_BENCH_LOCATION is not set")
	}
	reg, err := connect.Lookup("mongodb")
	if err != nil {
		t.Fatal(err)
	}
	cfg := connect.Config{Kind: "mongodb", Location: loc,
		Options:    map[string]string{"uri": os.Getenv("ARTIO_MONGODB_BENCH_URI"), "user": os.Getenv("ARTIO_MONGODB_BENCH_USER")},
		Credential: func(context.Context) (string, error) { return os.Getenv("ARTIO_MONGODB_BENCH_PASSWORD"), nil }}
	start := time.Now()
	src, err := reg.Open(context.Background(), cfg)
	if err != nil {
		t.Fatal(err)
	}
	defer src.Close()
	n := 0
	for {
		_, _, err := src.Next()
		if err == io.EOF {
			break
		}
		if err != nil {
			t.Fatal(err)
		}
		n++
	}
	d := time.Since(start)
	t.Logf("%s: %d rows in %v, %.0f rows/s", loc, n, d.Round(time.Millisecond), float64(n)/d.Seconds())
}
