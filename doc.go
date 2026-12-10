// Package sls implements the SLS/1 length-delimited string-list stream.
//
// Each frame carries a body length, length-prefixed string items, and a
// four-byte termination sentinel. Decoder.Feed accepts arbitrary chunk sizes
// and reports missing termination, duplicate termination, and truncated tails
// as distinct errors. Recoverable errors preserve the following list.
package sls
