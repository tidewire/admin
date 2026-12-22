package main

import (
	"encoding/binary"
	"encoding/json"
	"net"
	"strings"
	"testing"
	"time"
)

// encodeHEP3 builds a HEPv3 packet like kamailio's siptrace
func encodeHEP3(p *hepPacket) []byte {
	var body []byte
	chunk := func(typ uint16, v []byte) {
		h := make([]byte, 6)
		binary.BigEndian.PutUint16(h[2:], typ)
		binary.BigEndian.PutUint16(h[4:], uint16(6+len(v)))
		body = append(append(body, h...), v...)
	}
	u16 := func(v uint16) []byte { return binary.BigEndian.AppendUint16(nil, v) }
	u32 := func(v uint32) []byte { return binary.BigEndian.AppendUint32(nil, v) }
	if ip4 := p.src.To4(); ip4 != nil {
		chunk(0x01, []byte{2})
		chunk(0x03, ip4)
		chunk(0x04, p.dst.To4())
	} else {
		chunk(0x01, []byte{10})
		chunk(0x05, p.src.To16())
		chunk(0x06, p.dst.To16())
	}
	chunk(0x02, []byte{p.ipProto})
	chunk(0x07, u16(p.sport))
	chunk(0x08, u16(p.dport))
	chunk(0x09, u32(p.tsSec))
	chunk(0x0a, u32(p.tsUsec))
	chunk(0x0b, []byte{1})
	chunk(0x0c, u32(1))
	// a vendor chunk is skipped
	body = append(body, 0x00, 0x99, 0x00, 0x01, 0x00, 0x07, 0xff)
	chunk(0x0f, p.payload)
	out := append([]byte("HEP3"), u16(uint16(6+len(body)))...)
	return append(out, body...)
}

const testInvite = "INVITE sip:200@192.168.21.12 SIP/2.0\r\n" +
	"Via: SIP/2.0/UDP 192.168.21.50:5060;branch=z9hG4bK1\r\n" +
	"From: \"Alice\" <sip:100@192.168.21.12>;tag=a\r\n" +
	"To: <sip:200@192.168.21.12>\r\n" +
	"Call-ID: abc@phone\r\n" +
	"CSeq: 1 INVITE\r\n" +
	"Content-Length: 0\r\n\r\n"

const testReply = "SIP/2.0 180 Ringing\r\n" +
	"v: SIP/2.0/UDP 192.168.21.50:5060;branch=z9hG4bK1\r\n" +
	"f: <sip:100@192.168.21.12>;tag=a\r\n" +
	"t: <sip:200@192.168.21.12>;tag=b\r\n" +
	"i: abc@phone\r\n" +
	"CSeq: 1 INVITE\r\n\r\n"

func TestHEP3RoundTrip(t *testing.T) {
	for _, src := range []string{"192.168.21.50", "2001:db8::5"} {
		dst := "192.168.21.12"
		if strings.Contains(src, ":") {
			dst = "2001:db8::1"
		}
		in := &hepPacket{ipProto: 17, src: net.ParseIP(src), dst: net.ParseIP(dst), sport: 5062, dport: 5060,
			tsSec: 1766000000, tsUsec: 123456, protoType: 1, payload: []byte(testInvite)}
		p, err := parseHEP3(encodeHEP3(in))
		if err != nil {
			t.Fatal(err)
		}
		if !p.src.Equal(in.src) || !p.dst.Equal(in.dst) || p.sport != 5062 || p.dport != 5060 ||
			p.ipProto != 17 || p.tsSec != in.tsSec || p.tsUsec != in.tsUsec || p.protoType != 1 || string(p.payload) != testInvite {
			t.Errorf("%s: got %+v", src, p)
		}
	}
	if _, err := parseHEP3([]byte("HEP3\x00\x05")); err == nil {
		t.Error("short packet accepted")
	}
	if _, err := parseHEP3([]byte("GET / HTTP/1.1")); err == nil {
		t.Error("no HEP accepted")
	}
	b := encodeHEP3(&hepPacket{ipProto: 17, src: net.ParseIP("1.2.3.4"), dst: net.ParseIP("5.6.7.8"), payload: []byte("x")})
	if _, err := parseHEP3(b[:len(b)-1]); err == nil {
		t.Error("truncated packet accepted")
	}
}

func testSockets() *kamSockets {
	k := &kamSockets{local: map[string]bool{"192.168.21.12": true}}
	k.socks = []kamSocket{
		{"udp", net.IPv4zero, 5060, "192.168.21.12:5060"},
		{"tcp", net.IPv4zero, 5060, "192.168.21.12:5060"},
		{"tls", net.IPv4zero, 5061, "192.168.21.12:5061"},
	}
	return k
}

