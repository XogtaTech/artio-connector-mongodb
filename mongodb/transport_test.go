// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"math/big"
	"net"
	"strings"
	"sync"
	"testing"
	"time"

	connect "github.com/xogtatech/artio-connect"
	"github.com/xogtatech/artio-connect/connectv2"
	"github.com/xogtatech/artio-connector-mongodb/internal/fixtures"
	mopts "go.mongodb.org/mongo-driver/v2/mongo/options"
)

// applied parses options, builds the driver's options from the URI the way
// dialServer does, applies TLS, and returns them with the warnings given.
func applied(t *testing.T, opts map[string]string) (options, *mopts.ClientOptions, []string) {
	t.Helper()
	var warned []string
	old := warn
	warn = func(msg string) { warned = append(warned, msg) }
	t.Cleanup(func() { warn = old })
	o, err := parseOptions(connect.Config{Options: opts})
	if err != nil {
		t.Fatalf("%v: %v", opts, err)
	}
	c := mopts.Client().ApplyURI(o.uri)
	if err := o.applyTLS(c, "h:1"); err != nil {
		t.Fatalf("%v: %v", opts, err)
	}
	if err := c.Validate(); err != nil {
		t.Fatalf("%v: the driver refused the options: %v", opts, err)
	}

	return o, c, warned
}

// Every name MongoDB has for "do not verify the server's certificate", in
// the URI (in any case, after tls=true, after a ';' separator, with its
// name percent-encoded) or in the connection's options, is
// options.tls_skip_verify: allowed, warned naming the setting, and reported
// as the transport. Before, sslInsecure and its kin with tls=true turned
// verification off with no warning at all.
func TestVerificationAliasesAreSkipVerify(t *testing.T) {
	for _, c := range []struct {
		opts  map[string]string
		named string
	}{
		{map[string]string{"uri": "mongodb://h:1/?tls=true&sslInsecure=true"}, "options.uri sslInsecure=true"},
		{map[string]string{"uri": "mongodb://h:1/?ssl=true&SSLINSECURE=true"}, "options.uri SSLINSECURE=true"},
		{map[string]string{"uri": "mongodb://h:1/?sslInsecure=true"}, "options.uri sslInsecure=true"},
		{map[string]string{"uri": "mongodb://h:1/?tlsInsecure=true"}, "options.uri tlsInsecure=true"},
		{map[string]string{"uri": "mongodb://h:1/?tls=true;tlsinsecure=true"}, "options.uri tlsinsecure=true"},
		{map[string]string{"uri": "mongodb://h:1/?tls=true&tls%49nsecure=true"}, "options.uri tlsInsecure=true"},
		{map[string]string{"uri": "mongodb://h:1/?tlsAllowInvalidCertificates=true"}, "options.uri tlsAllowInvalidCertificates=true"},
		{map[string]string{"uri": "mongodb://h:1/?tlsAllowInvalidHostnames=true"}, "options.uri tlsAllowInvalidHostnames=true"},
		{map[string]string{"uri": "mongodb://h:1/?sslAllowInvalidCertificates=true"}, "options.uri sslAllowInvalidCertificates=true"},
		{map[string]string{"uri": "mongodb://h:1/?sslAllowInvalidHostnames=true&replicaSet=rs"}, "options.uri sslAllowInvalidHostnames=true"},
		{map[string]string{"uri": "h:1", "sslInsecure": "true"}, "options.sslInsecure=true"},
		{map[string]string{"uri": "h:1", "TLSALLOWINVALIDCERTIFICATES": "1"}, "options.TLSALLOWINVALIDCERTIFICATES=true"},
		{map[string]string{"uri": "h:1", "tls_skip_verify": "true"}, "options.tls_skip_verify"},
	} {
		o, opts, warned := applied(t, c.opts)
		if !opts.TLSConfig.InsecureSkipVerify || !o.tlsSkipVerify {
			t.Errorf("%v: verification is on", c.opts)
		}
		if lower := strings.ToLower(o.uri); strings.Contains(lower, "insecure") || strings.Contains(lower, "allowinvalid") {
			t.Errorf("%v: the driver is still given %s", c.opts, o.uri)
		}
		want := "without verifying the server's certificate (" + c.named + "); transport=" + TransportUnverified
		if len(warned) != 1 || !strings.Contains(warned[0], want) {
			t.Errorf("%v: warnings %q, want one with %q", c.opts, warned, want)
		}
		if tr, by, err := Transport(connect.Config{Options: c.opts}); err != nil || tr != TransportUnverified ||
			len(by) != 1 || by[0] != c.named {
			t.Errorf("%v: Transport = %q %q %v", c.opts, tr, by, err)
		}
	}
	// Other URI options survive the aliases' removal.
	o, _, _ := applied(t, map[string]string{"uri": "mongodb://h:1/db?replicaSet=rs;sslInsecure=true&authSource=x"})
	if o.uri != "mongodb://h:1/db?replicaSet=rs&authSource=x" {
		t.Errorf("the URI the driver sees: %s", o.uri)
	}
}

