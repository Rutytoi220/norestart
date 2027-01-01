//go:build !windows

package apply

import (
	"fmt"
	"os/exec"
	"strings"
	"syscall"

	"github.com/Rutytoi220/norestart/internal/config"
)

func (r *Runner) doSignal(step config.ApplyStep) error {
	sig, err := parseSignal(step.Signal)
	if err != nil {
		return err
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