func TestSipMsgDirection(t *testing.T) {
	k := testSockets()
	now := time.Unix(1766000000, 0)
	cases := []struct {
		proto      uint8
		src        string
		sport      uint16
		dst        string
		dport      uint16
		dir, ps, s string
		d          string
	}{
		// phone -> kamailio (the phone also uses port 5060)
		{17, "192.168.21.50", 5060, "192.168.21.12", 5060, "in", "UDP", "192.168.21.50:5060", "192.168.21.12:5060"},
		// kamailio -> phone from the wildcard socket: advertised address
		{17, "0.0.0.0", 5060, "192.168.21.50", 5060, "out", "UDP", "192.168.21.12:5060", "192.168.21.50:5060"},
		// kamailio -> asterisk on the loopback
		{17, "127.0.0.1", 5060, "127.0.0.1", 5080, "out", "UDP", "127.0.0.1:5060", "127.0.0.1:5080"},
		// asterisk -> kamailio
		{17, "127.0.0.1", 5080, "127.0.0.1", 5060, "in", "UDP", "127.0.0.1:5080", "127.0.0.1:5060"},
		// TLS phone -> kamailio
		{6, "192.168.21.60", 40000, "192.168.21.12", 5061, "in", "TLS", "192.168.21.60:40000", "192.168.21.12:5061"},
		// kamailio -> TLS phone
		{6, "192.168.21.12", 5061, "192.168.21.60", 40000, "out", "TLS", "192.168.21.12:5061", "192.168.21.60:40000"},
		// TCP stays TCP
		{6, "192.168.21.12", 5060, "10.0.0.1", 5060, "out", "TCP", "192.168.21.12:5060", "10.0.0.1:5060"},
	}
	for _, c := range cases {
		m := k.message(&hepPacket{ipProto: c.proto, src: net.ParseIP(c.src), sport: c.sport,
			dst: net.ParseIP(c.dst), dport: c.dport, payload: []byte(testInvite)}, now)
		if m.Dir != c.dir || m.Proto != c.ps || m.Src != c.s || m.Dst != c.d {
			t.Errorf("%s:%d -> %s:%d: got %s %s %s -> %s, want %s %s %s -> %s",
				c.src, c.sport, c.dst, c.dport, m.Dir, m.Proto, m.Src, m.Dst, c.dir, c.ps, c.s, c.d)
		}
		if m.TS != now.UnixMicro() {
			t.Errorf("ts %d", m.TS)
		}
	}
}

func TestParseSIPSummary(t *testing.T) {
	line, method, status, cseq, callID, from, to := parseSIPSummary([]byte(testInvite))
	if line != "INVITE sip:200@192.168.21.12 SIP/2.0" || method != "INVITE" || status != 0 ||
		cseq != "1 INVITE" || callID != "abc@phone" || from != "100" || to != "200" {
		t.Errorf("invite: %q %q %d %q %q %q %q", line, method, status, cseq, callID, from, to)
	}
	line, method, status, cseq, callID, from, to = parseSIPSummary([]byte(testReply))
	if line != "SIP/2.0 180 Ringing" || method != "INVITE" || status != 180 ||
		cseq != "1 INVITE" || callID != "abc@phone" || from != "100" || to != "200" {
		t.Errorf("reply: %q %q %d %q %q %q %q", line, method, status, cseq, callID, from, to)
	}
	if line, _, _, _, _, _, _ := parseSIPSummary([]byte("\r\n\r\n")); line != "keepalive (CRLF)" {
		t.Errorf("crlf: %q", line)
	}
}

func TestParseListSockets(t *testing.T) {
	raw := json.RawMessage(`[
		{"af":"IPv4","proto":"udp","name":"0.0.0.0","addrlist":{"addr":"0.0.0.0"},"port":5060,"advertise":"udp:192.168.21.12:5060"},
		{"af":"IPv4","proto":"tls","name":"0.0.0.0","addrlist":{"addr":"0.0.0.0"},"port":5061,"advertise":"tls:192.168.21.12:5061"},
		{"af":"IPv4","proto":"udp","name":"10.0.0.1","addrlist":{"addr":"10.0.0.1"},"port":5070,"advertise":"-"}]`)
	socks, err := parseListSockets(raw)
	if err != nil {
		t.Fatal(err)
	}
	if len(socks) != 3 || socks[0].advertise != "192.168.21.12:5060" || socks[1].proto != "tls" ||
		socks[1].port != 5061 || !socks[2].ip.Equal(net.ParseIP("10.0.0.1")) || socks[2].advertise != "" {
		t.Errorf("%+v", socks)
	}
	if _, err := parseListSockets(json.RawMessage(`{"proto":"udp","addrlist":{"addr":"0.0.0.0"},"port":5060}`)); err != nil {
		t.Errorf("single socket: %v", err)
	}
}

