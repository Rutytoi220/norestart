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
	"net/http"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"sync"
	"syscall"
	"time"

	"github.com/Rutytoi220/norestart/internal/apply"
	"github.com/Rutytoi220/norestart/internal/bus"
	"github.com/Rutytoi220/norestart/internal/config"
	"github.com/Rutytoi220/norestart/internal/presets"
	"github.com/Rutytoi220/norestart/internal/watcher"
)

const version = "0.2.0"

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
	fmt.Print(`norestart — universal live-reload & hot-apply engine for any app

Usage:
  norestart init [--preset <name>] [--out norestart.json]   Create a config file
  norestart presets                                         List built-in app presets
  norestart watch [-c file] [--listen addr] [--token tok]   Watch files & apply changes live
  norestart serve [--listen addr] [--token tok]             Run only the local SSE event bus
  norestart run [-c file] [--watch path] -- <command...>    Run an app with NORESTART_* env vars
  norestart emit --app <name> [--url http://127.0.0.1:4747] Manually trigger a live reload event
  norestart status [--url http://127.0.0.1:4747]            Show bus subscribers, recent events & acks
  norestart doctor [-c file]                                Validate config, watched paths & tools
  norestart version                                         Print version

Examples:
  norestart init --preset vesktop
  norestart init --preset floorp
  norestart watch
  norestart run --watch ./plugins -- node server.js
  norestart emit --app vesktop --path ~/.config/vesktop/plugins/my-plugin.js
`)
}

func cmdInit(args []string) error {
	fs := flag.NewFlagSet("init", flag.ContinueOnError)
	presetName := fs.String("preset", "generic", "preset name (generic, vesktop, floorp, electron, waybar, hyprland)")
	out := fs.String("out", "norestart.json", "output config file path")
	force := fs.Bool("force", false, "overwrite existing config file")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if !*force {
		if _, err := os.Stat(*out); err == nil {
			return fmt.Errorf("%s already exists (pass --force to overwrite)", *out)
		}
	}

	preset, err := presets.Get(*presetName)
	if err != nil {
		return err
	}

	cfg := &config.Config{
		Listen: config.DefaultListen,
		Apps:   []config.AppConfig{preset.Config},
	}
	if err := config.Save(*out, cfg); err != nil {
		return err
	}
	fmt.Printf("created %s using preset %q\n", *out, preset.Name)
	fmt.Println("run `norestart watch` to start watching and applying changes live.")
	return nil
}

func cmdPresets() {
	fmt.Println("Available presets:")
	for _, p := range presets.List() {
		fmt.Printf("  %-10s  %s\n", p.Name, p.Description)
	}
}

