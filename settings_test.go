package main

import (
	"bytes"
	"crypto/rand"
	"crypto/rsa"
	"crypto/x509"
	"crypto/x509/pkix"
	"encoding/base64"
	"encoding/pem"
	"math/big"
	"net"
	"strings"
	"testing"
	"time"

	"software.sslmate.com/src/go-pkcs12"
)

func ptr(s string) *string { return &s }

func rsaCert(t *testing.T) *Certificate {
	t.Helper()
	key, err := rsa.GenerateKey(rand.Reader, 2048)
	if err != nil {
		t.Fatal(err)
	}
	tmpl := &x509.Certificate{
		SerialNumber: big.NewInt(7),
		Subject:      pkix.Name{CommonName: "rsa.example.org"},
		NotBefore:    time.Now().Add(-time.Hour),
		NotAfter:     time.Now().AddDate(1, 0, 0),
	}
	der, err := x509.CreateCertificate(rand.Reader, tmpl, tmpl, &key.PublicKey, key)
	if err != nil {
		t.Fatal(err)
	}
	leaf, _ := x509.ParseCertificate(der)
	return &Certificate{Key: key, Leaf: leaf}
}

func TestImportPKCS12WithPassword(t *testing.T) {
	c, err := generateSelfSigned("p12.example.org", nil)
	if err != nil {
		t.Fatal(err)
	}
	der, err := pkcs12.Modern.Encode(c.Key, c.Leaf, nil, "secret")
	if err != nil {
		t.Fatal(err)
	}
	if _, err := importCertificate(der, "wrong"); err == nil || !strings.Contains(err.Error(), "password") {
		t.Fatalf("wrong password: %v", err)
	}
	file := base64.StdEncoding.EncodeToString(der)
	value, err := settingValue("pkcs12", SettingInput{File: &file, Password: "secret"})
	if err != nil {
		t.Fatal(err)
	}
	// stored with an empty password
	got, err := decodePKCS12(value)
	if err != nil {
		t.Fatal(err)
	}
	if got.Leaf.Subject.CommonName != "p12.example.org" {
		t.Fatalf("subject %s", got.Leaf.Subject)
	}
}

func TestImportPEM(t *testing.T) {
	c := rsaCert(t)
	other, _ := generateSelfSigned("ca.example.org", nil)
	key := x509.MarshalPKCS1PrivateKey(c.Key.(*rsa.PrivateKey))
	var b bytes.Buffer
	pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: other.Leaf.Raw}) // chain before the leaf
	pem.Encode(&b, &pem.Block{Type: "CERTIFICATE", Bytes: c.Leaf.Raw})
	pem.Encode(&b, &pem.Block{Type: "RSA PRIVATE KEY", Bytes: key})

	got, err := importCertificate(b.Bytes(), "")
	if err != nil {
		t.Fatal(err)
	}
	if got.Leaf.Subject.CommonName != "rsa.example.org" || len(got.Chain) != 1 {
		t.Fatalf("leaf %s, chain %d", got.Leaf.Subject, len(got.Chain))
	}
	info := certInfo(got.Leaf, len(got.Chain))
	if info.Key != "RSA 2048" || !info.SelfSigned || info.Chain != 1 {
		t.Fatalf("info %+v", info)
	}

	// pasted PEM text works too
	if _, err := settingValue("pkcs12", SettingInput{Value: ptr(b.String())}); err != nil {
		t.Fatal(err)
	}

	// key without its certificate
	var mismatch bytes.Buffer
	pem.Encode(&mismatch, &pem.Block{Type: "CERTIFICATE", Bytes: other.Leaf.Raw})
	pem.Encode(&mismatch, &pem.Block{Type: "RSA PRIVATE KEY", Bytes: key})
	if _, err := importCertificate(mismatch.Bytes(), ""); err == nil || !strings.Contains(err.Error(), "does not match") {
		t.Fatalf("mismatch: %v", err)
	}
	var noKey bytes.Buffer
	pem.Encode(&noKey, &pem.Block{Type: "CERTIFICATE", Bytes: c.Leaf.Raw})
	if _, err := importCertificate(noKey.Bytes(), ""); err == nil || !strings.Contains(err.Error(), "no private key") {
		t.Fatalf("no key: %v", err)
	}
	enc := []byte("-----BEGIN ENCRYPTED PRIVATE KEY-----\nAAAA\n-----END ENCRYPTED PRIVATE KEY-----\n")
	if _, err := importCertificate(enc, ""); err == nil || !strings.Contains(err.Error(), "encrypted") {
		t.Fatalf("encrypted: %v", err)
	}
}

