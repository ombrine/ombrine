package signal

import (
	"embed"
	"encoding/json"
	"errors"
	"io"
	"io/fs"
	"net/http"
	"os"
	"path/filepath"
	"regexp"
	"sort"
	"sync"
	"time"

	"golang.org/x/net/websocket"
)

//go:embed pages/*
var pagesFS embed.FS

// Limits bounds the server. Zero fields take DefaultLimits values.
type Limits struct {
	MaxMessageBytes   int // one WebSocket message (256 KiB)
	MaxPeersPerRoom   int // 16
	MaxRooms          int // 256
	MaxQueued         int // messages queued per client before it is dropped (256)
	MaxReportBytes    int // one report (256 KiB)
	MaxReportsPerRoom int // 32
	MaxCorpusBytes    int // one SDP (1 MiB)
}

// DefaultLimits returns the production limits.
func DefaultLimits() Limits {
	return Limits{
		MaxMessageBytes:   256 << 10,
		MaxPeersPerRoom:   16,
		MaxRooms:          256,
		MaxQueued:         256,
		MaxReportBytes:    256 << 10,
		MaxReportsPerRoom: 32,
		MaxCorpusBytes:    1 << 20,
	}
}

func (l Limits) withDefaults() Limits {
	d := DefaultLimits()
	set := func(v *int, dv int) {
		if *v <= 0 {
			*v = dv
		}
	}
	set(&l.MaxMessageBytes, d.MaxMessageBytes)
	set(&l.MaxPeersPerRoom, d.MaxPeersPerRoom)
	set(&l.MaxRooms, d.MaxRooms)
	set(&l.MaxQueued, d.MaxQueued)
	set(&l.MaxReportBytes, d.MaxReportBytes)
	set(&l.MaxReportsPerRoom, d.MaxReportsPerRoom)
	set(&l.MaxCorpusBytes, d.MaxCorpusBytes)
	return l
}

// Config configures a Server.
type Config struct {
	Limits Limits
	// CorpusDir enables POST /corpus: SDPs are written there (scrubbed by
	// ScrubSDP). Empty disables the endpoint.
	CorpusDir string
	// Logf receives diagnostics; nil discards them.
	Logf func(format string, args ...any)
}

// Server is the room relay. Create with New; serve Handler().
type Server struct {
	cfg Config
	lim Limits

	mu      sync.Mutex
	rooms   map[string]*room
	reports map[string]map[string]json.RawMessage
	corpus  sync.Mutex
}

type room struct {
	peers map[string]*client
}

type client struct {
	id   string
	room string
	out  chan []byte
	done chan struct{}
	once sync.Once
	ws   *websocket.Conn
}

func (c *client) close() {
	c.once.Do(func() {
		close(c.done)
		if c.ws != nil {
			c.ws.Close()
		}
	})
}

// New returns a server.
func New(cfg Config) *Server {
	return &Server{
		cfg:     cfg,
		lim:     cfg.Limits.withDefaults(),
		rooms:   map[string]*room{},
		reports: map[string]map[string]json.RawMessage{},
	}
}

func (s *Server) logf(format string, args ...any) {
	if s.cfg.Logf != nil {
		s.cfg.Logf(format, args...)
	}
}

var idRE = regexp.MustCompile(`^[A-Za-z0-9_-]{1,64}$`)
var nameRE = regexp.MustCompile(`^[a-z0-9_-]{1,128}$`)

// Handler returns the HTTP handler: pages, /ws, /report, /corpus.
func (s *Server) Handler() http.Handler {
	mux := http.NewServeMux()
	sub, _ := fs.Sub(pagesFS, "pages")
	files := http.FileServer(http.FS(sub))
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Cache-Control", "no-store")
		if r.URL.Path == "/" {
			w.Header().Set("Content-Type", "text/html; charset=utf-8")
			io.WriteString(w, `<!doctype html><title>rtc test pages</title><ul><li><a href="loopback.html">loopback.html</a><li><a href="call.html">call.html</a><li><a href="capture.html">capture.html</a></ul>`)
			return
		}
		files.ServeHTTP(w, r)
	})
	mux.HandleFunc("/ws", s.serveWS)
	mux.HandleFunc("/report", s.serveReport)
	mux.HandleFunc("/corpus", s.serveCorpus)
	return mux
}

// Rooms returns the number of rooms and peers (tests).
func (s *Server) Rooms() (rooms, peers int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	for _, r := range s.rooms {
		rooms++
		peers += len(r.peers)
	}
	return
}

