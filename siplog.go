package main

import (
	"bytes"
	"encoding/binary"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"net"
	"net/http"
	"regexp"
	"sort"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SIP message log: kamailio mirrors every SIP message it receives or sends as
// HEPv3 over UDP (siptrace, trace_mode 1). The last siplogMaxAge of messages
// are kept in memory and streamed to the "Logging" page as Server-Sent Events.

const (
	siplogMaxAge   = 10 * time.Minute
	siplogMaxBytes = 64 << 20 // raw bytes of all messages
	siplogMaxCount = 50000
	siplogBatch    = 250 * time.Millisecond // new messages are sent at most this often
)

// sipMsg is the summary of one message shown in the list
type sipMsg struct {
	ID     uint64 `json:"id"`
	TS     int64  `json:"ts"`  // unix µs, from HEP
	Dir    string `json:"dir"` // in (received by kamailio), out (sent)
	Proto  string `json:"proto"`
	Src    string `json:"src"`
	Dst    string `json:"dst"`
	Line   string `json:"line"`             // start line
	Method string `json:"method,omitempty"` // of the request, or of the CSeq of a reply
	Status int    `json:"status,omitempty"` // of a reply
	CSeq   string `json:"cseq,omitempty"`
	CallID string `json:"callId,omitempty"`
	From   string `json:"from,omitempty"`
	To     string `json:"to,omitempty"`
	Size   int    `json:"size"`

	raw  string
	recv time.Time // arrival at admin, for the age limit
}

// sipMsgFull is a message with its raw text, for the overlay
type sipMsgFull struct {
	*sipMsg
	Raw string `json:"raw"`
}

// ----- HEPv3 -----

// hepPacket holds the chunks of a HEPv3 packet used here
type hepPacket struct {
	ipProto      uint8 // 17 UDP, 6 TCP, 132 SCTP
	src, dst     net.IP
	sport, dport uint16
	tsSec        uint32
	tsUsec       uint32
	protoType    uint8 // 1 = SIP
	payload      []byte
}

// parseHEP3 decodes a HEPv3 packet: "HEP3", total length (uint16), then chunks
// of vendor id (uint16), type id (uint16), length (uint16, incl. this header)
func parseHEP3(b []byte) (*hepPacket, error) {
	if len(b) < 6 || string(b[:4]) != "HEP3" {
		return nil, errors.New("no HEP3 packet")
	}
	total := int(binary.BigEndian.Uint16(b[4:6]))
	if total < 6 || total > len(b) {
		return nil, fmt.Errorf("HEP3 length %d, packet %d bytes", total, len(b))
	}
	p := &hepPacket{}
	for off := 6; off < total; {
		if off+6 > total {
			return nil, errors.New("truncated HEP3 chunk header")
		}
		vendor := binary.BigEndian.Uint16(b[off:])
		typ := binary.BigEndian.Uint16(b[off+2:])
		n := int(binary.BigEndian.Uint16(b[off+4:]))
		if n < 6 || off+n > total {
			return nil, fmt.Errorf("HEP3 chunk %#x: bad length %d", typ, n)
		}
		v := b[off+6 : off+n]
		off += n
		if vendor != 0 {
			continue
		}
		switch typ {
		case 0x02:
			if len(v) == 1 {
				p.ipProto = v[0]
			}
		case 0x03, 0x05:
			if len(v) == 4 || len(v) == 16 {
				p.src = net.IP(bytes.Clone(v))
			}
		case 0x04, 0x06:
			if len(v) == 4 || len(v) == 16 {
				p.dst = net.IP(bytes.Clone(v))
			}
		case 0x07:
			if len(v) == 2 {
				p.sport = binary.BigEndian.Uint16(v)
			}
		case 0x08:
			if len(v) == 2 {
				p.dport = binary.BigEndian.Uint16(v)
			}
		case 0x09:
			if len(v) == 4 {
				p.tsSec = binary.BigEndian.Uint32(v)
			}
		case 0x0a:
			if len(v) == 4 {
				p.tsUsec = binary.BigEndian.Uint32(v)
			}
		case 0x0b:
			if len(v) == 1 {
				p.protoType = v[0]
			}
		case 0x0f:
			p.payload = v
		}
	}
	if p.payload == nil {
		return nil, errors.New("HEP3 packet without payload")
	}
	return p, nil
}

// ----- sockets of kamailio: direction and transport -----

type kamSocket struct {
	proto     string // udp, tcp, tls, sctp
	ip        net.IP
	port      int
	advertise string // host:port, empty if none
}

// kamSockets knows the listen sockets of kamailio (RPC corex.list_sockets)
// and the addresses of this host (admin and kamailio share the host network)
type kamSockets struct {
	mu    sync.RWMutex
	socks []kamSocket
	local map[string]bool
	ok    bool // socks came from kamailio
}

// defaultKamSockets are assumed until kamailio answers: kamailio.cfg listens on
// 0.0.0.0, UDP and TCP on 5060, TLS on 5061
func defaultKamSockets() []kamSocket {
	wild := net.IPv4zero
	return []kamSocket{{"udp", wild, 5060, ""}, {"tcp", wild, 5060, ""}, {"tls", wild, 5061, ""}}
}

func newKamSockets() *kamSockets {
	return &kamSockets{socks: defaultKamSockets(), local: localAddrs()}
}

func localAddrs() map[string]bool {
	out := map[string]bool{}
	addrs, err := net.InterfaceAddrs()
	if err != nil {
		return out
	}
	for _, a := range addrs {
		if n, ok := a.(*net.IPNet); ok {
			out[n.IP.String()] = true
		}
	}
	return out
}

// parseListSockets reads the result of RPC corex.list_sockets: one struct per
// socket, with proto, addrlist {addr}, port and advertise (proto:host:port or "-")
func parseListSockets(raw json.RawMessage) ([]kamSocket, error) {
	type sock struct {
		Proto     string          `json:"proto"`
		Name      string          `json:"name"`
		AddrList  json.RawMessage `json:"addrlist"`
		Port      any             `json:"port"`
		Advertise string          `json:"advertise"`
	}
	var list []sock
	if err := json.Unmarshal(raw, &list); err != nil {
		var one sock
		if err2 := json.Unmarshal(raw, &one); err2 != nil {
			return nil, err
		}
		list = []sock{one}
	}
	var out []kamSocket
	for _, s := range list {
		port, _ := strconv.Atoi(fmt.Sprint(s.Port))
		if s.Proto == "" || port == 0 {
			continue
		}
		var addrs []string
		var al struct {
			Addr any `json:"addr"`
		}
		if json.Unmarshal(s.AddrList, &al) == nil {
			switch a := al.Addr.(type) {
			case string:
				addrs = append(addrs, a)
			case []any:
				for _, x := range a {
					addrs = append(addrs, fmt.Sprint(x))
				}
			}
		}
		if len(addrs) == 0 {
			addrs = []string{s.Name}
		}
		adv := ""
		if s.Advertise != "" && s.Advertise != "-" {
			// proto:host:port, IPv6 hosts in brackets
			if _, hp, ok := strings.Cut(s.Advertise, ":"); ok {
				adv = hp
			}
		}
		for _, a := range addrs {
			ip := net.ParseIP(strings.Trim(a, "[]"))
			if ip == nil {
				continue
			}
			out = append(out, kamSocket{proto: strings.ToLower(s.Proto), ip: ip, port: port, advertise: adv})
		}
	}
	if len(out) == 0 {
		return nil, errors.New("corex.list_sockets: no sockets")
	}
	return out, nil
}

// refresh reads the sockets of kamailio, every 15 seconds until it answered,
// then every 5 minutes (a restart may change them)
func (k *kamSockets) refresh(kam *Kamailio) {
	for {
		ok := false
		raw, err := kam.rpc("corex.list_sockets", nil)
		if err == nil {
			var socks []kamSocket
			if socks, err = parseListSockets(raw); err == nil {
				k.mu.Lock()
				k.socks, k.local, k.ok = socks, localAddrs(), true
				k.mu.Unlock()
				ok = true
			}
		}
		if !ok {
			k.mu.RLock()
			wasOK := k.ok
			k.mu.RUnlock()
			if wasOK {
				log.Printf("siplog: %v (keeping the known sockets)", err)
			}
		}
		if ok {
			time.Sleep(5 * time.Minute)
		} else {
			time.Sleep(15 * time.Second)
		}
	}
}

// find returns the socket of kamailio with this address, nil if it is none
func (k *kamSockets) find(ip net.IP, port int) *kamSocket {
	if ip == nil {
		return nil
	}
	k.mu.RLock()
	defer k.mu.RUnlock()
	var match *kamSocket
	for i := range k.socks {
		s := &k.socks[i]
		if s.port != port {
			continue
		}
		switch {
		case s.ip.Equal(ip):
			return s
		case s.ip.IsUnspecified() && (ip.IsUnspecified() || ip.IsLoopback() || k.local[ip.String()]):
			if match == nil {
				match = s
			}
		}
	}
	return match
}

// SRTP keys of SDES (RFC 4568): a=crypto:1 <suite> inline:<key||salt>|<lifetime>|<MKI>,
// several keys are separated by ";"
var (
	cryptoLine = regexp.MustCompile(`(?mi)^a=crypto:.*$`)
	inlineKey  = regexp.MustCompile(`(?i)(inline:)([^|;\s]+)`)
)

// hideSRTPKeys replaces the SRTP keys in a SIP message: the log is served
// without encryption or login. Length and padding stay visible, phones are
// picky about them.
func hideSRTPKeys(msg string) string {
	return cryptoLine.ReplaceAllStringFunc(msg, func(line string) string {
		return inlineKey.ReplaceAllStringFunc(line, func(m string) string {
			key := m[len("inline:"):]
			pad := "no padding"
			if n := len(key) - len(strings.TrimRight(key, "=")); n > 0 {
				pad = "padding " + strings.Repeat("=", n)
			}
			return fmt.Sprintf("%s[key hidden, %d chars, %s]", m[:len("inline:")], len(key), pad)
		})
	})
}

// message turns a HEP packet into a log entry
func (k *kamSockets) message(p *hepPacket, recv time.Time) *sipMsg {
	m := &sipMsg{Dir: "in", raw: hideSRTPKeys(string(p.payload)), Size: len(p.payload), recv: recv}
	if p.tsSec != 0 {
		m.TS = int64(p.tsSec)*1e6 + int64(p.tsUsec)
	} else {
		m.TS = recv.UnixMicro()
	}
	kam := k.find(p.src, int(p.sport))
	if kam != nil {
		m.Dir = "out"
	} else {
		kam = k.find(p.dst, int(p.dport))
	}
	m.Src = endpoint(p.src, p.sport, kam, m.Dir == "out")
	m.Dst = endpoint(p.dst, p.dport, kam, m.Dir == "in")
	switch p.ipProto {
	case 17:
		m.Proto = "UDP"
	case 6:
		m.Proto = "TCP"
	case 132:
		m.Proto = "SCTP"
	default:
		m.Proto = strconv.Itoa(int(p.ipProto))
	}
	if kam != nil && kam.proto == "tls" && m.Proto == "TCP" {
		m.Proto = "TLS"
	}
	m.Line, m.Method, m.Status, m.CSeq, m.CallID, m.From, m.To = parseSIPSummary(p.payload)
	return m
}

// endpoint formats ip:port; the wildcard address of a kamailio socket is shown
// as its advertised address
func endpoint(ip net.IP, port uint16, kam *kamSocket, isKam bool) string {
	if ip == nil {
		return "?"
	}
	if isKam && kam != nil && ip.IsUnspecified() && kam.advertise != "" {
		return kam.advertise
	}
	return net.JoinHostPort(ip.String(), strconv.Itoa(int(port)))
}

// parseSIPSummary reads the start line and a few headers of a SIP message
func parseSIPSummary(b []byte) (line, method string, status int, cseq, callID, from, to string) {
	head := b
	if i := bytes.Index(b, []byte("\r\n\r\n")); i >= 0 {
		head = b[:i]
	} else if i := bytes.Index(b, []byte("\n\n")); i >= 0 {
		head = b[:i]
	}
	lines := strings.Split(string(head), "\n")
	line = strings.TrimSpace(lines[0])
	if strings.HasPrefix(line, "SIP/2.0 ") {
		f := strings.Fields(line)
		if len(f) > 1 {
			status, _ = strconv.Atoi(f[1])
		}
	} else if f := strings.Fields(line); len(f) > 0 {
		method = f[0]
	}
	if line == "" && len(b) <= 4 {
		line = "keepalive (CRLF)"
	}
	party := func(v string) string {
		user, hp := uriParts(v)
		if user != "" {
			return user
		}
		return hp
	}
	for _, l := range lines[1:] {
		name, val, ok := strings.Cut(l, ":")
		if !ok {
			continue
		}
		val = strings.TrimSpace(val)
		switch strings.ToLower(strings.TrimSpace(name)) {
		case "call-id", "i":
			callID = val
		case "cseq":
			cseq = val
			if method == "" {
				if f := strings.Fields(val); len(f) > 1 {
					method = f[1]
				}
			}
		case "from", "f":
			from = party(val)
		case "to", "t":
			to = party(val)
		}
	}
	return
}

// ----- store -----

type sipLog struct {
	mu      sync.Mutex
	boot    string // differs per start of admin: ids of an older run are not continued
	msgs    []*sipMsg
	bytes   int
	seq     uint64
	subs    map[chan struct{}]struct{}
	maxAge  time.Duration
	maxSize int
	maxN    int
	now     func() time.Time
}

func newSipLog() *sipLog {
	return &sipLog{
		boot:    strconv.FormatInt(time.Now().UnixMilli(), 36),
		subs:    map[chan struct{}]struct{}{},
		maxAge:  siplogMaxAge,
		maxSize: siplogMaxBytes,
		maxN:    siplogMaxCount,
		now:     time.Now,
	}
}

// add stores a message, gives it the next id and wakes the streams
func (l *sipLog) add(m *sipMsg) {
	l.mu.Lock()
	l.seq++
	m.ID = l.seq
	l.msgs = append(l.msgs, m)
	l.bytes += len(m.raw)
	l.pruneLocked()
	for ch := range l.subs {
		select {
		case ch <- struct{}{}:
		default:
		}
	}
	l.mu.Unlock()
}

// pruneLocked drops messages older than maxAge and the oldest above the caps
func (l *sipLog) pruneLocked() {
	cut := l.now().Add(-l.maxAge)
	i := 0
	for i < len(l.msgs) && (l.msgs[i].recv.Before(cut) || len(l.msgs)-i > l.maxN || l.bytes > l.maxSize) {
		l.bytes -= len(l.msgs[i].raw)
		l.msgs[i] = nil
		i++
	}
	if i == 0 {
		return
	}
	l.msgs = l.msgs[i:]
	if cap(l.msgs) > 1024 && len(l.msgs) < cap(l.msgs)/4 {
		l.msgs = append([]*sipMsg(nil), l.msgs...)
	}
}

func (l *sipLog) prune() {
	l.mu.Lock()
	l.pruneLocked()
	l.mu.Unlock()
}

// get returns the message with this id, nil once it was dropped
func (l *sipLog) get(id uint64) *sipMsg {
	l.mu.Lock()
	defer l.mu.Unlock()
	i := sort.Search(len(l.msgs), func(i int) bool { return l.msgs[i].ID >= id })
	if i < len(l.msgs) && l.msgs[i].ID == id {
		return l.msgs[i]
	}
	return nil
}

// since returns the messages after id. full is true when messages after id
// were already dropped (or id is of an older run): then all messages are
// returned and the browser starts over.
func (l *sipLog) since(boot string, id uint64) (msgs []*sipMsg, full bool, last uint64) {
	l.mu.Lock()
	defer l.mu.Unlock()
	l.pruneLocked()
	last = l.seq
	if boot != l.boot || id > l.seq || (len(l.msgs) > 0 && l.msgs[0].ID > id+1) {
		return append([]*sipMsg{}, l.msgs...), true, last
	}
	i := sort.Search(len(l.msgs), func(i int) bool { return l.msgs[i].ID > id })
	return append([]*sipMsg{}, l.msgs[i:]...), false, last
}

func (l *sipLog) subscribe() (chan struct{}, func()) {
	ch := make(chan struct{}, 1)
	l.mu.Lock()
	l.subs[ch] = struct{}{}
	l.mu.Unlock()
	return ch, func() {
		l.mu.Lock()
		delete(l.subs, ch)
		l.mu.Unlock()
	}
}

// eventID is the SSE id of the last message sent: <boot>-<id>
func (l *sipLog) eventID(id uint64) string { return l.boot + "-" + strconv.FormatUint(id, 10) }

func parseEventID(s string) (boot string, id uint64, ok bool) {
	b, n, found := strings.Cut(s, "-")
	if !found {
		return "", 0, false
	}
	id, err := strconv.ParseUint(n, 10, 64)
	return b, id, err == nil
}

// listen receives the HEP packets of kamailio, retried while the address is busy
func (l *sipLog) listen(addr string, socks *kamSockets) {
	go func() {
		for range time.Tick(10 * time.Second) {
			l.prune()
		}
	}()
	for {
		pc, err := net.ListenPacket("udp", addr)
		if err != nil {
			log.Printf("siplog: %v (retry in 10s)", err)
			time.Sleep(10 * time.Second)
			continue
		}
		log.Printf("siplog: HEP on udp %s", addr)
		buf := make([]byte, 65536)
		bad := 0
		for {
			n, _, err := pc.ReadFrom(buf)
			if err != nil {
				log.Printf("siplog: %v", err)
				break
			}
			p, err := parseHEP3(buf[:n])
			if err != nil || (p.protoType != 0 && p.protoType != 1) {
				if err != nil && bad < 10 {
					bad++
					log.Printf("siplog: %v", err)
				}
				continue
			}
			l.add(socks.message(p, time.Now()))
		}
		pc.Close()
		time.Sleep(time.Second)
	}
}

// ----- HTTP -----

// siplogStream sends the cached messages as event "backlog", then the new ones
// as event "msgs" (both {"msgs": [...], "now": unix ms, "maxAge": s,
// "listening": bool}), at most every siplogBatch. A browser
// that reconnects with Last-Event-ID only gets what it missed.
func (s *server) siplogStream(w http.ResponseWriter, r *http.Request) {
	flusher, ok := w.(http.Flusher)
	if !ok {
		writeErr(w, http.StatusInternalServerError, fmt.Errorf("streaming not supported"))
		return
	}
	l := s.siplog
	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("X-Accel-Buffering", "no")
	w.WriteHeader(http.StatusOK)
	fmt.Fprint(w, "retry: 3000\n\n")

	ch, unsubscribe := l.subscribe()
	defer unsubscribe()

	boot, last, resume := parseEventID(r.Header.Get("Last-Event-ID"))
	send := func(first bool) bool {
		msgs, full, seq := l.since(boot, last)
		boot, last = l.boot, seq
		if !first && !full && len(msgs) == 0 {
			return true
		}
		ev := "msgs"
		if full || first && !resume {
			ev = "backlog"
		}
		data, err := json.Marshal(map[string]any{"msgs": msgs, "now": l.now().UnixMilli(),
			"maxAge": int(l.maxAge / time.Second), "listening": s.siplogAddr != ""})
		if err != nil {
			return false
		}
		if _, err := fmt.Fprintf(w, "event: %s\nid: %s\ndata: %s\n\n", ev, l.eventID(seq), data); err != nil {
			return false
		}
		flusher.Flush()
		return true
	}
	if !resume {
		boot = ""
	}
	if !send(true) {
		return
	}

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()
	for {
		select {
		case <-r.Context().Done():
			return
		case <-ch:
			// collect a burst into one event
			select {
			case <-r.Context().Done():
				return
			case <-time.After(siplogBatch):
			}
			if !send(false) {
				return
			}
		case <-heartbeat.C:
			if _, err := fmt.Fprint(w, ": keepalive\n\n"); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

// getSipMsg returns one message with its raw text
func (s *server) getSipMsg(w http.ResponseWriter, r *http.Request) {
	id, err := strconv.ParseUint(r.PathValue("id"), 10, 64)
	if err != nil {
		writeErr(w, http.StatusBadRequest, errors.New("bad message id"))
		return
	}
	m := s.siplog.get(id)
	if m == nil {
		writeErr(w, http.StatusNotFound, errors.New("message no longer cached"))
		return
	}
	writeJSON(w, http.StatusOK, sipMsgFull{m, m.raw})
}
