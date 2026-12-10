package certsrv

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"errors"
	"fmt"
	"math/big"
	"os"
	"time"
)

// GenerationIDOID tags each leaf certificate with its generation id so both
// peers can identify which generation was negotiated.
var GenerationIDOID = []int{1, 3, 6, 1, 4, 1, 99999, 1, 1}

// GenerateSelfSigned creates an in-memory self-signed ECDSA certificate tagged
// with generationID. It is intended for demos, integration tests and local
// development; production deployments load certificates with LoadCertificate.
func GenerateSelfSigned(generationID string) (tls.Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return tls.Certificate{}, err
	}

	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 128))
	if err != nil {
		return tls.Certificate{}, err
	}

	template := x509.Certificate{
		SerialNumber: serial,
		Subject: pkix.Name{
			CommonName:   "certsrv",
			Organization: []string{"certsrv"},
			SerialNumber: generationID,
		},
		NotBefore:             time.Now().Add(-time.Minute),
		NotAfter:              time.Now().Add(90 * 24 * time.Hour),
		KeyUsage:              x509.KeyUsageDigitalSignature | x509.KeyUsageCertSign,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		BasicConstraintsValid: true,
		IsCA:                  true,
		DNSNames:              []string{"localhost"},
		ExtraExtensions: []pkix.Extension{
			{Id: asn1OID(GenerationIDOID), Value: asn1String(generationID)},
		},
	}

	der, err := x509.CreateCertificate(rand.Reader, &template, &template, &key.PublicKey, key)
	if err != nil {
		return tls.Certificate{}, err
	}
	cert := tls.Certificate{
		Certificate: [][]byte{der},
		PrivateKey:  key,
		Leaf:        mustParse(der),
	}
	return cert, nil
}

// LoadCertificate reads a PEM key pair and caches the parsed leaf so the TLS
// hot path never re-parses the chain.
func LoadCertificate(certFile, keyFile string) (tls.Certificate, error) {
	certPEM, err := os.ReadFile(certFile)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("certsrv: read certificate: %w", err)
	}
	keyPEM, err := os.ReadFile(keyFile)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("certsrv: read key: %w", err)
	}
	cert, err := tls.X509KeyPair(certPEM, keyPEM)
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("certsrv: parse key pair: %w", err)
	}
	leaf, err := x509.ParseCertificate(cert.Certificate[0])
	if err != nil {
		return tls.Certificate{}, fmt.Errorf("certsrv: parse leaf: %w", err)
	}
	cert.Leaf = leaf
	return cert, nil
}

// GenerationIDFromLeaf extracts the generation id embedded in a leaf
// certificate, falling back to Subject.SerialNumber (used by self-signed
// demo certificates) when the OID extension is absent.
func GenerationIDFromLeaf(leaf *x509.Certificate) string {
	if leaf == nil {
		return ""
	}
	for _, ext := range leaf.Extensions {
		if ext.Id.Equal(asn1OID(GenerationIDOID)) {
			return decodeASN1String(ext.Value)
		}
	}
	return leaf.Subject.SerialNumber
}

var errNoGeneration = errors.New("certsrv: leaf carries no generation id")

// AssertGeneration fails when the negotiated leaf is not generationID. It is
// the client-side guard backing the "wrong-generation handshakes = 0" SLO.
func AssertGeneration(leaf *x509.Certificate, generationID string) error {
	got := GenerationIDFromLeaf(leaf)
	if got != generationID {
		return fmt.Errorf("%w: want %q got %q", errNoGeneration, generationID, got)
	}
	return nil
}

func mustParse(der []byte) *x509.Certificate {
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		panic(err)
	}
	return leaf
}
