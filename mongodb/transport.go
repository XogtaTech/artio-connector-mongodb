// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"errors"
	"fmt"
	"net/url"
	"sort"
	"strconv"
	"strings"

	connect "github.com/xogtatech/artio-connect"
	"github.com/xogtatech/artio-connect/connectv2"
)

// The connection's transport, as Transport reports it and every warning
// names it (transport=...). A MongoDB source is the customer's system, so
// each weaker choice is allowed; none is ever silent.
const (
	TransportVerified   = connectv2.TransportTLSVerified
	TransportNoRevoke   = connectv2.TransportTLSVerifiedRevocationUnchecked
	TransportNoOCSP     = connectv2.TransportTLSVerifiedOCSPNotContacted
	TransportUnverified = connectv2.TransportTLSUnverified
	TransportPlaintext  = connectv2.TransportPlaintext
)

const (
	optPlaintext  = "plaintext"
	optSkipVerify = "tls_skip_verify"
)

// The ways MongoDB's URI options (and so a connection's options, which
// take the same names, in any case) say what TLS does. Each is decided here,
// in one place: the URI keys that weaken verification are taken out of the
// URI the driver sees, and the connector sets the driver's TLS itself.
var (
	// Turn verification of the server's certificate (or only its name,
	// which Go's TLS cannot skip on its own) off: options.tls_skip_verify.
	skipVerifyAliases = map[string]bool{
		"tlsinsecure": true, "sslinsecure": true,
		"tlsallowinvalidcertificates": true, "tlsallowinvalidhostnames": true,
		"sslallowinvalidcertificates": true, "sslallowinvalidhostnames": true,
	}
	// TLS on or off: the inverse of options.plaintext.
	tlsOnAliases = map[string]bool{"tls": true, "ssl": true}
	// Revocation checking off, the certificate still verified.
	noRevokeAliases = map[string]bool{"tlsdisablecertificaterevocationcheck": true}
	noOCSPAliases   = map[string]bool{"tlsdisableocspendpointcheck": true}
	// A CA file named in the URI: options.tls_root_ca is the one way.
	caFileAliases = map[string]bool{"tlscafile": true, "sslcertificateauthorityfile": true}
	// The client certificate and key, and the password that decrypts the
	// key. The password is a secret in the URI: taken (the driver needs it),
	// warned on every connection, scrubbed from every error.
	keyFileAliases     = map[string]bool{"tlscertificatekeyfile": true, "sslclientcertificatekeyfile": true}
	keyPasswordAliases = map[string]bool{"tlscertificatekeyfilepassword": true, "sslclientcertificatekeypassword": true}
)

// keyPasswordWarning says that the URI carries the client key's password,
// naming the option and never its value, and what to do instead.
func keyPasswordWarning(by string) string {
	return "options.uri carries " + by + ", a secret in the URI: the connector never writes its value " +
		"(it is redacted from every error), but a URI is configuration that is copied and shown. " +
		"Prefer the client key unencrypted in an owner-only file named by tlsCertificateKeyFile, " +
		"with no password in the URI"
}

// isTLSAlias says whether an option name (lower case) is one of MongoDB's
// TLS settings, which this connector takes in its options as well as in
// the URI.
func isTLSAlias(lower string) bool {
	return skipVerifyAliases[lower] || tlsOnAliases[lower] || noRevokeAliases[lower] ||
		noOCSPAliases[lower] || caFileAliases[lower]
}

// tlsSetting is one place a connection says something about TLS.
type tlsSetting struct {
	where string // "options.plaintext", "options.uri sslInsecure=true"
	on    bool
}

// vote is every setting that decides one thing, which must agree.
type vote []tlsSetting

func (v vote) decide() (bool, error) {
	for _, s := range v {
		if s.on != v[0].on {
			return false, fmt.Errorf("mongodb: %s and %s disagree; choose one", v[0].where, s.where)
		}
	}

	return len(v) > 0 && v[0].on, nil
}

// on is the settings of v that said true, for a warning to name.
func (v vote) on() []string {
	var out []string
	for _, s := range v {
		if s.on {
			out = append(out, s.where)
		}
	}

	return out
}

// queryPair is one option of a URI's query: as written, and decoded.
type queryPair struct {
	raw, key, value string
}