// reserve adds a client to its room or explains why not.
func (s *Server) reserve(c *client) (int, string) {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rooms[c.room]
	if r == nil {
		if len(s.rooms) >= s.lim.MaxRooms {
			return http.StatusServiceUnavailable, "too many rooms"
		}
		r = &room{peers: map[string]*client{}}
		s.rooms[c.room] = r
	}
	if r.peers[c.id] != nil {
		return http.StatusConflict, "peer id in use"
	}
	if len(r.peers) >= s.lim.MaxPeersPerRoom {
		return http.StatusServiceUnavailable, "room full"
	}
	r.peers[c.id] = c
	return 0, ""
}

func (s *Server) unreserve(c *client) []*client {
	s.mu.Lock()
	defer s.mu.Unlock()
	r := s.rooms[c.room]
	if r == nil || r.peers[c.id] != c {
		return nil
	}
	delete(r.peers, c.id)
	if len(r.peers) == 0 {
		delete(s.rooms, c.room)
		return nil
	}
	others := make([]*client, 0, len(r.peers))
	for _, o := range r.peers {
		others = append(others, o)
	}
	return others
}

// enqueue queues msg for c; a client that cannot keep up is dropped.
func (s *Server) enqueue(c *client, msg []byte) {
	select {
	case <-c.done:
	case c.out <- msg:
	default:
		s.logf("signal: dropping slow peer %s/%s", c.room, c.id)
		c.close()
	}
}

type wireMsg struct {
	To   string          `json:"to,omitempty"`
	From string          `json:"from,omitempty"`
	Self string          `json:"self,omitempty"`
	Type string          `json:"type"`
	Data json.RawMessage `json:"data,omitempty"`
}

func mustJSON(v any) []byte {
	b, err := json.Marshal(v)
	if err != nil {
		panic(err) // only server-built values are marshalled here
	}
	return b
}

func (s *Server) serveWS(w http.ResponseWriter, r *http.Request) {
	q := r.URL.Query()
	c := &client{id: q.Get("peer"), room: q.Get("room"), done: make(chan struct{})}
	if !idRE.MatchString(c.id) || !idRE.MatchString(c.room) {
		http.Error(w, "room and peer must match [A-Za-z0-9_-]{1,64}", http.StatusBadRequest)
		return
	}
	c.out = make(chan []byte, s.lim.MaxQueued)
	if code, why := s.reserve(c); code != 0 {
		http.Error(w, why, code)
		return
	}
	ws := websocket.Server{
		// Test pages come from this server or from file:// copies; any
		// origin is accepted (the server only ever runs on test hosts).
		Handshake: func(*websocket.Config, *http.Request) error { return nil },
		Handler:   func(conn *websocket.Conn) { s.run(c, conn) },
	}
	ws.ServeHTTP(w, r)
	// If the upgrade failed run never ran; release the slot either way.
	c.close()
	s.leave(c)
}

func (s *Server) leave(c *client) {
	for _, o := range s.unreserve(c) {
		s.enqueue(o, mustJSON(wireMsg{Type: "leave", From: c.id}))
	}
}

func (s *Server) run(c *client, conn *websocket.Conn) {
	conn.MaxPayloadBytes = s.lim.MaxMessageBytes
	c.ws = conn
	defer c.close()

	// Writer.
	writerDone := make(chan struct{})
	go func() {
		defer close(writerDone)
		for {
			select {
			case <-c.done:
				return
			case m := <-c.out:
				conn.SetWriteDeadline(time.Now().Add(10 * time.Second))
				if err := websocket.Message.Send(conn, string(m)); err != nil {
					c.close()
					return
				}
			}
		}
	}()

	// Greeting and join notices.
	s.mu.Lock()
	var ids []string
	var others []*client
	if rm := s.rooms[c.room]; rm != nil {
		for id, o := range rm.peers {
			if o != c {
				ids = append(ids, id)
				others = append(others, o)
			}
		}
	}
	s.mu.Unlock()
	sort.Strings(ids)
	if ids == nil {
		ids = []string{}
	}
	s.enqueue(c, mustJSON(wireMsg{Type: "peers", Self: c.id, Data: mustJSON(ids)}))
	for _, o := range others {
		s.enqueue(o, mustJSON(wireMsg{Type: "join", From: c.id}))
	}

	for {
		var raw []byte
		err := websocket.Message.Receive(conn, &raw)
		if err != nil {
			if errors.Is(err, websocket.ErrFrameTooLarge) {
				s.logf("signal: oversized message from %s/%s", c.room, c.id)
			}
			break
		}
		var m wireMsg
		if json.Unmarshal(raw, &m) != nil || m.Type == "" || len(m.Type) > 64 {
			s.enqueue(c, mustJSON(wireMsg{Type: "error", Data: mustJSON("malformed message")}))
			continue
		}
		m.From, m.Self = c.id, ""
		out := mustJSON(m)
		s.mu.Lock()
		var dst []*client
		if rm := s.rooms[c.room]; rm != nil {
			if m.To != "" {
				if o := rm.peers[m.To]; o != nil && o != c {
					dst = append(dst, o)
				}
			} else {
				for _, o := range rm.peers {
					if o != c {
						dst = append(dst, o)
					}
				}
			}
		}
		s.mu.Unlock()
		if m.To != "" && len(dst) == 0 {
			s.enqueue(c, mustJSON(wireMsg{Type: "error", Data: mustJSON("no such peer: " + m.To)}))
		}
		for _, o := range dst {
			s.enqueue(o, out)
		}
	}
	c.close()
	<-writerDone
}

