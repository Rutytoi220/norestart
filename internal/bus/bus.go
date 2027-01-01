package bus

import (
	"context"
	"encoding/json"
	"fmt"
	"net"
	"net/http"
	"strings"
	"sync"
	"time"
)

// Event is the universal payload emitted over HTTP/SSE to any connected app SDK.
type Event struct {
	Type      string    `json:"type"`                // "change", "reload", "ping"
	App       string    `json:"app,omitempty"`       // app name filter
	Event     string    `json:"event,omitempty"`     // "create", "modify", "remove", "mixed", "manual"
	Paths     []string  `json:"paths,omitempty"`     // changed file paths
	Timestamp time.Time `json:"timestamp"`
}

// Ack is sent by an SDK back to norestart after handling an event.
type Ack struct {
	App     string `json:"app"`
	Applied bool   `json:"applied"`
	Message string `json:"message,omitempty"`
}

type subscriber struct {
	app string
	ch  chan Event
}

// Server is a tiny loopback-only HTTP/JSON + SSE event bus.
// Any language or runtime (JS/Electron, Floorp/Firefox WebExtensions, Python, Go, Rust, Bash)
// can subscribe to live change events with zero dependencies.
type Server struct {
	addr   string
	token  string
	mu     sync.RWMutex
	subs   map[*subscriber]struct{}
	srv    *http.Server
	onAck  func(Ack)
	onEmit func(Event)
}

// New creates a new Bus server.
func New(addr, token string) *Server {
	return &Server{
		addr:  addr,
		token: token,
		subs:  make(map[*subscriber]struct{}),
	}
}

// SetCallbacks installs optional hooks for acknowledgements and emitted events.
func (s *Server) SetCallbacks(onEmit func(Event), onAck func(Ack)) {
	s.onEmit = onEmit
	s.onAck = onAck
}

// Addr returns the configured address (updated with actual port after Start).
func (s *Server) Addr() string {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return s.addr
}

// Start binds and begins serving HTTP/SSE in the background.
func (s *Server) Start(ctx context.Context) error {
	ln, err := net.Listen("tcp", s.addr)
	if err != nil {
		return fmt.Errorf("listen %s: %w", s.addr, err)
	}
	s.mu.Lock()
	s.addr = ln.Addr().String()
	s.mu.Unlock()

	mux := http.NewServeMux()
	mux.HandleFunc("/health", s.handleHealth)
	mux.HandleFunc("/events", s.handleEvents)
	mux.HandleFunc("/emit", s.handleEmit)
	mux.HandleFunc("/ack", s.handleAck)

	s.srv = &http.Server{Handler: s.corsMiddleware(mux)}
	go func() {
		<-ctx.Done()
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = s.srv.Shutdown(shutCtx)
	}()
	go func() {
		_ = s.srv.Serve(ln)
	}()
	return nil
}

// Publish broadcasts an event to matching subscribers and returns how many received it.
func (s *Server) Publish(ev Event) int {
	if ev.Timestamp.IsZero() {
		ev.Timestamp = time.Now().UTC()
	}
	if ev.Type == "" {
		ev.Type = "change"
	}
	s.mu.RLock()
	count := 0
	for sub := range s.subs {
		if sub.app != "" && ev.App != "" && sub.app != ev.App {
			continue
		}
		select {
		case sub.ch <- ev:
			count++
		default:
			// slow consumer; skip rather than blocking the watcher
		}
	}
	s.mu.RUnlock()
	return count
}

// SubscriberCount returns the number of currently connected SSE clients.
func (s *Server) SubscriberCount() int {
	s.mu.RLock()
	defer s.mu.RUnlock()
	return len(s.subs)
}

func (s *Server) authorized(r *http.Request) bool {
	if s.token == "" {
		return true
	}
	if q := r.URL.Query().Get("token"); q == s.token {
		return true
	}
	auth := r.Header.Get("Authorization")
	if strings.HasPrefix(auth, "Bearer ") && strings.TrimPrefix(auth, "Bearer ") == s.token {
		return true
	}
	return r.Header.Get("X-Norestart-Token") == s.token
}

func (s *Server) corsMiddleware(next http.Handler) http.Handler {
	return http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		w.Header().Set("Access-Control-Allow-Headers", "Content-Type, Authorization, X-Norestart-Token")
		w.Header().Set("Access-Control-Allow-Methods", "GET, POST, OPTIONS")
		if r.Method == http.MethodOptions {
			w.WriteHeader(http.StatusNoContent)
			return
		}
		next.ServeHTTP(w, r)
	})
}

func (s *Server) handleHealth(w http.ResponseWriter, r *http.Request) {
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{
		"ok":          true,
		"subscribers": s.SubscriberCount(),
	})
}

func (s *Server) handleEvents(w http.ResponseWriter, r *http.Request) {
	if !s.authorized(r) {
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

	sub := &subscriber{
		app: r.URL.Query().Get("app"),
		ch:  make(chan Event, 32),
	}
	s.mu.Lock()
	s.subs[sub] = struct{}{}
	s.mu.Unlock()
	defer func() {
		s.mu.Lock()
		delete(s.subs, sub)
		s.mu.Unlock()
	}()

	// Initial comment so clients confirm the stream is live.
	_, _ = fmt.Fprintf(w, ": connected\n\n")
	flusher.Flush()

	heartbeat := time.NewTicker(15 * time.Second)
	defer heartbeat.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-heartbeat.C:
			_, _ = fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case ev := <-sub.ch:
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			_, _ = fmt.Fprintf(w, "data: %s\n\n", data)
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
	var ev Event
	if err := json.NewDecoder(r.Body).Decode(&ev); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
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
	var ack Ack
	if err := json.NewDecoder(r.Body).Decode(&ack); err != nil {
		http.Error(w, "invalid json: "+err.Error(), http.StatusBadRequest)
		return
	}
	if s.onAck != nil {
		s.onAck(ack)
	}
	w.Header().Set("Content-Type", "application/json")
	_ = json.NewEncoder(w).Encode(map[string]any{"ok": true})
}
