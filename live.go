package main

import (
	"context"
	"encoding/json"
	"fmt"
	"log"
	"net/http"
	"sort"
	"strings"
	"sync"
	"time"
)

// Live dashboard: registrations (usrloc), trunk states and active calls
// (dialog module, rtpengine), sent to the browser as Server-Sent Events.

const liveInterval = 2 * time.Second

type Live struct {
	Time        int64             `json:"time"` // unix ms of the snapshot
	Summary     LiveSummary       `json:"summary"`
	Subscribers []LiveSubscriber  `json:"subscribers"`
	Trunks      []LiveTrunk       `json:"trunks"`
	Calls       []LiveCall        `json:"calls"`
	Errors      map[string]string `json:"errors,omitempty"` // per source: db, kamailio, dialogs, rtpengine
}

type LiveSummary struct {
	Subscribers int `json:"subscribers"`
	Registered  int `json:"registered"` // subscribers with at least one device
	Devices     int `json:"devices"`
	Trunks      int `json:"trunks"` // enabled trunks
	TrunksUp    int `json:"trunksUp"`
	Calls       int `json:"calls"`
	Answered    int `json:"answered"`
	Relayed     int `json:"relayed"`   // media through rtpengine
	Encrypted   int `json:"encrypted"` // every leg with SRTP
}

type LiveDevice struct {
	Contact      string `json:"contact"`
	Received     string `json:"received,omitempty"`
	Transport    string `json:"transport"`
	UserAgent    string `json:"userAgent,omitempty"`
	Expires      int64  `json:"expires"`      // seconds left
	LastModified int64  `json:"lastModified"` // unix time of the last REGISTER
}

type LiveSubscriber struct {
	Username   string       `json:"username"`
	Number     string       `json:"number,omitempty"`
	DeviceType string       `json:"deviceType"`
	Devices    []LiveDevice `json:"devices"`
	InCall     bool         `json:"inCall"`
}

type LiveTrunk struct {
	ID         int    `json:"id"`
	Name       string `json:"name"`
	Domain     string `json:"domain"`
	Enabled    bool   `json:"enabled"`
	Status     string `json:"status"` // up, down, unknown, disabled
	Reg        string `json:"reg"`    // off, registered, registering, failed, disabled, unknown
	RegExpires int64  `json:"regExpires,omitempty"`
	RegLast    int64  `json:"regLast,omitempty"`
	Keepalive  string `json:"keepalive"` // up, down, unknown, off
	KASince    int64  `json:"kaSince,omitempty"`
	CallsIn    int    `json:"callsIn"`
	CallsOut   int    `json:"callsOut"`
}

type CallParty struct {
	URI        string `json:"uri"`
	User       string `json:"user"`
	Kind       string `json:"kind"`  // subscriber, trunk, service, external
	Label      string `json:"label"` // subscriber, number, trunk or service name
	Subscriber string `json:"subscriber,omitempty"`
	Contact    string `json:"contact,omitempty"`
}

type CallLeg struct {
	Side  string    `json:"side"` // caller, callee
	SDP   *SDPMedia `json:"sdp,omitempty"`
	Stats *LegStats `json:"stats,omitempty"`
}

type CallMedia struct {
	Path      string    `json:"path"` // direct, rtpengine, media
	Codec     string    `json:"codec,omitempty"`
	Encrypted bool      `json:"encrypted"`
	Hold      bool      `json:"hold"`
	Legs      []CallLeg `json:"legs"`
}

type LiveCall struct {
	ID        string    `json:"id"`
	CallID    string    `json:"callId"`
	State     string    `json:"state"`     // ringing, answered, ending
	Init      int64     `json:"init"`      // unix time of the INVITE
	Start     int64     `json:"start"`     // unix time of the answer, 0 = not answered
	Direction string    `json:"direction"` // local, out, in, media
	Trunk     string    `json:"trunk,omitempty"`
	TrunkID   int       `json:"trunkId,omitempty"`
	Service   string    `json:"service,omitempty"`
	Caller    CallParty `json:"caller"`
	Callee    CallParty `json:"callee"`
	Media     CallMedia `json:"media"`
}

