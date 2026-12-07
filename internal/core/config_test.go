package core

import (
	"os"
	"path/filepath"
	"testing"

	"simplgent/internal/luasbox"
)

func TestLoadConfig(t *testing.T) {
	tests := []struct {
		name          string
		configContent string
		wantThreshold float64
	}{
		{
			name:          "no config file uses defaults",
			configContent: "",
			wantThreshold: 0.20,
		},
		{
			name:          "custom threshold",
			configContent: `return { compaction_threshold = 0.35 }`,
			wantThreshold: 0.35,
		},
		{
			name:          "invalid threshold falls back to default",
			configContent: `return { compaction_threshold = 2.0 }`,
			wantThreshold: 0.20,
		},
	}

	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			baseDir := t.TempDir()
			if tt.configContent != "" {
				os.WriteFile(filepath.Join(baseDir, "simplgent.config.lua"), []byte(tt.configContent), 0644)
			}

			s := &System{baseDir: baseDir}
			s.loadConfig()

			if s.compactionThreshold != tt.wantThreshold {
				t.Errorf("compactionThreshold: got %v, want %v", s.compactionThreshold, tt.wantThreshold)
			}
		})
	}
}

func TestLoadConfigFile(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "test.config.lua")
	os.WriteFile(path, []byte(`return { key = "value", num = 42, flag = true }`), 0644)

	cfg, err := luasbox.LoadConfigFile(path)
	if err != nil {
		t.Fatalf("LoadConfigFile: %v", err)
	}
	if cfg["key"] != "value" {
		t.Errorf("key: got %v", cfg["key"])
	}
	if cfg["num"] != 42.0 {
		t.Errorf("num: got %v", cfg["num"])
	}
	if cfg["flag"] != true {
		t.Errorf("flag: got %v", cfg["flag"])
	}
}

func TestLoadConfigFile_Missing(t *testing.T) {
	cfg, err := luasbox.LoadConfigFile("/nonexistent/config.lua")
	if err != nil {
		t.Fatalf("should not error on missing file: %v", err)
	}
	if cfg != nil {
		t.Errorf("expected nil config, got %v", cfg)
	}
}
