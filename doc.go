// Package kvid implements canonical, cross-platform key-value identifiers.
//
// A KVID is a fixed 16-byte record. Its header records the byte-order group,
// time-field version, and reserved bits together with a complemented layout
// byte. Canonical records always use big-endian payload fields; legacy
// little-endian and big-endian groups are accepted only so they can be
// normalized during migration.
package kvid
