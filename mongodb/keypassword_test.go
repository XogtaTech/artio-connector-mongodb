// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"context"
	"errors"
	"net/url"
	"strings"
	"sync"
	"testing"

	connect "github.com/xogtatech/artio-connect"
)

const keySecret = "k3y-s3cret"

// A URI that carries the client key's password is taken (the driver needs
// it) and warned about on the connection, naming the option and never the
// value; an error from the connection never carries it.
func TestAKeyPasswordInTheURIIsWarnedAndNeverEchoed(t *testing.T) {
	var mu sync.Mutex
	var warned []string
	old := warn
	warn = func(msg string) { mu.Lock(); warned = append(warned, msg); mu.Unlock() }
	t.Cleanup(func() { warn = old })

	missing := t.TempDir() + "/" + keySecret + "-client.pem"
	uri := "mongodb://127.0.0.1:1/?tlsCertificateKeyFile=" + url.QueryEscape(missing) +
		"&tlsCertificateKeyFilePassword=" + keySecret
	cfg := connect.Config{Location: "db.coll", Options: map[string]string{"uri": uri}}

	tr, by, err := Transport(cfg)
	if err != nil || tr != TransportVerified || len(by) != 0 {
		t.Fatalf("Transport = %q %v %v", tr, by, err)
	}
	_, err = Tables(context.Background(), cfg, connect.TablesRequest{})
	if err == nil {
		t.Fatal("a connection with an unreadable key file succeeded")
	}
	if strings.Contains(err.Error(), keySecret) {
		t.Fatalf("the error carries the key password: %v", err)
	}
	mu.Lock()
	defer mu.Unlock()
	if len(warned) != 1 || !strings.Contains(warned[0], "options.uri carries tlsCertificateKeyFilePassword") ||
		!strings.Contains(warned[0], "owner-only file") || strings.Contains(warned[0], keySecret) {
		t.Fatalf("warnings = %q", warned)
	}
}

// A key password that cannot be what was meant is refused, naming the option
// and never the value.
func TestAMalformedKeyPasswordIsRefused(t *testing.T) {
	for _, tc := range []struct{ uri, want string }{
		{"mongodb://h:27017/?tlsCertificateKeyFile=/k.pem&tlsCertificateKeyFilePassword=", "with no value"},
		{"mongodb://h:27017/?tlsCertificateKeyFile=/k.pem&tlsCertificateKeyFilePassword=" + keySecret +
			"&sslClientCertificateKeyPassword=" + keySecret, "give the key's password once"},
		{"mongodb://h:27017/?tlsCertificateKeyFilePassword=" + keySecret, "no tlsCertificateKeyFile"},
		{"mongodb://h:27017/?tls=false&tlsCertificateKeyFile=/k.pem&tlsCertificateKeyFilePassword=" + keySecret, "turns TLS off"},
	} {
		_, err := parseOptions(connect.Config{Options: map[string]string{"uri": tc.uri}})
		if err == nil || !strings.Contains(err.Error(), tc.want) || strings.Contains(err.Error(), keySecret) {
			t.Fatalf("%s: err = %v, want %q", tc.uri, err, tc.want)
		}
	}
}

// The scrubber removes the key password as it removes the user's.
func TestTheScrubberRemovesEverySecret(t *testing.T) {
	scrub := scrubber("pw-123", keySecret)
	err := scrub(errors.New("auth pw-123 failed; key " + url.QueryEscape(keySecret) + " " + keySecret))
	if strings.Contains(err.Error(), "pw-123") || strings.Contains(err.Error(), keySecret) {
		t.Fatalf("scrubbed = %v", err)
	}
	if scrub := scrubber("", ""); scrub(errors.New("x")).Error() != "x" {
		t.Fatal("no secrets changed the error")
	}
}
