package main

import (
	"bytes"
	"context"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"net"
	"net/http"
	"net/url"
	"os"
	"os/exec"
	"os/signal"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Rutytoi220/norestart/internal/apply"
	"github.com/Rutytoi220/norestart/internal/bus"
	"github.com/Rutytoi220/norestart/internal/config"
	"github.com/Rutytoi220/norestart/internal/presets"
	"github.com/Rutytoi220/norestart/internal/preview"
	"github.com/Rutytoi220/norestart/internal/watcher"
	"github.com/Rutytoi220/norestart/sdk"
)

const version = "0.4.0"

func randomToken() (string, error) {
	b := make([]byte, 24)
	if _, err := rand.Read(b); err != nil {
		return "", err
	}
	return hex.EncodeToString(b), nil
}

func main() {
	if len(os.Args) < 2 {
		printUsage()
		os.Exit(0)
	}

	var err error
	switch os.Args[1] {
	case "init":
		err = cmdInit(os.Args[2:])
	case "presets":
		cmdPresets()
	case "sdk":
		err = cmdSDK(os.Args[2:])
	case "watch":
		err = cmdWatch(os.Args[2:])
	case "serve":
		err = cmdServe(os.Args[2:])
	case "run":
		err = cmdRun(os.Args[2:])
	case "emit":
		err = cmdEmit(os.Args[2:])
	case "status":
		err = cmdStatus(os.Args[2:])
	case "doctor":
		err = cmdDoctor(os.Args[2:])
	case "preview":
		err = cmdPreview(os.Args[2:])
	case "proxy":
		err = cmdProxy(os.Args[2:])
	case "version", "-v", "--version":
		fmt.Printf("norestart v%s\n", version)
	case "help", "-h", "--help":
		printUsage()
	default:
		fmt.Fprintf(os.Stderr, "unknown command: %s\n\n", os.Args[1])
		printUsage()
		os.Exit(1)
	}

	if err != nil && !errors.Is(err, context.Canceled) {
		fmt.Fprintf(os.Stderr, "error: %v\n", err)
		os.Exit(1)
	}
}

func printUsage() {
	fmt.Print(`norestart — universal live-reload & hot-apply engine for any app (Protocol v1)

Usage:
  norestart init [--preset <name> | --detect] [--out norestart.json]  Create a config file
  norestart presets                                                   List built-in app presets
  norestart sdk list                                                  List bundled drop-in SDKs
  norestart sdk <lang> [--out <dir>]                                  Extract an SDK into your project
  norestart watch [-c file] [--socket path] [--listen addr] [--poll]  Watch files & apply changes live
  norestart serve [--socket path] [--listen addr] [--no-tcp]          Run only the local SSE event bus
  norestart run [-c file] [--watch path] [--poll] -- <command...>     Run an app with NORESTART_* env vars
  norestart emit --app <name> [--socket path] [--url url]             Manually trigger a live reload event
  norestart status [--socket path] [--url url] [--token tok]          Show bus status, events & ACK statuses
  norestart doctor [-c file]                                          Validate config, sockets, paths & tools
  norestart preview <dir> [--port 3000] [--host 127.0.0.1] [--poll]   Zero-line static Live Preview (CSS hot-swap)
  norestart proxy <upstream-url> [--port 3000] [--watch dir] [--poll] Reverse-proxy any dev server with live reload
  norestart version                                                   Print version

Examples:
  norestart init --detect
  norestart sdk python --out ./src
  norestart watch
  norestart run --watch ./plugins -- node server.js
`)
}

type sdkSpec struct {
	Lang        string
	Description string
	Dir         string
	Hint        string
}

