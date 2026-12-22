package main

import (
	"bytes"
	"net"
	"reflect"
	"strings"
	"testing"
	"time"
)

func TestBencodeRoundTrip(t *testing.T) {
	in := map[string]any{"command": "query", "call-id": "abc@1.2.3.4", "n": int64(42), "l": []any{"x", int64(-1), map[string]any{}}}
	var buf bytes.Buffer
	if err := bencode(&buf, in); err != nil {
		t.Fatal(err)
	}
	out, rest, err := bdecode(buf.Bytes())
	if err != nil || len(rest) != 0 {
		t.Fatalf("decode: %v rest %q", err, rest)
	}
	if !reflect.DeepEqual(in, out) {
		t.Errorf("round trip: %#v != %#v", out, in)
	}
	for _, bad := range []string{"", "i12", "5:abc", "l", "d1:ae", "x"} {
		if _, _, err := bdecode([]byte(bad)); err == nil {
			t.Errorf("%q: no error", bad)
		}
	}
}

// fake rtpengine answering one query
func TestRTPEngineQuery(t *testing.T) {
	pc, err := net.ListenPacket("udp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer pc.Close()
	go func() {
		buf := make([]byte, 4096)
		n, addr, err := pc.ReadFrom(buf)
		if err != nil {
			return
		}
		cookie, body, _ := strings.Cut(string(buf[:n]), " ")
		if !strings.Contains(body, "5:query") {
			return
		}
		reply := map[string]any{"result": "ok", "tags": map[string]any{
			"ftag": map[string]any{"medias": []any{map[string]any{"streams": []any{
				map[string]any{"endpoint": map[string]any{"address": "10.0.0.5", "port": int64(4000)},
					"last packet": int64(1700000000),
					"stats":       map[string]any{"packets": int64(100), "bytes": int64(17200), "errors": int64(0)}},
				map[string]any{"stats": map[string]any{"packets": int64(5), "bytes": int64(500)}},
			}}}},
		}}
		var out bytes.Buffer
		out.WriteString("stale {}") // reply of an earlier command, ignored
		pc.WriteTo(out.Bytes(), addr)
		out.Reset()
		out.WriteString(cookie + " ")
		bencode(&out, reply)
		pc.WriteTo(out.Bytes(), addr)
	}()
	r := &RTPEngine{addr: pc.LocalAddr().String(), timeout: 2 * time.Second}
	st, err := r.query("call1")
	if err != nil {
		t.Fatal(err)
	}
	f := st["ftag"]
	if f == nil || f.Packets != 100 || f.Bytes != 17200 || f.Endpoint != "10.0.0.5:4000" || f.LastPkt != 1700000000 {
		t.Errorf("stats: %+v", f)
	}
	if _, err := (&RTPEngine{}).query("x"); err == nil {
		t.Error("disabled: no error")
	}
}

func TestParseQueryCrypto(t *testing.T) {
	leg := func(proto, suite string, flags ...any) any {
		st := map[string]any{"stats": map[string]any{"packets": int64(1)}}
		if suite != "" {
			st["crypto suite"] = suite
		}
		return map[string]any{"medias": []any{map[string]any{"protocol": proto, "flags": flags, "streams": []any{st}}}}
	}
	st := parseQuery(map[string]any{"tags": map[string]any{
		"plain":   leg("RTP/AVP", "", "initialized"),
		"ringing": leg("RTP/AVP", "", "SDES"),
		"sdes":    leg("RTP/SAVP", "AES_256_CM_HMAC_SHA1_80", "SDES", "legacy OSRTP"),
		"dtls":    leg("RTP/AVP", "AEAD_AES_256_GCM", "SDES", "DTLS-SRTP"),
		"empty":   map[string]any{"medias": []any{}},
	}})
	for tag, want := range map[string][3]string{
		"plain":   {"RTP/AVP", "", ""},
		"ringing": {"RTP/AVP", "SDES", ""},
		"sdes":    {"RTP/SAVP", "SDES", "AES_256_CM_HMAC_SHA1_80"},
		"dtls":    {"RTP/AVP", "DTLS-SRTP", "AEAD_AES_256_GCM"},
		"empty":   {},
	} {
		if s := st[tag]; [3]string{s.proto, s.crypto, s.suite} != want {
			t.Errorf("%s: %+v", tag, s)
		}
	}
}