// ----- kamailio RPC structures -----

type ulDump struct {
	Domains []struct {
		Domain struct {
			Domain string `json:"Domain"`
			AoRs   []struct {
				Info struct {
					AoR      string `json:"AoR"`
					Contacts []struct {
						Contact struct {
							Address      string `json:"Address"`
							Expires      any    `json:"Expires"` // number, "permanent" or "deleted"
							UserAgent    string `json:"User-Agent"`
							Received     string `json:"Received"`
							Socket       string `json:"Socket"`
							LastModified int64  `json:"Last-Modified"`
						} `json:"Contact"`
					} `json:"Contacts"`
				} `json:"Info"`
			} `json:"AoRs"`
		} `json:"Domain"`
	} `json:"Domains"`
}

type dlgSide struct {
	Tag     string `json:"tag"`
	Contact string `json:"contact"`
}

// dlgInfo is one dialog of dlg.list_ctx
type dlgInfo struct {
	HEntry    int64            `json:"h_entry"`
	HID       int64            `json:"h_id"`
	CallID    string           `json:"call-id"`
	FromURI   string           `json:"from_uri"`
	ToURI     string           `json:"to_uri"`
	State     int              `json:"state"`
	StartTS   int64            `json:"start_ts"`
	InitTS    int64            `json:"init_ts"`
	Caller    dlgSide          `json:"caller"`
	Callee    dlgSide          `json:"callee"`
	Variables []map[string]any `json:"variables"`
	Context   *struct {
		Variables []map[string]any `json:"variables"`
	} `json:"context"`
}

// vars returns the dialog variables of a dialog
func (d *dlgInfo) vars() map[string]string {
	out := map[string]string{}
	list := d.Variables
	if d.Context != nil {
		list = append(list, d.Context.Variables...)
	}
	for _, m := range list {
		for k, v := range m {
			switch x := v.(type) {
			case string:
				out[k] = x
			case nil:
			default:
				out[k] = fmt.Sprint(x)
			}
		}
	}
	return out
}

// dialog states of kamailio's dialog module
const (
	dlgStateUnconfirmed = 1
	dlgStateEarly       = 2
	dlgStateConfirmedNA = 3
	dlgStateConfirmed   = 4
	dlgStateDeleted     = 5
)

// ----- SIP URI helpers -----

// uriParts returns user and host[:port] of a SIP URI or name-addr
func uriParts(s string) (user, hostport string) {
	if i := strings.IndexByte(s, '<'); i >= 0 {
		s = s[i+1:]
		if j := strings.IndexByte(s, '>'); j >= 0 {
			s = s[:j]
		}
	}
	s = strings.TrimSpace(s)
	for _, p := range []string{"sips:", "sip:", "tel:"} {
		if strings.HasPrefix(strings.ToLower(s), p) {
			s = s[len(p):]
			break
		}
	}
	if i := strings.IndexAny(s, ";?"); i >= 0 {
		s = s[:i]
	}
	if at := strings.LastIndexByte(s, '@'); at >= 0 {
		user, hostport = s[:at], s[at+1:]
		if i := strings.IndexByte(user, ':'); i >= 0 {
			user = user[:i] // user:password
		}
	} else {
		hostport = s
	}
	return user, hostport
}

// serviceLabel describes a service of the media server (route[TO_MEDIA])
func serviceLabel(svc string) string {
	switch {
	case svc == "echo":
		return "Echo test"
	case strings.HasPrefix(svc, "vmcheck-"):
		return "Voicemail box " + strings.TrimPrefix(svc, "vmcheck-")
	case strings.HasPrefix(svc, "vmu-"), strings.HasPrefix(svc, "vmb-"):
		return "Voicemail " + svc[4:]
	case strings.HasPrefix(svc, "ann-"):
		return "Announcement " + strings.TrimPrefix(svc, "ann-")
	}
	return svc
}

// ----- snapshot -----

