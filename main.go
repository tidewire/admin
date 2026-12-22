// admin: web UI to edit the kamailio configuration tables and to
// reload / restart kamailio. No authentication, meant for lab use.
package main

import (
	"context"
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"io/fs"
	"log"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"sync/atomic"
	"time"

	"github.com/jackc/pgx/v5/pgxpool"
)

//go:embed web
var webFS embed.FS

const usage = `usage: admin              serve the web UI
       admin healthcheck  GET /healthz of the running admin, exit 0 if healthy
       admin -h           this help

environment:
  ADMIN_LISTEN         listen address (default 0.0.0.0:8080)
  DBURL                postgres://user:password@host:port/db (required)
  KAMAILIO_RPC_SOCKET  jsonrpcs socket of kamailio (default /var/run/kamailio/kamailio_rpc.sock)
  KAMAILIO_TLS_PEM     TLS certificate file for kamailio (default /tls/kamailio.pem),
                       openssl.cnf (setting tls_pqc) is written next to it
  KAMAILIO_CONTAINER   container restarted through the docker API (default kamailio)
  DOCKER_SOCKET        docker API socket, optional (default /var/run/docker.sock)
  RTPENGINE_NG         ng control address of rtpengine for the media counters of
                       the live dashboard, empty = off (default 127.0.0.1:22222)
  SIPLOG_HEP           UDP address for the HEPv3 mirror of kamailio (siptrace), the
                       SIP messages of the "Logging" page, empty = off
                       (default 127.0.0.1:9060)
`

func env(key, def string) string {
	if v := os.Getenv(key); v != "" {
		return v
	}
	return def
}

type server struct {
	db      *DB
	kam     *Kamailio
	tls     *TLSCert
	pending *Pending
	rtp     *RTPEngine
	live    *liveHub
	siplog  *sipLog
	// HEP listen address of the SIP message log, empty = off
	siplogAddr string
	ready      atomic.Bool  // database reachable and TLS certificate written once
	setup      atomic.Value // string: last error of the startup, until ready
}

func writeJSON(w http.ResponseWriter, status int, v any) {
	w.Header().Set("Content-Type", "application/json")
	w.WriteHeader(status)
	json.NewEncoder(w).Encode(v)
}

func writeErr(w http.ResponseWriter, status int, err error) {
	writeJSON(w, status, map[string]string{"error": err.Error()})
}

func (s *server) lookupTable(w http.ResponseWriter, r *http.Request, name string) *Table {
	t, err := s.db.table(r.Context(), name)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return nil
	}
	if t == nil {
		writeErr(w, http.StatusNotFound, errors.New("unknown table "+name))
		return nil
	}
	return t
}

func (s *server) listTables(w http.ResponseWriter, r *http.Request) {
	names, err := s.db.tableNames(r.Context())
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, names)
}

func (s *server) getTable(w http.ResponseWriter, r *http.Request) {
	t := s.lookupTable(w, r, r.PathValue("table"))
	if t == nil {
		return
	}
	rows, err := s.db.rows(r.Context(), t)
	if err != nil {
		writeErr(w, http.StatusInternalServerError, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"table": t, "rows": rows})
}

func (s *server) saveTable(w http.ResponseWriter, r *http.Request) {
	t := s.lookupTable(w, r, r.PathValue("table"))
	if t == nil {
		return
	}
	var ch Changes
	if err := json.NewDecoder(r.Body).Decode(&ch); err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	var before map[string]string
	if t.Name == "settings" {
		before = s.settingSnapshot(r.Context())
	}
	if err := s.db.save(r.Context(), t, &ch); err != nil {
		writeErr(w, http.StatusUnprocessableEntity, err)
		return
	}
	log.Printf("table %s saved: %d inserts, %d updates, %d deletes", t.Name, len(ch.Inserts), len(ch.Updates), len(ch.Deletes))
	if t.Name == "trunks" {
		// keepalives of the trunks: kamailio reads view keepalive_trunks into htable katrunk
		if _, err := s.kam.rpc("htable.reload", []any{"katrunk"}); err != nil {
			log.Printf("htable.reload katrunk: %v", err)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "warning": "trunk keepalives not reloaded (htable.reload katrunk): " + err.Error()})
			return
		}
	}
	if t.Name == "settings" {
		// recreate a deleted certificate, write a changed one for kamailio
		_, tlsErr := s.tls.ensure(r.Context())
		if after := s.settingSnapshot(r.Context()); before != nil && after != nil {
			s.markChangedSettings(before, after)
		}
		if tlsErr != nil {
			log.Printf("TLS certificate: %v", tlsErr)
			writeJSON(w, http.StatusOK, map[string]any{"ok": true, "warning": "TLS certificate: " + tlsErr.Error()})
			return
		}
	}
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *server) getOptions(w http.ResponseWriter, r *http.Request) {
	t := s.lookupTable(w, r, r.PathValue("table"))
	if t == nil {
		return
	}
	opts, err := s.db.options(r.Context(), t, r.PathValue("column"))
	if err != nil {
		writeErr(w, http.StatusBadRequest, err)
		return
	}
	writeJSON(w, http.StatusOK, opts)
}

