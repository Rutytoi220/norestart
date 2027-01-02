package bus

import (
	"bytes"
	"context"
	"crypto/subtle"
	"encoding/json"
	"errors"
	"fmt"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"sync"
	"time"
)

// SchemaVersion is the wire protocol version emitted in every v1 event.
const SchemaVersion = 1

// DefaultMaxBodyBytes limits JSON bodies for POST /emit and POST /ack.
const DefaultMaxBodyBytes = 64 * 1024

// Standardized ACK status values for Protocol v1.
const (
	AckStatusOK              = "ok"
	AckStatusPartial         = "partial"
	AckStatusError           = "error"
	AckStatusRestartRequired = "restart_required"
)

// Event is the universal v1 payload emitted over HTTP/JSON + SSE to any connected app SDK.
type Event struct {
	SchemaVersion int             `json:"schema_version"`
	ID            uint64          `json:"id"`
	Revision      uint64          `json:"revision"`
	Type          string          `json:"type"`                // "change", "reload", "ping"
	App           string          `json:"app,omitempty"`       // app name filter
	Event         string          `json:"event,omitempty"`     // "create", "modify", "remove", "mixed", "manual"
	Paths         []string        `json:"paths,omitempty"`     // changed file paths
	Payload       json.RawMessage `json:"payload,omitempty"`   // optional typed JSON delta payload
	Timestamp     time.Time       `json:"timestamp"`
}

// Ack is sent by an SDK (or apply validator) back to norestart after handling an event.
type Ack struct {
	App     string `json:"app"`
	Applied bool   `json:"applied"`
	Status  string `json:"status,omitempty"` // "ok", "partial", "error", "restart_required"
	Message string `json:"message,omitempty"`
}

type subscriber struct {
	app     string
	ch      chan Event
	done    chan struct{}
	once    sync.Once
	dropped bool
}

func (sub *subscriber) closeDone() {
	sub.once.Do(func() {
		sub.dropped = true
		close(sub.done)
	})
}

// Server is a lightweight HTTP/JSON + SSE event bus supporting Unix domain sockets
// (default on Linux/macOS) and TCP loopback dual-mode.
type Server struct {
	addr              string
	socketPath        string
	enableTCP         bool
	token             string
	mu                sync.RWMutex
	subs              map[*subscriber]struct{}
	history           []Event
	acks              []Ack
	nextID            uint64
	revision          uint64
	maxHist           int
	maxBodyBytes      int64
	subBufSize        int
	heartbeatInterval time.Duration
	tcpSrv            *http.Server
	unixSrv           *http.Server
	onAck             func(Ack)
	onEmit            func(Event)
}

// New creates a TCP loopback Bus server (v0.2.0-compatible constructor).
func New(addr, token string) *Server {
	return &Server{
		addr:              addr,
		enableTCP:         addr != "",
		token:             token,
		subs:              make(map[*subscriber]struct{}),
		maxHist:           50,
		maxBodyBytes:      DefaultMaxBodyBytes,
		subBufSize:        32,
		heartbeatInterval: 15 * time.Second,
	}
}

// NewDual creates a Bus server supporting Unix domain socket and optional TCP loopback.
func NewDual(socketPath, tcpAddr, token string) *Server {
	s := New(tcpAddr, token)
	s.socketPath = socketPath
	s.enableTCP = tcpAddr != ""
	return s
}

// SetCallbacks installs optional hooks for acknowledgements and emitted events.
func (s *Server) SetCallbacks(onEmit func(Event), onAck func(Ack)) {
	s.onEmit = onEmit
	s.onAck = onAck
}

// Addr returns the bound TCP address ("" if TCP is disabled).
func (s *Server) Addr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.addr
}

// SocketPath returns the configured Unix socket path ("" if disabled).
func (s *Server) SocketPath() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.socketPath
}

