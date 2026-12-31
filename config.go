package main

import (
	"encoding/hex"
	"encoding/json"
	"os"
	"path/filepath"
	"strings"
)

// pairedPeer is a computer paired with this one: the key was agreed then.
type pairedPeer struct {
	Name string `json:"name"`
	OS   string `json:"os"`
	Key  []byte `json:"key"`
	Addr string `json:"addr,omitempty"` // on a client: where the main computer last answered
	W    int    `json:"w,omitempty"`    // on the main computer: the client's screen
	H    int    `json:"h,omitempty"`
}

const (
	roleMain   = "main"   // its mouse, keyboard and monitor are used
	roleClient = "client" // it is shown and controlled on the main computer
)

type config struct {
	DeviceID      []byte                 `json:"device_id"`
	Name          string                 `json:"name"`
	UIToken       string                 `json:"ui_token"`
	Role          string                 `json:"role"` // "" until chosen
	NoClipboard   bool                   `json:"no_clipboard,omitempty"`
	ShowStats     bool                   `json:"show_stats,omitempty"`
	TrayHintShown bool                   `json:"tray_hint_shown,omitempty"`
	Peers         map[string]*pairedPeer `json:"peers"`
	Layout        layout                 `json:"layout"`
}

func (c *config) id() string { return hex.EncodeToString(c.DeviceID) }

// configDir is where settings and log are kept. FINESTRA_DIR moves it, to
// run a second Finestra on the same computer while developing.
func configDir() string {
	if d := os.Getenv("FINESTRA_DIR"); d != "" {
		return d
	}
	d, err := os.UserConfigDir()
	if err != nil {
		d = "."
	}
	return filepath.Join(d, "Finestra")
}

func loadConfig() *config {
	c := &config{}
	if b, err := os.ReadFile(filepath.Join(configDir(), "config.json")); err == nil {
		json.Unmarshal(b, c)
	}
	if len(c.DeviceID) != 16 {
		c.DeviceID = randomBytes(16)
	}
	if c.Name == "" {
		h, _ := os.Hostname()
		if h == "" {
			h = "Il mio computer"
		}
		c.Name = strings.TrimSuffix(h, ".local")
	}
	if c.UIToken == "" {
		c.UIToken = hex.EncodeToString(randomBytes(16))
	}
	if c.Peers == nil {
		c.Peers = map[string]*pairedPeer{}
	}
	if c.Layout.Pos == nil {
		c.Layout.Pos = map[string]cell{}
	}
	c.Layout.keep(append(sortedKeys(c.Peers), c.id()), c.id())
	return c
}

func (c *config) save() error {
	if err := os.MkdirAll(configDir(), 0o700); err != nil {
		return err
	}
	b, _ := json.MarshalIndent(c, "", "  ")
	tmp := filepath.Join(configDir(), "config.json.tmp")
	if err := os.WriteFile(tmp, b, 0o600); err != nil {
		return err
	}
	return os.Rename(tmp, filepath.Join(configDir(), "config.json"))
}
