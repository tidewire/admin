package main

import (
	"bytes"
	"context"
	"crypto"
	"crypto/ecdsa"
	"crypto/ed25519"
	"crypto/rsa"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"encoding/pem"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"time"

	"github.com/jackc/pgx/v5"
	"software.sslmate.com/src/go-pkcs12"
)

// actions a changed setting needs before kamailio uses it
const (
	applyRestart = "restart" // restart kamailio
	applyReload  = "reload"  // reload the trunk registrations (uac.reg_reload)
)

type settingDef struct {
	Label       string
	Description string
	Apply       string          // "", applyRestart or applyReload
	Options     []settingOption // allowed values, empty: every value of the format
}

// settingOption is one value of a setting with a fixed set of values, the
// first one is the default
type settingOption struct {
	Value   string `json:"value"`
	Label   string `json:"label"`
	Help    string `json:"help"`
	Warning string `json:"warning,omitempty"` // shown while the option is selected
}

// checkOption returns the stored form of value, or an error if the setting has
// a fixed set of values and value is not one of them
func checkOption(key, value string) (string, error) {
	opts := settingDefs[key].Options
	if len(opts) == 0 {
		return value, nil
	}
	v := strings.TrimSpace(value)
	names := make([]string, len(opts))
	for i, o := range opts {
		if o.Value == v {
			return v, nil
		}
		names[i] = o.Value
	}
	return "", fmt.Errorf("%q is not one of %s", value, strings.Join(names, ", "))
}

// settingDefs describes the known settings for the card view. Settings that
// are not listed (added in expert mode) are shown with their key as label.
var settingDefs = map[string]settingDef{
	"realm":             {"Realm", "Digest realm, CN of a generated TLS certificate", "", nil},
	"lan_contact":       {"LAN contact", "Contact address (host:port) for registrations at LAN trunks", applyReload, nil},
	"max_contacts":      {"Max. contacts", "Parallel registrations per user (1 = last registration wins), overridden per subscriber", "", nil},
	"voicemail_number":  {"Voicemail number", "Number every user dials to reach the own voicemail box", "", nil},
	"voicemail_timeout": {"Voicemail timeout", "Ring time in seconds of internal calls before they go to voicemail", "", nil},
	tlsSettingKey:       {"TLS certificate", "Certificate and private key of kamailio", applyRestart, nil},
	tlsPQCKey: {"Post-quantum TLS", "Key exchange of SIP over TLS (port 5061), towards phones and TLS trunks. It also protects the SRTP keys (SDES) in the SIP messages.", applyRestart,
		pqcOptions("Use it for devices that fail to connect otherwise.",
			"Phones without ML-KEM and TLS 1.3 can no longer register, TLS trunks without it become unreachable.")},
	dtlsPQCKey: {"Post-quantum DTLS-SRTP", "Key exchange of DTLS-SRTP for trunk calls, voicemail, announcements and the echo test. A change is used by the next call. Internal calls are encrypted between the phones and not affected.", "",
		pqcOptions("Use it for phones without audio on DTLS calls.",
			"DTLS calls of phones without ML-KEM and DTLS 1.3 have no audio.")},
}

func settingApply(key string) string { return settingDefs[key].Apply }

// CertInfo summarizes a certificate for the card view
type CertInfo struct {
	Subject     string    `json:"subject"`
	Issuer      string    `json:"issuer"`
	SelfSigned  bool      `json:"selfSigned"`
	NotBefore   time.Time `json:"notBefore"`
	NotAfter    time.Time `json:"notAfter"`
	Key         string    `json:"key"` // e.g. "ECDSA P-256", "RSA 2048"
	Names       []string  `json:"names,omitempty"`
	Chain       int       `json:"chain"` // number of intermediate certificates
	Fingerprint string    `json:"fingerprint"`
}

func nameOf(n interface{ String() string }, cn string) string {
	if cn != "" {
		return cn
	}
	return n.String()
}

