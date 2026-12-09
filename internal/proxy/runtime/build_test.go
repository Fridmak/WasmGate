package runtime

import (
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/pem"
	"math/big"
	"testing"
	"time"

	"wasmgate/internal/config"
)

// TestBuildTLSConfigALPN covers invariant I6.1: NextProtos is advertised only
// when alpn is configured, in the configured order, and without aliasing the
// configuration slice.
func TestBuildTLSConfigALPN(t *testing.T) {
	certPEM, keyPEM := runtimeTestCertificate(t)

	t.Run("unset", func(t *testing.T) {
		cfg, err := buildTLSConfig(config.TLSConfig{CertPEM: certPEM, KeyPEM: keyPEM})
		if err != nil {
			t.Fatalf("build: %v", err)
		}
		if cfg.NextProtos != nil {
			t.Fatalf("NextProtos = %v, want nil", cfg.NextProtos)
		}
	})

	t.Run("configured", func(t *testing.T) {
		alpn := []string{config.ALPNH2, config.ALPNHTTP1}
		cfg, err := buildTLSConfig(config.TLSConfig{CertPEM: certPEM, KeyPEM: keyPEM, ALPN: alpn})
		if err != nil {
			t.Fatalf("build: %v", err)
		}
		if len(cfg.NextProtos) != 2 || cfg.NextProtos[0] != config.ALPNH2 || cfg.NextProtos[1] != config.ALPNHTTP1 {
			t.Fatalf("NextProtos = %v, want [h2 http/1.1]", cfg.NextProtos)
		}
		alpn[0] = "mutated"
		if cfg.NextProtos[0] != config.ALPNH2 {
			t.Fatalf("NextProtos aliases the configuration slice: %v", cfg.NextProtos)
		}
	})
}

func runtimeTestCertificate(t *testing.T) ([]byte, []byte) {
	t.Helper()
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(1),
		NotBefore:    time.Now().Add(-time.Minute),
		NotAfter:     time.Now().Add(time.Hour),
		KeyUsage:     x509.KeyUsageKeyEncipherment | x509.KeyUsageDigitalSignature,
		ExtKeyUsage:  []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth},
		Subject:      pkix.Name{CommonName: "test"},
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	keyDER, err := x509.MarshalECPrivateKey(key)
	if err != nil {
		t.Fatal(err)
	}
	return pem.EncodeToMemory(&pem.Block{Type: "CERTIFICATE", Bytes: der}),
		pem.EncodeToMemory(&pem.Block{Type: "EC PRIVATE KEY", Bytes: keyDER})
}
