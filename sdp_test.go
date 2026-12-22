package main

import (
	"reflect"
	"testing"
)

func parseSDP(body string) *SDPMedia { return usedMedia(parseSDPAudio(body)) }

func TestParseSDP(t *testing.T) {
	plain := "v=0\r\no=- 1 1 IN IP4 10.0.0.5\r\ns=-\r\nc=IN IP4 10.0.0.5\r\nt=0 0\r\n" +
		"m=audio 4000 RTP/AVP 9 8 0 101\r\na=rtpmap:101 telephone-event/8000\r\na=sendrecv\r\n" +
		"m=video 4002 RTP/AVP 96\r\na=rtpmap:96 H264/90000\r\n"
	m := parseSDP(plain)
	if m == nil || m.Addr != "10.0.0.5" || m.Port != 4000 || m.Proto != "RTP/AVP" || m.Crypto != "" || m.Direction != "sendrecv" {
		t.Fatalf("plain: %+v", m)
	}
	if !reflect.DeepEqual(m.Codecs, []string{"G722", "PCMA", "PCMU"}) {
		t.Errorf("plain codecs: %v", m.Codecs)
	}

	sdes := "v=0\nc=IN IP4 1.2.3.4\nm=audio 5000 RTP/SAVP 111 8\nc=IN IP4 5.6.7.8\na=rtpmap:111 opus/48000/2\n" +
		"a=crypto:1 AES_CM_128_HMAC_SHA1_80 inline:abc\na=sendonly\n"
	m = parseSDP(sdes)
	if m.Addr != "5.6.7.8" || m.Crypto != "SDES" || !m.Encrypted() || m.Direction != "sendonly" {
		t.Errorf("sdes: %+v", m)
	}
	if !reflect.DeepEqual(m.Codecs, []string{"opus", "PCMA"}) {
		t.Errorf("sdes codecs: %v", m.Codecs)
	}

	dtls := "v=0\nc=IN IP4 1.2.3.4\na=fingerprint:sha-256 AA:BB\nm=audio 9 UDP/TLS/RTP/SAVPF 0\n"
	if m := parseSDP(dtls); m.Crypto != "DTLS-SRTP" {
		t.Errorf("dtls: %+v", m)
	}
	if m := parseSDP("v=0\nm=video 1 RTP/AVP 96\n"); m != nil {
		t.Errorf("no audio: %+v", m)
	}
	var nilMedia *SDPMedia
	if nilMedia.Encrypted() {
		t.Error("nil encrypted")
	}
}

const (
	optSRTP = "a=crypto:1 AES_256_CM_HMAC_SHA1_80 inline:x\na=sendrecv\n"
	hdr     = "v=0\nc=IN IP4 192.168.0.147\na=setup:actpass\na=fingerprint:sha-256 AA:BB\n"
	// the two ways of a CP700 to offer optional SRTP
	oneLine  = hdr + "m=audio 5012 RTP/AVP 8 0 101\n" + optSRTP
	twoLines = "v=0\nc=IN IP4 192.168.0.147\nm=audio 5010 RTP/SAVP 8 0 101\na=fingerprint:sha-256 AA:BB\n" + optSRTP + "m=audio 5012 RTP/AVP 8 0 101\na=sendrecv\n"
	plainFS  = "v=0\nc=IN IP4 192.168.0.1\nm=audio 21542 RTP/AVP 8 101\n"
)

func TestMatchMedia(t *testing.T) {
	const ans = "v=0\nc=IN IP4 192.168.21.12\n"
	for name, c := range map[string]struct {
		offer, answer         string
		wantOffer, wantAnswer string // Crypto
		offerPort, answerPort int
	}{
		"optional SRTP accepted": {oneLine, ans + "m=audio 47314 RTP/AVP 8 0 101\n" + optSRTP, "SDES", "SDES", 5012, 47314},
		"optional SRTP not used": {oneLine, plainFS, "", "", 5012, 21542},
		"no answer yet":          {oneLine, "", "", "", 5012, 0},
		"two lines, SRTP used":   {twoLines, ans + "m=audio 4000 RTP/SAVP 8\n" + optSRTP + "m=audio 0 RTP/AVP 8\n", "SDES", "SDES", 5010, 4000},
		"two lines, plain used":  {twoLines, ans + "m=audio 0 RTP/SAVP 8\nm=audio 4000 RTP/AVP 8\n", "", "", 5012, 4000},
		"all audio refused":      {oneLine, ans + "m=audio 0 RTP/AVP 19\n", "", "", 5012, 0},
		"plain":                  {plainFS, plainFS, "", "", 21542, 21542},
	} {
		o, a := matchMedia(c.offer, c.answer)
		if o.Crypto != c.wantOffer || o.Port != c.offerPort {
			t.Errorf("%s: offer %+v", name, o)
		}
		if (a == nil) != (c.answer == "") || a != nil && (a.Crypto != c.wantAnswer || a.Port != c.answerPort) {
			t.Errorf("%s: answer %+v", name, a)
		}
	}
	if o, a := matchMedia("", ""); o != nil || a != nil {
		t.Error("empty")
	}
}