// queryPairs splits a MongoDB URI's query exactly as the driver does: on
// '&' and ';', each pair key=value, both percent-decoded. Anything the
// driver would refuse is refused here first, so that what this connector
// checks is what the driver reads.
func queryPairs(rawQuery string) ([]queryPair, error) {
	var out []queryPair
	for _, p := range strings.FieldsFunc(rawQuery, func(r rune) bool { return r == ';' || r == '&' }) {
		k, v, ok := strings.Cut(p, "=")
		if !ok || k == "" {
			return nil, errors.New("mongodb: options.uri has a query option that is not key=value")
		}
		key, err := url.QueryUnescape(k)
		if err != nil {
			return nil, errors.New("mongodb: options.uri has a query option whose name does not decode")
		}
		value, err := url.QueryUnescape(v)
		if err != nil {
			return nil, fmt.Errorf("mongodb: options.uri has %s with a value that does not decode", key)
		}
		out = append(out, queryPair{raw: p, key: key, value: value})
	}

	return out, nil
}

// decideTLS reads every TLS setting a connection has — options.plaintext,
// options.tls_skip_verify, and MongoDB's own names for them in the options
// and in the URI's query — into o, and returns the URI with the settings
// that weaken verification taken out, so that the driver applies none of
// them behind the connector's back. Settings that disagree are refused, as
// is a value other than true or false.
func decideTLS(o *options, opts map[string]string, uri string) (string, error) {
	var plain, skip, noRevoke, noOCSP vote
	add := func(where, lower, value string, strict, own bool) error {
		on, err := parseFlag(value, strict)
		if err != nil {
			return fmt.Errorf("mongodb: %s is %q; use true or false", where, value)
		}
		label := where + "=" + strconv.FormatBool(on)
		if own {
			label = where // options.plaintext, options.tls_skip_verify: named as always
		}
		switch {
		case lower == optPlaintext:
			plain = append(plain, tlsSetting{label, on})
		case lower == optSkipVerify || skipVerifyAliases[lower]:
			skip = append(skip, tlsSetting{label, on})
		case tlsOnAliases[lower]:
			plain = append(plain, tlsSetting{label, !on})
		case noRevokeAliases[lower]:
			noRevoke = append(noRevoke, tlsSetting{label, on})
		case noOCSPAliases[lower]:
			noOCSP = append(noOCSP, tlsSetting{label, on})
		}

		return nil
	}
	// The connection's options, in a fixed order so the messages are too.
	keys := make([]string, 0, len(opts))
	for k := range opts {
		keys = append(keys, k)
	}
	sort.Strings(keys)
	for _, k := range keys {
		lower := strings.ToLower(k)
		switch {
		case k == optPlaintext || k == optSkipVerify:
		case caFileAliases[lower]:
			return "", fmt.Errorf("mongodb: options.%s; use options.tls_root_ca", k)
		case isTLSAlias(lower):
		default:
			continue
		}
		v := strings.TrimSpace(opts[k])
		if v == "" && (k == optPlaintext || k == optSkipVerify) {
			continue // the connector's own options: empty is unset, as before
		}
		if err := add("options."+k, lower, v, false, k == optPlaintext || k == optSkipVerify); err != nil {
			return "", err
		}
	}
	// The URI's query, read as the driver reads it.
	base, rawQuery, hasQuery := strings.Cut(uri, "?")
	pairs, err := queryPairs(rawQuery)
	if err != nil {
		return "", err
	}
	var kept []string
	keyFile := false
	for _, p := range pairs {
		lower := strings.ToLower(p.key)
		if keyFileAliases[lower] {
			keyFile = true
		}
		if keyPasswordAliases[lower] {
			// Refusals name the option, never the value.
			if o.keyPasswordBy != "" {
				return "", fmt.Errorf("mongodb: options.uri has %s and %s; give the key's password once", o.keyPasswordBy, p.key)
			}
			if p.value == "" {
				return "", fmt.Errorf("mongodb: options.uri has %s with no value", p.key)
			}
			o.keyPasswordBy, o.keyPassword = p.key, p.value
		}
		if caFileAliases[lower] {
			return "", fmt.Errorf("mongodb: options.uri has %s; use options.tls_root_ca", p.key)
		}
		if isTLSAlias(lower) {
			if err := add("options.uri "+p.key, lower, p.value, true, false); err != nil {
				return "", err
			}
		}
		if skipVerifyAliases[lower] || noRevokeAliases[lower] || noOCSPAliases[lower] {
			continue // decided here; the driver never sees it
		}
		kept = append(kept, p.raw)
	}
	if hasQuery {
		uri = base
		if len(kept) > 0 {
			uri += "?" + strings.Join(kept, "&")
		}
	}

	if o.keyPasswordBy != "" && !keyFile {
		return "", fmt.Errorf("mongodb: options.uri has %s and no tlsCertificateKeyFile; the password decrypts that file's key", o.keyPasswordBy)
	}
	if o.plaintext, err = plain.decide(); err != nil {
		return "", err
	}
	if o.tlsSkipVerify, err = skip.decide(); err != nil {
		return "", err
	}
	if o.noRevoke, err = noRevoke.decide(); err != nil {
		return "", err
	}
	if o.noOCSP, err = noOCSP.decide(); err != nil {
		return "", err
	}
	switch {
	case o.plaintext:
		o.weakBy = plain.on()
		for _, v := range []vote{skip, noRevoke, noOCSP} {
			if w := v.on(); len(w) > 0 {
				return "", fmt.Errorf("mongodb: %s turns TLS off, and %s configures TLS; choose one", o.weakBy[0], w[0])
			}
		}
		if o.tlsRootCA != "" {
			return "", fmt.Errorf("mongodb: %s turns TLS off, and options.tls_root_ca configures TLS; choose one", o.weakBy[0])
		}
		if o.keyPasswordBy != "" {
			return "", fmt.Errorf("mongodb: %s turns TLS off, and options.uri %s configures TLS; choose one", o.weakBy[0], o.keyPasswordBy)
		}
	case o.tlsSkipVerify:
		// Verification off covers revocation; those settings are named, not
		// passed on (the driver refuses tlsInsecure with them).
		o.weakBy = append(append(skip.on(), noRevoke.on()...), noOCSP.on()...)
		o.noRevoke, o.noOCSP = false, false
	case o.noRevoke && o.noOCSP:
		return "", fmt.Errorf("mongodb: %s and %s cannot be used together; choose one",
			noRevoke.on()[0], noOCSP.on()[0])
	case o.noRevoke:
		o.weakBy = noRevoke.on()
	case o.noOCSP:
		o.weakBy = noOCSP.on()
	}

	return uri, nil
}

