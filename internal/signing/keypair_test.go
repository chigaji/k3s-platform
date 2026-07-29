package signing

import (
	"crypto/x509"
	"encoding/pem"
	"github.com/secure-systems-lab/go-securesystemslib/encrypted"
	"testing"
)

func TestGenerateProducesCosignCompatibleEncryptedKey(t *testing.T) {
	m, err := Generate()
	if err != nil {
		t.Fatal(err)
	}
	defer m.Destroy()
	private := m.PrivateKey.Copy()
	defer wipe(private)
	password := m.Password.Copy()
	defer wipe(password)
	block, _ := pem.Decode(private)
	if block == nil || block.Type != privatePEMType {
		t.Fatalf("unexpected private PEM")
	}
	der, err := encrypted.Decrypt(block.Bytes, password)
	if err != nil {
		t.Fatal(err)
	}
	defer wipe(der)
	if _, err := x509.ParsePKCS8PrivateKey(der); err != nil {
		t.Fatal(err)
	}
	public, _ := pem.Decode(m.PublicKey)
	if public == nil || public.Type != "PUBLIC KEY" {
		t.Fatal("unexpected public PEM")
	}
	if _, err := x509.ParsePKIXPublicKey(public.Bytes); err != nil {
		t.Fatal(err)
	}
}
