package presets

import (
	"testing"

	"github.com/Rutytoi220/norestart/internal/config"
)

func TestAllPresetsValid(t *testing.T) {
	list := List()
	if len(list) == 0 {
		t.Fatal("expected at least one preset")
	}
	for _, p := range list {
		cfg := &config.Config{Apps: []config.AppConfig{p.Config}}
		cfg.ApplyDefaults()
		if err := cfg.Validate(); err != nil {
			t.Fatalf("preset %q failed validation: %v", p.Name, err)
		}
	}
}