func TestSettingViewECDSA(t *testing.T) {
	c, _ := generateSelfSigned("sip.example.org", net.ParseIP("192.0.2.1"))
	value, _ := encodePKCS12(c)
	v := newSettingView(1, tlsSettingKey, "pkcs12", value)
	if v.Value != nil || v.Cert == nil || v.Error != "" {
		t.Fatalf("view %+v", v)
	}
	if v.Cert.Key != "ECDSA P-256" || v.Cert.Subject != "sip.example.org" || !v.Cert.SelfSigned || v.Apply != applyRestart {
		t.Fatalf("cert %+v", v.Cert)
	}
	if len(v.Cert.Names) != 2 || v.Cert.Names[1] != "192.0.2.1" {
		t.Fatalf("names %v", v.Cert.Names)
	}
	if bad := newSettingView(1, "x", "pkcs12", "AAAA"); bad.Error == "" || bad.Label != "x" {
		t.Fatalf("broken value %+v", bad)
	}
}

func TestSettingValueFormats(t *testing.T) {
	for _, tc := range []struct {
		format, in, want string
		ok               bool
	}{
		{"number", " 42 ", "42", true},
		{"number", "-3", "-3", true},
		{"number", "4.5", "", false},
		{"boolean", "TRUE", "true", true},
		{"boolean", "yes", "", false},
		{"text", " a b ", " a b ", true},
		{"base64", "QUJD\nREVG", "QUJDREVG", true},
		{"base64", "!!", "", false},
		{"pem", "", "", true},
		{"pem", "no pem", "", false},
	} {
		got, err := settingValue(tc.format, SettingInput{Value: ptr(tc.in)})
		if (err == nil) != tc.ok || got != tc.want {
			t.Errorf("%s %q: got %q, %v", tc.format, tc.in, got, err)
		}
	}
	file := base64.StdEncoding.EncodeToString([]byte{0, 1, 2})
	if got, err := settingValue("base64", SettingInput{File: &file}); err != nil || got != "AAEC" {
		t.Errorf("base64 file: %q %v", got, err)
	}
	if _, err := settingValue("text", SettingInput{}); err == nil {
		t.Error("missing value accepted")
	}
}

func TestPending(t *testing.T) {
	p := newPending()
	t0 := time.Now()
	p.mark(tlsSettingKey, t0)
	p.mark("lan_contact", t0)
	if l := p.list(); len(l) != 2 || l[0].Action != applyRestart || l[1].Action != applyReload {
		t.Fatalf("list %+v", l)
	}
	// kamailio started before the change: still pending
	p.started(t0.Add(-time.Minute))
	if len(p.list()) != 2 {
		t.Fatal("resolved by an older start")
	}
	// reload resolves only the reload entries
	p.done(applyReload, t0.Add(time.Second))
	if l := p.list(); len(l) != 1 || l[0].Keys[0] != tlsSettingKey {
		t.Fatalf("after reload %+v", l)
	}
	// a restart after the change resolves everything
	p.mark("lan_contact", t0)
	p.started(t0.Add(time.Second))
	if l := p.list(); len(l) != 0 {
		t.Fatalf("after restart %+v", l)
	}
}
