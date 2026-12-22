package main

import (
	"strconv"
	"strings"
)

// SDPMedia describes an audio stream of an SDP body, as shown on the live
// dashboard
type SDPMedia struct {
	Addr      string   `json:"addr"`
	Port      int      `json:"port"`
	Proto     string   `json:"proto"`               // RTP/AVP, RTP/SAVP, UDP/TLS/RTP/SAVPF, ...
	Codecs    []string `json:"codecs"`              // in order of preference, without DTMF/comfort noise
	Crypto    string   `json:"crypto,omitempty"`    // SDES, DTLS-SRTP, ZRTP, SRTP or empty
	Suite     string   `json:"suite,omitempty"`     // SRTP crypto suite, if known
	Direction string   `json:"direction,omitempty"` // sendrecv, sendonly, recvonly, inactive

	// optional SRTP (RFC 8643): SDES or DTLS-SRTP offered on RTP/AVP. It is
	// used only if the answer has it too, see matchMedia.
	optional string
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

// usedMedia returns the first audio stream that is not refused (port 0), else
// the first; nil if there is none
func usedMedia(list []*SDPMedia) *SDPMedia {
	for _, m := range list {
		if m.Port != 0 {
			return m
		}
	}
	if len(list) > 0 {
		return list[0]
	}
	return nil
}

// matchMedia returns the audio streams both sides use. A phone may offer the
// audio twice (RTP/AVP and RTP/SAVP): the answer tells which line is used, and
// if optional SRTP was accepted.
func matchMedia(offerSDP, answerSDP string) (offer, answer *SDPMedia) {
	offers, answers := parseSDPAudio(offerSDP), parseSDPAudio(answerSDP)
	offer, answer = usedMedia(offers), usedMedia(answers)
	if answer == nil {
		return offer, nil
	}
	if len(offers) == len(answers) {
		for i, m := range answers {
			if m == answer {
				offer = offers[i]
			}
		}
	}
	if answer.Crypto == "" {
		answer.Crypto = answer.optional
	}
	if offer != nil && offer.Crypto == "" && offer.optional != "" {
		offer.Crypto = answer.Crypto
	}
	return offer, answer
}

// parseSDPAudio returns all audio streams of body
func parseSDPAudio(body string) []*SDPMedia {
	type security struct{ fingerprint, crypto, zrtp bool }
	type stream struct {
		*SDPMedia
		security
		pts   []string
		names map[string]string
	}
	var streams []*stream
	var cur *stream // nil in the session part and in other media
	var sessionAddr, sessionDir string
	var session security
	inSession := true

	for _, line := range strings.Split(strings.ReplaceAll(body, "\r\n", "\n"), "\n") {
		line = strings.TrimSpace(line)
		if len(line) < 2 || line[1] != '=' {
			continue
		}
		typ, val := line[0], line[2:]
		if typ == 'm' {
			inSession, cur = false, nil
			if f := strings.Fields(val); len(f) >= 3 && f[0] == "audio" {
				port, _ := strconv.Atoi(strings.SplitN(f[1], "/", 2)[0])
				cur = &stream{SDPMedia: &SDPMedia{Port: port, Proto: f[2]}, pts: f[3:], names: map[string]string{}}
				streams = append(streams, cur)
			}
			continue
		}
		if !inSession && cur == nil {
			continue
		}
		sec := &session
		if cur != nil {
			sec = &cur.security
		}
		switch typ {
		case 'c':
			if f := strings.Fields(val); len(f) == 3 {
				if cur == nil {
					sessionAddr = f[2]
				} else {
					cur.Addr = f[2]
				}
			}
		case 'a':
			name, arg, _ := strings.Cut(val, ":")
			switch name {
			case "rtpmap":
				if pt, enc, _ := strings.Cut(arg, " "); cur != nil {
					cur.names[pt] = enc
				}
			case "crypto":
				sec.crypto = true
			case "fingerprint":
				sec.fingerprint = true
			case "zrtp-hash":
				sec.zrtp = true
			case "sendrecv", "sendonly", "recvonly", "inactive":
				if cur == nil {
					sessionDir = name
				} else {
					cur.Direction = name
				}
			}
		}
	}

	var out []*SDPMedia
	for _, st := range streams {
		m := st.SDPMedia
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
		for _, pt := range st.pts {
			name := staticPT[pt]
			if enc, ok := st.names[pt]; ok {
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
		fingerprint := st.fingerprint || session.fingerprint
		crypto := st.crypto || session.crypto
		secure := strings.Contains(m.Proto, "SAVP")
		switch {
		case fingerprint && strings.Contains(m.Proto, "TLS"):
			m.Crypto = "DTLS-SRTP"
		case crypto && secure:
			m.Crypto = "SDES"
		case st.zrtp || session.zrtp:
			m.Crypto = "ZRTP"
		case secure:
			m.Crypto = "SRTP"
		case crypto:
			m.optional = "SDES"
		case fingerprint:
			m.optional = "DTLS-SRTP"
		}
		out = append(out, m)
	}
	return out
}
