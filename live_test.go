package main

import (
	"encoding/json"
	"testing"
	"time"
)

const testUL = `{"Domains":[{"Domain":{"Domain":"location","AoRs":[
 {"Info":{"AoR":"5001","Contacts":[{"Contact":{"Address":"sip:5001@192.168.0.191:49306","Expires":89,"User-Agent":"Companion/0.1.0","Received":"[not set]","Socket":"udp:0.0.0.0:5060","Last-Modified":1797780787}}]}},
 {"Info":{"AoR":"5002","Contacts":[{"Contact":{"Address":"sip:abc@10.0.0.7:5061;transport=tls","Expires":300,"Received":"sip:10.0.0.7:40000","Socket":"tls:0.0.0.0:5061"}}]}}
]}}]}`

const testDialogs = `[
 {"h_entry":1,"h_id":1,"call-id":"local1","from_uri":"sip:5001@pbx","to_uri":"sip:5002@pbx","state":4,"start_ts":1000,"init_ts":990,
  "caller":{"tag":"a","contact":"sip:5001@192.168.0.191:49306"},"callee":{"tag":"b","contact":"<sip:abc@10.0.0.7:5061;transport=tls>"},
  "context":{"variables":[{"caller":"5001"},{"sdp_o":"v=0\nc=IN IP4 192.168.0.191\nm=audio 4000 RTP/SAVP 8\na=crypto:1 X inline:y\n"},
   {"sdp_a":"v=0\nc=IN IP4 10.0.0.7\nm=audio 5000 RTP/SAVP 8\na=crypto:1 X inline:z\n"}]}},
 {"h_entry":2,"h_id":1,"call-id":"out1","from_uri":"sip:4930111@provider","to_uri":"sip:0301234@provider","state":2,"start_ts":0,"init_ts":1010,
  "caller":{"tag":"c"},"callee":{"tag":""},
  "context":{"variables":[{"caller":"5001"},{"tdir":"out"},{"trunk":"3"},{"tname":"sipgate"},{"sdp_o":"v=0\nc=IN IP4 192.168.0.191\nm=audio 4000 RTP/AVP 0\n"}]}},
 {"h_entry":3,"h_id":1,"call-id":"in1","from_uri":"sip:017012345@provider","to_uri":"sip:4930111@pbx","state":4,"start_ts":1020,"init_ts":1015,
  "caller":{"tag":"d"},"callee":{"tag":"e","contact":"sip:5001@192.168.0.191:49306"},
  "context":{"variables":[{"tdir":"in"},{"trunk":"3"},{"tname":"sipgate"}]}},
 {"h_entry":4,"h_id":1,"call-id":"echo1","from_uri":"sip:5002@pbx","to_uri":"sip:*43@pbx","state":4,"start_ts":1030,"init_ts":1030,
  "caller":{"tag":"f"},"callee":{"tag":"g"},"context":{"variables":[{"svc":"echo"},{"caller":"5002"}]}},
 {"h_entry":5,"h_id":1,"call-id":"gone","state":5}
]`

func TestBuildLive(t *testing.T) {
	src := &liveSources{
		subs: []liveSubRow{{"5001", "4930111", "Generic"}, {"5002", "", "Unify"}, {"5003", "", "Generic"}},
		trunks: []liveTrunkRow{
			{LiveTrunk: LiveTrunk{ID: 3, Name: "sipgate", Domain: "sipgate.de", Enabled: true}, register: true, authUsername: "u1", kaMode: "auto", kaUp: new(true)},
			{LiveTrunk: LiveTrunk{ID: 4, Name: "lab", Domain: "lab", Enabled: true}, kaMode: "auto"},
			{LiveTrunk: LiveTrunk{ID: 5, Name: "off", Domain: "x", Enabled: false}, kaMode: "off"},
		},
		regs:   []uacRegFull{{LUUID: "u1", RDomain: "sipgate.de", Flags: uacRegOnline, TimerExpires: 2000}},
		rtp:    map[string]map[string]*LegStats{"out1": {"c": {Tag: "c", Packets: 10}}},
		errors: map[string]string{},
	}
	src.ul = &ulDump{}
	if err := json.Unmarshal([]byte(testUL), src.ul); err != nil {
		t.Fatal(err)
	}
	if err := json.Unmarshal([]byte(testDialogs), &src.dialogs); err != nil {
		t.Fatal(err)
	}
	live := buildLive(src, time.Unix(1040, 0))

	want := LiveSummary{Subscribers: 3, Registered: 2, Devices: 2, Trunks: 2, TrunksUp: 1, Calls: 4, Answered: 3, Relayed: 2, Encrypted: 1}
	if live.Summary != want {
		t.Errorf("summary %+v, want %+v", live.Summary, want)
	}
	calls := map[string]LiveCall{}
	for _, c := range live.Calls {
		calls[c.CallID] = c
	}
	if c := calls["local1"]; c.Direction != "local" || c.Media.Path != "direct" || c.Callee.Subscriber != "5002" ||
		c.Caller.Subscriber != "5001" || !c.Media.Encrypted || c.Media.Codec != "PCMA" || c.State != "answered" {
		t.Errorf("local: %+v", c)
	}
	if c := calls["out1"]; c.Direction != "out" || c.Media.Path != "rtpengine" || c.State != "ringing" || c.Trunk != "sipgate" ||
		c.Callee.Kind != "trunk" || c.Media.Legs[0].Stats == nil || c.Media.Codec != "PCMU" || c.Media.Encrypted {
		t.Errorf("out: %+v", c)
	}
	if c := calls["in1"]; c.Direction != "in" || c.Caller.Kind != "trunk" || c.Callee.Subscriber != "5001" {
		t.Errorf("in: %+v", c)
	}
	if c := calls["echo1"]; c.Direction != "media" || c.Media.Path != "media" || c.Callee.Label != "Echo test" || c.Caller.Subscriber != "5002" {
		t.Errorf("echo: %+v", c)
	}
	tr := live.Trunks[0]
	if tr.Name != "sipgate" || tr.Status != "up" || tr.Reg != "registered" || tr.CallsIn != 1 || tr.CallsOut != 1 {
		t.Errorf("trunk: %+v", tr)
	}
	if live.Trunks[1].Status != "unknown" || live.Trunks[1].Reg != "off" || live.Trunks[2].Status != "disabled" {
		t.Errorf("trunks: %+v", live.Trunks)
	}
	if s := live.Subscribers[1]; len(s.Devices) != 1 || s.Devices[0].Transport != "TLS" || !s.InCall {
		t.Errorf("subscriber 5002: %+v", s)
	}
}

