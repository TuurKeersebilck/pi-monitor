package config

import (
	"bytes"
	"crypto/rand"
	"encoding/hex"
	"encoding/json"
	"log"
	"os"
	"path/filepath"
	"sync"
)

type Service struct {
	ID   string `json:"id"`
	Name string `json:"name"`
	URL  string `json:"url"`
	Icon string `json:"icon"`
}

// Theme holds styling on top of the built-in look. Light and Dark map design
// token names (see ThemeTokens) to CSS values for that mode.
type Theme struct {
	Title     string            `json:"title,omitempty"`
	Mode      string            `json:"mode,omitempty"` // "light" or "dark": default for browsers that never used the toggle
	Light     map[string]string `json:"light,omitempty"`
	Dark      map[string]string `json:"dark,omitempty"`
	CustomCSS string            `json:"custom_css,omitempty"`
}

// ThemeTokens are the CSS variables from frontend/src/global.css that a theme may override.
var ThemeTokens = []string{
	"bg", "bg-elevated", "text", "text-2", "text-3",
	"accent", "accent-hover", "green", "orange", "red",
	"header-bg", "border", "border-subtle", "pill", "pill-hover", "input-bg", "ring-track",
	"card-bg", "card-bg-hover", "card-border", "card-shadow", "card-shadow-hover", "card-shine",
}

// ContainerOverride changes how a container is shown without touching its labels.
type ContainerOverride struct {
	URL    string `json:"url,omitempty"`
	Group  string `json:"group,omitempty"`
	Hidden bool   `json:"hidden,omitempty"`
}

// Resolve returns the URL and group to show, falling back to the label values.
func (o ContainerOverride) Resolve(labelURL, labelGroup string) (url, group string) {
	url, group = labelURL, labelGroup
	if o.URL != "" {
		url = o.URL
	}
	if o.Group != "" {
		group = o.Group
	}
	return url, group
}

type Config struct {
	Revision       int64                        `json:"revision"` // goes up with every change, so browsers can ignore an older config that arrives late
	Services       []Service                    `json:"services"`
	Background     string                       `json:"background"`
	BackgroundBlur float64                      `json:"background_blur"`
	Theme          Theme                        `json:"theme,omitzero"`
	Containers     map[string]ContainerOverride `json:"containers,omitempty"` // by container name
}

type Store struct {
	path string
	mu   sync.RWMutex
}

func NewStore(dataDir string) (*Store, error) {
	if err := os.MkdirAll(dataDir, 0755); err != nil {
		return nil, err
	}
	s := &Store{path: filepath.Join(dataDir, "config.json")}

	// Configs written before services had IDs get them here, once, so they stay stable.
	if _, err := s.Update(func(*Config) error { return nil }); err != nil {
		log.Printf("config: could not prepare %s: %v", s.path, err)
	}
	return s, nil
}

func (s *Store) Load() (*Config, error) {
	s.mu.RLock()
	defer s.mu.RUnlock()

	cfg, _, err := s.read()
	return cfg, err
}

// Update applies fn to the current config and saves the result as one atomic
// step, so concurrent writers never lose each other's changes. If fn returns
// an error, nothing is saved.
func (s *Store) Update(fn func(*Config) error) (*Config, error) {
	s.mu.Lock()
	defer s.mu.Unlock()

	cfg, old, err := s.read()
	if err != nil {
		return nil, err
	}
	if err := fn(cfg); err != nil {
		return nil, err
	}
	ensureServiceIDs(cfg)

	data, err := json.MarshalIndent(cfg, "", "  ")
	if err != nil {
		return nil, err
	}
	if bytes.Equal(data, old) {
		return cfg, nil
	}
	cfg.Revision++
	if data, err = json.MarshalIndent(cfg, "", "  "); err != nil {
		return nil, err
	}

	// Write to a temp file first: a crash halfway must not leave a truncated config.
	tmp := s.path + ".tmp"
	if err := os.WriteFile(tmp, data, 0644); err != nil {
		return nil, err
	}
	if err := os.Rename(tmp, s.path); err != nil {
		return nil, err
	}
	return cfg, nil
}

func (s *Store) read() (*Config, []byte, error) {
	data, err := os.ReadFile(s.path)
	if os.IsNotExist(err) {
		return &Config{Services: []Service{}}, nil, nil
	}
	if err != nil {
		return nil, nil, err
	}

	var cfg Config
	if err := json.Unmarshal(data, &cfg); err != nil {
		return nil, nil, err
	}
	if cfg.Services == nil {
		cfg.Services = []Service{}
	}
	return &cfg, data, nil
}

func ensureServiceIDs(cfg *Config) {
	if cfg.Services == nil {
		cfg.Services = []Service{}
	}
	seen := make(map[string]bool, len(cfg.Services))
	for i := range cfg.Services {
		for cfg.Services[i].ID == "" || seen[cfg.Services[i].ID] {
			cfg.Services[i].ID = newID()
		}
		seen[cfg.Services[i].ID] = true
	}
}

func newID() string {
	b := make([]byte, 4)
	rand.Read(b)
	return hex.EncodeToString(b)
}