// An alias set false changes nothing, and verified TLS is reported as such.
func TestAliasFalseIsVerified(t *testing.T) {
	o, opts, warned := applied(t, map[string]string{"uri": "mongodb://h:1/?tls=true&sslInsecure=false", "tlsAllowInvalidHostnames": "false"})
	if opts.TLSConfig.InsecureSkipVerify || o.transport() != TransportVerified || len(warned) != 0 {
		t.Errorf("skip %v, transport %s, warnings %q", opts.TLSConfig.InsecureSkipVerify, o.transport(), warned)
	}
}

// tls=false and ssl=false are plaintext, as options.plaintext is: allowed,
// warned naming the setting. Before, they were refused without
// options.plaintext.
func TestTLSFalseIsPlaintext(t *testing.T) {
	for _, c := range []struct {
		opts  map[string]string
		named string
	}{
		{map[string]string{"uri": "mongodb://h:1/?tls=false"}, "options.uri tls=false"},
		{map[string]string{"uri": "mongodb://h:1/?SSL=false"}, "options.uri SSL=false"},
		{map[string]string{"uri": "h:1", "tls": "false"}, "options.tls=false"},
		{map[string]string{"uri": "mongodb://h:1/?tls=false", "plaintext": "true"}, "options.plaintext, options.uri tls=false"},
	} {
		o, opts, warned := applied(t, c.opts)
		if opts.TLSConfig != nil || o.transport() != TransportPlaintext {
			t.Errorf("%v: TLS %v, transport %s", c.opts, opts.TLSConfig != nil, o.transport())
		}
		want := "plaintext connection to h:1 (" + c.named + "): rows and credentials cross the network unencrypted; transport=" + TransportPlaintext
		if len(warned) != 1 || warned[0] != want {
			t.Errorf("%v: warnings %q, want %q", c.opts, warned, want)
		}
	}
}

// Turning revocation checking off keeps the certificate verified, is passed
// to the driver, and is warned and reported in its own right; with
// verification off as well, verification off is what is reported.
func TestRevocationAliases(t *testing.T) {
	o, opts, warned := applied(t, map[string]string{"uri": "mongodb://h:1/?tlsDisableCertificateRevocationCheck=true"})
	if opts.TLSConfig.InsecureSkipVerify || opts.DisableCertificateRevocationCheck == nil || !*opts.DisableCertificateRevocationCheck ||
		o.transport() != TransportNoRevoke || len(warned) != 1 ||
		!strings.Contains(warned[0], "(options.uri tlsDisableCertificateRevocationCheck=true); transport="+TransportNoRevoke) {
		t.Errorf("revocation check off: transport %s, warnings %q", o.transport(), warned)
	}
	o, opts, warned = applied(t, map[string]string{"uri": "h:1", "tlsDisableOCSPEndpointCheck": "true"})
	if opts.DisableOCSPEndpointCheck == nil || !*opts.DisableOCSPEndpointCheck || o.transport() != TransportNoOCSP ||
		len(warned) != 1 || !strings.Contains(warned[0], "(options.tlsDisableOCSPEndpointCheck=true); transport="+TransportNoOCSP) {
		t.Errorf("OCSP endpoints off: transport %s, warnings %q", o.transport(), warned)
	}
	o, opts, warned = applied(t, map[string]string{"uri": "mongodb://h:1/?tlsDisableCertificateRevocationCheck=true&sslInsecure=true"})
	if !opts.TLSConfig.InsecureSkipVerify || opts.DisableCertificateRevocationCheck != nil || o.transport() != TransportUnverified ||
		len(warned) != 1 || !strings.Contains(warned[0], "(options.uri sslInsecure=true, options.uri tlsDisableCertificateRevocationCheck=true)") {
		t.Errorf("both: transport %s, warnings %q", o.transport(), warned)
	}
}