var sdkCatalog = []sdkSpec{
	{Lang: "js", Description: "Node.js (Unix socket + TCP), Electron, WebExtensions, TypeScript defs", Dir: "js", Hint: "import { connect } from './norestart.js'"},
	{Lang: "python", Description: "Zero-dep stdlib HTTP/AF_UNIX + TCP client + pyproject.toml", Dir: "python", Hint: "from norestart import connect"},
	{Lang: "go", Description: "Zero-dep Go package (UDS + TCP + Last-Event-ID + tests)", Dir: "go", Hint: "go norestart.Connect(ctx, norestart.Options{...})"},
	{Lang: "rust", Description: "Zero-dep Rust std client (UnixStream + TCP + Cargo.toml)", Dir: "rust", Hint: "norestart::spawn_listener(\"app\", |ev| { ... })"},
	{Lang: "c", Description: "Single-header stb-style C99/C++ library (POSIX UDS + TCP)", Dir: "c", Hint: "#define NORESTART_IMPLEMENTATION\n#include \"norestart.h\""},
	{Lang: "lua", Description: "Zero-dep Lua module (Neovim vim.uv pipe + curl fallback)", Dir: "lua", Hint: "require('norestart').connect({ app = 'nvim', ... })"},
	{Lang: "shell", Description: "POSIX/Bash curl SSE listener (UDS + TCP + backoff)", Dir: "shell", Hint: "./norestart.sh my-app 'reload-cmd'"},
}

func cmdSDK(args []string) error {
	if len(args) == 0 || args[0] == "list" {
		fmt.Println("Available drop-in SDKs (embedded in binary):")
		for _, s := range sdkCatalog {
			fmt.Printf("  %-8s  %s\n", s.Lang, s.Description)
		}
		fmt.Println("\nExtract into your project with: norestart sdk <lang> [--out <dir>]")
		return nil
	}
	lang := strings.ToLower(args[0])
	fsFlag := flag.NewFlagSet("sdk", flag.ContinueOnError)
	outDir := fsFlag.String("out", ".", "destination directory")
	if err := fsFlag.Parse(args[1:]); err != nil {
		return err
	}

	var spec *sdkSpec
	for i := range sdkCatalog {
		if sdkCatalog[i].Lang == lang {
			spec = &sdkCatalog[i]
			break
		}
	}
	if spec == nil {
		return fmt.Errorf("unknown SDK %q (run `norestart sdk list`)", lang)
	}

	if err := os.MkdirAll(*outDir, 0o755); err != nil {
		return err
	}
	entries, err := fs.ReadDir(sdk.Files, spec.Dir)
	if err != nil {
		return fmt.Errorf("read embedded SDK %s: %w", spec.Dir, err)
	}
	var written []string
	for _, entry := range entries {
		if entry.IsDir() {
			continue
		}
		src := spec.Dir + "/" + entry.Name()
		data, err := sdk.Files.ReadFile(src)
		if err != nil {
			return err
		}
		dst := filepath.Join(*outDir, entry.Name())
		mode := os.FileMode(0o644)
		if strings.HasSuffix(entry.Name(), ".sh") {
			mode = 0o755
		}
		if err := os.WriteFile(dst, data, mode); err != nil {
			return err
		}
		written = append(written, dst)
	}
	fmt.Printf("extracted %s SDK (%d file(s)):\n", spec.Lang, len(written))
	for _, p := range written {
		fmt.Printf("  %s\n", p)
	}
	fmt.Printf("\nQuick usage:\n  %s\n", strings.ReplaceAll(spec.Hint, "\n", "\n  "))
	return nil
}

func detectProject(dir string) (preset string, suggestedSDK string, reason string) {
	exists := func(name string) bool {
		_, err := os.Stat(filepath.Join(dir, name))
		return err == nil
	}
	switch {
	case exists("Cargo.toml"):
		return "generic", "rust", "detected Cargo.toml"
	case exists("go.mod"):
		return "generic", "go", "detected go.mod"
	case exists("pyproject.toml") || exists("requirements.txt"):
		return "generic", "python", "detected Python project"
	case exists("package.json"):
		return "electron", "js", "detected package.json"
	case exists("CMakeLists.txt") || exists("Makefile"):
		return "generic", "c", "detected C/C++ build file"
	case exists("hyprland.lua") || exists("hyprland.conf"):
		return "hyprland", "shell", "detected Hyprland config"
	case exists("dunstrc"):
		return "dunst", "shell", "detected dunstrc"
	case exists("init.lua"):
		return "generic", "lua", "detected init.lua"
	default:
		return "generic", "js", "no specific project marker found"
	}
}

