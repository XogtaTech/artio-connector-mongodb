# Changelog

## Unreleased

### Contract v2

- **Registers through artio-connect's `connectv2`** (artio-connect v1.1.0,
  where it is experimental); the program offers process protocol 2 for
  `mongodb`. A v1 platform reads the same code through `connectv2.ToV1`;
  `mongodb.Open` is that adapter.
- **Typed fields.** The schema pass records each field's BSON types; a field
  with one type is typed (int64, float64, decimal, bool, timestamptz, bytes,
  string), any other is text in the v1 forms.
- **Projection** as a `$project`; **filters** as a query document only where
  MongoDB's comparison is `Eval`'s (README, "What is pushed down").
- **Splits** on `_id` ranges from `$bucketAuto`; the last `_id` as the
  **resume token**; an optional **watermark**.
- New options `split_documents` and `watermark`.

### Changed for v1 readers — check your contracts

- **A Decimal128 field is written with the fewest digits**: `1234.50` is now
  `1234.5`, and `-0.00` is `0`. The value is the same; the text is the
  contract's canonical decimal. A field that mixes Decimal128 with other
  types keeps the old form.
- **A NaN or infinite Decimal128 in a decimal-only field fails the read**; it
  has no decimal value. In a mixed field it is still `NaN` / `Infinity`.
- **A document written during the read with a new type in a typed field
  fails the read**, as a new field already did.
- Requires artio-connect v1.1.0.

## v0.1.0

First release: MongoDB collections read through the artio-connect contract,
as a connector run as its own program (`process.Serve`).

- Tables are collections (views listed as views); keys are `_id`.
- Columns are the union of top-level fields, fixed before the first row;
  nested documents and arrays as canonical JSON text; BSON values in the
  SDK's canonical text forms.
- Options: `uri` (no password; `authSource` and `authMechanism` in its query),
  `database`, `user`, `tls_skip_verify`, `tls_root_ca`. The password is the
  credential, never an option.
- Proven against MongoDB 8.0 on Linux and macOS: 68,000 rows read and landed
  identically through the Artio platform demo.

0.x: the options and the column inference may still change.