// Start binds configured listeners (Unix socket and/or TCP loopback) and serves until ctx is cancelled.
func (s *Server) Start(ctx context.Context) error {
	if s.socketPath == "" && !s.enableTCP {
		return errors.New("bus has neither Unix socket nor TCP listener enabled")
	}

	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/events", s.handleEvents)
	mux.HandleFunc("/emit", s.handleEmit)
	mux.HandleFunc("/ack", s.handleAck)
	mux.HandleFunc("/history", s.handleHistory)

	var startedUnix bool
	var unixLn net.Listener

	if s.socketPath != "" {
		ln, err := listenUnix(s.socketPath)
		if err != nil {
			return err
		}
		unixLn = ln
		startedUnix = true
		s.unixSrv = &http.Server{Handler: s.securityMiddleware(true, mux)}
		go func() {
			_ = s.unixSrv.Serve(ln)
		}()
	}

	if s.enableTCP {
		ln, err := net.Listen("tcp", s.addr)
		if err != nil {
			if startedUnix {
				_ = s.unixSrv.Close()
				_ = os.Remove(s.socketPath)
			}
			return fmt.Errorf("listen %s: %w", s.addr, err)
		}
		s.mu.Lock()
		s.addr = ln.Addr().String()
		s.mu.Unlock()
		s.tcpSrv = &http.Server{Handler: s.securityMiddleware(false, mux)}
		go func() {
			_ = s.tcpSrv.Serve(ln)
		}()
	}

	sockToRemove := s.socketPath
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		if s.tcpSrv != nil {
			_ = s.tcpSrv.Shutdown(shutCtx)
		}
		if s.unixSrv != nil {
			_ = s.unixSrv.Shutdown(shutCtx)
		}
		if unixLn != nil && sockToRemove != "" {
			_ = os.Remove(sockToRemove)
		}
	}()
	return nil
}

// Publish assigns monotonic v1 ID/revision, records into history, and broadcasts non-blockingly.
// Slow subscribers whose bounded buffer is full are evicted rather than stalling the bus.
func (s *Server) Publish(ev Event) int {
	ev = sanitizeEvent(ev)
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	if ev.Type == "" {
		ev.Type = "change"
	}
	ev.SchemaVersion = SchemaVersion

	s.mu.Lock()
	s.nextID++
	s.revision++
	ev.ID = s.nextID
	ev.Revision = s.revision
	s.history = append(s.history, ev)
	if len(s.history) > s.maxHist {
		s.history = s.history[len(s.history)-s.maxHist:]
	}
	count := 0
	var toEvict []*subscriber
	for sub := range s.subs {
		if sub.app != "" && ev.App != "" && sub.app != ev.App {
			continue
		}
		select {
		case sub.ch <- ev:
			count++
		default:
			toEvict = append(toEvict, sub)
		}
	}
	for _, sub := range toEvict {
		delete(s.subs, sub)
		sub.closeDone()
	}
	s.mu.Unlock()
	return count
}

// RecordAck sanitizes, normalizes status, appends to history, and invokes onAck callback.
func (s *Server) RecordAck(ack Ack) Ack {
	ack.App = sanitizeLine(ack.App)
	ack.Message = sanitizeLine(ack.Message)
	status, applied := NormalizeAckStatus(ack.Status, ack.Applied)
	ack.Status = status
	ack.Applied = applied

	s.mu.Lock()
	s.acks = append(s.acks, ack)
	if len(s.acks) > s.maxHist {
		s.acks = s.acks[len(s.acks)-s.maxHist:]
	}
	cb := s.onAck
	s.mu.Unlock()

	if cb != nil {
		cb(ack)
	}
	return ack
}

// NormalizeAckStatus maps legacy bool applied or v1 status strings to canonical values.
func NormalizeAckStatus(status string, applied bool) (string, bool) {
	switch strings.ToLower(strings.TrimSpace(status)) {
	case AckStatusOK:
		return AckStatusOK, true
	case AckStatusPartial:
		return AckStatusPartial, false
	case AckStatusError:
		return AckStatusError, false
	case AckStatusRestartRequired:
		return AckStatusRestartRequired, false
	default:
		if applied {
			return AckStatusOK, true
		}
		return AckStatusError, false
	}
}

// SubscriberCount returns the number of currently connected SSE clients.
func (s *Server) SubscriberCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.subs)
}

func (s *Server) tokenMatches(candidate string) bool {
	if s.token == "" {
		return true
	}
	if len(candidate) != len(s.token) {
		return false
	}
	return subtle.ConstantTimeCompare([]byte(candidate), []byte(s.token)) == 1
}

func (s *Server) authorized(r *http.Request) bool {
	if s.token == "" {
		return true
	}
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(auth, "Bearer ") {
		if s.tokenMatches(strings.TrimPrefix(auth, "Bearer ")) {
			return true
		}
	}
	if tok := r.Header.Get("X-Norestart-Token"); tok != "" {
		if s.tokenMatches(tok) {
			return true
		}
	}
	// Fallback for native browser EventSource, which cannot send custom Authorization headers.
	if q := r.URL.Query().Get("token"); q != "" {
		return s.tokenMatches(q)
	}
	return false
}

