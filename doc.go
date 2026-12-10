// Package boundednested parses a compact binary tree of nested unsigned
// integer arrays with hard input, depth, count, and memory budgets.
//
// The wire format is deliberately small and canonical:
//
//	magic  "BNA\x01"
//	node   width:u8 count:u64be payload
//	leaf   width in {1,2,4,8}; payload is count big-endian unsigned values
//	array  width == 0; payload is exactly count recursively encoded nodes
//
// Parse validates every declared span before reading or allocating it. A leaf
// payload is exposed as a zero-copy view of the caller's input. Child slices
// are allocated only after the complete node budget has been checked.
package boundednested
