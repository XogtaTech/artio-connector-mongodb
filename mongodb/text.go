// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"encoding/hex"
	"errors"
	"fmt"
	"math"
	"math/big"
	"strconv"
	"strings"
	"time"
	"unicode/utf8"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// text writes one top-level BSON value in the contract's text form. ok false
// means the field is absent: BSON null and undefined, like a missing field,
// are a NULL downstream.
//
//	string              as it is
//	int32, int64        decimal digits
//	double              shortest round-trip digits, plain notation;
//	                    NaN, Infinity, -Infinity
//	decimal128          plain notation at the value's own scale (1.50
//	                    stays 1.50); NaN, Infinity, -Infinity
//	bool                true, false
//	date                RFC 3339 in UTC with Z: a BSON date is an instant
//	ObjectId            24 lowercase hex digits
//	binary              lowercase hex of the bytes, whatever the subtype
//	document, array     JSON, by the rules of appendJSON
//	symbol              as a string
//
// Anything else — a regular expression, JavaScript code, a replication
// timestamp, MinKey, MaxKey, a DBPointer — has no form here, and is an error
// naming the field rather than a guess.
func text(v bson.RawValue, scratch *[]byte) (string, bool, error) {
	switch v.Type {
	case bson.TypeNull, bson.TypeUndefined:
		return "", false, nil
	case bson.TypeString:
		return v.StringValue(), true, nil
	case bson.TypeSymbol:
		return v.Symbol(), true, nil
	case bson.TypeInt32:
		return strconv.FormatInt(int64(v.Int32()), 10), true, nil
	case bson.TypeInt64:
		return strconv.FormatInt(v.Int64(), 10), true, nil
	case bson.TypeDouble:
		return formatDouble(v.Double()), true, nil
	case bson.TypeDecimal128:
		return formatDecimal(v.Decimal128())
	case bson.TypeBoolean:
		return strconv.FormatBool(v.Boolean()), true, nil
	case bson.TypeDateTime:
		s, err := formatDate(v.DateTime())
		return s, err == nil, err
	case bson.TypeObjectID:
		return v.ObjectID().Hex(), true, nil
	case bson.TypeBinary:
		_, data := v.Binary()
		return hex.EncodeToString(data), true, nil
	case bson.TypeEmbeddedDocument, bson.TypeArray:
		out, err := appendJSON((*scratch)[:0], v)
		*scratch = out
		if err != nil {
			return "", false, err
		}
		return string(out), true, nil
	}

	return "", false, fmt.Errorf("BSON type %s has no text form in the connector contract", v.Type)
}

func formatDouble(f float64) string {
	switch {
	case math.IsNaN(f):
		return "NaN"
	case math.IsInf(f, 1):
		return "Infinity"
	case math.IsInf(f, -1):
		return "-Infinity"
	}

	return strconv.FormatFloat(f, 'f', -1, 64)
}

// formatDecimal writes a Decimal128 in plain notation. Its String method
// switches to an exponent for large and small values ("1.23E+40"), which the
// contract forbids.
func formatDecimal(d bson.Decimal128) (string, bool, error) {
	if d.IsNaN() {
		return "NaN", true, nil
	}
	switch d.IsInf() {
	case 1:
		return "Infinity", true, nil
	case -1:
		return "-Infinity", true, nil
	}
	coef, exp, err := d.BigInt()
	if err != nil {
		return "", false, err
	}

	return plainDecimal(coef, exp), true, nil
}

// plainDecimal is coef × 10^exp with the digits the exponent implies: a
// negative exponent is the scale, kept even when its digits are zeros.
func plainDecimal(coef *big.Int, exp int) string {
	neg := coef.Sign() < 0
	digits := new(big.Int).Abs(coef).String()
	var s string
	switch {
	case exp >= 0:
		if digits == "0" {
			s = "0"
		} else {
			s = digits + strings.Repeat("0", exp)
		}
	default:
		scale := -exp
		if len(digits) <= scale {
			digits = strings.Repeat("0", scale-len(digits)+1) + digits
		}
		s = digits[:len(digits)-scale] + "." + digits[len(digits)-scale:]
	}
	// Zero is not negative, whatever sign bit the value carries.
	if neg && strings.Trim(s, "0.") != "" {
		s = "-" + s
	}

	return s
}

