// Package norestart is a zero-dependency drop-in client SDK for any Go app.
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
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"
)

// Event matches the payload emitted by the norestart bus.
type Event struct {
	Type      string    `json:"type"`
	App       string    `json:"app"`
	Event     string    `json:"event"`
	Paths     []string  `json:"paths"`
	Timestamp time.Time `json:"timestamp"`
}

// Options configures the drop-in client.
type Options struct {
	URL       string
	App       string
	Token     string
	Reconnect time.Duration
	OnChange  func(Event) error
}

// Connect subscribes to the local norestart SSE bus until ctx is cancelled.
func Connect(ctx context.Context, opts Options) {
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
		opts.Reconnect = 2 * time.Second
	}

	q := url.Values{}
	if opts.App != "" {
		q.Set("app", opts.App)
	}
	if opts.Token != "" {
		q.Set("token", opts.Token)
	}
	eventsURL := opts.URL + "/events"
	if encoded := q.Encode(); encoded != "" {
		eventsURL += "?" + encoded
	}

	client := &http.Client{}
	for {
		if ctx.Err() != nil {
			return
		}
		req, err := http.NewRequestWithContext(ctx, http.MethodGet, eventsURL, nil)
		if err != nil {
			time.Sleep(opts.Reconnect)
			continue
		}
		if opts.Token != "" {
			req.Header.Set("Authorization", "Bearer "+opts.Token)
		}
		resp, err := client.Do(req)
		if err != nil {
			time.Sleep(opts.Reconnect)
			continue
		}

		scanner := bufio.NewScanner(resp.Body)
		for scanner.Scan() {
			line := scanner.Text()
			if !strings.HasPrefix(line, "data: ") {
				continue
			}
			var ev Event
			if err := json.Unmarshal([]byte(line[6:]), &ev); err != nil {
				continue
			}
			if opts.OnChange != nil {
				err := opts.OnChange(ev)
				sendAck(ctx, client, opts, err)
			}
		}
		resp.Body.Close()

		select {
		case <-ctx.Done():
			return
		case <-time.After(opts.Reconnect):
		}
	}
}

func sendAck(ctx context.Context, client *http.Client, opts Options, applyErr error) {
	payload := map[string]any{
		"app":     opts.App,
		"applied": applyErr == nil,
		"message": "applied",
	}
	if applyErr != nil {
		payload["message"] = applyErr.Error()
	}
	data, _ := json.Marshal(payload)
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, opts.URL+"/ack", bytes.NewReader(data))
	if err != nil {
		return
	}
	req.Header.Set("Content-Type", "application/json")
	if opts.Token != "" {
		req.Header.Set("Authorization", "Bearer "+opts.Token)
	}
	resp, err := client.Do(req)
	if err == nil {
		resp.Body.Close()
	}
}