// parseFlag reads true or false: in the URI exactly as the driver spells
// them, in the options as every other boolean option of this connector.
func parseFlag(v string, strict bool) (bool, error) {
	if strict {
		switch v {
		case "true":
			return true, nil
		case "false":
			return false, nil
		}

		return false, errors.New("not true or false")
	}

	return strconv.ParseBool(v)
}

// transport names what the connection's TLS settings come to.
func (o options) transport() string {
	switch {
	case o.plaintext:
		return TransportPlaintext
	case o.tlsSkipVerify:
		return TransportUnverified
	case o.noRevoke:
		return TransportNoRevoke
	case o.noOCSP:
		return TransportNoOCSP
	}

	return TransportVerified
}

// weakness is the warning a connection's transport earns, naming the host,
// every setting that chose it, and the transport; empty for verified TLS.
func (o options) weakness(host string) string {
	by := strings.Join(o.weakBy, ", ")
	var what string
	switch o.transport() {
	case TransportPlaintext:
		what = "plaintext connection to " + host + " (" + by + "): rows and credentials cross the network unencrypted"
	case TransportUnverified:
		what = "TLS to " + host + " without verifying the server's certificate (" + by + ")"
	case TransportNoRevoke:
		what = "TLS to " + host + " without checking whether the server's certificate is revoked (" + by + ")"
	case TransportNoOCSP:
		what = "TLS to " + host + " without asking OCSP responders whether the server's certificate is revoked (" + by + ")"
	default:
		return ""
	}

	return what + "; transport=" + o.transport()
}

// Transport reports, without connecting, the transport a connection's
// settings come to — one of the Transport constants — and every setting
// that weakened it. Every plan reports the same through the contract
// (connectv2.Plan.Transport), in process or out, which is what a platform
// records with the read; each connection also warns of a weakened one in
// the log. The error is the one Open would give for settings that do not
// parse.
func Transport(cfg connect.Config) (transport string, weakenedBy []string, err error) {
	o, err := parseOptions(cfg)
	if err != nil {
		return "", nil, err
	}

	return o.transport(), append([]string(nil), o.weakBy...), nil
}

// planTransport is the transport every plan reports through the contract
// (connectv2.Plan.Transport): what Transport gives, with a note naming the
// hosts the URI names.
func (o options) planTransport() *connectv2.Transport {
	host := "the server"
	if u, err := url.Parse(o.uri); err == nil && u.Host != "" {
		host = u.Host
	}
	note := o.weakness(host)
	if note == "" {
		note = "TLS to " + host + " with the server's certificate verified"
	}

	return &connectv2.Transport{Value: o.transport(), Settings: append([]string(nil), o.weakBy...), Note: note}
}