// A malformed value, or settings that disagree, are refused: never a
// weaker transport by default.
func TestTLSSettingsRefused(t *testing.T) {
	for want, opts := range map[string]map[string]string{
		`options.uri sslInsecure is "yes"`:                                        {"uri": "mongodb://h:1/?sslInsecure=yes"},
		`options.uri tlsInsecure is ""`:                                           {"uri": "mongodb://h:1/?tlsInsecure="},
		`options.uri TLSALLOWINVALIDHOSTNAMES is "1"`:                             {"uri": "mongodb://h:1/?TLSALLOWINVALIDHOSTNAMES=1"},
		`options.uri tlsDisableOCSPEndpointCheck is "TRUE"`:                       {"uri": "mongodb://h:1/?tlsDisableOCSPEndpointCheck=TRUE"},
		`options.sslInsecure is "maybe"`:                                          {"uri": "h:1", "sslInsecure": "maybe"},
		`options.Tls is ""`:                                                       {"uri": "h:1", "Tls": ""},
		"not key=value":                                                           {"uri": "mongodb://h:1/?tls=true;sslInsecure"},
		"options.tls_skip_verify and options.uri sslInsecure=true disagree":       {"uri": "mongodb://h:1/?sslInsecure=true", "tls_skip_verify": "false"},
		"options.uri sslInsecure=true and options.uri tlsInsecure=false disagree": {"uri": "mongodb://h:1/?sslInsecure=true&tlsInsecure=false"},
		"options.uri tls=true and options.uri ssl=false disagree":                 {"uri": "mongodb://h:1/?tls=true&ssl=false"},
		"options.plaintext and options.uri tls=true disagree":                     {"uri": "mongodb://h:1/?tls=true", "plaintext": "true"},
		"options.uri tls=false turns TLS off, and options.uri sslInsecure=true configures TLS; choose one": {"uri": "mongodb://h:1/?tls=false&sslInsecure=true"},
		"options.tls=false turns TLS off, and options.tls_root_ca configures TLS; choose one":              {"uri": "h:1", "tls": "false", "tls_root_ca": "/ca.pem"},
		"cannot be used together":                                      {"uri": "mongodb://h:1/?tlsDisableCertificateRevocationCheck=true&tlsDisableOCSPEndpointCheck=true"},
		"options.sslCertificateAuthorityFile; use options.tls_root_ca": {"uri": "h:1", "sslCertificateAuthorityFile": "/ca.pem"},
		"options.uri has sslCertificateAuthorityFile; use":             {"uri": "mongodb://h:1/?sslCertificateAuthorityFile=/ca.pem"},
	} {
		_, err := parseOptions(connect.Config{Options: opts})
		if err == nil || !strings.Contains(err.Error(), want) {
			t.Errorf("%v: %v, want %q", opts, err, want)
		}
	}
}

// selfSigned is a TLS listener on loopback whose certificate no client
// trusts, and a channel of each connection's handshake error.
func selfSigned(t *testing.T) (string, <-chan error) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{SerialNumber: big.NewInt(1), Subject: pkix.Name{CommonName: "untrusted"},
		NotBefore: time.Now().Add(-time.Hour), NotAfter: time.Now().Add(time.Hour),
		IPAddresses: []net.IP{net.ParseIP("127.0.0.1")}}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	l, err := tls.Listen("tcp", "127.0.0.1:0", &tls.Config{MinVersion: tls.VersionTLS12,
		Certificates: []tls.Certificate{{Certificate: [][]byte{der}, PrivateKey: key}}})
	if err != nil {
		t.Fatal(err)
	}
	t.Cleanup(func() { l.Close() })
	done := make(chan error, 16)
	go func() {
		for {
			c, err := l.Accept()
			if err != nil {
				return
			}
			go func() {
				defer c.Close()
				_ = c.SetDeadline(time.Now().Add(5 * time.Second))
				done <- c.(*tls.Conn).Handshake()
			}()
		}
	}()

	return l.Addr().String(), done
}

