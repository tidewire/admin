package main

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestOpensslConf(t *testing.T) {
	for mode, want := range map[string][]string{
		pqcOff:     {"openssl_conf = tidewire", "Groups = X25519:secp256r1"},
		pqcRequire: {"openssl_conf = tidewire", "Groups = X25519MLKEM768:", "Protocol = ALL,-TLSv1.2"},
	} {
		conf := string(opensslConf(mode))
		for _, w := range want {
			if !strings.Contains(conf, w) {
				t.Errorf("%s: %q missing in\n%s", mode, w, conf)
			}
		}
	}
	if conf := string(opensslConf(pqcOff)); strings.Contains(conf, "MLKEM") || strings.Contains(conf, "Protocol") {
		t.Errorf("off:\n%s", conf)
	}
	if conf := string(opensslConf(pqcRequire)); strings.Contains(conf, "X25519:") || strings.Contains(conf, "secp") {
		t.Errorf("require has classical groups:\n%s", conf)
	}
	// prefer and unknown values keep the defaults of OpenSSL
	for _, mode := range []string{pqcPrefer, "", "maybe"} {
		for _, l := range strings.Split(strings.TrimSpace(string(opensslConf(mode))), "\n") {
			if !strings.HasPrefix(l, "#") {
				t.Errorf("%q: directive %q", mode, l)
			}
		}
	}
}

func TestWriteConf(t *testing.T) {
	path := filepath.Join(t.TempDir(), "openssl.cnf")
	for i, tc := range []struct {
		mode    string
		changed bool
	}{
		{pqcPrefer, false}, // no file needed
		{pqcRequire, true},
		{pqcRequire, false},
		{pqcOff, true},
		{pqcPrefer, true}, // replaces the old configuration
		{pqcPrefer, false},
	} {
		changed, err := writeConf(path, tc.mode)
		if err != nil || changed != tc.changed {
			t.Fatalf("step %d (%s): changed=%v err=%v", i, tc.mode, changed, err)
		}
		if i == 0 {
			if _, err := os.Stat(path); !os.IsNotExist(err) {
				t.Fatalf("file created for prefer: %v", err)
			}
		}
	}
	if got, _ := os.ReadFile(path); string(got) != string(opensslConf(pqcPrefer)) {
		t.Errorf("content:\n%s", got)
	}
}

func TestSettingOptions(t *testing.T) {
	for _, key := range []string{tlsPQCKey, dtlsPQCKey} {
		for _, v := range []string{pqcOff, pqcPrefer, " require\n"} {
			if got, err := checkOption(key, v); err != nil || got != strings.TrimSpace(v) {
				t.Errorf("%s %q: %q, %v", key, v, got, err)
			}
		}
		for _, v := range []string{"", "on", "Prefer"} {
			if _, err := checkOption(key, v); err == nil {
				t.Errorf("%s %q accepted", key, v)
			}
		}
		if v := newSettingView(1, key, "text", pqcOff); v.Error != "" || len(v.Options) != 3 || *v.Value != pqcOff {
			t.Errorf("%s: %+v", key, v)
		}
		if v := newSettingView(1, key, "text", "on"); !strings.Contains(v.Error, `"prefer" is used`) {
			t.Errorf("%s: error %q", key, v.Error)
		}
	}
	if got, err := checkOption("realm", " any "); err != nil || got != " any " {
		t.Errorf("realm: %q %v", got, err)
	}
	if settingApply(tlsPQCKey) != applyRestart || settingApply(dtlsPQCKey) != "" {
		t.Error("apply action")
	}
}
