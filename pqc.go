package main

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"log"
	"os"

	"github.com/jackc/pgx/v5"
)

// Settings for post-quantum key exchange (hybrid ML-KEM, RFC 10024). admin
// turns tls_pqc into an OpenSSL configuration file for kamailio; kamailio reads
// dtls_pqc itself for every call and passes it to rtpengine and asterisk.
const (
	tlsPQCKey  = "tls_pqc"
	dtlsPQCKey = "dtls_pqc"

	pqcOff     = "off"
	pqcPrefer  = "prefer"
	pqcRequire = "require"
)

const (
	groupsClassical = "X25519:secp256r1:X448:secp384r1:secp521r1"
	groupsHybrid    = "X25519MLKEM768:SecP256r1MLKEM768:SecP384r1MLKEM1024"
)

func pqcOptions(offHelp, requireHelp string) []settingOption {
	return []settingOption{
		{Value: pqcPrefer, Label: "Preferred", Help: "Post-quantum (hybrid ML-KEM) when the other side supports it, otherwise classical. Recommended."},
		{Value: pqcRequire, Label: "Required", Help: "Post-quantum only.", Warning: requireHelp},
		{Value: pqcOff, Label: "Off", Help: "Classical key exchange only. " + offHelp},
	}
}

// opensslConf returns the OpenSSL configuration of kamailio for a value of
// tls_pqc. An unknown value counts as "prefer", the default of OpenSSL.
func opensslConf(mode string) []byte {
	const head = "# written by admin from the setting " + tlsPQCKey + ", do not edit\n"
	const section = `openssl_conf = tidewire
[tidewire]
ssl_conf = ssl
[ssl]
system_default = tls
[tls]
`
	switch mode {
	case pqcOff:
		return []byte(head + section + "Groups = " + groupsClassical + "\n")
	case pqcRequire:
		// the groups alone are not enough: TLS 1.2 could still use the RSA key
		// exchange, which needs no group. A minimum version would be replaced by
		// the parameter tls_method of kamailio, a disabled protocol is not.
		return []byte(head + section + "Groups = " + groupsHybrid + "\nProtocol = ALL,-TLSv1.2\n")
	}
	return []byte(head + "# prefer: the defaults of OpenSSL offer hybrid and classical groups\n")
}

// ensureConf writes the OpenSSL configuration for the setting tls_pqc
func (t *TLSCert) ensureConf(ctx context.Context) error {
	if t.confPath == "" {
		return nil
	}
	_, mode, err := t.db.setting(ctx, tlsPQCKey)
	if errors.Is(err, pgx.ErrNoRows) {
		mode = pqcPrefer
	} else if err != nil {
		return err
	}
	changed, err := writeConf(t.confPath, mode)
	if err != nil {
		return fmt.Errorf("setting %s: %w", tlsPQCKey, err)
	}
	if changed {
		log.Printf("OpenSSL configuration written to %s: %s = %s", t.confPath, tlsPQCKey, mode)
	}
	return nil
}

// writeConf writes the configuration if it changed. A missing file means the
// defaults of OpenSSL, so "prefer" does not create one (kamailio would seem to
// need a restart).
func writeConf(path, mode string) (bool, error) {
	conf := opensslConf(mode)
	if _, err := os.Stat(path); errors.Is(err, os.ErrNotExist) && bytes.Equal(conf, opensslConf(pqcPrefer)) {
		return false, nil
	}
	return writeIfChanged(path, conf)
}