func (s *Server) serveReport(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Access-Control-Allow-Origin", "*")
	q := r.URL.Query()
	rm := q.Get("room")
	if !idRE.MatchString(rm) {
		http.Error(w, "bad room", http.StatusBadRequest)
		return
	}
	switch r.Method {
	case http.MethodGet:
		s.mu.Lock()
		out := map[string]json.RawMessage{}
		for k, v := range s.reports[rm] {
			out[k] = v
		}
		s.mu.Unlock()
		w.Header().Set("Content-Type", "application/json")
		w.Write(mustJSON(out))
	case http.MethodPost:
		peer := q.Get("peer")
		if !idRE.MatchString(peer) {
			http.Error(w, "bad peer", http.StatusBadRequest)
			return
		}
		body, err := io.ReadAll(io.LimitReader(r.Body, int64(s.lim.MaxReportBytes)+1))
		if err != nil || len(body) > s.lim.MaxReportBytes {
			http.Error(w, "report too large", http.StatusRequestEntityTooLarge)
			return
		}
		if !json.Valid(body) {
			http.Error(w, "report is not JSON", http.StatusBadRequest)
			return
		}
		s.mu.Lock()
		defer s.mu.Unlock()
		m := s.reports[rm]
		if m == nil {
			if len(s.reports) >= s.lim.MaxRooms {
				http.Error(w, "too many report rooms", http.StatusServiceUnavailable)
				return
			}
			m = map[string]json.RawMessage{}
			s.reports[rm] = m
		}
		if _, ok := m[peer]; !ok && len(m) >= s.lim.MaxReportsPerRoom {
			http.Error(w, "too many reports in room", http.StatusServiceUnavailable)
			return
		}
		m[peer] = body
		w.WriteHeader(http.StatusNoContent)
	default:
		http.Error(w, "GET or POST", http.StatusMethodNotAllowed)
	}
}

func (s *Server) serveCorpus(w http.ResponseWriter, r *http.Request) {
	if s.cfg.CorpusDir == "" {
		http.Error(w, "corpus capture disabled", http.StatusNotFound)
		return
	}
	if r.Method != http.MethodPost {
		http.Error(w, "POST", http.StatusMethodNotAllowed)
		return
	}
	name := r.URL.Query().Get("name")
	if !nameRE.MatchString(name) {
		http.Error(w, "name must match [a-z0-9_-]{1,128}", http.StatusBadRequest)
		return
	}
	body, err := io.ReadAll(io.LimitReader(r.Body, int64(s.lim.MaxCorpusBytes)+1))
	if err != nil || len(body) > s.lim.MaxCorpusBytes {
		http.Error(w, "too large", http.StatusRequestEntityTooLarge)
		return
	}
	s.corpus.Lock()
	defer s.corpus.Unlock()
	path := filepath.Join(s.cfg.CorpusDir, name+".sdp")
	if err := os.WriteFile(path, []byte(ScrubSDP(string(body))), 0o644); err != nil {
		http.Error(w, err.Error(), http.StatusInternalServerError)
		return
	}
	s.logf("signal: wrote %s (%d bytes)", path, len(body))
	w.WriteHeader(http.StatusNoContent)
}
