//go:build windows

package apply

import (
	"fmt"

	"github.com/Rutytoi220/norestart/internal/config"
)

func (r *Runner) doSignal(_ config.ApplyStep) error {
	return fmt.Errorf("POSIX signals are not supported on windows")
}
