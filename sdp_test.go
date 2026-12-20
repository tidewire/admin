package main

import (
	"reflect"
	"testing"
)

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
