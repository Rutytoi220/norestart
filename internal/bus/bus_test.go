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