func cmdInit(args []string) error {
	fsFlag := flag.NewFlagSet("init", flag.ContinueOnError)
	presetName := fsFlag.String("preset", "generic", "preset name (run `norestart presets`)")
	detect := fsFlag.Bool("detect", false, "auto-detect project language/app in current directory")
	out := fsFlag.String("out", "norestart.json", "output config file path")
	force := fsFlag.Bool("force", false, "overwrite existing config file")
	if err := fsFlag.Parse(args); err != nil {
		return err
	}

	if !*force {
		if _, err := os.Stat(*out); err == nil {
			return fmt.Errorf("%s already exists (pass --force to overwrite)", *out)
		}
	}

	var suggestedSDK string
	if *detect {
		p, sdkLang, reason := detectProject(".")
		*presetName = p
		suggestedSDK = sdkLang
		fmt.Printf("detect: %s -> preset=%q, suggested SDK=%q\n", reason, p, sdkLang)
	}

	preset, err := presets.Get(*presetName)
	if err != nil {
		return err
	}

	cfg := &config.Config{
		Listen: config.DefaultListen,
		Socket: config.DefaultSocketPath(),
		Apps:   []config.AppConfig{preset.Config},
	}
	if err := config.Save(*out, cfg); err != nil {
		return err
	}
	fmt.Printf("created %s using preset %q\n", *out, preset.Name)
	if suggestedSDK != "" {
		fmt.Printf("next: run `norestart sdk %s` to drop the SDK into your project\n", suggestedSDK)
	}
	fmt.Println("run `norestart watch` to start watching and applying changes live.")
	return nil
}

func cmdPresets() {
	fmt.Println("Available presets:")
	for _, p := range presets.List() {
		fmt.Printf("  %-10s  %s\n", p.Name, p.Description)
	}
}

func resolveBusEndpoints(cfgSocket, flagSocket, cfgListen, flagListen string, noTCP, forceTCP bool) (sockPath, tcpAddr string) {
	sockPath = flagSocket
	if sockPath == "" {
		sockPath = os.Getenv("NORESTART_SOCKET")
	}
	if sockPath == "" {
		sockPath = cfgSocket
	}
	if sockPath == "" && runtime.GOOS != "windows" {
		sockPath = config.DefaultSocketPath()
	}

	tcpEnabled := !noTCP || forceTCP
	if tcpEnabled {
		tcpAddr = flagListen
		if tcpAddr == "" {
			tcpAddr = cfgListen
		}
		if tcpAddr == "" {
			tcpAddr = config.DefaultListen
		}
	}
	return sockPath, tcpAddr
}

func cmdServe(args []string) error {
	fsFlag := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := fsFlag.String("listen", config.DefaultListen, "TCP loopback listen address")
	socketPath := fsFlag.String("socket", "", "Unix domain socket path (default on Unix: $XDG_RUNTIME_DIR/norestart/norestart.sock)")
	noTCP := fsFlag.Bool("no-tcp", false, "disable TCP loopback listener")
	forceTCP := fsFlag.Bool("tcp", false, "explicitly enable TCP loopback listener")
	token := fsFlag.String("token", os.Getenv("NORESTART_TOKEN"), "optional shared auth token")
	if err := fsFlag.Parse(args); err != nil {
		return err
	}

	if *token == "" {
		fmt.Fprintln(os.Stderr, "warning: norestart serve running without auth token (set --token or NORESTART_TOKEN to require Bearer auth)")
	}

	sock, tcpAddr := resolveBusEndpoints("", *socketPath, "", *listen, *noTCP, *forceTCP)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	b := bus.NewDual(sock, tcpAddr, *token)
	b.SetCallbacks(
		func(ev bus.Event) {
			fmt.Printf("[emit] id=%d app=%s event=%s paths=%v\n", ev.ID, ev.App, ev.Event, ev.Paths)
		},
		func(ack bus.Ack) {
			fmt.Printf("[ack] app=%s status=%s %s\n", ack.App, ack.Status, ack.Message)
		},
	)
	if err := b.Start(ctx); err != nil {
		return err
	}
	fmt.Printf("norestart v%s bus ready:\n", version)
	if b.SocketPath() != "" {
		fmt.Printf("  unix: %s\n", b.SocketPath())
	}
	if b.Addr() != "" {
		fmt.Printf("  tcp:  http://%s\n", b.Addr())
	}
	<-ctx.Done()
	return nil
}

