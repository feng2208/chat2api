package config

import (
	"os"
	"path/filepath"
	"strings"
	"testing"
)

func TestValidateBind(t *testing.T) {
	for _, value := range []string{"127.0.0.1", "0.0.0.0", "::1", "::", "fe80::1%eth0", "localhost"} {
		if err := validateBind(value); err != nil {
			t.Errorf("validateBind(%q) = %v", value, err)
		}
	}
	for _, value := range []string{"127.0.0.1:8080", "localhost:3000", "[::1]", "1.2.3.4/24", "127.0.0.1 192.168.1.1"} {
		if err := validateBind(value); err == nil {
			t.Errorf("validateBind(%q) = nil, want error", value)
		}
	}
}

func TestLoadBind(t *testing.T) {
	t.Setenv("CHATGPT2API_AUTH_KEY", "test-key")
	t.Setenv("PORT", "3999")
	path := filepath.Join(t.TempDir(), "config.yaml")

	t.Setenv("BIND_ADDR", " 127.0.0.1 ")
	cfg, err := Load(path)
	if err != nil {
		t.Fatal(err)
	}
	if cfg.Bind != "127.0.0.1" || cfg.Port != "3999" {
		t.Fatalf("Bind = %q, Port = %q", cfg.Bind, cfg.Port)
	}

	t.Setenv("BIND_ADDR", "127.0.0.1:8080")
	if _, err := Load(path); err == nil || !strings.Contains(err.Error(), "PORT") {
		t.Fatalf("Load error = %v, want hint about PORT", err)
	}
}

func TestLoadDebug(t *testing.T) {
	cases := []struct {
		name    string
		yaml    string
		env     string
		want    bool
		wantErr bool
	}{
		{name: "default false", yaml: "", env: "", want: false},
		{name: "yaml true", yaml: "debug: true\n", env: "", want: true},
		{name: "env true overrides yaml false", yaml: "debug: false\n", env: "true", want: true},
		{name: "env 1 overrides yaml false", yaml: "debug: false\n", env: "1", want: true},
		{name: "env false overrides yaml true", yaml: "debug: true\n", env: "false", want: false},
		{name: "env 0 overrides yaml true", yaml: "debug: true\n", env: "0", want: false},
		{name: "invalid env returns error", yaml: "", env: "not-a-bool", wantErr: true},
	}
	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			t.Setenv("CHATGPT2API_AUTH_KEY", "test-key")
			t.Setenv("DEBUG", tc.env)
			path := filepath.Join(t.TempDir(), "config.yaml")
			if tc.yaml != "" {
				if err := os.WriteFile(path, []byte(tc.yaml), 0o600); err != nil {
					t.Fatal(err)
				}
			}
			cfg, err := Load(path)
			if tc.wantErr {
				if err == nil {
					t.Fatalf("Load() = nil error, want error")
				}
				return
			}
			if err != nil {
				t.Fatalf("Load() unexpected error: %v", err)
			}
			if cfg.Debug != tc.want {
				t.Fatalf("cfg.Debug = %v, want %v", cfg.Debug, tc.want)
			}
		})
	}
}
