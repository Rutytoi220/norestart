package bus

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net/http"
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
