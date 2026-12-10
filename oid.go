package certsrv

import (
	"encoding/asn1"
)

func asn1OID(parts []int) asn1.ObjectIdentifier {
	return asn1.ObjectIdentifier(parts)
}

// asn1String DER-encodes a UTF8String for use as a certificate extension value.
func asn1String(value string) []byte {
	der, err := asn1.Marshal(value)
	if err != nil {
		panic(err)
	}
	return der
}

func decodeASN1String(der []byte) string {
	var value string
	if _, err := asn1.Unmarshal(der, &value); err != nil {
		return ""
	}
	return value
}