func keyDescription(pub any) string {
	switch k := pub.(type) {
	case *rsa.PublicKey:
		return fmt.Sprintf("RSA %d", k.N.BitLen())
	case *ecdsa.PublicKey:
		return "ECDSA " + k.Curve.Params().Name
	case ed25519.PublicKey:
		return "Ed25519"
	}
	return fmt.Sprintf("%T", pub)
}

func certInfo(leaf *x509.Certificate, chain int) *CertInfo {
	sum := sha256.Sum256(leaf.Raw)
	hexs := make([]string, len(sum))
	for i, b := range sum {
		hexs[i] = fmt.Sprintf("%02X", b)
	}
	info := &CertInfo{
		Subject:     nameOf(leaf.Subject, leaf.Subject.CommonName),
		Issuer:      nameOf(leaf.Issuer, leaf.Issuer.CommonName),
		SelfSigned:  bytes.Equal(leaf.RawSubject, leaf.RawIssuer) && leaf.CheckSignature(leaf.SignatureAlgorithm, leaf.RawTBSCertificate, leaf.Signature) == nil,
		NotBefore:   leaf.NotBefore,
		NotAfter:    leaf.NotAfter,
		Key:         keyDescription(leaf.PublicKey),
		Names:       leaf.DNSNames,
		Chain:       chain,
		Fingerprint: strings.Join(hexs, ":"),
	}
	for _, ip := range leaf.IPAddresses {
		info.Names = append(info.Names, ip.String())
	}
	return info
}

// importCertificate reads certificate, chain and private key from a PKCS#12
// file (with password) or from PEM (certificates and an unencrypted key)
func importCertificate(data []byte, password string) (*Certificate, error) {
	var c *Certificate
	if bytes.Contains(data, []byte("-----BEGIN")) {
		var err error
		if c, err = parsePEMBundle(data); err != nil {
			return nil, err
		}
	} else {
		key, leaf, chain, err := pkcs12.DecodeChain(data, password)
		if err != nil {
			if errors.Is(err, pkcs12.ErrIncorrectPassword) {
				return nil, errors.New("wrong password for the PKCS#12 file")
			}
			return nil, errors.New("not a PKCS#12 (.p12/.pfx) or PEM file")
		}
		c = &Certificate{Key: key, Leaf: leaf, Chain: chain}
	}
	if err := c.check(); err != nil {
		return nil, err
	}
	return c, nil
}

// parsePEMBundle finds the certificate that belongs to the private key, all
// other certificates are the chain (in file order)
func parsePEMBundle(data []byte) (*Certificate, error) {
	var certs []*x509.Certificate
	var key crypto.Signer
	for {
		var b *pem.Block
		b, data = pem.Decode(data)
		if b == nil {
			break
		}
		switch b.Type {
		case "CERTIFICATE":
			cert, err := x509.ParseCertificate(b.Bytes)
			if err != nil {
				return nil, fmt.Errorf("certificate: %w", err)
			}
			certs = append(certs, cert)
		case "ENCRYPTED PRIVATE KEY":
			return nil, errors.New("the private key is encrypted, export it without a password (openssl pkey -in key.pem)")
		case "PRIVATE KEY", "RSA PRIVATE KEY", "EC PRIVATE KEY":
			if key != nil {
				return nil, errors.New("more than one private key")
			}
			if _, ok := b.Headers["DEK-Info"]; ok {
				return nil, errors.New("the private key is encrypted, export it without a password (openssl pkey -in key.pem)")
			}
			var k any
			var err error
			switch b.Type {
			case "PRIVATE KEY":
				k, err = x509.ParsePKCS8PrivateKey(b.Bytes)
			case "RSA PRIVATE KEY":
				k, err = x509.ParsePKCS1PrivateKey(b.Bytes)
			default:
				k, err = x509.ParseECPrivateKey(b.Bytes)
			}
			if err != nil {
				return nil, fmt.Errorf("private key: %w", err)
			}
			s, ok := k.(crypto.Signer)
			if !ok {
				return nil, fmt.Errorf("unsupported private key %T", k)
			}
			key = s
		}
	}
	if len(certs) == 0 {
		return nil, errors.New("no certificate found")
	}
	if key == nil {
		return nil, errors.New("no private key found, add the key to the certificate (PEM)")
	}
	pub, ok := key.Public().(interface{ Equal(crypto.PublicKey) bool })
	if !ok {
		return nil, errors.New("unsupported private key")
	}
	for i, cert := range certs {
		if pub.Equal(cert.PublicKey) {
			chain := append(append([]*x509.Certificate{}, certs[:i]...), certs[i+1:]...)
			return &Certificate{Key: key, Leaf: cert, Chain: chain}, nil
		}
	}
	return nil, errors.New("the private key does not match any certificate")
}

