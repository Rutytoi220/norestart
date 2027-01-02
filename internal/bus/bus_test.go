package bus

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

func TestBusSSEAndEmit(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := New("127.0.0.1:0", "secret")
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("start bus: %v", err)
	}
	baseURL := "http://" + srv.Addr()

	// Subscribe via SSE.
	req, err := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/events?app=vesktop&token=secret", nil)
	if err != nil {
		t.Fatal(err)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatalf("subscribe: %v", err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}

	scanner := bufio.NewScanner(resp.Body)
	if !scanner.Scan() || scanner.Text() != "retry: 2000" {
		t.Fatalf("expected initial retry hint, got %q", scanner.Text())
	}
	if !scanner.Scan() || !strings.HasPrefix(scanner.Text(), ": connected") {
		t.Fatalf("expected initial connected comment, got %q", scanner.Text())
	}

	// Emit an event for vesktop.
	payload, _ := json.Marshal(Event{
		App:   "vesktop",
		Event: "modify",
		Paths: []string{"/tmp/plugin.js"},
	})
	emitReq, _ := http.NewRequest(http.MethodPost, baseURL+"/emit", bytes.NewReader(payload))
	emitReq.Header.Set("Authorization", "Bearer secret")
	emitReq.Header.Set("Content-Type", "application/json")
	emitResp, err := http.DefaultClient.Do(emitReq)
	if err != nil {
		t.Fatalf("emit: %v", err)
	}
	emitResp.Body.Close()
	if emitResp.StatusCode != http.StatusOK {
		t.Fatalf("expected emit 200, got %d", emitResp.StatusCode)
	}

	done := make(chan Event, 1)
	go func() {
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data: ") {
				var ev Event
				if err := json.Unmarshal([]byte(line[6:]), &ev); err == nil {
					done <- ev
					return
				}
			}
		}
	}()

	select {
	case ev := <-done:
		if ev.App != "vesktop" || ev.Event != "modify" {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE event")
	}
}

func TestSecurityOriginAndHostValidation(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := New("127.0.0.1:0", "secret")
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("start bus: %v", err)
	}
	baseURL := "http://" + srv.Addr()

	// Reject untrusted Origin and never emit ACAO: *.
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/health", nil)
	req.Header.Set("Origin", "https://evil.example")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for untrusted origin, got %d", resp.StatusCode)
	}
	if acao := resp.Header.Get("Access-Control-Allow-Origin"); acao == "*" || acao != "" {
		t.Fatalf("expected no ACAO header for untrusted origin, got %q", acao)
	}

	// Reflect trusted loopback Origin (never *).
	req, _ = http.NewRequest(http.MethodGet, baseURL+"/health", nil)
	req.Header.Set("Origin", "http://127.0.0.1:3000")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 for loopback origin, got %d", resp.StatusCode)
	}
	if acao := resp.Header.Get("Access-Control-Allow-Origin"); acao != "http://127.0.0.1:3000" {
		t.Fatalf("expected reflected loopback ACAO, got %q", acao)
	}

	// Reject DNS-rebinding Host header.
	req, _ = http.NewRequest(http.MethodGet, baseURL+"/health", nil)
	req.Host = "evil.example:4747"
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback host, got %d", resp.StatusCode)
	}

	// Reject prefix-spoofed loopback Host header.
	req, _ = http.NewRequest(http.MethodGet, baseURL+"/health", nil)
	req.Host = "127.0.0.1.evil.example:4747"
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for spoofed loopback host, got %d", resp.StatusCode)
	}

	// Reject Origin: null.
	req, _ = http.NewRequest(http.MethodGet, baseURL+"/health", nil)
	req.Header.Set("Origin", "null")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusForbidden {
		t.Fatalf("expected 403 for Origin: null, got %d", resp.StatusCode)
	}

	// OPTIONS CORS preflight from allowed loopback origin.
	req, _ = http.NewRequest(http.MethodOptions, baseURL+"/events", nil)
	req.Header.Set("Origin", "http://127.0.0.1:3000")
	req.Header.Set("Access-Control-Request-Method", "GET")
	req.Header.Set("Access-Control-Request-Headers", "Authorization")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 for preflight OPTIONS, got %d", resp.StatusCode)
	}
	if !strings.Contains(resp.Header.Get("Access-Control-Allow-Headers"), "Authorization") {
		t.Fatalf("expected Authorization in Access-Control-Allow-Headers, got %q", resp.Header.Get("Access-Control-Allow-Headers"))
	}
	if resp.Header.Get("Access-Control-Allow-Methods") != "GET, POST, OPTIONS" {
		t.Fatalf("unexpected Access-Control-Allow-Methods: %q", resp.Header.Get("Access-Control-Allow-Methods"))
	}
}