type liveSubRow struct {
	username, number, deviceType string
}

type liveTrunkRow struct {
	LiveTrunk
	register     bool
	authUsername string
	kaMode       string
	kaUp         *bool
}

// liveSources is the raw input of a snapshot
type liveSources struct {
	subs    []liveSubRow
	trunks  []liveTrunkRow
	ul      *ulDump
	regs    []uacRegFull
	dialogs []dlgInfo
	rtp     map[string]map[string]*LegStats // call-id -> tag -> stats
	errors  map[string]string
}

// uacRegFull is a record of uac.reg_dump with its state flags
type uacRegFull struct {
	LUUID        string `json:"l_uuid"`
	RDomain      string `json:"r_domain"`
	Flags        int    `json:"flags"`
	TimerExpires int64  `json:"timer_expires"`
}

const (
	uacRegDisabled = 1 << 0
	uacRegOngoing  = 1 << 1
)

func (s *server) liveSnapshot(ctx context.Context) *Live {
	src := &liveSources{errors: map[string]string{}}
	var mu sync.Mutex
	fail := func(key string, err error) {
		mu.Lock()
		defer mu.Unlock()
		if _, ok := src.errors[key]; !ok {
			src.errors[key] = err.Error()
		}
	}
	var wg sync.WaitGroup
	wg.Go(func() {
		rows, err := s.db.pool.Query(ctx, `SELECT username, number, device_type FROM subscribers ORDER BY username`)
		if err != nil {
			fail("db", err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var r liveSubRow
			if err := rows.Scan(&r.username, &r.number, &r.deviceType); err != nil {
				fail("db", err)
				return
			}
			src.subs = append(src.subs, r)
		}
		if err := rows.Err(); err != nil {
			fail("db", err)
		}
	})
	wg.Go(func() {
		rows, err := s.db.pool.Query(ctx, `
			SELECT id, name, domain, enabled, register, coalesce(auth_username, ''),
			       coalesce(reg_last, 0), coalesce(reg_expires, 0),
			       keepalive_mode, keepalive_up, coalesce(keepalive_changed, 0)
			FROM trunks ORDER BY name`)
		if err != nil {
			fail("db", err)
			return
		}
		defer rows.Close()
		for rows.Next() {
			var r liveTrunkRow
			if err := rows.Scan(&r.ID, &r.Name, &r.Domain, &r.Enabled, &r.register, &r.authUsername,
				&r.RegLast, &r.RegExpires, &r.kaMode, &r.kaUp, &r.KASince); err != nil {
				fail("db", err)
				return
			}
			src.trunks = append(src.trunks, r)
		}
		if err := rows.Err(); err != nil {
			fail("db", err)
		}
	})
	wg.Go(func() {
		raw, err := s.kam.rpc("ul.dump", nil)
		if err != nil {
			fail("kamailio", err)
			return
		}
		var ul ulDump
		if err := json.Unmarshal(raw, &ul); err != nil {
			fail("kamailio", fmt.Errorf("ul.dump: %w", err))
			return
		}
		src.ul = &ul
	})
	wg.Go(func() {
		raw, err := s.kam.rpc("uac.reg_dump", nil)
		if err != nil {
			fail("kamailio", err)
			return
		}
		if len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &src.regs); err != nil {
				fail("kamailio", fmt.Errorf("uac.reg_dump: %w", err))
			}
		}
	})
	wg.Go(func() {
		raw, err := s.kam.rpc("dlg.list_ctx", nil)
		if err != nil {
			fail("dialogs", err)
			return
		}
		if len(raw) > 0 && string(raw) != "null" {
			if err := json.Unmarshal(raw, &src.dialogs); err != nil {
				fail("dialogs", fmt.Errorf("dlg.list_ctx: %w", err))
				return
			}
		}
		// media counters of the calls relayed by rtpengine
		src.rtp = map[string]map[string]*LegStats{}
		var rwg sync.WaitGroup
		for _, d := range src.dialogs {
			if d.State >= dlgStateDeleted || d.vars()["tdir"] == "" || s.rtp == nil || s.rtp.addr == "" {
				continue
			}
			rwg.Go(func() {
				st, err := s.rtp.query(d.CallID)
				if err != nil {
					// a call that is still being set up may not be known yet
					if !strings.Contains(err.Error(), "Unknown call-id") {
						fail("rtpengine", err)
					}
					return
				}
				mu.Lock()
				src.rtp[d.CallID] = st
				mu.Unlock()
			})
		}
		rwg.Wait()
	})
	wg.Wait()
	return buildLive(src, time.Now())
}

