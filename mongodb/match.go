// SPDX-License-Identifier: Apache-2.0

package mongodb

import (
	"bytes"
	"fmt"
	"math"
	"math/big"

	"go.mongodb.org/mongo-driver/v2/bson"
)

// MongoDB's query semantics, for the in-memory store: enough of them to run
// the query documents this connector writes — $and, $or, $eq, $ne, $lt,
// $lte, $gt, $gte, $in, $exists, $type and $not — with the server's rules:
// comparisons only within a type bracket, numbers by value across int, long,
// double and decimal, NaN equal to NaN and below every other number, $ne true
// for a missing field. It is what the connector's own tests run its
// pushdown against when there is no server; the live test runs the same
// suite against MongoDB itself.

// matches reports whether doc satisfies the query document filter.
func matches(doc bson.Raw, filter bson.Raw) (bool, error) {
	elems, err := filter.Elements()
	if err != nil {
		return false, err
	}
	for _, e := range elems {
		var ok bool
		switch e.Key() {
		case "$and", "$or":
			arr, isArr := e.Value().ArrayOK()
			if !isArr {
				return false, fmt.Errorf("%s takes an array", e.Key())
			}
			vals, _ := arr.Values()
			ok = e.Key() == "$and"
			for _, v := range vals {
				sub, err := matches(doc, v.Document())
				if err != nil {
					return false, err
				}
				if e.Key() == "$and" && !sub {
					ok = false
					break
				}
				if e.Key() == "$or" && sub {
					ok = true
					break
				}
			}
		default:
			v, err := doc.LookupErr(e.Key())
			present := err == nil
			ok, err = fieldMatches(v, present, e.Value())
			if err != nil {
				return false, err
			}
		}
		if !ok {
			return false, nil
		}
	}

	return true, nil
}

func fieldMatches(v bson.RawValue, present bool, cond bson.RawValue) (bool, error) {
	ops, isDoc := cond.DocumentOK()
	if !isDoc {
		return present && equal(v, cond), nil
	}
	elems, err := ops.Elements()
	if err != nil {
		return false, err
	}
	for _, op := range elems {
		arg := op.Value()
		var ok bool
		switch op.Key() {
		case "$eq":
			ok = present && equal(v, arg)
		case "$ne":
			ok = !present || !equal(v, arg)
		case "$lt", "$lte", "$gt", "$gte":
			c, comparable := compareBSON(v, arg)
			ok = present && comparable && map[string]bool{
				"$lt": c < 0, "$lte": c <= 0, "$gt": c > 0, "$gte": c >= 0}[op.Key()]
		case "$in":
			vals, _ := arg.Array().Values()
			for _, a := range vals {
				if present && equal(v, a) {
					ok = true
					break
				}
			}
		case "$exists":
			ok = present == arg.Boolean()
		case "$type":
			names := []bson.RawValue{arg}
			if arr, isArr := arg.ArrayOK(); isArr {
				names, _ = arr.Values()
			}
			for _, n := range names {
				if code, isInt := n.Int32OK(); isInt && present && int32(v.Type) == code {
					ok = true
				}
				if name, isStr := n.StringValueOK(); isStr && present && aliases[v.Type] == name {
					ok = true
				}
			}
		case "$not":
			sub, err := fieldMatches(v, present, arg)
			if err != nil {
				return false, err
			}
			ok = !sub
		default:
			return false, fmt.Errorf("the in-memory store has no %s", op.Key())
		}
		if !ok {
			return false, nil
		}
	}

	return true, nil
}

func equal(a, b bson.RawValue) bool {
	c, ok := compareBSON(a, b)
	return ok && c == 0
}