// Against a server whose certificate is not trusted, the alias really
// completes the handshake — verification is off — and says so; without it
// the handshake fails.
func TestAliasHandshakeAgainstUntrustedServer(t *testing.T) {
	for _, c := range []struct {
		query  string
		accept bool
	}{{"?tls=true&sslInsecure=true", true}, {"?tls=true", false}} {
		addr, done := selfSigned(t)
		var mu sync.Mutex
		var warned []string
		old := warn
		warn = func(msg string) { mu.Lock(); warned = append(warned, msg); mu.Unlock() }
		o, err := parseOptions(connect.Config{Options: map[string]string{"uri": "mongodb://" + addr + "/" + c.query}})
		if err != nil {
			t.Fatal(err)
		}
		s, err := dialServer(context.Background(), o, "")
		if err != nil {
			t.Fatal(err)
		}
		ctx, cancel := context.WithTimeout(context.Background(), 3*time.Second)
		_, _ = s.databases(ctx) // fails: no MongoDB behind the handshake
		cancel()
		_ = s.close(context.Background())
		warn = old
		select {
		case err := <-done:
			if (err == nil) != c.accept {
				t.Errorf("%s: handshake error %v", c.query, err)
			}
		case <-time.After(5 * time.Second):
			t.Fatalf("%s: no connection reached the server", c.query)
		}
		mu.Lock()
		if c.accept && (len(warned) != 1 || !strings.Contains(warned[0], "transport="+TransportUnverified)) {
			t.Errorf("%s: warnings %q", c.query, warned)
		}
		if !c.accept && len(warned) != 0 {
			t.Errorf("%s: warnings %q", c.query, warned)
		}
		mu.Unlock()
	}
}

// Every plan reports the transport through the contract — the value and
// every setting Transport gives, and a note naming the hosts — so a
// platform records it with the read rather than finding it only in the log.
func TestPlanReportsTheTransport(t *testing.T) {
	useMemStore(t)
	for _, c := range []struct {
		opts      map[string]string
		transport string
		note      string
	}{
		{map[string]string{"uri": "h1:27017,h2:27017"}, TransportVerified, "TLS to h1:27017,h2:27017 with the server's certificate verified"},
		{map[string]string{"uri": "h:1", "tls_skip_verify": "true"}, TransportUnverified, "without verifying"},
		{map[string]string{"uri": "mongodb://h:1/?tlsInsecure=true"}, TransportUnverified, "without verifying"},
		{map[string]string{"uri": "h:1", "plaintext": "true"}, TransportPlaintext, "plaintext connection to h:1"},
		{map[string]string{"uri": "mongodb://h:1/?tlsDisableOCSPEndpointCheck=true"}, TransportNoOCSP, "OCSP"},
	} {
		opts := map[string]string{"user": "tester"}
		for k, v := range c.opts {
			opts[k] = v
		}
		cfg := connect.Config{Kind: Kind, Location: "shop.people", Options: opts,
			Credential: func(context.Context) (string, error) { return fixtures.Password, nil }}
		read, err := connectv2.Prepare(context.Background(), registration, cfg, connectv2.ReadRequest{})
		if err != nil {
			t.Fatalf("%v: %v", c.opts, err)
		}
		got := read.Plan.ReportedTransport()
		tr, by, _ := Transport(cfg)
		if got.Value != c.transport || tr != got.Value || strings.Join(got.Settings, ",") != strings.Join(by, ",") ||
			!strings.Contains(got.Note, c.note) {
			t.Errorf("%v: the plan reports %+v; Transport gives %q %q", c.opts, got, tr, by)
		}
		if (c.transport == TransportVerified) != (len(got.Settings) == 0) || got.Verified() != (c.transport == TransportVerified) {
			t.Errorf("%v: settings %q, verified %v", c.opts, got.Settings, got.Verified())
		}
	}
}
