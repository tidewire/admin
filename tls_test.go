package main

import (
	"crypto/tls"
	"net"
	"os"
	"path/filepath"
	"testing"
)

func TestCertificateRoundTrip(t *testing.T) {
	c, err := generateSelfSigned("sip.example.org", net.ParseIP("192.0.2.10"))
	if err != nil {
		t.Fatal(err)
	}
	value, err := encodePKCS12(c)
	if err != nil {
		t.Fatal(err)
	}
	// pasted base64 often contains line breaks
	got, err := decodePKCS12(value[:40] + "\n" + value[40:])
	if err != nil {
		t.Fatal(err)
	}
	if got.Leaf.SerialNumber.Cmp(c.Leaf.SerialNumber) != 0 || got.Leaf.Subject.CommonName != "sip.example.org" {
		t.Fatalf("decoded %s, want %s", got, c)
	}
	if len(got.Leaf.IPAddresses) != 1 || !got.Leaf.IPAddresses[0].Equal(net.ParseIP("192.0.2.10")) {
		t.Fatalf("IP SAN %v", got.Leaf.IPAddresses)
	}
	p, err := got.pem()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := tls.X509KeyPair(p, p); err != nil {
		t.Fatal(err)
	}

	path := filepath.Join(t.TempDir(), "tls", "kamailio.pem")
	for i, want := range []bool{true, false} {
		changed, err := writeIfChanged(path, p)
		if err != nil || changed != want {
			t.Fatalf("write %d: changed=%v err=%v, want changed=%v", i, changed, err, want)
		}
	}
	if fi, err := os.Stat(path); err != nil || fi.Mode().Perm() != 0o600 {
		t.Fatalf("stat: %v %v", fi.Mode(), err)
	}
}

func TestDecodeInvalid(t *testing.T) {
	for _, v := range []string{"", "not base64!", "aGVsbG8="} {
		if _, err := decodePKCS12(v); err == nil {
			t.Errorf("decodePKCS12(%q) succeeded", v)
		}
	}
}
