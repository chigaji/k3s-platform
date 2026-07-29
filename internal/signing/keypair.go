package signing

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"encoding/base64"
	"encoding/pem"
	"fmt"

	"github.com/chigaji/platform-cli/internal/secret"
	"github.com/secure-systems-lab/go-securesystemslib/encrypted"
)

const privatePEMType = "ENCRYPTED SIGSTORE PRIVATE KEY"

type Material struct {
	PrivateKey, Password *secret.Value
	PublicKey            []byte
}

func (m *Material) Destroy() {
	if m.PrivateKey != nil {
		m.PrivateKey.Destroy()
	}
	if m.Password != nil {
		m.Password.Destroy()
	}
	for i := range m.PublicKey {
		m.PublicKey[i] = 0
	}
	m.PublicKey = nil
}
func Generate() (*Material, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, fmt.Errorf("generate Cosign ECDSA key")
	}
	der, err := x509.MarshalPKCS8PrivateKey(key)
	if err != nil {
		return nil, fmt.Errorf("marshal Cosign private key")
	}
	passwordRaw := make([]byte, 32)
	if _, err := rand.Read(passwordRaw); err != nil {
		return nil, fmt.Errorf("generate Cosign key password")
	}
	password := make([]byte, base64.RawURLEncoding.EncodedLen(len(passwordRaw)))
	base64.RawURLEncoding.Encode(password, passwordRaw)
	wipe(passwordRaw)
	ciphertext, err := encrypted.Encrypt(der, password)
	wipe(der)
	if err != nil {
		wipe(password)
		return nil, fmt.Errorf("encrypt Cosign private key")
	}
	privatePEM := pem.EncodeToMemory(&pem.Block{Type: privatePEMType, Bytes: ciphertext})
	wipe(ciphertext)
	publicDER, err := x509.MarshalPKIXPublicKey(&key.PublicKey)
	if err != nil {
		wipe(password)
		wipe(privatePEM)
		return nil, fmt.Errorf("marshal Cosign public key")
	}
	publicPEM := pem.EncodeToMemory(&pem.Block{Type: "PUBLIC KEY", Bytes: publicDER})
	wipe(publicDER)
	return &Material{PrivateKey: secret.New(privatePEM), Password: secret.New(password), PublicKey: publicPEM}, nil
}
func wipe(v []byte) {
	for i := range v {
		v[i] = 0
	}
}
