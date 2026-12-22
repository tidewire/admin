package main

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"errors"
	"fmt"
	"net"
	"slices"
	"sort"
	"strconv"
	"strings"
	"time"
)

// RTPEngine queries rtpengine over its ng control protocol (bencode over UDP)
type RTPEngine struct {
	addr    string // host:port of --listen-ng, empty = off
	timeout time.Duration
}

func newRTPEngine(addr string) *RTPEngine { return &RTPEngine{addr: addr, timeout: time.Second} }

// ----- bencode -----

func bencode(buf *bytes.Buffer, v any) error {
	switch x := v.(type) {
	case string:
		fmt.Fprintf(buf, "%d:%s", len(x), x)
	case []byte:
		fmt.Fprintf(buf, "%d:", len(x))
		buf.Write(x)
	case int:
		fmt.Fprintf(buf, "i%de", x)
	case int64:
		fmt.Fprintf(buf, "i%de", x)
	case []any:
		buf.WriteByte('l')
		for _, e := range x {
			if err := bencode(buf, e); err != nil {
				return err
			}
		}
		buf.WriteByte('e')
	case []string:
		buf.WriteByte('l')
		for _, e := range x {
			bencode(buf, e)
		}
		buf.WriteByte('e')
	case map[string]any:
		keys := make([]string, 0, len(x))
		for k := range x {
			keys = append(keys, k)
		}
		sort.Strings(keys)
		buf.WriteByte('d')
		for _, k := range keys {
			bencode(buf, k)
			if err := bencode(buf, x[k]); err != nil {
				return err
			}
		}
		buf.WriteByte('e')
	default:
		return fmt.Errorf("bencode: unsupported type %T", v)
	}
	return nil
}

var errBencode = errors.New("bencode: invalid data")

// bdecode decodes one value: strings become string, integers int64, lists
// []any and dictionaries map[string]any. It returns the rest of the input.
func bdecode(b []byte) (any, []byte, error) {
	if len(b) == 0 {
		return nil, nil, errBencode
	}
	switch c := b[0]; {
	case c == 'i':
		end := bytes.IndexByte(b, 'e')
		if end < 0 {
			return nil, nil, errBencode
		}
		n, err := strconv.ParseInt(string(b[1:end]), 10, 64)
		if err != nil {
			return nil, nil, errBencode
		}
		return n, b[end+1:], nil
	case c == 'l':
		out := []any{}
		b = b[1:]
		for len(b) > 0 && b[0] != 'e' {
			v, rest, err := bdecode(b)
			if err != nil {
				return nil, nil, err
			}
			out = append(out, v)
			b = rest
		}
		if len(b) == 0 {
			return nil, nil, errBencode
		}
		return out, b[1:], nil
	case c == 'd':
		out := map[string]any{}
		b = b[1:]
		for len(b) > 0 && b[0] != 'e' {
			k, rest, err := bdecode(b)
			if err != nil {
				return nil, nil, err
			}
			key, ok := k.(string)
			if !ok {
				return nil, nil, errBencode
			}
			v, rest, err := bdecode(rest)
			if err != nil {
				return nil, nil, err
			}
			out[key] = v
			b = rest
		}
		if len(b) == 0 {
			return nil, nil, errBencode
		}
		return out, b[1:], nil
	case c >= '0' && c <= '9':
		colon := bytes.IndexByte(b, ':')
		if colon < 0 {
			return nil, nil, errBencode
		}
		n, err := strconv.Atoi(string(b[:colon]))
		if err != nil || n < 0 || colon+1+n > len(b) {
			return nil, nil, errBencode
		}
		return string(b[colon+1 : colon+1+n]), b[colon+1+n:], nil
	}
	return nil, nil, errBencode
}

// ----- ng protocol -----