// bracket is a type's place in MongoDB's order across types; values compare
// only within one.
func bracket(t bson.Type) int {
	switch t {
	case bson.TypeMinKey:
		return 0
	case bson.TypeNull, bson.TypeUndefined:
		return 1
	case bson.TypeInt32, bson.TypeInt64, bson.TypeDouble, bson.TypeDecimal128:
		return 2
	case bson.TypeString, bson.TypeSymbol:
		return 3
	case bson.TypeEmbeddedDocument:
		return 4
	case bson.TypeArray:
		return 5
	case bson.TypeBinary:
		return 6
	case bson.TypeObjectID:
		return 7
	case bson.TypeBoolean:
		return 8
	case bson.TypeDateTime:
		return 9
	case bson.TypeTimestamp:
		return 10
	case bson.TypeRegex:
		return 11
	case bson.TypeMaxKey:
		return 13
	}

	return 12
}

// compareBSON orders two values of one bracket; ok false across brackets.
func compareBSON(a, b bson.RawValue) (int, bool) {
	if bracket(a.Type) != bracket(b.Type) {
		return 0, false
	}
	switch bracket(a.Type) {
	case 1:
		return 0, true
	case 2:
		ra, rankA := number(a)
		rb, rankB := number(b)
		if rankA != rankB || rankA != 2 {
			return cmpInt(rankA, rankB), true
		}
		return ra.Cmp(rb), true
	case 3:
		return bytes.Compare([]byte(str(a)), []byte(str(b))), true
	case 6:
		sa, da := a.Binary()
		sb, db := b.Binary()
		if len(da) != len(db) {
			return cmpInt(len(da), len(db)), true
		}
		if sa != sb {
			return cmpInt(int(sa), int(sb)), true
		}
		return bytes.Compare(da, db), true
	case 7:
		x, y := a.ObjectID(), b.ObjectID()
		return bytes.Compare(x[:], y[:]), true
	case 8:
		x, y := a.Boolean(), b.Boolean()
		switch {
		case x == y:
			return 0, true
		case !x:
			return -1, true
		}
		return 1, true
	case 9:
		return cmpInt(a.DateTime(), b.DateTime()), true
	}
	if a.Equal(b) {
		return 0, true
	}

	return 0, false
}

func str(v bson.RawValue) string {
	if v.Type == bson.TypeSymbol {
		return v.Symbol()
	}

	return v.StringValue()
}

func cmpInt[T int | int64](a, b T) int {
	switch {
	case a < b:
		return -1
	case a > b:
		return 1
	}

	return 0
}

// number is a numeric value as an exact rational, with a rank: 0 NaN, 1
// minus infinity, 2 finite, 3 infinity — MongoDB puts NaN below them all.
func number(v bson.RawValue) (*big.Rat, int) {
	switch v.Type {
	case bson.TypeInt32:
		return new(big.Rat).SetInt64(int64(v.Int32())), 2
	case bson.TypeInt64:
		return new(big.Rat).SetInt64(v.Int64()), 2
	case bson.TypeDouble:
		f := v.Double()
		switch {
		case math.IsNaN(f):
			return nil, 0
		case math.IsInf(f, -1):
			return nil, 1
		case math.IsInf(f, 1):
			return nil, 3
		}
		return new(big.Rat).SetFloat64(f), 2
	}
	d := v.Decimal128()
	if d.IsNaN() {
		return nil, 0
	}
	switch d.IsInf() {
	case -1:
		return nil, 1
	case 1:
		return nil, 3
	}
	coef, exp, err := d.BigInt()
	if err != nil {
		return nil, 0
	}
	r := new(big.Rat).SetInt(coef)
	p := new(big.Rat).SetInt(new(big.Int).Exp(big.NewInt(10), big.NewInt(int64(abs(exp))), nil))
	if exp < 0 {
		return r.Quo(r, p), 2
	}

	return r.Mul(r, p), 2
}

func abs(n int) int {
	if n < 0 {
		return -n
	}

	return n
}

// sortKey orders two _id values as MongoDB sorts them: by bracket, then
// within it.
func sortKey(a, b bson.RawValue) int {
	if ba, bb := bracket(a.Type), bracket(b.Type); ba != bb {
		return cmpInt(ba, bb)
	}
	c, _ := compareBSON(a, b)

	return c
}