func (s *server) rpc(w http.ResponseWriter, r *http.Request) {
	var body struct {
		Method string `json:"method"`
		Params []any  `json:"params"`
	}
	if err := json.NewDecoder(r.Body).Decode(&body); err != nil || body.Method == "" {
		writeErr(w, http.StatusBadRequest, errors.New("method required"))
		return
	}
	res, err := s.kam.rpc(body.Method, body.Params)
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	writeJSON(w, http.StatusOK, map[string]any{"result": res})
}

func (s *server) reload(w http.ResponseWriter, r *http.Request) {
	at := time.Now()
	if _, err := s.kam.rpc("uac.reg_reload", nil); err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	log.Print("uac registrations reloaded")
	s.pending.done(applyReload, at)
	writeJSON(w, http.StatusOK, map[string]bool{"ok": true})
}

func (s *server) restart(w http.ResponseWriter, r *http.Request) {
	how, err := s.kam.restart(r.Context())
	if err != nil {
		writeErr(w, http.StatusBadGateway, err)
		return
	}
	log.Printf("kamailio restarted (%s)", how)
	writeJSON(w, http.StatusOK, map[string]string{"method": how})
}

// status collects container state and RPC information, errors are reported per source
func (s *server) status(w http.ResponseWriter, r *http.Request) {
	out := map[string]any{}
	if s.kam.hasDocker() {
		if st, err := s.kam.containerState(r.Context()); err != nil {
			out["containerError"] = err.Error()
		} else {
			out["container"] = st
		}
	}
	if v, err := s.kam.rpc("core.uptime", nil); err != nil {
		out["rpcError"] = err.Error()
	} else {
		out["uptime"] = v
		var up struct {
			Uptime float64 `json:"uptime"`
		}
		if json.Unmarshal(v, &up) == nil {
			// changes before the start of kamailio are in use
			s.pending.started(time.Now().Add(-time.Duration(up.Uptime) * time.Second))
		}
		if v, err := s.kam.rpc("core.version", nil); err == nil {
			out["version"] = v
		}
		if v, err := s.kam.rpc("uac.reg_dump", nil); err == nil {
			out["registrations"] = v
		}
	}
	out["pending"] = s.pending.list()
	writeJSON(w, http.StatusOK, out)
}

// healthz reports whether admin is ready: the database is reachable and the
// TLS certificate of kamailio is written. Kamailio waits for this state.
func (s *server) healthz(w http.ResponseWriter, r *http.Request) {
	out := map[string]string{"db": "ok", "tls": "ok"}
	status := http.StatusOK
	if !s.ready.Load() {
		msg, _ := s.setup.Load().(string)
		out["db"], out["tls"] = "starting", "starting"
		if msg != "" {
			out["error"] = msg
		}
		writeJSON(w, http.StatusServiceUnavailable, out)
		return
	}
	ctx, cancel := context.WithTimeout(r.Context(), 2*time.Second)
	defer cancel()
	if err := s.db.pool.Ping(ctx); err != nil {
		out["db"], status = err.Error(), http.StatusServiceUnavailable
	}
	if _, err := os.Stat(s.tls.pemPath); err != nil {
		out["tls"], status = err.Error(), http.StatusServiceUnavailable
	}
	writeJSON(w, status, out)
}

// startup waits for the database and makes sure the TLS certificate exists,
// retried until it succeeds
func (s *server) startup() {
	for {
		ctx, cancel := context.WithTimeout(context.Background(), 10*time.Second)
		err := s.db.pool.Ping(ctx)
		if err == nil {
			var c *Certificate
			if c, err = s.tls.ensure(ctx); err == nil {
				log.Printf("ready, TLS certificate: %s", c)
			}
		}
		cancel()
		if err == nil {
			s.ready.Store(true)
			return
		}
		s.setup.Store(err.Error())
		log.Printf("not ready: %v (retry in 5s)", err)
		time.Sleep(5 * time.Second)
	}
}

