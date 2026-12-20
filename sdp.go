package main

import (
	"strconv"
	"strings"
)

// SDPMedia describes the first audio stream of an SDP body, as shown on the
// live dashboard
type SDPMedia struct {
	Addr      string   `json:"addr"`
	Port      int      `json:"port"`
	Proto     string   `json:"proto"`               // RTP/AVP, RTP/SAVP, UDP/TLS/RTP/SAVPF, ...
	Codecs    []string `json:"codecs"`              // in order of preference, without DTMF/comfort noise
	Crypto    string   `json:"crypto,omitempty"`    // SDES, DTLS-SRTP, ZRTP, SRTP or empty
	Direction string   `json:"direction,omitempty"` // sendrecv, sendonly, recvonly, inactive
}

// Encrypted reports whether the stream uses secure media
func (m *SDPMedia) Encrypted() bool { return m != nil && m.Crypto != "" }

// static RTP payload types (RFC 3551)
var staticPT = map[string]string{
	"0": "PCMU", "3": "GSM", "4": "G723", "8": "PCMA", "9": "G722",
	"13": "CN", "15": "G728", "18": "G729",
}

// payloads that are no voice codecs
var nonCodec = map[string]bool{
	"telephone-event": true, "cn": true, "red": true, "rtx": true, "ulpfec": true, "flexfec": true,
}

// parseSDP returns the first audio stream of body, nil if it has none
func parseSDP(body string) *SDPMedia {
	if body == "" {
		return nil
	}
	var m *SDPMedia
	var sessionAddr, sessionDir string
	var pts []string
	names := map[string]string{}
	fingerprint, crypto, zrtp := false, false, false
	inAudio, done := false, false

	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 2 || line[1] != '=' {
			continue
		}
		typ, val := line[0], line[2:]
		if typ == 'm' {
			if m != nil {
				done = true // only the first audio stream
			}
			if done {
				inAudio = false
				continue
			}
			f := strings.Fields(val)
			if len(f) >= 3 && f[0] == "audio" {
				port, _ := strconv.Atoi(strings.SplitN(f[1], "/", 2)[0])
				m = &SDPMedia{Port: port, Proto: f[2]}
				pts = f[3:]
				inAudio = true
			}
			continue
		}
		inSession := m == nil && !done
		if !inSession && !inAudio {
			continue
		}
		switch typ {
		case 'c':
			if f := strings.Fields(val); len(f) == 3 {
				if inSession {
					sessionAddr = f[2]
				} else {
					m.Addr = f[2]
				}
			}
		case 'a':
			name, arg, _ := strings.Cut(val, ":")
			switch name {
			case "rtpmap":
				pt, enc, _ := strings.Cut(arg, " ")
				if inAudio {
					names[pt] = enc
				}
			case "crypto":
				crypto = true
			case "fingerprint":
				fingerprint = true
			case "zrtp-hash":
				zrtp = true
			case "sendrecv", "sendonly", "recvonly", "inactive":
				if inSession {
					sessionDir = name
				} else {
					m.Direction = name
				}
			}
		}
	}
	if m == nil {
		return nil
	}
	if m.Addr == "" {
		m.Addr = sessionAddr
	}
	if m.Direction == "" {
		m.Direction = sessionDir
	}
	if m.Direction == "" {
		m.Direction = "sendrecv"
	}
	m.Codecs = []string{}
	for _, pt := range pts {
		name := staticPT[pt]
		if enc, ok := names[pt]; ok {
			// opus/48000/2 -> opus, G722/8000 -> G722
			name = strings.SplitN(enc, "/", 2)[0]
		}
		if name == "" {
			name = "PT " + pt
		}
		if nonCodec[strings.ToLower(name)] {
			continue
		}
		m.Codecs = append(m.Codecs, name)
	}
	secure := strings.Contains(m.Proto, "SAVP")
	switch {
	case fingerprint && strings.Contains(m.Proto, "TLS"):
		m.Crypto = "DTLS-SRTP"
	case crypto && secure:
		m.Crypto = "SDES"
	case zrtp:
		m.Crypto = "ZRTP"
	case secure:
		m.Crypto = "SRTP"
	}
	return m
}
