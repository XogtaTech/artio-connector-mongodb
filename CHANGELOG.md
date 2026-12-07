# Changelog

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
