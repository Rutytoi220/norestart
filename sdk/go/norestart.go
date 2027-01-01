// Package norestart is a zero-dependency drop-in client SDK for any Go app.
// Supports Unix domain sockets (NORESTART_SOCKET) with TCP loopback fallback (NORESTART_URL),
// Last-Event-ID reconnect replay, exponential backoff, and standardized v1 ACK statuses.
//
// Usage:
//
//	go norestart.Connect(ctx, norestart.Options{
//	    App: "my-go-app",
//	    OnChange: func(ev norestart.Event) error {
//	        return reloadConfig(ev.Paths)
//	    },
//	})
package norestart

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"net"
	"net/http"
	"net/url"
	"os"
	"strconv"
	"strings"
	"time"
)

// Standardized ACK status values matching Protocol v1.
const (
	StatusOK              = "ok"
	StatusPartial         = "partial"
	StatusError           = "error"
	StatusRestartRequired = "restart_required"
)

// Event matches the v1 payload emitted by the norestart bus.
type Event struct {
	SchemaVersion int       `json:"schema_version"`
	ID            uint64    `json:"id"`
	Revision      uint64    `json:"revision"`
	Type          string    `json:"type"`
	App           string    `json:"app"`
	Event         string    `json:"event"`
	Paths         []string  `json:"paths"`
	Timestamp     time.Time `json:"timestamp"`
}

// Options configures the drop-in client.
type Options struct {
	URL        string
	SocketPath string
	App        string
	Token      string
	Reconnect  time.Duration
	MaxBackoff time.Duration
	OnChange   func(Event) error
}

// Connect subscribes to the local norestart SSE bus until ctx is cancelled.
func Connect(ctx context.Context, opts Options) {
	if opts.SocketPath == "" {
		opts.SocketPath = os.Getenv("NORESTART_SOCKET")
	}
	if opts.URL == "" {
		opts.URL = os.Getenv("NORESTART_URL")
	}
	if opts.URL == "" {
		opts.URL = "http://127.0.0.1:4747"
	}
	opts.URL = strings.TrimRight(opts.URL, "/")
	if opts.App == "" {
		opts.App = os.Getenv("NORESTART_APP")
	}
	if opts.Token == "" {
		opts.Token = os.Getenv("NORESTART_TOKEN")
	}
	if opts.Reconnect <= 0 {
		opts.Reconnect = 500 * time.Millisecond
	}
	if opts.MaxBackoff <= 0 {
		opts.MaxBackoff = 15 * time.Second
	}

	var lastID uint64
	backoff := opts.Reconnect

	for {
		if ctx.Err() != nil {
			return
		}
		client, baseURL := makeClientAndBase(opts.SocketPath, opts.URL)
		eventsURL := buildEventsURL(baseURL, opts.App)

		req, err := http.NewRequestWithContext(ctx, http.MethodGet, eventsURL, nil)
		if err != nil {
			sleepCtx(ctx, backoff)
			backoff = nextBackoff(backoff, opts.MaxBackoff)
			continue
		}
		req.Header.Set("Accept", "text/event-stream")
		if opts.Token != "" {
			req.Header.Set("Authorization", "Bearer "+opts.Token)
		}
		if lastID > 0 {
			req.Header.Set("Last-Event-ID", strconv.FormatUint(lastID, 10))
		}

		resp, err := client.Do(req)
		if err != nil {
			sleepCtx(ctx, backoff)
			backoff = nextBackoff(backoff, opts.MaxBackoff)
			continue
		}

		if resp.StatusCode == http.StatusNoContent || resp.StatusCode == http.StatusUnauthorized || resp.StatusCode == http.StatusForbidden {
			resp.Body.Close()
			return
		}
		if resp.StatusCode != http.StatusOK {
			resp.Body.Close()
			sleepCtx(ctx, backoff)
			backoff = nextBackoff(backoff, opts.MaxBackoff)
			continue
		}

		backoff = opts.Reconnect
		scanner := bufio.NewScanner(resp.Body)
		scanner.Buffer(make([]byte, 0, 64*1024), 1024*1024)
		for scanner.Scan() {
			line := scanner.Text()
			if strings.HasPrefix(line, "id: ") {
				if parsed, err := strconv.ParseUint(strings.TrimSpace(line[4:]), 10, 64); err == nil && parsed > lastID {
					lastID = parsed
				}
				continue
			}
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var ev Event
			if err := json.Unmarshal([]byte(line[6:]), &ev); err != nil {
				continue
			}
			if ev.ID > lastID {
				lastID = ev.ID
			}
			if opts.OnChange != nil {
				err := opts.OnChange(ev)
				status := StatusOK
				msg := "applied"
				if err != nil {
					status = StatusError
					msg = err.Error()
				}
				_ = SendAck(ctx, client, baseURL, opts.App, opts.Token, status, msg)
			}
		}
		resp.Body.Close()

		sleepCtx(ctx, backoff)
		backoff = nextBackoff(backoff, opts.MaxBackoff)
	}
}

// SendAck posts a standardized v1 ACK back to the norestart bus.
func SendAck(ctx context.Context, client *http.Client, baseURL, app, token, status, message string) error {
	if client == nil {
		client = http.DefaultClient
	}
	payload := map[string]any{
		"app":     app,
		"applied": status == StatusOK,
		"status":  status,
		"message": message,
	}
	data, err := json.Marshal(payload)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, strings.TrimRight(baseURL, "/")+"/ack", bytes.NewReader(data))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	return nil
}

func makeClientAndBase(socketPath, tcpURL string) (*http.Client, string) {
	if socketPath != "" {
		if _, err := os.Stat(socketPath); err == nil {
			tr := &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", socketPath)
				},
			}
			return &http.Client{Transport: tr}, "http://localhost"
		}
	}
	return &http.Client{}, strings.TrimRight(tcpURL, "/")
}

func buildEventsURL(baseURL, app string) string {
	q := url.Values{}
	if app != "" {
		q.Set("app", app)
	}
	if encoded := q.Encode(); encoded != "" {
		return baseURL + "/events?" + encoded
	}
	return baseURL + "/events"
}

func nextBackoff(curr, max time.Duration) time.Duration {
	next := curr * 2
	if next > max {
		return max
	}
	return next
}

func sleepCtx(ctx context.Context, d time.Duration) {
	t := time.NewTimer(d)
	defer t.Stop()
	select {
	case <-ctx.Done():
	case <-t.C:
	}
}