func TestSipLogPrune(t *testing.T) {
	l := newSipLog()
	now := time.Unix(1766000000, 0)
	l.now = func() time.Time { return now }
	add := func(age time.Duration, size int) {
		l.add(&sipMsg{raw: strings.Repeat("x", size), recv: now.Add(-age)})
	}
	add(11*time.Minute, 10) // too old
	add(5*time.Minute, 10)
	add(0, 10)
	if len(l.msgs) != 2 || l.msgs[0].ID != 2 || l.bytes != 20 {
		t.Fatalf("age: %d msgs, first %d, %d bytes", len(l.msgs), l.msgs[0].ID, l.bytes)
	}
	now = now.Add(6 * time.Minute)
	l.prune()
	if len(l.msgs) != 1 || l.msgs[0].ID != 3 {
		t.Fatalf("later: %d msgs", len(l.msgs))
	}
	l.maxN, l.maxSize = 3, 35
	for range 3 {
		add(0, 10)
	}
	if len(l.msgs) != 3 || l.msgs[0].ID != 4 || l.bytes != 30 {
		t.Errorf("caps: %d msgs, first %d, %d bytes", len(l.msgs), l.msgs[0].ID, l.bytes)
	}
	if l.get(3) != nil || l.get(5) == nil || l.get(5).ID != 5 {
		t.Error("get")
	}
}

func TestSipLogSince(t *testing.T) {
	l := newSipLog()
	l.maxN = 5
	for range 4 {
		l.add(&sipMsg{recv: time.Now()})
	}
	// new browser: everything
	msgs, full, last := l.since("", 0)
	if !full || len(msgs) != 4 || last != 4 {
		t.Fatalf("new: full %v, %d msgs, last %d", full, len(msgs), last)
	}
	// resume: only newer ones
	l.add(&sipMsg{recv: time.Now()})
	msgs, full, last = l.since(l.boot, 4)
	if full || len(msgs) != 1 || msgs[0].ID != 5 || last != 5 {
		t.Fatalf("resume: full %v, %d msgs, last %d", full, len(msgs), last)
	}
	// nothing new
	if msgs, full, _ = l.since(l.boot, 5); full || len(msgs) != 0 {
		t.Fatalf("idle: full %v, %d msgs", full, len(msgs))
	}
	// messages after the id were dropped: start over
	for range 3 {
		l.add(&sipMsg{recv: time.Now()})
	}
	if msgs, full, _ = l.since(l.boot, 2); !full || len(msgs) != 5 || msgs[0].ID != 4 {
		t.Fatalf("gap: full %v, %d msgs", full, len(msgs))
	}
	// id of an older run of admin
	if _, full, _ = l.since("other", 8); !full {
		t.Fatal("other boot not full")
	}
	if b, id, ok := parseEventID(l.eventID(42)); !ok || b != l.boot || id != 42 {
		t.Errorf("event id %q %d %v", b, id, ok)
	}
}

func TestHideSRTPKeys(t *testing.T) {
	k128 := strings.Repeat("k", 40)
	k256 := strings.Repeat("K", 62) + "=="
	msg := "INVITE sip:1@h SIP/2.0\r\nX-Note: inline:kept\r\n\r\nv=0\r\n" +
		"a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:" + k128 + "|2^20|1:4\r\n" +
		"a=crypto:2 AES_256_CM_HMAC_SHA1_80 inline:" + k256 + "\r\n" +
		"a=crypto:3 AES_CM_128_HMAC_SHA1_32 inline:" + k128 + "|2^20|1:4;inline:" + k128 + "|2^20|2:4\r\n" +
		"a=sendrecv\r\n"
	want := "INVITE sip:1@h SIP/2.0\r\nX-Note: inline:kept\r\n\r\nv=0\r\n" +
		"a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:[key hidden, 40 chars, no padding]|2^20|1:4\r\n" +
		"a=crypto:2 AES_256_CM_HMAC_SHA1_80 inline:[key hidden, 64 chars, padding ==]\r\n" +
		"a=crypto:3 AES_CM_128_HMAC_SHA1_32 inline:[key hidden, 40 chars, no padding]|2^20|1:4;inline:[key hidden, 40 chars, no padding]|2^20|2:4\r\n" +
		"a=sendrecv\r\n"
	if got := hideSRTPKeys(msg); got != want {
		t.Errorf("got\n%s", got)
	}
	if got := hideSRTPKeys(testInvite); got != testInvite {
		t.Errorf("message without a=crypto changed:\n%s", got)
	}
	m := testSockets().message(&hepPacket{ipProto: 17, src: net.ParseIP("192.168.21.50"), sport: 5060,
		dst: net.ParseIP("192.168.21.12"), dport: 5060, payload: []byte(msg)}, time.Now())
	if strings.Contains(m.raw, k128) || strings.Contains(m.raw, k256) || m.Size != len(msg) {
		t.Errorf("stored message: size %d, raw\n%s", m.Size, m.raw)
	}
}