// healthcheck is the docker HEALTHCHECK: GET /healthz of the running admin
func healthcheck(listen string) int {
	host, port, err := net.SplitHostPort(listen)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	if ip := net.ParseIP(host); host == "" || (ip != nil && ip.IsUnspecified()) {
		host = "127.0.0.1"
	}
	c := &http.Client{Timeout: 3 * time.Second}
	resp, err := c.Get("http://" + net.JoinHostPort(host, port) + "/healthz")
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		return 1
	}
	defer resp.Body.Close()
	var body map[string]string
	json.NewDecoder(resp.Body).Decode(&body)
	fmt.Println(resp.Status, body)
	if resp.StatusCode != http.StatusOK {
		return 1
	}
	return 0
}

func main() {
	listen := env("ADMIN_LISTEN", "0.0.0.0:8080")
	if len(os.Args) > 1 {
		switch os.Args[1] {
		case "healthcheck":
			os.Exit(healthcheck(listen))
		case "-h", "--help", "help":
			fmt.Print(usage)
			return
		default:
			fmt.Fprintf(os.Stderr, "unknown argument %q\n%s", os.Args[1], usage)
			os.Exit(2)
		}
	}
	dbURL := os.Getenv("DBURL")
	if dbURL == "" {
		log.Fatal("DBURL not set")
	}

	// connects lazily, an unreachable database is retried by startup()
	pool, err := pgxpool.New(context.Background(), dbURL)
	if err != nil {
		log.Fatal(err)
	}
	defer pool.Close()

	db := &DB{pool: pool}
	pemPath := env("KAMAILIO_TLS_PEM", "/tls/kamailio.pem")
	s := &server{
		db:      db,
		pending: newPending(),
		tls:     &TLSCert{db: db, pemPath: pemPath, confPath: filepath.Join(filepath.Dir(pemPath), "openssl.cnf")},
		kam: newKamailio(
			env("KAMAILIO_RPC_SOCKET", "/var/run/kamailio/kamailio_rpc.sock"),
			env("DOCKER_SOCKET", "/var/run/docker.sock"),
			env("KAMAILIO_CONTAINER", "kamailio")),
	}

	rtpAddr := "127.0.0.1:22222"
	if v, ok := os.LookupEnv("RTPENGINE_NG"); ok {
		rtpAddr = v
	}
	s.rtp = newRTPEngine(rtpAddr)
	s.live = newLiveHub(s)

	s.siplog = newSipLog()
	s.siplogAddr = "127.0.0.1:9060"
	if v, ok := os.LookupEnv("SIPLOG_HEP"); ok {
		s.siplogAddr = v
	}
	if s.siplogAddr != "" {
		socks := newKamSockets()
		go socks.refresh(s.kam)
		go s.siplog.listen(s.siplogAddr, socks)
	}

	// the files are only written when their setting changes: if that was after
	// the start of kamailio, it still uses the old ones
	if fi, err := os.Stat(s.tls.pemPath); err == nil {
		s.pending.mark(tlsSettingKey, fi.ModTime())
	}
	if fi, err := os.Stat(s.tls.confPath); err == nil {
		s.pending.mark(tlsPQCKey, fi.ModTime())
	}
	s.tls.written = func(at time.Time) { s.pending.mark(tlsSettingKey, at) }

	web, _ := fs.Sub(webFS, "web")
	mux := http.NewServeMux()
	// embedded files have no modification time: make browsers fetch them
	// again, so a new version is never mixed with cached old files
	static := http.FileServerFS(web)
	mux.HandleFunc("GET /", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-cache")
		static.ServeHTTP(w, r)
	})
	mux.HandleFunc("GET /healthz", s.healthz)
	mux.HandleFunc("GET /api/tables", s.listTables)
	mux.HandleFunc("GET /api/tables/{table}", s.getTable)
	mux.HandleFunc("POST /api/tables/{table}/save", s.saveTable)
	mux.HandleFunc("GET /api/settings", s.getSettings)
	mux.HandleFunc("POST /api/settings/{key}", s.setSetting)
	mux.HandleFunc("GET /api/options/{table}/{column}", s.getOptions)
	mux.HandleFunc("GET /api/kamailio/status", s.status)
	mux.HandleFunc("POST /api/kamailio/rpc", s.rpc)
	mux.HandleFunc("POST /api/kamailio/reload", s.reload)
	mux.HandleFunc("POST /api/kamailio/restart", s.restart)
	mux.HandleFunc("GET /api/live", s.getLive)
	mux.HandleFunc("GET /api/live/stream", s.liveStream)
	mux.HandleFunc("GET /api/siplog/stream", s.siplogStream)
	mux.HandleFunc("GET /api/siplog/{id}", s.getSipMsg)

	go s.startup()
	go s.regSync()

	log.Printf("admin listening on %s", listen)
	log.Fatal(http.ListenAndServe(listen, mux))
}
