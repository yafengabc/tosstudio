package main

// Small user settings file: the last COM port and the last board path.  It
// lives under the OS config directory, never in the image, and is best-effort:
// a read-only profile must not stop the editor.

import (
	"encoding/json"
	"os"
	"path/filepath"
)

type settings struct {
	Port     string   `json:"port,omitempty"`
	Path     string   `json:"path,omitempty"`
	Recent   []string `json:"recent,omitempty"`
	Tabs     []string `json:"tabs,omitempty"`
	Active   int      `json:"active,omitempty"`
	TabWidth int      `json:"tab_width,omitempty"`
	Spaces   bool     `json:"spaces,omitempty"`
	EOL      string   `json:"eol,omitempty"` // "lf" (default) or "crlf"
}

func settingsPath() string {
	dir, err := os.UserConfigDir()
	if err != nil || dir == "" {
		home, _ := os.UserHomeDir()
		dir = home
	}
	return filepath.Join(dir, "tosedit", "settings.json")
}

func loadSettings() settings {
	var s settings
	b, err := os.ReadFile(settingsPath())
	if err != nil {
		return s
	}
	_ = json.Unmarshal(b, &s)
	return s
}

func saveSettings(s settings) {
	p := settingsPath()
	if err := os.MkdirAll(filepath.Dir(p), 0o755); err != nil {
		return
	}
	b, err := json.MarshalIndent(s, "", "  ")
	if err != nil {
		return
	}
	_ = os.WriteFile(p, b, 0o644)
}
