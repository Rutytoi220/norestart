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
	"strconv"
	"strings"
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

// Execute runs optional validate_cmd first, then all configured apply steps.
// If validate_cmd exits non-zero or times out, reload is aborted and the running app is untouched.
func (r *Runner) Execute(ctx context.Context, app config.AppConfig, ev bus.Event) ([]string, error) {
	var logs []string

	if strings.TrimSpace(app.ValidateCmd) != "" {
		out, err := r.runValidate(ctx, app, ev)
		if err != nil {
			msg := fmt.Sprintf("validate %q: FAILED (%v)", app.ValidateCmd, err)
			if out != "" {
				msg += " -> " + out
			}
			logs = append(logs, msg)
			if r.Bus != nil {
				r.Bus.RecordAck(bus.Ack{
					App:     app.Name,
					Applied: false,
					Status:  bus.AckStatusError,
					Message: msg,
				})
			}
			return logs, fmt.Errorf("validation failed: %w", err)
		}
		vmsg := fmt.Sprintf("validate %q: ok", app.ValidateCmd)
		if out != "" {
			vmsg += " -> " + out
		}
		logs = append(logs, vmsg)
	}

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
			out, err := r.doCmd(ctx, step.Cmd, ev)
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

func (r *Runner) runValidate(ctx context.Context, app config.AppConfig, ev bus.Event) (string, error) {
	timeoutMs := app.ValidateTimeoutMs
	if timeoutMs <= 0 {
		timeoutMs = config.DefaultValidateTimeoutMs
	}
	vctx, cancel := context.WithTimeout(ctx, time.Duration(timeoutMs)*time.Millisecond)
	defer cancel()
	return r.doCmd(vctx, app.ValidateCmd, ev)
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

func (r *Runner) doCmd(ctx context.Context, cmdStr string, ev bus.Event) (string, error) {
	var cmd *exec.Cmd
	if runtime.GOOS == "windows" {
		cmd = exec.CommandContext(ctx, "cmd", "/C", cmdStr)
	} else {
		cmd = exec.CommandContext(ctx, "sh", "-c", cmdStr)
	}
	cmd.Env = append(os.Environ(),
		"NORESTART_APP="+ev.App,
		"NORESTART_EVENT="+ev.Event,
		"NORESTART_EVENT_ID="+strconv.FormatUint(ev.ID, 10),
		"NORESTART_PATHS="+strings.Join(ev.Paths, string(os.PathListSeparator)),
	)
	out, err := cmd.CombinedOutput()
	return strings.TrimSpace(string(out)), err
}
