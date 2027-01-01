package config

import "testing"

func TestValidateAndDefaults(t *testing.T) {
	cfg := &Config{
		Apps: []AppConfig{
			{
				Name:  "demo",
				Watch: []string{"./plugins"},
			},
		},
	}
	cfg.ApplyDefaults()
	if cfg.Listen != DefaultListen {
		t.Fatalf("expected default listen %q, got %q", DefaultListen, cfg.Listen)
	}
	if len(cfg.Apps[0].Apply) != 1 || cfg.Apps[0].Apply[0].Type != "bus" {
		t.Fatalf("expected default bus apply step, got %+v", cfg.Apps[0].Apply)
	}
	if err := cfg.Validate(); err != nil {
		t.Fatalf("unexpected validation error: %v", err)
	}
}

func TestValidateRejectsInvalid(t *testing.T) {
	cfg := &Config{
		Apps: []AppConfig{
			{
				Name:  "bad",
				Watch: []string{"./plugins"},
				Apply: []ApplyStep{{Type: "http"}},
			},
		},
	}
	if err := cfg.Validate(); err == nil {
		t.Fatal("expected validation error for http step missing url")
	}
}
