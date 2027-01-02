package preview

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"net"
	"net/http"
	"net/http/httputil"
	"net/url"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"time"
)

// EventsPath is the same-origin SSE endpoint served by preview/proxy mode.
const EventsPath = "/__norestart/events"

// ChangeEvent is emitted over SSE to injected browser clients.
type ChangeEvent struct {
	Paths     []string  `json:"paths"`
	CSSOnly   bool      `json:"css_only"`
	Timestamp time.Time `json:"timestamp"`
}

// InlineClientScript is injected right before </body> on text/html responses.
// It hot-swaps matching <link rel="stylesheet"> tags on CSS-only changes and
// performs a scroll-preserving location.reload() on HTML/JS/other changes.
const InlineClientScript = `<script>(function(){try{var k="__nr_scroll";var s=sessionStorage.getItem(k);if(s!==null){sessionStorage.removeItem(k);var y=parseInt(s,10);if(!isNaN(y))window.scrollTo(0,y);}var es=new EventSource("` + EventsPath + `");es.onmessage=function(e){try{var d=JSON.parse(e.data);if(d&&d.css_only){var changed=(d.paths||[]).map(function(p){return p.replace(/\\\\/g,"/");});var links=Array.prototype.slice.call(document.querySelectorAll('link[rel~="stylesheet"]'));var matched=links.filter(function(l){var h=l.getAttribute("href");if(!h||/^https?:\/\//i.test(h))return false;var base=h.split("?")[0].replace(/^\.\//,"").replace(/^\//,"");return changed.some(function(p){return p===base||p.endsWith("/"+base);});});var targets=matched.length?matched:links.filter(function(l){var h=l.getAttribute("href");return h&&!/^https?:\/\//i.test(h);});var ts=Date.now();targets.forEach(function(l){var h=l.getAttribute("href");if(!h)return;var base=h.split("?")[0];l.setAttribute("href",base+"?_nr="+ts);});}else{sessionStorage.setItem(k,String(window.scrollY||0));location.reload();}}catch(_){location.reload();}};}catch(_){}})();</script>`

// Hub broadcasts ChangeEvents to connected browser EventSource clients.
type Hub struct {
	mu   sync.RWMutex
	subs map[chan ChangeEvent]struct{}
}

// NewHub returns an initialized SSE hub.
func NewHub() *Hub {
	return &Hub{subs: make(map[chan ChangeEvent]struct{})}
}

// Broadcast publishes a change event non-blockingly to all connected tabs.
func (h *Hub) Broadcast(paths []string) {
	cssOnly := len(paths) > 0
	for _, p := range paths {
		if !strings.EqualFold(filepath.Ext(p), ".css") {
			cssOnly = false
			break
		}
	}
	ev := ChangeEvent{
		Paths:     paths,
		CSSOnly:   cssOnly,
		Timestamp: time.Now().UTC(),
	}
	h.mu.RLock()
	defer h.mu.RUnlock()
	for ch := range h.subs {
		select {
		case ch <- ev:
		default:
		}
	}
}

func (h *Hub) subscribe() (chan ChangeEvent, func()) {
	ch := make(chan ChangeEvent, 8)
	h.mu.Lock()
	h.subs[ch] = struct{}{}
	h.mu.Unlock()
	unsub := func() {
		h.mu.Lock()
		delete(h.subs, ch)
		h.mu.Unlock()
	}
	return ch, unsub
}

func isLoopbackHost(host string) bool {
	if host == "" {
		return true
	}
	h := host
	if parsed, _, err := net.SplitHostPort(host); err == nil {
		h = parsed
	}
	h = strings.Trim(strings.ToLower(h), "[]")
	if h == "localhost" {
		return true
	}
	ip := net.ParseIP(h)
	return ip != nil && ip.IsLoopback()
}

func checkSameOrigin(r *http.Request) bool {
	if !isLoopbackHost(r.Host) {
		return false
	}
	origin := r.Header.Get("Origin")
	if origin == "" {
		return true
	}
	u, err := url.Parse(origin)
	if err != nil {
		return false
	}
	return isLoopbackHost(u.Host)
}