// isLoopbackHost returns true only for loopback hostnames/IPs (with or without port).
func isLoopbackHost(hostport string) bool {
	host := hostport
	if h, _, err := net.SplitHostPort(hostport); err == nil {
		host = h
	}
	host = strings.Trim(strings.ToLower(host), "[]")
	if host == "localhost" {
		return true
	}
	ip := net.ParseIP(host)
	return ip != nil && ip.IsLoopback()
}

// isAllowedOrigin allows only requests with no Origin header (non-browser clients)
// or loopback origins (http/https on localhost, 127.0.0.1, [::1]).
func isAllowedOrigin(origin string) bool {
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	if u.Scheme != "http" && u.Scheme != "https" {
		return false
	}
	return isLoopbackHost(u.Host)
}

// securityMiddleware enforces Host (TCP only) and Origin checks explicitly based on listener type.
// It never inspects RemoteAddr, so Unix sockets with portless `Host: localhost` work cleanly.
func (s *Server) securityMiddleware(isUnix bool, next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if !isUnix {
			// Prevent DNS rebinding on TCP by rejecting non-loopback Host headers.
			if !isLoopbackHost(r.Host) {
				http.Error(w, "forbidden host", http.StatusForbidden)
				return
			}
		}

		// Never emit Access-Control-Allow-Origin: *.
		// Only reflect Origin back when it is a trusted loopback origin.
		origin := r.Header.Get("Origin")
		if origin != "" {
			if !isAllowedOrigin(origin) {
				http.Error(w, "forbidden origin", http.StatusForbidden)
				return
			}
			w.Header().Set("Access-Control-Allow-Origin", origin)
			w.Header().Set("Vary", "Origin")
			w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Norestart-Token")
			w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
			w.Header().Set("Access-Control-Max-Age", "7200")
		}

		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

// sanitizeLine strips CR, LF, and NUL bytes to prevent SSE frame/event injection.
func sanitizeLine(s string) string {
	return strings.NewReplacer("\r", "", "\n", "", "\x00", "").Replace(s)
}

func sanitizeEvent(ev Event) Event {
	ev.Type = sanitizeLine(ev.Type)
	ev.App = sanitizeLine(ev.App)
	ev.Event = sanitizeLine(ev.Event)
	if len(ev.Paths) > 0 {
		clean := make([]string, len(ev.Paths))
		for i, p := range ev.Paths {
			clean[i] = sanitizeLine(p)
		}
		ev.Paths = clean
	}
	if len(ev.Payload) > 0 {
		var compact bytes.Buffer
		if err := json.Compact(&compact, ev.Payload); err == nil {
			ev.Payload = json.RawMessage(compact.Bytes())
		} else {
			ev.Payload = nil
		}
	}
	return ev
}

func formatSSEData(ev Event) (string, error) {
	data, err := json.Marshal(sanitizeEvent(ev))
	if err != nil {
		return "", err
	}
	line := sanitizeLine(string(data))
	if ev.ID > 0 {
		return fmt.Sprintf("id: %d\ndata: %s\n\n", ev.ID, line), nil
	}
	return "data: " + line + "\n\n", nil
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	s.mu.RLock()
	subs := len(s.subs)
	rev := s.revision
	sock := s.socketPath
	tcp := s.enableTCP
	s.mu.RUnlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":             true,
		"schema_version": SchemaVersion,
		"subscribers":    subs,
		"revision":       rev,
		"socket":         sock,
		"tcp":            tcp,
	})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		// Per the WHATWG EventSource spec, a 204 response permanently stops reconnect loops
		// for native EventSource clients, whereas non-2xx responses trigger infinite retries.
		if strings.Contains(r.Header.Get("Accept"), "text/event-stream") {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	flusher, ok := w.(http.Flusher)
	if !ok {
		http.Error(w, "streaming unsupported", http.StatusInternalServerError)
		return
	}

	w.Header().Set("Content-Type", "text/event-stream")
	w.Header().Set("Cache-Control", "no-cache")
	w.Header().Set("Connection", "keep-alive")

	appFilter := sanitizeLine(r.URL.Query().Get("app"))
	lastIDRaw := strings.TrimSpace(r.Header.Get("Last-Event-ID"))
	if lastIDRaw == "" {
		lastIDRaw = strings.TrimSpace(r.URL.Query().Get("last_event_id"))
	}
	var lastID uint64
	if lastIDRaw != "" {
		if parsed, err := strconv.ParseUint(lastIDRaw, 10, 64); err == nil {
			lastID = parsed
		}
	}

	bufSize := s.subBufSize
	if bufSize <= 0 {
		bufSize = 32
	}
	sub := &subscriber{
		app:  appFilter,
		ch:   make(chan Event, bufSize),
		done: make(chan struct{}),
	}

	// Register subscriber and snapshot replay events under the same lock to avoid gaps.
	var replay []Event
	s.mu.Lock()
	if lastID > 0 {
		for _, ev := range s.history {
			if ev.ID > lastID && (appFilter == "" || ev.App == "" || ev.App == appFilter) {
				replay = append(replay, ev)
			}
		}
	}
	s.subs[sub] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.subs, sub)
		s.mu.Unlock()
	}()

	// Initial retry hint and connected comment so clients confirm the stream is live.
	_, _ = fmt.Fprintf(w, "retry: 2000\n: connected\n\n")
	flusher.Flush()

	// Replay missed events if client supplied Last-Event-ID.
	for _, ev := range replay {
		frame, err := formatSSEData(ev)
		if err != nil {
			continue
		}
		if _, err := fmt.Fprint(w, frame); err != nil {
			return
		}
		flusher.Flush()
	}

	interval := s.heartbeatInterval
	if interval <= 0 {
		interval = 15 * time.Second
	}
	heartbeat := time.NewTicker(interval)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-sub.done:
			return
		case <-heartbeat.C:
			if _, err := fmt.Fprintf(w, ": ping\n\n"); err != nil {
				return
			}
			flusher.Flush()
		case ev := <-sub.ch:
			frame, err := formatSSEData(ev)
			if err != nil {
				continue
			}
			if _, err := fmt.Fprint(w, frame); err != nil {
				return
			}
			flusher.Flush()
		}
	}
}