func cmdServe(args []string) error {
	fs := flag.NewFlagSet("serve", flag.ContinueOnError)
	listen := fs.String("listen", config.DefaultListen, "listen address")
	token := fs.String("token", os.Getenv("NORESTART_TOKEN"), "optional shared auth token")
	if err := fs.Parse(args); err != nil {
		return err
	}

	if *token == "" {
		fmt.Fprintln(os.Stderr, "warning: norestart serve running without auth token (set --token or NORESTART_TOKEN to require Bearer auth)")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	b := bus.New(*listen, *token)
	b.SetCallbacks(
		func(ev bus.Event) {
			fmt.Printf("[emit] app=%s event=%s paths=%v\n", ev.App, ev.Event, ev.Paths)
		},
		func(ack bus.Ack) {
			fmt.Printf("[ack] app=%s applied=%v %s\n", ack.App, ack.Applied, ack.Message)
		},
	)
	if err := b.Start(ctx); err != nil {
		return err
	}
	fmt.Printf("norestart bus listening on http://%s\n", b.Addr())
	fmt.Println("SSE endpoint: GET /events?app=<name>")
	<-ctx.Done()
	return nil
}

func cmdWatch(args []string) error {
	fs := flag.NewFlagSet("watch", flag.ContinueOnError)
	cfgPath := fs.String("c", "", "config file path (default: norestart.json)")
	listen := fs.String("listen", "", "override listen address")
	token := fs.String("token", "", "override shared auth token")
	if err := fs.Parse(args); err != nil {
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
	if *listen != "" {
		cfg.Listen = *listen
	}
	if *token != "" {
		cfg.Token = *token
	} else if cfg.Token == "" {
		cfg.Token = os.Getenv("NORESTART_TOKEN")
	}
	if cfg.Token == "" {
		fmt.Fprintln(os.Stderr, "warning: norestart watch running without auth token (set --token, NORESTART_TOKEN, or config \"token\" to require Bearer auth)")
	}

	ctx, stop := signal.NotifyContext(context.Background(), os.Interrupt, syscall.SIGTERM)
	defer stop()

	b := bus.New(cfg.Listen, cfg.Token)
	b.SetCallbacks(
		func(ev bus.Event) {
			fmt.Printf("[emit] app=%s event=%s paths=%v\n", ev.App, ev.Event, ev.Paths)
		},
		func(ack bus.Ack) {
			fmt.Printf("[ack] app=%s applied=%v %s\n", ack.App, ack.Applied, ack.Message)
		},
	)
	if err := b.Start(ctx); err != nil {
		return err
	}
	fmt.Printf("norestart v%s watching %d app(s) — bus on http://%s\n", version, len(cfg.Apps), b.Addr())

	runner := apply.NewRunner(b)
	startWatchers(ctx, cfg, runner)
	<-ctx.Done()
	return nil
}

type multiFlag []string

func (m *multiFlag) String() string     { return strings.Join(*m, ",") }
func (m *multiFlag) Set(v string) error { *m = append(*m, v); return nil }

func cmdRun(args []string) error {
	// Split at "--" so flags for the child command aren't eaten by FlagSet.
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

	fs := flag.NewFlagSet("run", flag.ContinueOnError)
	cfgPath := fs.String("c", "", "optional config file path")
	appName := fs.String("app", "app", "app name")
	listen := fs.String("listen", "127.0.0.1:4747", "bus listen address")
	token := fs.String("token", "", "optional shared auth token")
	restartOnChange := fs.Bool("restart", false, "also restart the child process on change (fallback mode)")
	var watchPaths multiFlag
	fs.Var(&watchPaths, "watch", "path to watch (repeatable)")
	if err := fs.Parse(flagArgs); err != nil {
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
			Token:  *token,
			Apps: []config.AppConfig{
				{
					Name:       *appName,
					Watch:      watchPaths,
					DebounceMs: 250,
					Apply:      steps,
				},
			},
		}
		cfg.ApplyDefaults()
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

	b := bus.New(cfg.Listen, cfg.Token)
	b.SetCallbacks(nil, func(ack bus.Ack) {
		fmt.Printf("[ack] app=%s applied=%v %s\n", ack.App, ack.Applied, ack.Message)
	})
	if err := b.Start(ctx); err != nil {
		return err
	}
	busURL := "http://" + b.Addr()
	fmt.Printf("norestart v%s running %q (app=%s, bus=%s)\n", version, strings.Join(childCmd, " "), *appName, busURL)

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

	// Wait for signal or initial child exit when not restarting.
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
		fmt.Printf("  watching %-12s paths=%v apply=%d step(s)\n", app.Name, app.Watch, len(app.Apply))
		go func() {
			opts := watcher.Options{
				Paths:      app.Watch,
				Include:    app.Include,
				Exclude:    app.Exclude,
				Interval:   time.Duration(app.IntervalMs) * time.Millisecond,
				Debounce:   time.Duration(app.DebounceMs) * time.Millisecond,
				HashDedupe: app.HashDedupe,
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

func cmdEmit(args []string) error {
	fs := flag.NewFlagSet("emit", flag.ContinueOnError)
	url := fs.String("url", "http://"+config.DefaultListen, "norestart bus URL")
	app := fs.String("app", "", "target app name")
	event := fs.String("event", "manual", "event kind")
	token := fs.String("token", os.Getenv("NORESTART_TOKEN"), "optional shared auth token")
	var paths multiFlag
	fs.Var(&paths, "path", "changed path (repeatable)")
	if err := fs.Parse(args); err != nil {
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

	endpoint := strings.TrimRight(*url, "/") + "/emit"
	req, err := http.NewRequest(http.MethodPost, endpoint, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	if *token != "" {
		req.Header.Set("Authorization", "Bearer "+*token)
	}

	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("emit failed with status %d", resp.StatusCode)
	}
	fmt.Printf("emitted %s event for app=%q\n", *event, *app)
	return nil
}

func cmdStatus(args []string) error {
	fs := flag.NewFlagSet("status", flag.ContinueOnError)
	url := fs.String("url", "http://"+config.DefaultListen, "norestart bus URL")
	token := fs.String("token", os.Getenv("NORESTART_TOKEN"), "optional shared auth token")
	if err := fs.Parse(args); err != nil {
		return err
	}

	endpoint := strings.TrimRight(*url, "/") + "/history"
	req, err := http.NewRequest(http.MethodGet, endpoint, nil)
	if err != nil {
		return err
	}
	if *token != "" {
		req.Header.Set("Authorization", "Bearer "+*token)
	}
	resp, err := http.DefaultClient.Do(req)
	if err != nil {
		return fmt.Errorf("connect to %s: %w", endpoint, err)
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("status check failed with HTTP %d", resp.StatusCode)
	}
	var res struct {
		OK          bool        `json:"ok"`
		Subscribers int         `json:"subscribers"`
		Events      []bus.Event `json:"events"`
		Acks        []bus.Ack   `json:"acks"`
	}
	if err := json.NewDecoder(resp.Body).Decode(&res); err != nil {
		return err
	}
	fmt.Printf("norestart bus: ok=%v subscribers=%d events=%d acks=%d\n", res.OK, res.Subscribers, len(res.Events), len(res.Acks))
	if len(res.Events) > 0 {
		fmt.Println("Recent events:")
		start := len(res.Events) - 5
		if start < 0 {
			start = 0
		}
		for _, ev := range res.Events[start:] {
			fmt.Printf("  %s  app=%s event=%s files=%d\n", ev.Timestamp.Format("15:04:05"), ev.App, ev.Event, len(ev.Paths))
		}
	}
	if len(res.Acks) > 0 {
		fmt.Println("Recent acks:")
		start := len(res.Acks) - 5
		if start < 0 {
			start = 0
		}
		for _, a := range res.Acks[start:] {
			fmt.Printf("  app=%s applied=%v %s\n", a.App, a.Applied, a.Message)
		}
	}
	return nil
}

func cmdDoctor(args []string) error {
	fs := flag.NewFlagSet("doctor", flag.ContinueOnError)
	cfgPath := fs.String("c", "", "config file path (default: norestart.json)")
	if err := fs.Parse(args); err != nil {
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
	for _, app := range cfg.Apps {
		fmt.Printf("\n[%s] debounce=%dms interval=%dms hash_dedupe=%v\n", app.Name, app.DebounceMs, app.IntervalMs, app.HashDedupe)
		for _, wp := range app.Watch {
			expanded := config.ExpandPath(wp)
			if _, err := os.Stat(expanded); err != nil {
				fmt.Printf("  WARN watch path missing: %s\n", expanded)
				warnings++
			} else {
				fmt.Printf("  OK   watch path: %s\n", expanded)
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
