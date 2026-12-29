package config

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
)

func newStore(t *testing.T, existing string) (*Store, string) {
	t.Helper()
	dir := t.TempDir()
	if existing != "" {
		if err := os.WriteFile(filepath.Join(dir, "config.json"), []byte(existing), 0644); err != nil {
			t.Fatal(err)
		}
	}
	s, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	return s, dir
}

func TestOldConfigGetsStableIDs(t *testing.T) {
	old := `{"services":[{"name":"A","url":"http://a","icon":""},{"name":"B","url":"http://b","icon":"/uploads/b.png"}],"background":"/uploads/x.jpg","background_blur":16}`
	s, dir := newStore(t, old)

	first, err := s.Load()
	if err != nil {
		t.Fatal(err)
	}
	if len(first.Services) != 2 || first.Services[0].ID == "" || first.Services[0].ID == first.Services[1].ID {
		t.Fatalf("services need unique IDs: %+v", first.Services)
	}
	if first.Services[1].Icon != "/uploads/b.png" || first.Background != "/uploads/x.jpg" || first.BackgroundBlur != 16 {
		t.Fatalf("existing settings changed: %+v", first)
	}

	reopened, err := NewStore(dir)
	if err != nil {
		t.Fatal(err)
	}
	second, _ := reopened.Load()
	if second.Services[0].ID != first.Services[0].ID {
		t.Fatal("IDs changed after a restart")
	}
}

func TestCorruptConfigIsLeftAlone(t *testing.T) {
	s, dir := newStore(t, `{"services": [`)
	if _, err := s.Update(func(*Config) error { return nil }); err == nil {
		t.Fatal("expected an error")
	}
	data, _ := os.ReadFile(filepath.Join(dir, "config.json"))
	if string(data) != `{"services": [` {
		t.Fatalf("file was overwritten: %s", data)
	}
}

func TestFailedUpdateSavesNothing(t *testing.T) {
	s, _ := newStore(t, "")
	_, err := s.Update(func(c *Config) error {
		c.Background = "red"
		return errors.New("no")
	})
	if err == nil {
		t.Fatal("expected an error")
	}
	if cfg, _ := s.Load(); cfg.Background != "" {
		t.Fatal("change was saved")
	}
}

func TestRevisionFollowsChanges(t *testing.T) {
	s, _ := newStore(t, "")
	set := func(bg string) int64 {
		cfg, err := s.Update(func(c *Config) error { c.Background = bg; return nil })
		if err != nil {
			t.Fatal(err)
		}
		return cfg.Revision
	}
	first := set("red")
	if again := set("red"); again != first {
		t.Errorf("revision went from %d to %d without a change", first, again)
	}
	if next := set("blue"); next != first+1 {
		t.Errorf("got revision %d after %d", next, first)
	}
	if cfg, _ := s.Load(); cfg.Revision != first+1 {
		t.Errorf("revision was not saved: %d", cfg.Revision)
	}
}

func TestConcurrentUpdatesAllLand(t *testing.T) {
	s, _ := newStore(t, "")
	var wg sync.WaitGroup
	for range 50 {
		wg.Add(1)
		go func() {
			defer wg.Done()
			s.Update(func(c *Config) error {
				c.Services = append(c.Services, Service{Name: "x", URL: "http://x"})
				return nil
			})
		}()
	}
	wg.Wait()
	if cfg, _ := s.Load(); len(cfg.Services) != 50 {
		t.Fatalf("got %d services, want 50", len(cfg.Services))
	}
}

// The tokens are defined in the frontend: this catches a rename on one side only.
func TestThemeTokensExistInCSS(t *testing.T) {
	css, err := os.ReadFile("../../../frontend/src/global.css")
	if err != nil {
		t.Skip("frontend source not available")
	}
	for _, token := range ThemeTokens {
		if strings.Count(string(css), "\n  --"+token+":") != 2 {
			t.Errorf("--%s must be defined for light and dark in global.css", token)
		}
	}
}