// formatDate writes a BSON date, milliseconds since the epoch in UTC, as RFC
// 3339 with Z, the fraction only when it is not zero.
func formatDate(ms int64) (string, error) {
	t := time.UnixMilli(ms).UTC()
	if t.Year() < 0 || t.Year() > 9999 {
		return "", fmt.Errorf("date %d ms is outside the years RFC 3339 can write", ms)
	}

	return t.Format("2006-01-02T15:04:05.999999999Z07:00"), nil
}

// appendJSON writes a document or array as JSON, the form a nested value
// takes in a text column. Deterministic, so that the same document is the
// same text on every read:
//
//   - a document's fields in its own order, an array's elements in order;
//   - numbers as JSON numbers in their text forms (plain notation), except
//     NaN and the infinities, which JSON has no number for and are strings;
//   - true, false, and null for BSON null and undefined;
//   - strings as strings, and a date, ObjectId or binary value as a string
//     in its text form.
//
// This is not MongoDB Extended JSON: that form records each value's BSON
// type ({"$date": ...}) so a document can be rebuilt, which a column read
// by people and SQL has no use for.
func appendJSON(dst []byte, v bson.RawValue) ([]byte, error) {
	switch v.Type {
	case bson.TypeEmbeddedDocument, bson.TypeArray:
		var raw bson.Raw
		open, close := byte('{'), byte('}')
		if v.Type == bson.TypeArray {
			raw = bson.Raw(v.Array())
			open, close = '[', ']'
		} else {
			raw = v.Document()
		}
		elems, err := raw.Elements()
		if err != nil {
			return dst, err
		}
		dst = append(dst, open)
		for i, e := range elems {
			if i > 0 {
				dst = append(dst, ',')
			}
			if open == '{' {
				dst, err = appendJSONString(dst, e.Key())
				if err != nil {
					return dst, err
				}
				dst = append(dst, ':')
			}
			if dst, err = appendJSON(dst, e.Value()); err != nil {
				return dst, fmt.Errorf("%s: %w", e.Key(), err)
			}
		}
		return append(dst, close), nil
	case bson.TypeNull, bson.TypeUndefined:
		return append(dst, "null"...), nil
	case bson.TypeBoolean:
		return strconv.AppendBool(dst, v.Boolean()), nil
	case bson.TypeInt32, bson.TypeInt64:
		s, _, _ := text(v, nil)
		return append(dst, s...), nil
	case bson.TypeDouble:
		f := v.Double()
		if math.IsNaN(f) || math.IsInf(f, 0) {
			return appendJSONString(dst, formatDouble(f))
		}
		return append(dst, formatDouble(f)...), nil
	case bson.TypeDecimal128:
		s, _, err := formatDecimal(v.Decimal128())
		if err != nil {
			return dst, err
		}
		if s == "NaN" || strings.HasSuffix(s, "Infinity") {
			return appendJSONString(dst, s)
		}
		return append(dst, s...), nil
	case bson.TypeString, bson.TypeSymbol, bson.TypeDateTime, bson.TypeObjectID, bson.TypeBinary:
		s, _, err := text(v, nil)
		if err != nil {
			return dst, err
		}
		return appendJSONString(dst, s)
	}

	return dst, fmt.Errorf("BSON type %s has no text form in the connector contract", v.Type)
}

// appendJSONString quotes s as a JSON string. BSON strings are meant to be
// UTF-8 but nothing enforces it, and JSON cannot carry anything else.
func appendJSONString(dst []byte, s string) ([]byte, error) {
	if !utf8.ValidString(s) {
		return dst, errors.New("a string inside the value is not UTF-8")
	}
	dst = append(dst, '"')
	for i := 0; i < len(s); i++ {
		c := s[i]
		switch {
		case c == '"' || c == '\\':
			dst = append(dst, '\\', c)
		case c == '\n':
			dst = append(dst, '\\', 'n')
		case c == '\r':
			dst = append(dst, '\\', 'r')
		case c == '\t':
			dst = append(dst, '\\', 't')
		case c < 0x20:
			dst = append(dst, fmt.Sprintf(`\u%04x`, c)...)
		default:
			dst = append(dst, c)
		}
	}

	return append(dst, '"'), nil
}
