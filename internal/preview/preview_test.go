package preview

import (
	"bufio"
	"encoding/json"
	"io"
	"net/http"
	"net/http/httptest"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"
)

func TestInjectScriptBeforeBody(t *testing.T) {
	in := []byte("<html><body><h1>hi</h1></body></html>")
	out := string(InjectScript(in))
	if !strings.Contains(out, EventsPath) {
		t.Fatalf("expected SSE endpoint in injected HTML, got %s", out)
	}
	if !strings.HasSuffix(out, "</body></html>") {
		t.Fatalf("expected script before </body>, got %s", out)
	}
}

func TestStaticHandlerInjectsHTMLAndServesCSS(t *testing.T) {
	dir := t.TempDir()
	if err := os.WriteFile(filepath.Join(dir, "index.html"), []byte("<html><body><link rel='stylesheet' href='a.css'></body></html>"), 0o644); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(dir, "a.css"), []byte("body { color: red; }"), 0o644); err != nil {
		t.Fatal(err)
	}

	hub := NewHub()
	srv := httptest.NewServer(NewStaticHandler(dir, hub))
	defer srv.Close()

	resp, err := http.Get(srv.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), EventsPath) {
		t.Fatalf("expected injected SSE script in index.html, got: %s", body)
	}

	cssResp, err := http.Get(srv.URL + "/a.css")
	if err != nil {
		t.Fatal(err)
	}
	defer cssResp.Body.Close()
	cssBody, _ := io.ReadAll(cssResp.Body)
	if strings.Contains(string(cssBody), "<script>") {
		t.Fatalf("CSS should not be injected with script tags")
	}
}

func TestProxyHandlerInjectsAndUpdatesContentLength(t *testing.T) {
	upstream := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		if r.Header.Get("Accept-Encoding") != "" {
			t.Errorf("expected Accept-Encoding stripped, got %q", r.Header.Get("Accept-Encoding"))
		}
		w.Header().Set("Content-Type", "text/html; charset=utf-8")
		_, _ = w.Write([]byte("<html><body>ok</body></html>"))
	}))
	defer upstream.Close()

	u, _ := url.Parse(upstream.URL)
	hub := NewHub()
	proxy := httptest.NewServer(NewProxyHandler(u, hub))
	defer proxy.Close()

	resp, err := http.Get(proxy.URL + "/")
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()
	body, _ := io.ReadAll(resp.Body)
	if !strings.Contains(string(body), EventsPath) {
		t.Fatalf("expected injected script on proxied HTML")
	}
	if resp.ContentLength != int64(len(body)) {
		t.Fatalf("expected Content-Length=%d, got %d", len(body), resp.ContentLength)
	}
}

func TestHubBroadcastCSSOnlyVsHTML(t *testing.T) {
	hub := NewHub()
	srv := httptest.NewServer(NewStaticHandler(t.TempDir(), hub))
	defer srv.Close()

	resp, err := http.Get(srv.URL + EventsPath)
	if err != nil {
		t.Fatal(err)
	}
	defer resp.Body.Close()

	reader := bufio.NewReader(resp.Body)
	readNext := func() ChangeEvent {
		t.Helper()
		deadline := time.Now().Add(2 * time.Second)
		for time.Now().Before(deadline) {
			line, err := reader.ReadString('\n')
			if err != nil {
				t.Fatalf("read sse: %v", err)
			}
			if strings.HasPrefix(line, "data: ") {
				var ev ChangeEvent
				if err := json.Unmarshal([]byte(strings.TrimPrefix(line, "data: ")), &ev); err != nil {
					t.Fatal(err)
				}
				return ev
			}
		}
		t.Fatal("timed out waiting for SSE event")
		return ChangeEvent{}
	}

	hub.Broadcast([]string{"style.css"})
	ev1 := readNext()
	if !ev1.CSSOnly {
		t.Fatalf("expected css_only=true for style.css, got %+v", ev1)
	}

	hub.Broadcast([]string{"index.html"})
	ev2 := readNext()
	if ev2.CSSOnly {
		t.Fatalf("expected css_only=false for index.html, got %+v", ev2)
	}
}

func TestRejectsNonLoopbackHost(t *testing.T) {
	hub := NewHub()
	req := httptest.NewRequest(http.MethodGet, "http://evil.example/", nil)
	req.Host = "evil.example"
	rec := httptest.NewRecorder()
	NewStaticHandler(t.TempDir(), hub).ServeHTTP(rec, req)
	if rec.Code != http.StatusForbidden {
		t.Fatalf("expected 403 for non-loopback host, got %d", rec.Code)
	}
}