func cmdWatch(args []string) error {
	fsFlag := flag.NewFlagSet("watch", flag.ContinueOnError)
	cfgPath := fsFlag.String("c", "", "config file path (default: norestart.json)")
	listen := fsFlag.String("listen", "", "override TCP listen address")
	socketPath := fsFlag.String("socket", "", "override Unix domain socket path")
	noTCP := fsFlag.Bool("no-tcp", false, "disable TCP loopback listener")
	forceTCP := fsFlag.Bool("tcp", false, "explicitly enable TCP loopback listener")
	poll := fsFlag.Bool("poll", false, "force polling watcher instead of native inotify")
	token := fsFlag.String("token", "", "override shared auth token")
	if err := fsFlag.Parse(args); err != nil {
		return err
	}

	path := *cfgPath
	if path == "" {
		found, err := config.FindDefault()
		if err != nil {
			return err
		}
		path = found
	}
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	if *token != "" {
		cfg.Token = *token
	} else if cfg.Token == "" {
		cfg.Token = os.Getenv("NORESTART_TOKEN")
	}
	if cfg.Token == "" {
		fmt.Fprintln(os.Stderr, "warning: norestart watch running without auth token (set --token, NORESTART_TOKEN, or config \"token\" to require Bearer auth)")
	}
	if *poll {
		for i := range cfg.Apps {
			cfg.Apps[i].Poll = true
		}
	}

	sock, tcpAddr := resolveBusEndpoints(cfg.Socket, *socketPath, cfg.Listen, *listen, cfg.NoTCP || *noTCP, *forceTCP)
	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	b := bus.NewDual(sock, tcpAddr, cfg.Token)
	b.SetCallbacks(
		func(ev bus.Event) {
			fmt.Printf("[emit] id=%d app=%s event=%s paths=%v\n", ev.ID, ev.App, ev.Event, ev.Paths)
		},
		func(ack bus.Ack) {
			fmt.Printf("[ack] app=%s status=%s %s\n", ack.App, ack.Status, ack.Message)
		},
	)
	if err := b.Start(ctx); err != nil {
		return err
	}
	fmt.Printf("norestart v%s watching %d app(s):\n", version, len(cfg.Apps))
	if b.SocketPath() != "" {
		fmt.Printf("  unix: %s\n", b.SocketPath())
	}
	if b.Addr() != "" {
		fmt.Printf("  tcp:  http://%s\n", b.Addr())
	}

	runner := apply.NewRunner(b)
	startWatchers(ctx, cfg, runner)
	<-ctx.Done()
	return nil
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func cmdRun(args []string) error {
	var flagArgs, childCmd []string
	for i, a := range args {
		if a == "--" {
			flagArgs = args[:i]
			childCmd = args[i+1:]
			break
		}
	}
	if childCmd == nil {
		flagArgs = args
	}

	fsFlag := flag.NewFlagSet("run", flag.ContinueOnError)
	cfgPath := fsFlag.String("c", "", "optional config file path")
	appName := fsFlag.String("app", "app", "app name")
	listen := fsFlag.String("listen", config.DefaultListen, "TCP loopback listen address")
	socketPath := fsFlag.String("socket", "", "Unix domain socket path")
	noTCP := fsFlag.Bool("no-tcp", false, "disable TCP loopback listener")
	forceTCP := fsFlag.Bool("tcp", false, "explicitly enable TCP loopback listener")
	poll := fsFlag.Bool("poll", false, "force polling watcher instead of native inotify")
	token := fsFlag.String("token", "", "optional shared auth token")
	restartOnChange := fsFlag.Bool("restart", false, "also restart the child process on change (fallback mode)")
	var watchPaths multiFlag
	fsFlag.Var(&watchPaths, "watch", "path to watch (repeatable)")
	if err := fsFlag.Parse(flagArgs); err != nil {
		return err
	}

	var cfg *config.Config
	if *cfgPath != "" {
		loaded, err := config.Load(*cfgPath)
		if err != nil {
			return err
		}
		cfg = loaded
		if len(childCmd) == 0 && len(cfg.Apps[0].Command) > 0 {
			childCmd = cfg.Apps[0].Command
			*appName = cfg.Apps[0].Name
		}
	} else {
		if len(watchPaths) == 0 {
			watchPaths = multiFlag{"."}
		}
		steps := []config.ApplyStep{{Type: "bus"}}
		if *restartOnChange {
			steps = append(steps, config.ApplyStep{Type: "restart"})
		}
		cfg = &config.Config{
			Listen: *listen,
			Socket: *socketPath,
			NoTCP:  *noTCP,
			Token:  *token,
			Apps: []config.AppConfig{
				{
					Name:       *appName,
					Watch:      watchPaths,
					DebounceMs: 250,
					Poll:       *poll,
					Apply:      steps,
				},
			},
		}
		cfg.ApplyDefaults()
	}
	if *poll {
		for i := range cfg.Apps {
			cfg.Apps[i].Poll = true
		}
	}

	if len(childCmd) == 0 {
		return errors.New("missing command to run (use `norestart run --watch ./src -- <command>`)")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	if cfg.Token == "" {
		if tok, err := randomToken(); err == nil {
			cfg.Token = tok
		}
	}

	sock, tcpAddr := resolveBusEndpoints(cfg.Socket, *socketPath, cfg.Listen, *listen, cfg.NoTCP || *noTCP, *forceTCP)
	b := bus.NewDual(sock, tcpAddr, cfg.Token)
	b.SetCallbacks(nil, func(ack bus.Ack) {
		fmt.Printf("[ack] app=%s status=%s %s\n", ack.App, ack.Status, ack.Message)
	})
	if err := b.Start(ctx); err != nil {
		return err
	}
	busURL := ""
	if b.Addr() != "" {
		busURL = "http://" + b.Addr()
	}
	fmt.Printf("norestart v%s running %q (app=%s)\n", version, strings.Join(childCmd, " "), *appName)

	var (
		mu   sync.Mutex
		proc *exec.Cmd
	)

	startProc := func() error {
		c := exec.CommandContext(ctx, childCmd[0], childCmd[1:]...)
		c.Stdin = os.Stdin
		c.Stdout = os.Stdout
		c.Stderr = os.Stderr
		c.Env = append(os.Environ(),
			"NORESTART_SOCKET="+b.SocketPath(),
			"NORESTART_URL="+busURL,
			"NORESTART_APP="+*appName,
			"NORESTART_TOKEN="+cfg.Token,
		)
		if err := c.Start(); err != nil {
			return err
		}
		mu.Lock()
		proc = c
		mu.Unlock()
		return nil
	}

	restartProc := func(_ string) error {
		mu.Lock()
		old := proc
		mu.Unlock()
		if old != nil && old.Process != nil {
			_ = old.Process.Signal(syscall.SIGTERM)
			done := make(chan struct{})
			go func() {
				_ = old.Wait()
				close(done)
			}()
			select {
			case <-done:
			case <-time.After(3 * time.Second):
				_ = old.Process.Kill()
			}
		}
		return startProc()
	}

	if err := startProc(); err != nil {
		return fmt.Errorf("start command: %w", err)
	}

	runner := apply.NewRunner(b)
	runner.RestartFn = restartProc
	startWatchers(ctx, cfg, runner)

	exitCh := make(chan error, 1)
	go func() {
		mu.Lock()
		c := proc
		mu.Unlock()
		if c != nil {
			exitCh <- c.Wait()
		}
	}()

	select {
	case <-ctx.Done():
		return nil
	case err := <-exitCh:
		if *restartOnChange {
			<-ctx.Done()
			return nil
		}
		return err
	}
}

func startWatchers(ctx context.Context, cfg *config.Config, runner *apply.Runner) {
	for _, app := range cfg.Apps {
		app := app
		mode := "native"
		if app.Poll || runtime.GOOS != "linux" {
			mode = "poll"
		}
		fmt.Printf("  watching %-12s paths=%v mode=%s apply=%d step(s)\n", app.Name, app.Watch, mode, len(app.Apply))
		go func() {
			opts := watcher.Options{
				Paths:      app.Watch,
				Include:    app.Include,
				Exclude:    app.Exclude,
				Interval:   time.Duration(app.IntervalMs) * time.Millisecond,
				Debounce:   time.Duration(app.DebounceMs) * time.Millisecond,
				HashDedupe: app.HashDedupe,
				Poll:       app.Poll,
			}
			_ = watcher.Watch(ctx, opts, func(ch watcher.Change) {
				ev := bus.Event{
					Type:      "change",
					App:       app.Name,
					Event:     ch.Kind,
					Paths:     ch.Paths,
					Timestamp: ch.Timestamp,
				}
				logs, _ := runner.Execute(ctx, app, ev)
				fmt.Printf("[%s] %s (%d file(s)): %s\n",
					app.Name, ch.Kind, len(ch.Paths), strings.Join(logs, " | "))
			})
		}()
	}
}

func makeClientForProbe(sockFlag, urlFlag string) (*http.Client, string, string) {
	sock := sockFlag
	if sock == "" {
		sock = os.Getenv("NORESTART_SOCKET")
	}
	if sock == "" && runtime.GOOS != "windows" {
		sock = config.DefaultSocketPath()
	}
	if sock != "" {
		if conn, err := net.DialTimeout("unix", sock, 200*time.Millisecond); err == nil {
			_ = conn.Close()
			tr := &http.Transport{
				DialContext: func(ctx context.Context, _, _ string) (net.Conn, error) {
					var d net.Dialer
					return d.DialContext(ctx, "unix", sock)
				},
			}
			return &http.Client{Transport: tr, Timeout: 3 * time.Second}, "http://localhost", "unix:" + sock
		}
	}
	base := urlFlag
	if base == "" {
		base = os.Getenv("NORESTART_URL")
	}
	if base == "" {
		base = "http://" + config.DefaultListen
	}
	base = strings.TrimRight(base, "/")
	return &http.Client{Timeout: 3 * time.Second}, base, "tcp:" + base
}

func cmdEmit(args []string) error {
	fsFlag := flag.NewFlagSet("emit", flag.ContinueOnError)
	sockFlag := fsFlag.String("socket", "", "Unix domain socket path")
	urlFlag := fsFlag.String("url", "", "norestart bus TCP URL")
	app := fsFlag.String("app", "", "target app name")
	event := fsFlag.String("event", "manual", "event kind")
	token := fsFlag.String("token", os.Getenv("NORESTART_TOKEN"), "optional shared auth token")
	var paths multiFlag
	fsFlag.Var(&paths, "path", "changed path (repeatable)")
	if err := fsFlag.Parse(args); err != nil {
		return err
	}

	payload := bus.Event{
		Type:      "change",
		App:       *app,
		Event:     *event,
		Paths:     paths,
		Timestamp: time.Now().UTC(),
	}
	body, err := json.Marshal(payload)
	if err != nil {
		return err
	}

	client, base, label := makeClientForProbe(*sockFlag, *urlFlag)
	endpoint := base + "/emit"
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if *token != "" {
		req.Header.Set("Authorization", "Bearer "+*token)
	}

	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", label, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("emit failed with status %d", resp.StatusCode)
	}
	fmt.Printf("emitted %s event for app=%q via %s\n", *event, *app, label)
	return nil
}

func cmdStatus(args []string) error {
	fsFlag := flag.NewFlagSet("status", flag.ContinueOnError)
	sockFlag := fsFlag.String("socket", "", "Unix domain socket path")
	urlFlag := fsFlag.String("url", "", "norestart bus TCP URL")
	token := fsFlag.String("token", os.Getenv("NORESTART_TOKEN"), "optional shared auth token")
	if err := fsFlag.Parse(args); err != nil {
		return err
	}

	client, base, label := makeClientForProbe(*sockFlag, *urlFlag)
	endpoint := base + "/history"
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	if *token != "" {
		req.Header.Set("Authorization", "Bearer "+*token)
	}
	resp, err := client.Do(req)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", label, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("status check failed with HTTP %d", resp.StatusCode)
	}
	var res struct {
		OK            bool        `json:"ok"`
		SchemaVersion int         `json:"schema_version"`
		Revision      uint64      `json:"revision"`
		Subscribers   int         `json:"subscribers"`
		Events        []bus.Event `json:"events"`
		Acks          []bus.Ack   `json:"acks"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return err
	}
	fmt.Printf("norestart bus (%s): ok=%v schema=v%d revision=%d subscribers=%d events=%d acks=%d\n",
		label, res.OK, res.SchemaVersion, res.Revision, res.Subscribers, len(res.Events), len(res.Acks))
	if len(res.Events) > 0 {
		fmt.Println("Recent events:")
		start := len(res.Events) - 5
		if start < 0 {
			start = 0
		}
		for _, ev := range res.Events[start:] {
			fmt.Printf("  #%d %s  app=%s event=%s files=%d\n", ev.ID, ev.Timestamp.Format("15:04:05"), ev.App, ev.Event, len(ev.Paths))
		}
	}
	if len(res.Acks) > 0 {
		fmt.Println("Recent acks:")
		start := len(res.Acks) - 5
		if start < 0 {
			start = 0
		}
		for _, a := range res.Acks[start:] {
			st := a.Status
			if st == "" {
				if a.Applied {
					st = bus.AckStatusOK
				} else {
					st = bus.AckStatusError
				}
			}
			fmt.Printf("  app=%s status=%s %s\n", a.App, st, a.Message)
		}
	}
	return nil
}

func cmdDoctor(args []string) error {
	fsFlag := flag.NewFlagSet("doctor", flag.ContinueOnError)
	cfgPath := fsFlag.String("c", "", "config file path (default: norestart.json)")
	if err := fsFlag.Parse(args); err != nil {
		return err
	}
	path := *cfgPath
	if path == "" {
		found, err := config.FindDefault()
		if err != nil {
			return err
		}
		path = found
	}
	cfg, err := config.Load(path)
	if err != nil {
		return err
	}
	fmt.Printf("config: OK (%s, %d app(s))\n", path, len(cfg.Apps))
	warnings := 0

	// Probe Unix socket and TCP bus connectivity.
	sock := cfg.Socket
	if sock == "" && runtime.GOOS != "windows" {
		sock = config.DefaultSocketPath()
	}
	if sock != "" {
		if conn, err := net.DialTimeout("unix", sock, 200*time.Millisecond); err == nil {
			_ = conn.Close()
			fmt.Printf("  OK   live unix socket: %s\n", sock)
		} else {
			fmt.Printf("  INFO unix socket not currently listening: %s\n", sock)
		}
	}
	if !cfg.NoTCP {
		if conn, err := net.DialTimeout("tcp", cfg.Listen, 200*time.Millisecond); err == nil {
			_ = conn.Close()
			fmt.Printf("  OK   live tcp bus: %s\n", cfg.Listen)
		} else {
			fmt.Printf("  INFO tcp bus not currently listening: %s\n", cfg.Listen)
		}
	}

	for _, app := range cfg.Apps {
		fmt.Printf("\n[%s] debounce=%dms interval=%dms hash_dedupe=%v poll=%v\n",
			app.Name, app.DebounceMs, app.IntervalMs, app.HashDedupe, app.Poll)
		for _, wp := range app.Watch {
			expanded := config.ExpandPath(wp)
			if _, err := os.Stat(expanded); err != nil {
				fmt.Printf("  WARN watch path missing: %s\n", expanded)
				warnings++
			} else {
				fmt.Printf("  OK   watch path: %s\n", expanded)
			}
		}
		if strings.TrimSpace(app.ValidateCmd) != "" {
			fields := strings.Fields(app.ValidateCmd)
			if len(fields) > 0 {
				if _, err := exec.LookPath(fields[0]); err != nil {
					fmt.Printf("  WARN validate_cmd binary not found in PATH: %s\n", fields[0])
					warnings++
				} else {
					fmt.Printf("  OK   validate_cmd binary: %s\n", fields[0])
				}
			}
		}
		for _, step := range app.Apply {
			switch strings.ToLower(step.Type) {
			case "signal":
				if _, err := exec.LookPath("pkill"); err != nil {
					fmt.Printf("  WARN signal step needs pkill (not found in PATH)\n")
					warnings++
				} else {
					fmt.Printf("  OK   signal %s -> %s (pkill found)\n", step.Signal, step.Process)
				}
			case "cmd":
				fields := strings.Fields(step.Cmd)
				if len(fields) > 0 {
					if _, err := exec.LookPath(fields[0]); err != nil {
						fmt.Printf("  WARN cmd binary not found in PATH: %s\n", fields[0])
						warnings++
					} else {
						fmt.Printf("  OK   cmd binary: %s\n", fields[0])
					}
				}
			default:
				fmt.Printf("  OK   apply step: %s\n", step.Type)
			}
		}
	}
	if warnings > 0 {
		fmt.Printf("\ndoctor finished with %d warning(s).\n", warnings)
	} else {
		fmt.Println("\ndoctor finished: all checks OK.")
	}
	return nil
}

func splitFlagAndPositional(args []string) (pos []string, flags []string) {
	// Allow `preview <dir> --port 3000` as well as `preview --port 3000 <dir>`
	for i := 0; i < len(args); i++ {
		a := args[i]
		if strings.HasPrefix(a, "-") {
			flags = append(flags, a)
			if !strings.Contains(a, "=") && (a == "--port" || a == "-port" || a == "--host" || a == "-host" || a == "--watch" || a == "-watch") && i+1 < len(args) {
				i++
				flags = append(flags, args[i])
			}
		} else {
			pos = append(pos, a)
		}
	}
	return pos, flags
}

func cmdPreview(args []string) error {
	pos, flagArgs := splitFlagAndPositional(args)
	fs := flag.NewFlagSet("preview", flag.ContinueOnError)
	port := fs.Int("port", 3000, "port to listen on")
	host := fs.String("host", "127.0.0.1", "host interface to bind (loopback default)")
	poll := fs.Bool("poll", false, "force polling file watcher")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	dir := "."
	if len(pos) > 0 {
		dir = pos[0]
	}
	absDir, err := filepath.Abs(dir)
	if err != nil {
		return err
	}
	info, err := os.Stat(absDir)
	if err != nil || !info.IsDir() {
		return fmt.Errorf("preview directory not found: %s", absDir)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	hub := preview.NewHub()
	go func() {
		_ = watcher.Watch(ctx, watcher.Options{
			Paths:    []string{absDir},
			Debounce: 120 * time.Millisecond,
			Poll:     *poll,
		}, func(ch watcher.Change) {
			fmt.Printf("[preview] %s: %s\n", ch.Kind, strings.Join(ch.Paths, ", "))
			hub.Broadcast(ch.Paths)
		})
	}()

	addr := net.JoinHostPort(*host, fmt.Sprintf("%d", *port))
	fmt.Printf("norestart preview v%s serving %s at http://%s\n", version, absDir, addr)
	return preview.ListenAndServe(ctx, addr, preview.NewStaticHandler(absDir, hub))
}

func cmdProxy(args []string) error {
	pos, flagArgs := splitFlagAndPositional(args)
	fs := flag.NewFlagSet("proxy", flag.ContinueOnError)
	port := fs.Int("port", 3000, "local proxy port")
	host := fs.String("host", "127.0.0.1", "host interface to bind (loopback default)")
	watchDir := fs.String("watch", ".", "directory to watch for reload events")
	poll := fs.Bool("poll", false, "force polling file watcher")
	if err := fs.Parse(flagArgs); err != nil {
		return err
	}
	if len(pos) < 1 {
		return fmt.Errorf("usage: norestart proxy http://127.0.0.1:<upstream> [--port 3000] [--watch dir]")
	}
	rawUpstream := pos[0]
	upstream, err := url.Parse(rawUpstream)
	if err != nil || upstream.Scheme == "" || upstream.Host == "" {
		return fmt.Errorf("invalid upstream URL: %s", rawUpstream)
	}

	ctx, stop := signal.NotifyContext(context.Background(), syscall.SIGINT, syscall.SIGTERM)
	defer stop()

	hub := preview.NewHub()
	if *watchDir != "" {
		absDir, err := filepath.Abs(*watchDir)
		if err == nil {
			if info, err := os.Stat(absDir); err == nil && info.IsDir() {
				go func() {
					_ = watcher.Watch(ctx, watcher.Options{
						Paths:    []string{absDir},
						Debounce: 120 * time.Millisecond,
						Poll:     *poll,
					}, func(ch watcher.Change) {
						fmt.Printf("[proxy] %s: %s\n", ch.Kind, strings.Join(ch.Paths, ", "))
						hub.Broadcast(ch.Paths)
					})
				}()
			}
		}
	}

	addr := net.JoinHostPort(*host, fmt.Sprintf("%d", *port))
	fmt.Printf("norestart proxy v%s forwarding http://%s -> %s\n", version, addr, upstream.String())
	return preview.ListenAndServe(ctx, addr, preview.NewProxyHandler(upstream, hub))
}
