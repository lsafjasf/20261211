package kvid_test

import (
	"fmt"

	"github.com/lsafjasf/20261211"
)

func ExampleID_Encode() {
	id := kvid.ID{
		Time:     0x0123456789ab,
		Sequence: 0xbeef,
		Node:     0x1234,
		Version:  kvid.Version2,
	}
	record, err := id.Encode()
	if err != nil {
		panic(err)
	}
	fmt.Printf("%x\n", record)
	// Output:
	// 4b5610ef00000123456789abbeef1234
}

func ExampleCanonicalize() {
	legacy, _ := kvid.ID{
		Time:     0x0123456789ab,
		Sequence: 0xbeef,
		Node:     0x1234,
		Version:  kvid.Version2,
	}.EncodeLegacy(kvid.GroupLittle)

	canonical := legacy
	if err := kvid.Canonicalize(canonical[:], canonical[:]); err != nil {
		panic(err)
	}
	fmt.Printf("%x\n", canonical)
	// Output:
	// 4b5610ef00000123456789abbeef1234
}