func TestURIParts(t *testing.T) {
	for in, want := range map[string][2]string{
		"<sip:5001@1.2.3.4:5060;transport=tcp>": {"5001", "1.2.3.4:5060"},
		"sip:a:pw@h":                            {"a", "h"},
		"sip:1.2.3.4:5080":                      {"", "1.2.3.4:5080"},
		`"Name" <sips:x@y>`:                     {"x", "y"},
	} {
		u, h := uriParts(in)
		if u != want[0] || h != want[1] {
			t.Errorf("%s: %q %q", in, u, h)
		}
	}
}

// SRTP between phone and rtpengine, plain RTP to the trunk: the legs show what
// rtpengine uses, not the SDP of the other side
func TestBuildLiveSRTPLegs(t *testing.T) {
	var d []dlgInfo
	mk := func(id, dir, offer, answer string) {
		vars, _ := json.Marshal([]map[string]string{{"tdir": dir}, {"sdp_o": offer}, {"sdp_a": answer}})
		raw := `[{"call-id":"` + id + `","state":4,"caller":{"tag":"a"},"callee":{"tag":"b"},"context":{"variables":` + string(vars) + `}}]`
		var one []dlgInfo
		if err := json.Unmarshal([]byte(raw), &one); err != nil {
			t.Fatal(err)
		}
		d = append(d, one...)
	}
	mk("out1", "out", oneLine, plainFS)
	mk("out2", "out", twoLines, plainFS)
	mk("ringing", "out", oneLine, "")
	mk("held", "in", plainFS, plainFS) // SRTP since the phone's re-INVITE
	mk("both", "out", oneLine, plainFS)
	mk("noquery", "out", oneLine, plainFS)
	const suite = "AES_256_CM_HMAC_SHA1_80"
	srtp, plain := &LegStats{proto: "RTP/AVP", crypto: "SDES", suite: suite}, &LegStats{proto: "RTP/AVP"}
	live := buildLive(&liveSources{dialogs: d, rtp: map[string]map[string]*LegStats{
		"out1": {"a": srtp, "b": plain}, "out2": {"a": srtp, "b": plain}, "ringing": {"a": srtp},
		"held": {"a": plain, "b": srtp}, "both": {"a": srtp, "b": srtp},
	}}, time.Unix(1, 0))
	want := map[string][2]string{"out1": {"SDES", ""}, "out2": {"SDES", ""}, "ringing": {"SDES", ""},
		"held": {"", "SDES"}, "both": {"SDES", "SDES"}, "noquery": {"", ""}}
	for _, c := range live.Calls {
		got := [2]string{}
		for i, l := range c.Media.Legs {
			if l.SDP != nil {
				got[i] = l.SDP.Crypto
			}
		}
		if got != want[c.CallID] || c.Media.Encrypted != (c.CallID == "both") {
			t.Errorf("%s: legs %q encrypted %v", c.CallID, got, c.Media.Encrypted)
		}
	}
	if len(live.Calls) != 6 || live.Summary.Encrypted != 1 {
		t.Errorf("summary %+v", live.Summary)
	}
}
