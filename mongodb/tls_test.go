// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"context"
	"crypto/tls"
	"encoding/binary"
	"io"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	connect "github.com/xogtatech/artio-connect"
	mopts "go.mongodb.org/mongo-driver/v2/mongo/options"
)

// firstBytes listens on loopback and returns its address and the first 16
// bytes the first client sends: what a connection opens with.
func firstBytes(t *testing.T) (string, <-chan []byte) {
	t.Helper()
	l, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	got := make(chan []byte, 1)
	go func() {
		c, err := l.Accept()
		if err != nil {
			return
		}
		defer c.Close()
		_ = c.SetReadDeadline(time.Now().Add(10 * time.Second))
		b := make([]byte, 16)
		if _, err := io.ReadFull(c, b); err == nil {
			got <- b
		}
	}()

	return l.Addr().String(), got
}

// opening dials the connector against addr with options and returns what
// the server saw first, and the warnings the connector gave.
func opening(t *testing.T, addr string, extra map[string]string) []string {
	t.Helper()
	var mu sync.Mutex
	var warned []string
	old := warn
	warn = func(msg string) { mu.Lock(); warned = append(warned, msg); mu.Unlock() }
	t.Cleanup(func() { warn = old })

	opts := map[string]string{"uri": addr}
	for k, v := range extra {
		opts[k] = v
	}
	o, err := parseOptions(connect.Config{Options: opts})
	if err != nil {
		t.Fatal(err)
	}
	s, err := dialServer(context.Background(), o, "")
	if err != nil {
		t.Fatal(err)
	}
	defer s.close(context.Background())
	ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
	defer cancel()
	_, _ = s.databases(ctx) // fails: the listener is no MongoDB; it only has to be reached

	mu.Lock()
	defer mu.Unlock()

	return append([]string(nil), warned...)
}

func isTLSHello(b []byte) bool { return len(b) >= 3 && b[0] == 0x16 && b[1] == 0x03 }

// isMongoMessage is a MongoDB wire message header: int32 length, request
// and response IDs, and an opcode of OP_QUERY (2004) or OP_MSG (2013).
func isMongoMessage(b []byte) bool {
	if len(b) < 16 {
		return false
	}
	op := binary.LittleEndian.Uint32(b[12:16])
	return op == 2004 || op == 2013
}

// With no TLS option at all, the connector opens with a TLS ClientHello,
// not a MongoDB message: TLS is the default, as it is for HANA.
func TestTLSIsTheDefault(t *testing.T) {
	addr, got := firstBytes(t)
	warned := opening(t, addr, nil)
	b := <-got
	if !isTLSHello(b) {
		t.Fatalf("the connection opened with % x, not a TLS handshake", b)
	}
	if len(warned) != 0 {
		t.Errorf("verified TLS warned: %q", warned)
	}
}

// options.plaintext is the explicit way to read without TLS: the connector
// speaks MongoDB in the clear, and warns, naming the option.
func TestPlaintextIsExplicitAndWarned(t *testing.T) {
	addr, got := firstBytes(t)
	warned := opening(t, addr, map[string]string{"plaintext": "true"})
	b := <-got
	if isTLSHello(b) || !isMongoMessage(b) {
		t.Fatalf("options.plaintext opened with % x, not a MongoDB message", b)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "plaintext connection to "+addr+" (options.plaintext)") {
		t.Errorf("warnings: %q", warned)
	}
}

// Skipping verification is still TLS, and is warned.
func TestSkipVerifyIsWarned(t *testing.T) {
	addr, got := firstBytes(t)
	warned := opening(t, addr, map[string]string{"tls_skip_verify": "true"})
	if b := <-got; !isTLSHello(b) {
		t.Fatalf("tls_skip_verify opened with % x, not a TLS handshake", b)
	}
	if len(warned) != 1 || !strings.Contains(warned[0], "without verifying the server's certificate (options.tls_skip_verify)") {
		t.Errorf("warnings: %q", warned)
	}
}

// A URI that turns TLS on itself (tls=true, with a client certificate,
// say) keeps the driver's configuration, held to TLS 1.2 or later; a URI
// that turns it off is accepted only with options.plaintext.
func TestTLSFromTheURI(t *testing.T) {
	o, err := parseOptions(connect.Config{Options: map[string]string{"uri": "mongodb://h:1/?tls=true"}})
	if err != nil {
		t.Fatal(err)
	}
	opts := mopts.Client().ApplyURI(o.uri)
	base := opts.TLSConfig
	if base == nil {
		t.Fatal("the driver did not turn TLS on for tls=true")
	}
	base.ServerName = "kept"
	if err := o.applyTLS(opts, "h:1"); err != nil {
		t.Fatal(err)
	}
	if c := opts.TLSConfig; c.ServerName != "kept" || c.MinVersion < tls.VersionTLS12 || c.InsecureSkipVerify {
		t.Errorf("server name %q, min version %#x, skip verify %v", c.ServerName, c.MinVersion, c.InsecureSkipVerify)
	}
	if _, err := parseOptions(connect.Config{Options: map[string]string{"uri": "mongodb://h:1/?tls=false", "plaintext": "true"}}); err != nil {
		t.Errorf("tls=false with options.plaintext: %v", err)
	}
}
