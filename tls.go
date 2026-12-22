package main

import (
	"bytes"
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/tls"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"math/big"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"time"

	"github.com/jackc/pgx/v5"
	"software.sslmate.com/src/go-pkcs12"
)

// setting that holds certificate and private key of kamailio:
// format pkcs12, value = base64 of a DER PKCS#12 with an empty password
const tlsSettingKey = "tls_certificate"

// Certificate is the decoded content of a pkcs12 setting
type Certificate struct {
	Key   any
	Leaf  *x509.Certificate
	Chain []*x509.Certificate
}

// generateSelfSigned creates an ECDSA P-256 certificate valid for 10 years,
// usable as TLS server and client (kamailio also connects to trunks via TLS)
func generateSelfSigned(cn string, ip net.IP) (*Certificate, error) {
	key, err := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	if err != nil {
		return nil, err
	}
	serial, err := rand.Int(rand.Reader, new(big.Int).Lsh(big.NewInt(1), 127))
	if err != nil {
		return nil, err
	}
	now := time.Now()
	tmpl := &x509.Certificate{
		SerialNumber:          serial,
		Subject:               pkix.Name{CommonName: cn},
		NotBefore:             now.Add(-time.Hour),
		NotAfter:              now.AddDate(10, 0, 0),
		KeyUsage:              x509.KeyUsageDigitalSignature,
		ExtKeyUsage:           []x509.ExtKeyUsage{x509.ExtKeyUsageServerAuth, x509.ExtKeyUsageClientAuth},
		BasicConstraintsValid: true,
		DNSNames:              []string{cn},
	}
	if ip != nil {
		tmpl.IPAddresses = []net.IP{ip}
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		return nil, err
	}
	leaf, err := x509.ParseCertificate(der)
	if err != nil {
		return nil, err
	}
	return &Certificate{Key: key, Leaf: leaf}, nil
}

// encodePKCS12 returns the setting value: base64 of the PKCS#12 container
func encodePKCS12(c *Certificate) (string, error) {
	der, err := pkcs12.Modern.Encode(c.Key, c.Leaf, c.Chain, "")
	if err != nil {
		return "", err
	}
	return base64.StdEncoding.EncodeToString(der), nil
}

// decodePKCS12 parses a setting value, whitespace (line breaks of pasted
// base64) is ignored. The private key must match the certificate.
func decodePKCS12(value string) (*Certificate, error) {
	der, err := base64.StdEncoding.DecodeString(strings.Join(strings.Fields(value), ""))
	if err != nil {
		return nil, fmt.Errorf("invalid base64: %w", err)
	}
	key, leaf, chain, err := pkcs12.DecodeChain(der, "")
	if err != nil {
		return nil, err
	}
	c := &Certificate{Key: key, Leaf: leaf, Chain: chain}
	if err := c.check(); err != nil {
		return nil, err
	}
	return c, nil
}

// check verifies that the private key belongs to the certificate
func (c *Certificate) check() error {
	p, err := c.pem()
	if err != nil {
		return err
	}
	_, err = tls.X509KeyPair(p, p)
	return err
}

// pem returns certificate, chain and private key (PKCS#8) as PEM, the format
// of the kamailio tls module (certificate and private_key from the same file)
func (c *Certificate) pem() ([]byte, error) {
	var b bytes.Buffer
	for _, cert := range append([]*x509.Certificate{c.Leaf}, c.Chain...) {
		pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: cert.Raw})
	}
	key, err := x509.MarshalPKCS8PrivateKey(c.Key)
	if err != nil {
		return nil, err
	}
	pem.Encode(&b, &pem.Block{Type: "PRIVATE KEY", Bytes: key})
	return b.Bytes(), nil
}

func (c *Certificate) String() string {
	return fmt.Sprintf("%s, valid until %s", c.Leaf.Subject, c.Leaf.NotAfter.Format(time.DateOnly))
}

// TLSCert keeps the kamailio certificate in the database and its PEM file in sync
type TLSCert struct {
	db       *DB
	pemPath  string
	confPath string          // OpenSSL configuration (setting tls_pqc), empty: not written
	written  func(time.Time) // called after the PEM file changed
	mu       sync.Mutex
}

// ensure creates a self-signed certificate when the setting is missing and
// writes the certificate as PEM and the OpenSSL configuration for kamailio
func (t *TLSCert) ensure(ctx context.Context) (*Certificate, error) {
	t.mu.Lock()
	defer t.mu.Unlock()

	if err := t.ensureConf(ctx); err != nil {
		return nil, err
	}
	format, value, err := t.db.setting(ctx, tlsSettingKey)
	if errors.Is(err, pgx.ErrNoRows) {
		if err := t.create(ctx); err != nil {
			return nil, fmt.Errorf("create self-signed certificate: %w", err)
		}
		format, value, err = t.db.setting(ctx, tlsSettingKey)
	}
	if err != nil {
		return nil, err
	}
	if format != "pkcs12" {
		return nil, fmt.Errorf("setting %s: format is %q, expected pkcs12", tlsSettingKey, format)
	}
	c, err := decodePKCS12(value)
	if err != nil {
		return nil, fmt.Errorf("setting %s: %w", tlsSettingKey, err)
	}
	p, err := c.pem()
	if err != nil {
		return nil, err
	}
	changed, err := writeIfChanged(t.pemPath, p)
	if err != nil {
		return nil, err
	}
	if changed {
		log.Printf("TLS certificate written to %s: %s", t.pemPath, c)
		if t.written != nil {
			t.written(time.Now())
		}
	}
	return c, nil
}

// create generates a self-signed certificate for the realm (and the LAN address)
func (t *TLSCert) create(ctx context.Context) error {
	cn := "kamailio"
	if _, v, err := t.db.setting(ctx, "realm"); err == nil && v != "" {
		cn = v
	}
	var ip net.IP
	if _, v, err := t.db.setting(ctx, "lan_contact"); err == nil && v != "" {
		host := v
		if h, _, err := net.SplitHostPort(v); err == nil {
			host = h
		}
		ip = net.ParseIP(host)
	}
	c, err := generateSelfSigned(cn, ip)
	if err != nil {
		return err
	}
	value, err := encodePKCS12(c)
	if err != nil {
		return err
	}
	// another admin instance may have been faster: keep its certificate
	tag, err := t.db.pool.Exec(ctx, `INSERT INTO settings (key, format, value) VALUES ($1, 'pkcs12', $2)
		ON CONFLICT (key) DO NOTHING`, tlsSettingKey, value)
	if err != nil {
		return err
	}
	if tag.RowsAffected() == 1 {
		log.Printf("no TLS certificate in the database, created a self-signed one: %s", c)
	}
	return nil
}

// writeIfChanged replaces the file atomically (mode 0600) if its content differs
func writeIfChanged(path string, data []byte) (bool, error) {
	if old, err := os.ReadFile(path); err == nil && bytes.Equal(old, data) {
		return false, nil
	}
	dir := filepath.Dir(path)
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	f, err := os.CreateTemp(dir, ".kamailio-*.pem")
	if err != nil {
		return false, err
	}
	defer os.Remove(f.Name())
	if _, err := f.Write(data); err != nil {
		f.Close()
		return false, err
	}
	if err := f.Chmod(0o600); err != nil {
		f.Close()
		return false, err
	}
	if err := f.Close(); err != nil {
		return false, err
	}
	return true, os.Rename(f.Name(), path)
}
