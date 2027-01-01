package apply

import (
	"context"
	"os/exec"
	"strings"
	"syscall"
	"testing"
	"time"

	"github.com/Rutytoi220/norestart/internal/bus"
	"github.com/Rutytoi220/norestart/internal/config"
)

func TestExecuteCmdSuccessAndFailure(t *testing.T) {
	runner := NewRunner(nil)
	ev := bus.Event{
		App:   "demo",
		Event: "modify",
		Paths: []string{"/tmp/example.css"},
	}

	// Success case passes NORESTART_* env vars.
	appOK := config.AppConfig{
		Name:  "demo",
		Apply: []config.ApplyStep{{Type: "cmd", Cmd: "echo $NORESTART_APP:$NORESTART_EVENT:$NORESTART_PATHS"}},
	}
	logs, err := runner.Execute(context.Background(), appOK, ev)
	if err != nil {
		t.Fatalf("unexpected cmd error: %v", err)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "demo:modify:/tmp/example.css") {
		t.Fatalf("unexpected cmd logs: %v", logs)
	}

	// Failure case returns an error and records FAILED in logs.
	appFail := config.AppConfig{
		Name:  "demo",
		Apply: []config.ApplyStep{{Type: "cmd", Cmd: "exit 42"}},
	}
	logs, err = runner.Execute(context.Background(), appFail, ev)
	if err == nil {
		t.Fatal("expected error from failing command")
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "FAILED") {
		t.Fatalf("expected FAILED in logs, got %v", logs)
	}
}

func TestExecuteSignalDispatch(t *testing.T) {
	if _, err := exec.LookPath("pkill"); err != nil {
		t.Skip("pkill not available")
	}

	// Launch a harmless sleep process with a unique command-line token.
	marker := "norestart_signal_test_marker_98765"
	cmd := exec.Command("sh", "-c", "sleep 30; echo "+marker)
	if err := cmd.Start(); err != nil {
		t.Fatalf("start child: %v", err)
	}
	done := make(chan error, 1)
	go func() {
		done <- cmd.Wait()
	}()
	defer func() {
		if cmd.Process != nil {
			_ = cmd.Process.Kill()
		}
	}()

	time.Sleep(50 * time.Millisecond)

	runner := NewRunner(nil)
	app := config.AppConfig{
		Name:  "sigtest",
		Apply: []config.ApplyStep{{Type: "signal", Signal: "SIGTERM", Process: marker}},
	}
	logs, err := runner.Execute(context.Background(), app, bus.Event{App: "sigtest", Event: "modify"})
	if err != nil {
		t.Fatalf("signal dispatch failed: %v (logs: %v)", err, logs)
	}
	if len(logs) != 1 || !strings.Contains(logs[0], "sent") {
		t.Fatalf("unexpected signal logs: %v", logs)
	}

	select {
	case <-done:
		// Process exited due to dispatched SIGTERM.
	case <-time.After(2 * time.Second):
		t.Fatal("timed out waiting for child process to exit after SIGTERM")
	}
}

func TestParseSignalValidation(t *testing.T) {
	sig, err := parseSignal("SIGUSR2")
	if err != nil || sig != syscall.SIGUSR2 {
		t.Fatalf("expected SIGUSR2, got %v, %v", sig, err)
	}
	if _, err := parseSignal("SIGKILL"); err == nil {
		t.Fatal("expected unsupported signal error for SIGKILL")
	}
}