// command sends one ng command and returns the reply dictionary
func (r *RTPEngine) command(msg map[string]any) (map[string]any, error) {
	if r == nil || r.addr == "" {
		return nil, errors.New("rtpengine query disabled (RTPENGINE_NG empty)")
	}
	var cookie [6]byte
	rand.Read(cookie[:])
	ck := hex.EncodeToString(cookie[:])
	var buf bytes.Buffer
	buf.WriteString(ck + " ")
	if err := bencode(&buf, msg); err != nil {
		return nil, err
	}
	conn, err := net.Dial("udp", r.addr)
	if err != nil {
		return nil, err
	}
	defer conn.Close()
	conn.SetDeadline(time.Now().Add(r.timeout))
	if _, err := conn.Write(buf.Bytes()); err != nil {
		return nil, err
	}
	in := make([]byte, 1<<16)
	for {
		n, err := conn.Read(in)
		if err != nil {
			return nil, fmt.Errorf("rtpengine: %w", err)
		}
		got, body, ok := bytes.Cut(in[:n], []byte(" "))
		if !ok || string(got) != ck {
			continue // reply of an earlier command
		}
		v, _, err := bdecode(body)
		if err != nil {
			return nil, err
		}
		d, ok := v.(map[string]any)
		if !ok {
			return nil, errBencode
		}
		if res, _ := d["result"].(string); res != "ok" {
			reason, _ := d["error-reason"].(string)
			return d, fmt.Errorf("rtpengine: %s %s", res, reason)
		}
		return d, nil
	}
}

// LegStats are the media counters and the transport of one party of a call in
// rtpengine
type LegStats struct {
	Tag      string `json:"tag"`
	Endpoint string `json:"endpoint,omitempty"` // address the media comes from
	Packets  int64  `json:"packets"`
	Bytes    int64  `json:"bytes"`
	Errors   int64  `json:"errors"`
	LastPkt  int64  `json:"lastPacket,omitempty"` // unix time

	// what rtpengine uses towards this party, also after a re-INVITE
	proto  string // RTP/AVP, RTP/SAVP, ...; empty = not known
	crypto string // SDES, DTLS-SRTP, SRTP or empty
	suite  string // SRTP crypto suite, known once the call is answered
}

// query returns the media counters per tag (party) of a call
func (r *RTPEngine) query(callID string) (map[string]*LegStats, error) {
	d, err := r.command(map[string]any{"command": "query", "call-id": callID})
	if err != nil {
		return nil, err
	}
	return parseQuery(d), nil
}

func bint(v any) int64 {
	switch x := v.(type) {
	case int64:
		return x
	case string:
		n, _ := strconv.ParseInt(x, 10, 64)
		return n
	}
	return 0
}

// parseQuery sums the RTP streams of every media per tag. The first stream of
// a media is RTP, a second one RTCP.
func parseQuery(d map[string]any) map[string]*LegStats {
	out := map[string]*LegStats{}
	tags, _ := d["tags"].(map[string]any)
	for tag, tv := range tags {
		t, _ := tv.(map[string]any)
		ls := &LegStats{Tag: tag}
		medias, _ := t["medias"].([]any)
		for _, mv := range medias {
			m, _ := mv.(map[string]any)
			streams, _ := m["streams"].([]any)
			if len(streams) == 0 {
				continue
			}
			s, _ := streams[0].(map[string]any)
			if ls.proto == "" {
				ls.proto, _ = m["protocol"].(string)
				ls.suite, _ = s["crypto suite"].(string)
				ls.crypto = mediaCrypto(m, ls)
			}
			if st, ok := s["stats"].(map[string]any); ok {
				ls.Packets += bint(st["packets"])
				ls.Bytes += bint(st["bytes"])
				ls.Errors += bint(st["errors"])
			}
			if lp := bint(s["last packet"]); lp > ls.LastPkt {
				ls.LastPkt = lp
			}
			if ep, ok := s["endpoint"].(map[string]any); ok && ls.Endpoint == "" {
				addr, _ := ep["address"].(string)
				if addr != "" {
					ls.Endpoint = net.JoinHostPort(addr, strconv.FormatInt(bint(ep["port"]), 10))
				}
			}
		}
		out[tag] = ls
	}
	return out
}

// mediaCrypto tells how a media of rtpengine is encrypted. With both flags set
// rtpengine uses DTLS.
func mediaCrypto(m map[string]any, ls *LegStats) string {
	flags, _ := m["flags"].([]any)
	switch {
	case slices.Contains(flags, any("DTLS-SRTP")):
		return "DTLS-SRTP"
	case slices.Contains(flags, any("SDES")):
		return "SDES"
	case ls.suite != "" || strings.Contains(ls.proto, "SAVP"):
		return "SRTP"
	}
	return ""
}