func (h *Hub) serveSSE(w http.ResponseWriter, r *http.Request) {
	if !checkSameOrigin(r) {
		http.Error(w, "forbidden origin", http.StatusForbidden)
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
	w.WriteHeader(http.StatusOK)
	fmt.Fprintf(w, ": norestart live preview connected\n\n")
	flusher.Flush()

	ch, unsub := h.subscribe()
	defer unsub()

	ticker := time.NewTicker(15 * time.Second)
	defer ticker.Stop()

	for {
		select {
		case <-r.Context().Done():
			return
		case <-ticker.C:
			fmt.Fprintf(w, ": ping\n\n")
			flusher.Flush()
		case ev := <-ch:
			data, err := json.Marshal(ev)
			if err != nil {
				continue
			}
			fmt.Fprintf(w, "data: %s\n\n", data)
			flusher.Flush()
		}
	}
}

// InjectScript inserts InlineClientScript before </body> (case-insensitive),
// or appends it if no closing body tag is present.
func InjectScript(body []byte) []byte {
	lower := bytes.ToLower(body)
	idx := bytes.LastIndex(lower, []byte("</body>"))
	if idx < 0 {
		var out bytes.Buffer
		out.Write(body)
		out.WriteString(InlineClientScript)
		return out.Bytes()
	}
	var out bytes.Buffer
	out.Grow(len(body) + len(InlineClientScript))
	out.Write(body[:idx])
	out.WriteString(InlineClientScript)
	out.Write(body[idx:])
	return out.Bytes()
}

func isHTMLContentType(ct string) bool {
	ct = strings.ToLower(ct)
	return strings.Contains(ct, "text/html")
}

// NewStaticHandler returns an http.Handler serving dir with zero-line SSE injection.
func NewStaticHandler(dir string, hub *Hub) http.Handler {
	fs := http.FileServer(http.Dir(dir))
	mux := http.NewServeMux()
	mux.HandleFunc(EventsPath, hub.serveSSE)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		if r.URL.Path == EventsPath {
			hub.serveSSE(w, r)
			return
		}
		// Resolve direct HTML files or directory index.html for clean injection
		clean := filepath.Clean("/" + r.URL.Path)
		target := filepath.Join(dir, filepath.FromSlash(clean))
		if info, err := os.Stat(target); err == nil {
			if info.IsDir() {
				idx := filepath.Join(target, "index.html")
				if _, err := os.Stat(idx); err == nil {
					serveInjectedHTML(w, idx)
					return
				}
			} else if strings.EqualFold(filepath.Ext(target), ".html") || strings.EqualFold(filepath.Ext(target), ".htm") {
				serveInjectedHTML(w, target)
				return
			}
		}
		fs.ServeHTTP(w, r)
	})
	return mux
}

func serveInjectedHTML(w http.ResponseWriter, path string) {
	raw, err := os.ReadFile(path)
	if err != nil {
		http.Error(w, "not found", http.StatusNotFound)
		return
	}
	injected := InjectScript(raw)
	w.Header().Set("Content-Type", "text/html; charset=utf-8")
	w.Header().Set("Cache-Control", "no-store")
	w.Header().Set("Content-Length", strconv.Itoa(len(injected)))
	w.WriteHeader(http.StatusOK)
	_, _ = w.Write(injected)
}

// NewProxyHandler returns a reverse-proxy handler injecting the SSE reload script
// into uncompressed text/html responses from upstream.
func NewProxyHandler(upstream *url.URL, hub *Hub) http.Handler {
	rp := httputil.NewSingleHostReverseProxy(upstream)
	rp.Transport = &http.Transport{DisableCompression: true}
	origDirector := rp.Director
	rp.Director = func(req *http.Request) {
		origDirector(req)
		req.Host = upstream.Host
		// Strip Accept-Encoding so upstream sends uncompressed HTML we can inject cleanly.
		req.Header.Del("Accept-Encoding")
	}
	rp.ModifyResponse = func(resp *http.Response) error {
		if resp.Header.Get("Content-Encoding") != "" {
			return nil
		}
		if !isHTMLContentType(resp.Header.Get("Content-Type")) {
			return nil
		}
		if csp := resp.Header.Get("Content-Security-Policy"); csp != "" {
			fmt.Fprintf(os.Stderr, "[norestart proxy] WARN: upstream sent Content-Security-Policy; inline reload script may be blocked: %s\n", csp)
		}
		body, err := io.ReadAll(resp.Body)
		if err != nil {
			return err
		}
		_ = resp.Body.Close()
		injected := InjectScript(body)
		resp.Body = io.NopCloser(bytes.NewReader(injected))
		resp.ContentLength = int64(len(injected))
		resp.Header.Set("Content-Length", strconv.Itoa(len(injected)))
		resp.Header.Set("Cache-Control", "no-store")
		return nil
	}

	mux := http.NewServeMux()
	mux.HandleFunc(EventsPath, hub.serveSSE)
	mux.HandleFunc("/", func(w http.ResponseWriter, r *http.Request) {
		if !isLoopbackHost(r.Host) {
			http.Error(w, "forbidden host", http.StatusForbidden)
			return
		}
		rp.ServeHTTP(w, r)
	})
	return mux
}

// ListenAndServe binds addr and serves handler until ctx is cancelled.
func ListenAndServe(ctx context.Context, addr string, handler http.Handler) error {
	ln, err := net.Listen("tcp", addr)
	if err != nil {
		return err
	}
	srv := &http.Server{
		Handler:           handler,
		ReadHeaderTimeout: 5 * time.Second,
	}
	errCh := make(chan error, 1)
	go func() {
		if err := srv.Serve(ln); err != nil && err != http.ErrServerClosed {
			errCh <- err
		}
		close(errCh)
	}()
	select {
	case <-ctx.Done():
		shutCtx, cancel := context.WithTimeout(context.Background(), 2*time.Second)
		defer cancel()
		_ = srv.Shutdown(shutCtx)
		return ctx.Err()
	case err := <-errCh:
		return err
	}
}