// buildLive combines the sources to the snapshot shown by the dashboard
func buildLive(src *liveSources, now time.Time) *Live {
	live := &Live{
		Time:        now.UnixMilli(),
		Subscribers: []LiveSubscriber{},
		Trunks:      []LiveTrunk{},
		Calls:       []LiveCall{},
	}
	if len(src.errors) > 0 {
		live.Errors = src.errors
	}

	// registrations: AoR -> devices, contact host:port -> AoR
	devices := map[string][]LiveDevice{}
	contactAoR := map[string]string{}
	if src.ul != nil {
		for _, d := range src.ul.Domains {
			for _, a := range d.Domain.AoRs {
				for _, c := range a.Info.Contacts {
					ct := c.Contact
					exp, ok := ct.Expires.(float64)
					if !ok {
						if s, _ := ct.Expires.(string); s == "deleted" || s == "expired" {
							continue
						}
					}
					transport := "UDP"
					if proto, _, ok := strings.Cut(ct.Socket, ":"); ok {
						transport = strings.ToUpper(proto)
					}
					recv := ct.Received
					if recv == "[not set]" {
						recv = ""
					}
					devices[a.Info.AoR] = append(devices[a.Info.AoR], LiveDevice{
						Contact: ct.Address, Received: recv, Transport: transport,
						UserAgent: ct.UserAgent, Expires: int64(exp), LastModified: ct.LastModified,
					})
					_, hp := uriParts(ct.Address)
					contactAoR[hp] = a.Info.AoR
					if recv != "" {
						_, hp := uriParts(recv)
						contactAoR[hp] = a.Info.AoR
					}
				}
			}
		}
	}

	// subscribers by username and number
	byUser := map[string]*liveSubRow{}
	byNumber := map[string]*liveSubRow{}
	for i := range src.subs {
		r := &src.subs[i]
		byUser[r.username] = r
		if r.number != "" {
			byNumber[r.number] = r
		}
	}
	findSub := func(user string) *liveSubRow {
		if r := byUser[user]; r != nil {
			return r
		}
		return byNumber[user]
	}
	subParty := func(p *CallParty, r *liveSubRow) {
		p.Kind, p.Subscriber, p.Label = "subscriber", r.username, r.username
	}

	// calls
	trunkCalls := map[int][2]int{} // in, out
	inCall := map[string]bool{}
	for _, d := range src.dialogs {
		if d.State >= dlgStateDeleted {
			continue
		}
		v := d.vars()
		c := LiveCall{
			ID:     fmt.Sprintf("%d:%d", d.HEntry, d.HID),
			CallID: d.CallID,
			Init:   d.InitTS,
			Trunk:  v["tname"],
			Media:  CallMedia{Path: "direct", Legs: []CallLeg{}},
		}
		switch d.State {
		case dlgStateConfirmed, dlgStateConfirmedNA:
			c.State, c.Start = "answered", d.StartTS
		default:
			c.State = "ringing"
		}
		if c.Init == 0 {
			c.Init = d.StartTS
		}
		fmt.Sscan(v["trunk"], &c.TrunkID)

		cu, _ := uriParts(d.FromURI)
		c.Caller = CallParty{URI: d.FromURI, User: cu, Kind: "external", Label: cu, Contact: d.Caller.Contact}
		tu, _ := uriParts(d.ToURI)
		c.Callee = CallParty{URI: d.ToURI, User: tu, Kind: "external", Label: tu, Contact: d.Callee.Contact}

		// the caller of local and outgoing calls is the authenticated subscriber
		if r := findSub(v["caller"]); r != nil && v["tdir"] != "in" {
			subParty(&c.Caller, r)
		} else if r := findSub(cu); r != nil && v["tdir"] != "in" {
			subParty(&c.Caller, r)
		}
		// the callee is the device that answered, else the dialled user
		var calleeSub *liveSubRow
		if d.Callee.Contact != "" {
			_, hp := uriParts(d.Callee.Contact)
			if aor := contactAoR[hp]; aor != "" {
				calleeSub = byUser[aor]
			}
		}

		switch {
		case v["svc"] != "":
			c.Direction, c.Service = "media", v["svc"]
			c.Media.Path = "media"
			c.Callee.Kind, c.Callee.Label = "service", serviceLabel(v["svc"])
		case v["tdir"] == "out":
			c.Direction = "out"
			c.Media.Path = "rtpengine"
			c.Callee.Kind, c.Callee.Label = "trunk", tu
		case v["tdir"] == "in":
			c.Direction = "in"
			c.Media.Path = "rtpengine"
			c.Caller.Kind = "trunk"
			if calleeSub != nil {
				subParty(&c.Callee, calleeSub)
			}
		default:
			c.Direction = "local"
			if calleeSub == nil {
				calleeSub = findSub(tu)
			}
			if calleeSub != nil {
				subParty(&c.Callee, calleeSub)
			}
		}
		if c.TrunkID != 0 && (c.Direction == "in" || c.Direction == "out") {
			n := trunkCalls[c.TrunkID]
			if c.Direction == "in" {
				n[0]++
			} else {
				n[1]++
			}
			trunkCalls[c.TrunkID] = n
		}
		if c.Caller.Subscriber != "" {
			inCall[c.Caller.Subscriber] = true
		}
		if c.Callee.Subscriber != "" {
			inCall[c.Callee.Subscriber] = true
		}

		// media: offer of the caller, answer of the callee
		offer, answer := matchMedia(v["sdp_o"], v["sdp_a"])
		stats := src.rtp[d.CallID]
		legs := []CallLeg{{Side: "caller", SDP: offer}, {Side: "callee", SDP: answer}}
		if stats != nil {
			legs[0].Stats = stats[d.Caller.Tag]
			legs[1].Stats = stats[d.Callee.Tag]
		}
		// relayed calls: SRTP may end at rtpengine, the SDP of the other side
		// does not tell what this side uses
		for _, l := range legs {
			if l.SDP != nil && l.Stats != nil && l.Stats.proto != "" {
				l.SDP.Proto, l.SDP.Crypto, l.SDP.Suite = l.Stats.proto, l.Stats.crypto, l.Stats.suite
			}
		}
		c.Media.Legs = legs
		if answer != nil && len(answer.Codecs) > 0 {
			c.Media.Codec = answer.Codecs[0]
		} else if offer != nil && len(offer.Codecs) > 0 {
			c.Media.Codec = offer.Codecs[0]
		}
		// without an answer the other side of a relayed call is not known yet
		c.Media.Encrypted = offer.Encrypted() && (answer.Encrypted() || answer == nil && c.Media.Path != "rtpengine")
		for _, m := range []*SDPMedia{offer, answer} {
			if m != nil && m.Direction != "sendrecv" {
				c.Media.Hold = true
			}
		}

		live.Summary.Calls++
		if c.State == "answered" {
			live.Summary.Answered++
		}
		if c.Media.Path == "rtpengine" {
			live.Summary.Relayed++
		}
		if c.Media.Encrypted {
			live.Summary.Encrypted++
		}
		live.Calls = append(live.Calls, c)
	}
	sort.Slice(live.Calls, func(i, j int) bool { return live.Calls[i].Init > live.Calls[j].Init })

	// subscribers
	for _, r := range src.subs {
		s := LiveSubscriber{Username: r.username, Number: r.number, DeviceType: r.deviceType,
			Devices: devices[r.username], InCall: inCall[r.username]}
		if s.Devices == nil {
			s.Devices = []LiveDevice{}
		}
		live.Summary.Subscribers++
		if len(s.Devices) > 0 {
			live.Summary.Registered++
			live.Summary.Devices += len(s.Devices)
		}
		live.Subscribers = append(live.Subscribers, s)
	}

	// trunks
	for _, r := range src.trunks {
		t := r.LiveTrunk
		n := trunkCalls[t.ID]
		t.CallsIn, t.CallsOut = n[0], n[1]
		t.Reg = "off"
		if r.register {
			t.Reg = "unknown"
			for _, reg := range src.regs {
				if reg.LUUID != r.authUsername || reg.RDomain != t.Domain {
					continue
				}
				switch {
				case reg.Flags&uacRegOnline != 0 && reg.TimerExpires > 0:
					t.Reg, t.RegExpires = "registered", reg.TimerExpires
				case reg.Flags&uacRegDisabled != 0:
					t.Reg = "disabled"
				case reg.Flags&uacRegOngoing != 0:
					t.Reg = "registering"
				default:
					t.Reg = "failed"
				}
			}
		}
		switch {
		case r.kaMode == "off":
			t.Keepalive = "off"
		case r.kaUp == nil:
			t.Keepalive = "unknown"
		case *r.kaUp:
			t.Keepalive = "up"
		default:
			t.Keepalive = "down"
		}
		switch {
		case !t.Enabled:
			t.Status = "disabled"
		case t.Keepalive == "down" || t.Reg == "failed" || t.Reg == "disabled":
			t.Status = "down"
		case t.Keepalive == "up" || t.Reg == "registered":
			t.Status = "up"
		default:
			t.Status = "unknown"
		}
		if t.Enabled {
			live.Summary.Trunks++
			if t.Status == "up" {
				live.Summary.TrunksUp++
			}
		}
		live.Trunks = append(live.Trunks, t)
	}
	return live
}