func TestUnauthorizedEventSourceReturns204(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := New("127.0.0.1:0", "secret")
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("start bus: %v", err)
	}
	baseURL := "http://" + srv.Addr()

	// Native EventSource sends Accept: text/event-stream; returning 204 stops reconnect loops.
	req, _ := http.NewRequest(http.MethodGet, baseURL+"/events?app=vesktop&token=wrong", nil)
	req.Header.Set("Accept", "text/event-stream")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusNoContent {
		t.Fatalf("expected 204 for unauthorized EventSource, got %d", resp.StatusCode)
	}

	// Plain HTTP client without text/event-stream gets 401.
	req, _ = http.NewRequest(http.MethodGet, baseURL+"/events?app=vesktop&token=wrong", nil)
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusUnauthorized {
		t.Fatalf("expected 401 for unauthorized non-EventSource request, got %d", resp.StatusCode)
	}
}

func TestSSEFramingStripsNewlines(t *testing.T) {
	ev := Event{
		Type:  "change\nevent: evil",
		App:   "vesktop\r\ndata: injected",
		Event: "modify\n",
		Paths: []string{"/tmp/a\nb\rc\x00.js"},
	}
	frame, err := formatSSEData(ev)
	if err != nil {
		t.Fatal(err)
	}
	if !strings.HasPrefix(frame, "data: ") || !strings.HasSuffix(frame, "\n\n") {
		t.Fatalf("unexpected SSE frame delimiters: %q", frame)
	}
	inner := strings.TrimSuffix(strings.TrimPrefix(frame, "data: "), "\n\n")
	if strings.ContainsAny(inner, "\r\n\x00") {
		t.Fatalf("SSE payload still contains raw control chars: %q", inner)
	}
	var decoded Event
	if err := json.Unmarshal([]byte(inner), &decoded); err != nil {
		t.Fatalf("unmarshal sanitized event: %v", err)
	}
	if decoded.Paths[0] != "/tmp/abc.js" {
		t.Fatalf("expected sanitized path %q, got %q", "/tmp/abc.js", decoded.Paths[0])
	}
}

