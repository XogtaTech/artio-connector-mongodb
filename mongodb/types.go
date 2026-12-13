// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"errors"
	"fmt"
	"sort"
	"strings"
	"time"

	"github.com/xogtatech/artio-connect/connectv2"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// aliases are the names $type gives the BSON types, which is how the server
// reports a field's types and how a filter names one.
var aliases = map[bson.Type]string{
	bson.TypeDouble: "double", bson.TypeString: "string", bson.TypeEmbeddedDocument: "object",
	bson.TypeArray: "array", bson.TypeBinary: "binData", bson.TypeUndefined: "undefined",
	bson.TypeObjectID: "objectId", bson.TypeBoolean: "bool", bson.TypeDateTime: "date",
	bson.TypeNull: "null", bson.TypeRegex: "regex", bson.TypeDBPointer: "dbPointer",
	bson.TypeJavaScript: "javascript", bson.TypeSymbol: "symbol", bson.TypeCodeWithScope: "javascriptWithScope",
	bson.TypeInt32: "int", bson.TypeTimestamp: "timestamp", bson.TypeInt64: "long",
	bson.TypeDecimal128: "decimal", bson.TypeMinKey: "minKey", bson.TypeMaxKey: "maxKey",
}

// field is one top-level field of a collection: its name and every BSON
// type any document holds in it.
type field struct {
	Name  string   `bson:"n"`
	Types []string `bson:"t,omitempty"`
}

// column is a field as this connector reads it. bsonType is the field's one
// BSON type when every value it holds has the same one (nulls aside), and
// empty when the field mixes types or holds documents and arrays, which are
// then read as text in the v1 forms.
type column struct {
	connectv2.Column
	bsonType string
}

// typed reads as text unless every non-null value has the same BSON type:
//
//	string, symbol      string
//	int, long           int64 (each alone: a field mixing the two is text)
//	double              float64
//	decimal             decimal, canonical text with the fewest digits
//	bool                bool
//	date                timestamptz, in UTC
//	objectId            string, 24 lowercase hex digits
//	binData             bytes
//
// Anything else, and any mixture, is string, in the v1 text forms (nested
// documents and arrays as JSON). _id is NOT NULL: every document has one.
func typed(f field) column {
	c := column{Column: connectv2.Column{Name: f.Name, Type: connectv2.String, NotNull: f.Name == "_id"}}
	var kinds []string
	for _, t := range f.Types {
		if t != "null" && t != "undefined" {
			kinds = append(kinds, t)
		}
	}
	if len(kinds) != 1 {
		return c
	}
	switch kinds[0] {
	case "string", "symbol", "objectId":
	case "int", "long":
		c.Type = connectv2.Int64
	case "double":
		c.Type = connectv2.Float64
	case "decimal":
		c.Type = connectv2.Decimal(0, 0)
	case "bool":
		c.Type = connectv2.Bool
	case "date":
		c.Type = connectv2.TimestampTZ
	case "binData":
		c.Type = connectv2.Bytes
	default:
		return c
	}
	c.bsonType = kinds[0]

	return c
}

// orderFields puts a collection's fields in column order (columnsFor) and
// sorts each one's types, so the same data always plans the same.
func orderFields(first []string, all []field) []field {
	byName := make(map[string]field, len(all))
	names := make([]string, 0, len(all))
	for _, f := range all {
		sort.Strings(f.Types)
		byName[f.Name] = f
		names = append(names, f.Name)
	}
	cols := columnsFor(first, names)
	out := make([]field, len(cols))
	for i, n := range cols {
		out[i] = byName[n]
		out[i].Name = n
	}

	return out
}

// appendValue converts one BSON value of col to the contract's form and
// appends it to vec. A missing field, null and undefined are null.
func appendValue(vec *connectv2.Vector, rows int, col *column, v bson.RawValue, present bool, scratch *[]byte) error {
	if !present || v.Type == bson.TypeNull || v.Type == bson.TypeUndefined {
		if col.NotNull {
			return errors.New("a document without the field")
		}
		if vec.Valid == nil {
			vec.Valid = make([]bool, rows, max(2*rows, 64))
			for i := range vec.Valid {
				vec.Valid[i] = true
			}
		}
		vec.Valid = append(vec.Valid, false)
		appendZero(vec, col.Type)
		return nil
	}
	if vec.Valid != nil {
		vec.Valid = append(vec.Valid, true)
	}
	if col.bsonType == "" {
		s, _, err := text(v, scratch)
		if err != nil {
			return err
		}
		vec.Strs = append(vec.Strs, s)
		return nil
	}
	if aliases[v.Type] != col.bsonType {
		return fmt.Errorf("a %s value in a field whose every value was %s when the read was planned "+
			"(the collection changed during the read); read it again", aliases[v.Type], col.bsonType)
	}
	switch v.Type {
	case bson.TypeString:
		vec.Strs = append(vec.Strs, v.StringValue())
	case bson.TypeSymbol:
		vec.Strs = append(vec.Strs, v.Symbol())
	case bson.TypeObjectID:
		vec.Strs = append(vec.Strs, v.ObjectID().Hex())
	case bson.TypeInt32:
		vec.Ints = append(vec.Ints, int64(v.Int32()))
	case bson.TypeInt64:
		vec.Ints = append(vec.Ints, v.Int64())
	case bson.TypeDouble:
		vec.Floats = append(vec.Floats, v.Double())
	case bson.TypeDecimal128:
		s, err := canonicalDecimal(v.Decimal128())
		if err != nil {
			return err
		}
		vec.Strs = append(vec.Strs, s)
	case bson.TypeBoolean:
		vec.Bools = append(vec.Bools, v.Boolean())
	case bson.TypeDateTime:
		vec.Times = append(vec.Times, time.UnixMilli(v.DateTime()).UTC())
	case bson.TypeBinary:
		_, data := v.Binary()
		vec.Bytes = append(vec.Bytes, append([]byte(nil), data...))
	default:
		return fmt.Errorf("BSON type %s has no typed form", v.Type)
	}

	return nil
}

// canonicalDecimal is a Decimal128 as the contract's decimal with no
// declared scale: plain notation, the fewest digits (1.50 is 1.5), zero never
// negative. NaN and the infinities are not decimals, and fail.
func canonicalDecimal(d bson.Decimal128) (string, error) {
	s, _, err := formatDecimal(d)
	if err != nil {
		return "", err
	}
	if s == "NaN" || strings.HasSuffix(s, "Infinity") {
		return "", fmt.Errorf("a Decimal128 %s in a decimal field; it has no decimal value", s)
	}
	if strings.Contains(s, ".") {
		s = strings.TrimRight(strings.TrimRight(s, "0"), ".")
	}
	if s == "-0" {
		s = "0"
	}

	return s, nil
}

func appendZero(vec *connectv2.Vector, t connectv2.Type) {
	switch t.Kind {
	case connectv2.KindBool:
		vec.Bools = append(vec.Bools, false)
	case connectv2.KindInt64:
		vec.Ints = append(vec.Ints, 0)
	case connectv2.KindFloat64:
		vec.Floats = append(vec.Floats, 0)
	case connectv2.KindDecimal, connectv2.KindString:
		vec.Strs = append(vec.Strs, "")
	case connectv2.KindBytes:
		vec.Bytes = append(vec.Bytes, nil)
	case connectv2.KindTimestampTZ:
		vec.Times = append(vec.Times, time.Time{})
	}
}
