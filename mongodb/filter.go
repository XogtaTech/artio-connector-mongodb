// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"math"
	"strings"
	"time"

	"github.com/xogtatech/artio-connect/connectv2"
	"go.mongodb.org/mongo-driver/v2/bson"
)

// Filter pushdown: the parts of a filter MongoDB evaluates exactly as
// connectv2.Eval does, written as a query document. MongoDB orders values
// across BSON types and matches a missing field against $ne, so a comparison
// is pushed down only on a field whose every value has one BSON type, with a
// literal of that type, where the server's comparison is Eval's:
//
//   - string: binary (the simple collation) — only when the collection has
//     no default collation of its own; then every comparison.
//   - int, long, double, decimal, bool, objectId (whose byte order is its hex
//     order): every comparison. A NaN literal is not pushed down; a NaN
//     value, which MongoDB sorts below every number, is excluded from < and
//     <= on a double field explicitly.
//   - date: every comparison, when the literal is whole milliseconds.
//   - binData (compared by length and subtype first), text columns (mixed
//     types, documents, arrays): only IS NULL and IS NOT NULL.
//
// <> is written with the field's type ({$ne: v, $type: t}), because MongoDB's
// $ne matches a document without the field and Eval's does not. A field whose
// name has a dot or starts with $ cannot be named in a query and is never
// pushed down.

// nullish is the values the contract reads as null, by type number: null
// (10) and the deprecated undefined (6), which {field: null} stopped
// matching in MongoDB 8.0.
var nullish = bson.A{int32(bson.TypeNull), int32(bson.TypeUndefined)}

func addressable(name string) bool {
	return name != "" && !strings.Contains(name, ".") && !strings.HasPrefix(name, "$")
}

// literal is v as the BSON value a field of col's type compares with it
// exactly, or ok false.
func literal(col *column, v connectv2.Value) (any, bool) {
	switch col.bsonType {
	case "string":
		return v.Str, v.Kind == connectv2.KindString
	case "int", "long":
		return v.Int, v.Kind == connectv2.KindInt64
	case "double":
		return v.Float, v.Kind == connectv2.KindFloat64 && !math.IsNaN(v.Float)
	case "decimal":
		if v.Kind != connectv2.KindDecimal || len(strings.TrimLeft(strings.ReplaceAll(strings.TrimPrefix(v.Str, "-"), ".", ""), "0")) > 34 {
			return nil, false
		}
		d, err := bson.ParseDecimal128(v.Str)
		return d, err == nil
	case "bool":
		return v.Bool, v.Kind == connectv2.KindBool
	case "date":
		if v.Kind != connectv2.KindTimestampTZ || v.Time.Nanosecond()%int(time.Millisecond) != 0 {
			return nil, false
		}
		return bson.NewDateTimeFromTime(v.Time), true
	case "objectId":
		id, err := bson.ObjectIDFromHex(v.Str)
		return id, v.Kind == connectv2.KindString && err == nil && id.Hex() == v.Str
	}

	return nil, false
}

var mongoOps = map[connectv2.Op]string{
	connectv2.OpEq: "$eq", connectv2.OpLt: "$lt", connectv2.OpLe: "$lte",
	connectv2.OpGt: "$gt", connectv2.OpGe: "$gte",
}

// translate writes e as a query document when every part of it can be
// pushed down. e has passed Check against the columns' schema.
func translate(e connectv2.Expr, cols map[string]*column, simpleStrings bool) (bson.D, bool) {
	switch e.Op {
	case connectv2.OpAnd, connectv2.OpOr:
		parts := make(bson.A, len(e.Args))
		for i, a := range e.Args {
			d, ok := translate(a, cols, simpleStrings)
			if !ok {
				return nil, false
			}
			parts[i] = d
		}
		op := "$and"
		if e.Op == connectv2.OpOr {
			op = "$or"
		}
		return bson.D{{Key: op, Value: parts}}, true
	}
	col := cols[e.Column]
	if col == nil || !addressable(col.Name) {
		return nil, false
	}
	name := col.Name
	switch e.Op {
	case connectv2.OpIsNull:
		return bson.D{{Key: "$or", Value: bson.A{
			bson.D{{Key: name, Value: bson.D{{Key: "$exists", Value: false}}}},
			bson.D{{Key: name, Value: bson.D{{Key: "$type", Value: nullish}}}},
		}}}, true
	case connectv2.OpIsNotNull:
		return bson.D{{Key: name, Value: bson.D{{Key: "$exists", Value: true},
			{Key: "$not", Value: bson.D{{Key: "$type", Value: nullish}}}}}}, true
	}
	if col.bsonType == "" || col.bsonType == "binData" || col.bsonType == "symbol" ||
		(col.bsonType == "string" && !simpleStrings) {
		return nil, false
	}
	if e.Op == connectv2.OpIn {
		vals := make(bson.A, len(e.Values))
		for i, v := range e.Values {
			l, ok := literal(col, v)
			if !ok {
				return nil, false
			}
			vals[i] = l
		}
		return bson.D{{Key: name, Value: bson.D{{Key: "$in", Value: vals}}}}, true
	}
	l, ok := literal(col, e.Value)
	if !ok {
		return nil, false
	}
	if e.Op == connectv2.OpNe {
		return bson.D{{Key: name, Value: bson.D{{Key: "$ne", Value: l}, {Key: "$type", Value: col.bsonType}}}}, true
	}
	op, known := mongoOps[e.Op]
	if !known {
		return nil, false
	}
	cond := bson.D{{Key: op, Value: l}}
	if col.bsonType == "double" && (e.Op == connectv2.OpLt || e.Op == connectv2.OpLe) {
		cond = append(cond, bson.E{Key: "$ne", Value: math.NaN()}) // MongoDB sorts NaN below every number
	}

	return bson.D{{Key: name, Value: cond}}, true
}
