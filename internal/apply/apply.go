package apply

import (
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"net/http"
	"os"
	"os/exec"
	"runtime"
	"strings"
	"syscall"
	"time"

	"github.com/Rutytoi220/norestart/internal/bus"
	"github.com/Rutytoi220/norestart/internal/config"
)

// Runner executes apply steps for an app change event.
type Runner struct {
	Bus        *bus.Server
	RestartFn  func(appName string) error // optional callback wired by `norestart run`
	HTTPClient *http.Client
}

// NewRunner creates an apply runner.
func NewRunner(b *bus.Server) *Runner {
	return &Runner{
		Bus: b,
		HTTPClient: &http.Client{
			Timeout: 5 * time.Second,
		},
	}
}

// Execute runs all configured apply steps for an event and returns human-readable log lines.
func (r *Runner) Execute(ctx context.Context, app config.AppConfig, ev bus.Event) ([]string, error) {
	var logs []string
	var firstErr error

	for _, step := range app.Apply {
		switch strings.ToLower(step.Type) {
		case "bus", "sdk":
			n := 0
			if r.Bus != nil {
				n = r.Bus.Publish(ev)
			}
			logs = append(logs, fmt.Sprintf("bus: notified %d connected client(s)", n))

		case "http":
			if err := r.doHTTP(ctx, step, ev); err != nil {
				logs = append(logs, fmt.Sprintf("http %s: FAILED (%v)", step.URL, err))
				if firstErr == nil {
					firstErr = err
				}
			} else {
				logs = append(logs, fmt.Sprintf("http %s: ok", step.URL))
			}

		case "signal":
			if err := r.doSignal(step); err != nil {
				logs = append(logs, fmt.Sprintf("signal %s: FAILED (%v)", step.Signal, err))
				if firstErr == nil {
					firstErr = err
				}
			} else {
				logs = append(logs, fmt.Sprintf("signal %s (%s): sent", step.Signal, step.Process))
			}

		case "cmd":
			out, err := r.doCmd(ctx, step, ev)
			if err != nil {
				logs = append(logs, fmt.Sprintf("cmd %q: FAILED (%v)", step.Cmd, err))
				if firstErr == nil {
					firstErr = err
				}
			} else {
				msg := fmt.Sprintf("cmd %q: ok", step.Cmd)
				if out != "" {
					msg += " -> " + out
				}
				logs = append(logs, msg)
			}

		case "restart":
			if r.RestartFn == nil {
				logs = append(logs, "restart: skipped (only available with `norestart run`)")
				continue
			}
			if err := r.RestartFn(app.Name); err != nil {
				logs = append(logs, fmt.Sprintf("restart: FAILED (%v)", err))
				if firstErr == nil {
					firstErr = err
				}
			} else {
				logs = append(logs, "restart: process restarted")
			}

		default:
			err := fmt.Errorf("unknown apply type %q", step.Type)
			if firstErr == nil {
				firstErr = err
			}
		}
	}
	return logs, firstErr
}

func (r *Runner) doHTTP(ctx context.Context, step config.ApplyStep, ev bus.Event) error {
	body, err := json.Marshal(ev)
	if err != nil {
		return err
	}
	req, err := http.NewRequestWithContext(ctx, http.MethodPost, step.URL, bytes.NewReader(body))
	if err != nil {
		return err
	}
	req.Header.Set("Content-Type", "application/json")
	for k, v := range step.Headers {
		req.Header.Set(k, v)
	}
	resp, err := r.HTTPClient.Do(req)
	if err != nil {
		return err
	}
	defer resp.Body.Close()
	if resp.StatusCode >= 300 {
		return fmt.Errorf("status %d", resp.StatusCode)
	}
	return nil
}

func (r *Runner) doSignal(step config.ApplyStep) error {
	sig, err := parseSignal(step.Signal)
	if err != nil {
		return err
	}
	if runtime.GOOS == "windows" {
		return fmt.Errorf("POSIX signals are not supported on windows")
	}
	if step.Process == "" {
		return fmt.Errorf("signal step requires process name")
	}
	cmd := exec.Command("pkill", "-"+sigName(sig), "-f", step.Process)
	if err := cmd.Run(); err != nil {
		return fmt.Errorf("pkill -%s -f %s: %w", sigName(sig), step.Process, err)
	}
	return nil
}

func (r *Runner) doCmd(ctx context.Context, step config.ApplyStep, ev bus.Event) (string, error) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd", "/C", step.Cmd)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", step.Cmd)
	}
	cmd.Env = append(os.Environ(),
		"NORESTART_APP="+ev.App,
		"NORESTART_EVENT="+ev.Event,
		"NORESTART_PATHS="+strings.Join(ev.Paths, string(os.PathListSeparator)),
	)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}

func parseSignal(name string) (syscall.Signal, error) {
	s := strings.ToUpper(strings.TrimPrefix(strings.TrimSpace(name), "SIG"))
	switch s {
	case "HUP":
		return syscall.SIGHUP, nil
	case "USR1":
		return syscall.SIGUSR1, nil
	case "USR2":
		return syscall.SIGUSR2, nil
	case "INT":
		return syscall.SIGINT, nil
	case "TERM":
		return syscall.SIGTERM, nil
	default:
		return 0, fmt.Errorf("unsupported signal %q (use HUP, USR1, USR2, INT, or TERM)", name)
	}
}

func sigName(sig syscall.Signal) string {
	switch sig {
	case syscall.SIGHUP:
		return "HUP"
	case syscall.SIGUSR1:
		return "USR1"
	case syscall.SIGUSR2:
		return "USR2"
	case syscall.SIGINT:
		return "INT"
	case syscall.SIGTERM:
		return "TERM"
	default:
		return "HUP"
	}
}