func TestHistoryEndpointAndRingBuffer(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := New("127.0.0.1:0", "tok")
	srv.maxHist = 3
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("start bus: %v", err)
	}
	baseURL := "http://" + srv.Addr()

	for i := 0; i < 5; i++ {
		srv.Publish(Event{App: "demo", Event: "modify", Paths: []string{"/tmp/f.css"}})
	}

	req, _ := http.NewRequest(http.MethodGet, baseURL+"/history", nil)
	req.Header.Set("Authorization", "Bearer tok")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200, got %d", resp.StatusCode)
	}
	var out struct {
		OK     bool    `json:"ok"`
		Events []Event `json:"events"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&out); err != nil {
		t.Fatal(err)
	}
	if !out.OK || len(out.Events) != 3 {
		t.Fatalf("expected capped history of 3 events, got %d", len(out.Events))
	}
}

func TestUnixSocketHostWithoutPortAndPerms(t *testing.T) {
	if runtime.GOOS == "windows" {
		t.Skip("unix sockets not supported on windows")
	}
	dir := filepath.Join(t.TempDir(), "nr")
	sockPath := filepath.Join(dir, "norestart.sock")

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := NewDual(sockPath, "", "tok-unix")
	if err := srv.Start(ctx); err != nil {
		t.Fatalf("start unix bus: %v", err)
	}

	dirInfo, err := os.Stat(dir)
	if err != nil {
		t.Fatal(err)
	}
	if perm := dirInfo.Mode().Perm(); perm != 0o700 {
		t.Fatalf("expected dir mode 0700, got %o", perm)
	}
	sockInfo, err := os.Stat(sockPath)
	if err != nil {
		t.Fatal(err)
	}
	if perm := sockInfo.Mode().Perm(); perm != 0o600 {
		t.Fatalf("expected socket mode 0600, got %o", perm)
	}

	// Refuse starting a second listener on the same live socket.
	srv2 := NewDual(sockPath, "", "tok-unix")
	if err := srv2.Start(ctx); err == nil {
		t.Fatal("expected error when socket is already live")
	}

	// Portless Host: localhost (like curl --unix-socket) must succeed.
	tr := &http.Transport{
		DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
			var d net.Dialer
			return d.DialContext(ctx, "unix", sockPath)
		},
	}
	client := &http.Client{Transport: tr}
	req, _ := http.NewRequest(http.MethodGet, "http://localhost/health", nil)
	resp, err := client.Do(req)
	if err != nil {
		t.Fatalf("unix /health failed: %v", err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on unix socket, got %d", resp.StatusCode)
	}

	// Verify graceful shutdown removes socket.
	cancel()
	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if _, err := os.Stat(sockPath); os.IsNotExist(err) {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatal("expected socket file to be removed on shutdown")
}

func TestLastEventIDReplayAndSlowSubscriberEviction(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := New("127.0.0.1:0", "")
	srv.subBufSize = 2
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	baseURL := "http://" + srv.Addr()

	// Publish 3 events -> IDs 1, 2, 3.
	srv.Publish(Event{App: "demo", Event: "modify", Paths: []string{"1.css"}})
	srv.Publish(Event{App: "demo", Event: "modify", Paths: []string{"2.css"}})
	srv.Publish(Event{App: "demo", Event: "modify", Paths: []string{"3.css"}})

	// Connect with Last-Event-ID: 1 -> must replay events 2 and 3.
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/events?app=demo", nil)
	req.Header.Set("Last-Event-ID", "1")
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	scanner := bufio.NewScanner(resp.Body)
	var replayed []Event
	deadline := time.After(2 * time.Second)
	readDone := make(chan struct{})
	go func() {
		defer close(readDone)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "data: ") {
				var ev Event
				if err := json.Unmarshal([]byte(line[6:]), &ev); err == nil {
					replayed = append(replayed, ev)
					if len(replayed) == 2 {
						return
					}
				}
			}
		}
	}()
	select {
	case <-readDone:
	case <-deadline:
		t.Fatalf("timed out waiting for replay, got %d event(s)", len(replayed))
	}
	if replayed[0].ID != 2 || replayed[1].ID != 3 {
		t.Fatalf("expected replayed IDs [2, 3], got [%d, %d]", replayed[0].ID, replayed[1].ID)
	}

	// Slow subscriber eviction: register a subscriber whose channel is never drained.
	slow := &subscriber{app: "demo", ch: make(chan Event, 1), done: make(chan struct{})}
	srv.mu.Lock()
	srv.subs[slow] = struct{}{}
	srv.mu.Unlock()
	srv.Publish(Event{App: "demo", Event: "modify"})
	srv.Publish(Event{App: "demo", Event: "modify"})
	select {
	case <-slow.done:
	case <-time.After(1 * time.Second):
		t.Fatal("expected slow subscriber to be evicted non-blockingly")
	}
}

func TestMaxBodyCapAndCORSMaxAge(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := New("127.0.0.1:0", "")
	srv.maxBodyBytes = 128
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	baseURL := "http://" + srv.Addr()

	// Oversized /emit JSON must return 413.
	big := []byte(`{"app":"` + strings.Repeat("a", 256) + `"}`)
	resp, err := http.Post(baseURL+"/emit", "application/json", bytes.NewReader(big))
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.StatusCode != http.StatusRequestEntityTooLarge {
		t.Fatalf("expected 413 for oversized emit body, got %d", resp.StatusCode)
	}

	// Allowed loopback OPTIONS preflight must include Access-Control-Max-Age: 7200.
	req, _ := http.NewRequest(http.MethodOptions, baseURL+"/events", nil)
	req.Header.Set("Origin", "http://127.0.0.1:3000")
	resp, err = http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	resp.Body.Close()
	if resp.Header.Get("Access-Control-Max-Age") != "7200" {
		t.Fatalf("expected Access-Control-Max-Age: 7200, got %q", resp.Header.Get("Access-Control-Max-Age"))
	}
}

func TestEmitPayloadRoundTripAndInvalidJSON(t *testing.T) {
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	srv := New("127.0.0.1:0", "")
	if err := srv.Start(ctx); err != nil {
		t.Fatal(err)
	}
	baseURL := "http://" + srv.Addr()

	// Subscribe to SSE stream
	req, _ := http.NewRequestWithContext(ctx, http.MethodGet, baseURL+"/events?app=sw-tui", nil)
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	// Valid multi-line JSON payload must be compacted & round-tripped
	body := []byte("{\n  \"app\": \"sw-tui\",\n  \"event\": \"favorite_toggled\",\n  \"payload\": {\n    \"trackhashes\": [\"h1\", \"h2\"],\n    \"added\": true\n  }\n}")
	emitResp, err := http.Post(baseURL+"/emit", "application/json", bytes.NewReader(body))
	if err != nil {
		t.Fatal(err)
	}
	emitResp.Body.Close()
	if emitResp.StatusCode != http.StatusOK {
		t.Fatalf("expected 200 on valid payload emit, got %d", emitResp.StatusCode)
	}

	// Read from SSE
	scanner := bufio.NewScanner(resp.Body)
	var sseEv Event
	for scanner.Scan() {
		line := scanner.Text()
		if strings.HasPrefix(line, "data: ") {
			if err := json.Unmarshal([]byte(line[6:]), &sseEv); err != nil {
				t.Fatalf("invalid SSE JSON: %v (%s)", err, line)
			}
			break
		}
	}
	if sseEv.Event != "favorite_toggled" || string(sseEv.Payload) != `{"trackhashes":["h1","h2"],"added":true}` {
		t.Fatalf("unexpected SSE event payload: %+v raw=%s", sseEv, string(sseEv.Payload))
	}

	// Check /history preserves payload
	histResp, err := http.Get(baseURL + "/history")
	if err != nil {
		t.Fatal(err)
	}
	defer histResp.Body.Close()
	var hist struct {
		Events []Event `json:"events"`
	}
	if err := json.NewDecoder(histResp.Body).Decode(&hist); err != nil {
		t.Fatal(err)
	}
	if len(hist.Events) == 0 || string(hist.Events[len(hist.Events)-1].Payload) != `{"trackhashes":["h1","h2"],"added":true}` {
		t.Fatalf("expected payload in /history, got %+v", hist.Events)
	}

	// Invalid JSON must return 400
	badResp, err := http.Post(baseURL+"/emit", "application/json", strings.NewReader(`{"app":"sw-tui","payload":{bad}}`))
	if err != nil {
		t.Fatal(err)
	}
	badResp.Body.Close()
	if badResp.StatusCode != http.StatusBadRequest {
		t.Fatalf("expected 400 for invalid payload JSON, got %d", badResp.StatusCode)
	}
}
