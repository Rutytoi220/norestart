package norestart

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strings"
	"sync/atomic"
	"testing"
	"time"
)

func TestConnectReceivesEventSendsAckAndReplaysLastEventID(t *testing.T) {
	var seenAuth atomic.Value
	var seenLastID atomic.Value
	var seenAckStatus atomic.Value
	var connCount atomic.Int32

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		switch r.URL.Path {
		case "/events":
			seenAuth.Store(r.Header.Get("Authorization"))
			n := connCount.Add(1)
			w.Header().Set("Content-Type", "text/event-stream")
			flusher := w.(http.Flusher)
			if n == 1 {
				_, _ = w.Write([]byte("id: 7\ndata: {\"schema_version\":1,\"id\":7,\"revision\":7,\"type\":\"change\",\"app\":\"goapp\",\"event\":\"modify\",\"paths\":[\"a.go\"]}\n\n"))
				flusher.Flush()
				return
			}
			seenLastID.Store(r.Header.Get("Last-Event-ID"))
			<-r.Context().Done()
		case "/ack":
			var body map[string]any
			_ = json.NewDecoder(r.Body).Decode(&body)
			if st, ok := body["status"].(string); ok {
				seenAckStatus.Store(st)
			}
			w.WriteHeader(http.StatusOK)
		}
	}))
	defer srv.Close()

	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()

	got := make(chan Event, 1)
	go Connect(ctx, Options{
		URL:       srv.URL,
		App:       "goapp",
		Token:     "tok-go",
		Reconnect: 30 * time.Millisecond,
		OnChange: func(ev Event) error {
			got <- ev
			return nil
		},
	})

	select {
	case ev := <-got:
		if ev.ID != 7 || ev.App != "goapp" {
			t.Fatalf("unexpected event: %+v", ev)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for SSE event")
	}

	deadline := time.Now().Add(2 * time.Second)
	for time.Now().Before(deadline) {
		if seenLastID.Load() != nil && seenAckStatus.Load() != nil {
			break
		}
		time.Sleep(20 * time.Millisecond)
	}

	if auth, _ := seenAuth.Load().(string); auth != "Bearer tok-go" {
		t.Fatalf("expected Bearer tok-go, got %q", auth)
	}
	if last, _ := seenLastID.Load().(string); last != "7" {
		t.Fatalf("expected Last-Event-ID 7 on reconnect, got %q", last)
	}
	if st, _ := seenAckStatus.Load().(string); st != StatusOK {
		t.Fatalf("expected ack status ok, got %q", st)
	}
	if !strings.HasPrefix(srv.URL, "http://") {
		t.Fatal("unexpected test server URL")
	}
}
