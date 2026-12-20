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