func (s *Server) handleEmit(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	maxBody := s.maxBodyBytes
	if maxBody <= 0 {
		maxBody = DefaultMaxBodyBytes
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	var ev Event
	if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if len(ev.Payload) > 0 {
		if !json.Valid(ev.Payload) {
			http.Error(w, "invalid payload json", http.StatusBadRequest)
			return
		}
		var compact bytes.Buffer
		if err := json.Compact(&compact, ev.Payload); err != nil {
			http.Error(w, "invalid payload json", http.StatusBadRequest)
			return
		}
		ev.Payload = json.RawMessage(compact.Bytes())
	}
	ev = sanitizeEvent(ev)
	if ev.Event == "" {
		ev.Event = "manual"
	}
	if ev.Type == "" {
		ev.Type = "change"
	}
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	delivered := s.Publish(ev)
	if s.onEmit != nil {
		s.onEmit(ev)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":        true,
		"delivered": delivered,
	})
}

func (s *Server) handleAck(w http.ResponseWriter, r *http.Request) {
	if r.Method != http.MethodPost {
		http.Error(w, "method not allowed", http.StatusMethodNotAllowed)
		return
	}
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	maxBody := s.maxBodyBytes
	if maxBody <= 0 {
		maxBody = DefaultMaxBodyBytes
	}
	r.Body = http.MaxBytesReader(w, r.Body, maxBody)
	var ack Ack
	if err := json.NewDecoder(r.Body).Decode(&ack); err != nil {
		var maxErr *http.MaxBytesError
		if errors.As(err, &maxErr) {
			http.Error(w, "request body too large", http.StatusRequestEntityTooLarge)
			return
		}
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	ack = s.RecordAck(ack)
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":     true,
		"status": ack.Status,
	})
}

func (s *Server) handleHistory(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
		http.Error(w, "unauthorized", http.StatusUnauthorized)
		return
	}
	s.mu.RLock()
	events := append([]Event(nil), s.history...)
	acks := append([]Ack(nil), s.acks...)
	subs := len(s.subs)
	rev := s.revision
	s.mu.RUnlock()
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":             true,
		"schema_version": SchemaVersion,
		"revision":       rev,
		"subscribers":    subs,
		"events":         events,
		"acks":           acks,
	})
}