// SettingView is a setting as shown by the card view. Values of the binary
// formats (pkcs12, base64) are not sent, only their size and content summary.
type SettingView struct {
	ID          int       `json:"id"`
	Key         string    `json:"key"`
	Format      string    `json:"format"`
	Value       *string   `json:"value,omitempty"`
	Size        int       `json:"size"` // decoded size of binary values
	Label       string    `json:"label"`
	Description string    `json:"description"`
	Apply       string    `json:"apply"`
	Cert        *CertInfo `json:"cert,omitempty"`
	Error       string    `json:"error,omitempty"` // value cannot be read

	Options []settingOption `json:"options,omitempty"`
}

func compactBase64(v string) string { return strings.Join(strings.Fields(v), "") }

func newSettingView(id int, key, format, value string) SettingView {
	def := settingDefs[key]
	v := SettingView{ID: id, Key: key, Format: format, Label: def.Label, Description: def.Description, Apply: def.Apply, Options: def.Options}
	if v.Label == "" {
		v.Label = key
	}
	switch format {
	case "pkcs12":
		if value == "" {
			break
		}
		der, _ := base64.StdEncoding.DecodeString(compactBase64(value))
		v.Size = len(der)
		if c, err := decodePKCS12(value); err != nil {
			v.Error = err.Error()
		} else {
			v.Cert = certInfo(c.Leaf, len(c.Chain))
		}
	case "base64":
		der, err := base64.StdEncoding.DecodeString(compactBase64(value))
		if err != nil {
			v.Error = "invalid base64"
		}
		v.Size = len(der)
	case "pem":
		v.Value = &value
		v.Size = len(value)
		var certs []*x509.Certificate
		rest := []byte(value)
		for {
			var b *pem.Block
			if b, rest = pem.Decode(rest); b == nil {
				break
			}
			if b.Type == "CERTIFICATE" {
				if cert, err := x509.ParseCertificate(b.Bytes); err == nil {
					certs = append(certs, cert)
				}
			}
		}
		if len(certs) > 0 {
			v.Cert = certInfo(certs[0], len(certs)-1)
		}
	default:
		v.Value = &value
		if _, err := checkOption(key, value); err != nil {
			v.Error = fmt.Sprintf("%v, %q is used", err, def.Options[0].Value)
		}
	}
	return v
}

// SettingInput is the body of POST /api/settings/{key}: a value as text, or a
// file (base64 of its bytes) with an optional password for PKCS#12
type SettingInput struct {
	Value    *string `json:"value"`
	File     *string `json:"file"`
	Password string  `json:"password"`
}