// ----- hub and HTTP -----

// liveHub polls while at least one browser listens and sends every snapshot
// to all of them
type liveHub struct {
	s       *server
	mu      sync.Mutex
	subs    map[chan []byte]struct{}
	last    []byte
	lastAt  time.Time
	running bool
}

func newLiveHub(s *server) *liveHub { return &liveHub{s: s, subs: map[chan []byte]struct{}{}} }

func (h *liveHub) subscribe() (chan []byte, func()) {
	ch := make(chan []byte, 1)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	if h.last != nil && time.Since(h.lastAt) < 2*liveInterval {
		ch <- h.last
	}
	if !h.running {
		h.running = true
		go h.run()
	}
	h.mu.Unlock()
	return ch, func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
}

func (h *liveHub) run() {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		live := h.s.liveSnapshot(ctx)
		cancel()
		data, err := json.Marshal(live)
		if err != nil {
			log.Printf("live: %v", err)
		}
		h.mu.Lock()
		if len(h.subs) == 0 {
			h.running = false
			h.mu.Unlock()
			return
		}
		if data != nil {
			h.last, h.lastAt = data, time.Now()
			for ch := range h.subs {
				// a slow browser only gets the newest snapshot
				select {
				case <-ch:
				default:
				}
				ch <- data
			}
		}
		h.mu.Unlock()
		time.Sleep(liveInterval)
	}
}

// getLive returns one snapshot
func (s *server) getLive(w http.ResponseWriter, r *http.Request) {
	ctx, cancel := context.WithTimeout(r.Context(), 5*time.Second)
	defer cancel()
	writeJSON(w, http.StatusOK, s.liveSnapshot(ctx))
}

// liveStream sends a snapshot every liveInterval as Server-Sent Events
func (s *server) liveStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, fmt.Errorf("streaming not supported"))
		return
	}
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 3000\n\n")
	flusher.Flush()

	ch, unsubscribe := s.live.subscribe()
	defer unsubscribe()
	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case data := <-ch:
			if _, err := fmt.Fprintf(w, "data: %s\n\n", data); err != nil {
				return
			}
			flusher.Flush()
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}