// settingValue validates the input for the format and returns the value to store
func settingValue(format string, in SettingInput) (string, error) {
	var file []byte
	if in.File != nil {
		var err error
		if file, err = base64.StdEncoding.DecodeString(*in.File); err != nil {
			return "", fmt.Errorf("file: %w", err)
		}
	} else if in.Value == nil {
		return "", errors.New("value or file required")
	}
	text := func() string {
		if in.File != nil {
			return string(file)
		}
		return *in.Value
	}
	switch format {
	case "text":
		return text(), nil
	case "number":
		v := strings.TrimSpace(text())
		if _, err := strconv.ParseInt(v, 10, 64); err != nil {
			return "", fmt.Errorf("%q is not an integer", v)
		}
		return v, nil
	case "boolean":
		v := strings.ToLower(strings.TrimSpace(text()))
		if v != "true" && v != "false" {
			return "", fmt.Errorf("%q is not true or false", v)
		}
		return v, nil
	case "pem":
		v := text()
		if strings.TrimSpace(v) != "" {
			if b, _ := pem.Decode([]byte(v)); b == nil {
				return "", errors.New("no PEM block found")
			}
		}
		return v, nil
	case "base64":
		if in.File != nil {
			return base64.StdEncoding.EncodeToString(file), nil
		}
		v := compactBase64(*in.Value)
		if _, err := base64.StdEncoding.DecodeString(v); err != nil {
			return "", errors.New("invalid base64")
		}
		return v, nil
	case "pkcs12":
		if in.File == nil {
			// pasted base64 of a PKCS#12 or PEM text
			v := *in.Value
			if strings.Contains(v, "-----BEGIN") {
				file = []byte(v)
			} else {
				var err error
				if file, err = base64.StdEncoding.DecodeString(compactBase64(v)); err != nil {
					return "", errors.New("invalid base64")
				}
			}
		}
		c, err := importCertificate(file, in.Password)
		if err != nil {
			return "", err
		}
		return encodePKCS12(c)
	}
	return "", fmt.Errorf("unknown format %q", format)
}

func (s *server) getSettings(w http.ResponseWriter, r *http.Request) {
	rows, err := s.db.pool.Query(r.Context(), `SELECT id, key, format, value FROM settings ORDER BY key`)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	list, err := pgx.CollectRows(rows, func(row pgx.CollectableRow) (SettingView, error) {
		var id int
		var key, format, value string
		if err := row.Scan(&id, &key, &format, &value); err != nil {
			return SettingView{}, err
		}
		return newSettingView(id, key, format, value), nil
	})
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, list)
}

// setSetting validates and writes one setting. With ?dryRun=1 nothing is
// written, the response shows what would be stored.
func (s *server) setSetting(w http.ResponseWriter, r *http.Request) {
	key := r.PathValue("key")
	var in SettingInput
	if err := json.NewDecoder(http.MaxBytesReader(w, r.Body, 1<<20)).Decode(&in); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var id int
	var format string
	err := s.db.pool.QueryRow(r.Context(), `SELECT id, format FROM settings WHERE key = $1`, key).Scan(&id, &format)
	if errors.Is(err, pgx.ErrNoRows) {
		writeErr(w, http.StatusNotFound, fmt.Errorf("unknown setting %s", key))
		return
	} else if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	value, err := settingValue(format, in)
	if err == nil {
		value, err = checkOption(key, value)
	}
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err)
		return
	}
	view := newSettingView(id, key, format, value)
	if r.URL.Query().Get("dryRun") != "" {
		writeJSON(w, http.StatusOK, map[string]any{"setting": view})
		return
	}
	old, err := s.db.updateSetting(r.Context(), key, value)
	if err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err)
		return
	}
	if old != value {
		log.Printf("setting %s changed", key)
		if settingApply(key) != "" {
			s.pending.mark(key, time.Now())
		}
	}
	out := map[string]any{"setting": view}
	if key == tlsSettingKey || key == tlsPQCKey {
		if _, err := s.tls.ensure(r.Context()); err != nil {
			log.Printf("TLS certificate: %v", err)
			out["warning"] = "TLS certificate: " + err.Error()
		}
	}
	writeJSON(w, http.StatusOK, out)
}

// markChangedSettings marks the settings with an apply action whose value
// differs between two snapshots (expert mode saves the whole table)
func (s *server) markChangedSettings(before, after map[string]string) {
	now := time.Now()
	for key := range settingDefs {
		if settingApply(key) == "" {
			continue
		}
		b, okb := before[key]
		a, oka := after[key]
		if okb != oka || a != b {
			s.pending.mark(key, now)
		}
	}
}

// settingSnapshot returns all settings as key -> value, nil on error
func (s *server) settingSnapshot(ctx context.Context) map[string]string {
	m, err := s.db.settingValues(ctx)
	if err != nil {
		log.Printf("settings snapshot: %v", err)
		return nil
	}
	return m
}
