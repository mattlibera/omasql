package theme

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
)

const catppuccin = `mode = "dark"
accent = "#89b4fa"
selection = "#45475a"
muted = "#585b70"
background = "#1e1e2e"
foreground = "#cdd6f4"
red = "#f38ba8"
`

func hex(c interface{ RGBA() (r, g, b, a uint32) }) string {
	r, g, b, _ := c.RGBA()
	return fmt.Sprintf("#%02x%02x%02x", r>>8, g>>8, b>>8)
}

func TestParse(t *testing.T) {
	p, err := Parse(strings.NewReader(catppuccin))
	if err != nil {
		t.Fatal(err)
	}
	if hex(p.Accent) != "#89b4fa" || p.Mode != "dark" {
		t.Error(hex(p.Accent))
	}
	if p.Green != ANSI().Green {
		t.Error("missing key should fall back to ANSI")
	}
	if _, err := Parse(strings.NewReader(`accent = "blue"`)); err == nil {
		t.Error("bad hex should error")
	}
}

func setupDirs(t *testing.T) (state, cfg string) {
	state, cfg = t.TempDir(), t.TempDir()
	t.Setenv("XDG_STATE_HOME", state)
	t.Setenv("XDG_CONFIG_HOME", cfg)
	return
}

func write(t *testing.T, path, body string) {
	os.MkdirAll(filepath.Dir(path), 0o755)
	if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
		t.Fatal(err)
	}
}

func TestLoadOrder(t *testing.T) {
	setupDirs(t)
	if _, src := Load(); src != SourceANSI {
		t.Error(src)
	}
	write(t, UserThemePath(), `accent = "#111111"`)
	if _, src := Load(); src != SourceUser {
		t.Error(src)
	}
	write(t, OmarchyColorsPath(), catppuccin)
	if p, src := Load(); src != SourceOmarchy || hex(p.Accent) != "#89b4fa" {
		t.Error(src)
	}
}

func TestStylesNoBaseBackground(t *testing.T) {
	s := NewStyles(ANSI())
	if _, ok := s.Text.GetBackground().(lipgloss.NoColor); !ok {
		t.Error("text style must not set a background")
	}
}

func recv(ch <-chan Palette, d time.Duration) (Palette, bool) {
	select {
	case p := <-ch:
		return p, true
	case <-time.After(d):
		return Palette{}, false
	}
}

func TestWatch(t *testing.T) {
	setupDirs(t)
	write(t, OmarchyColorsPath(), catppuccin)
	write(t, OmarchyGenerationPath(), "1")
	ctx, cancel := context.WithCancel(context.Background())
	defer cancel()
	ch, err := Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}

	write(t, OmarchyColorsPath(), `accent = "#ff0000"`)
	for i := 0; i < 5; i++ {
		write(t, OmarchyGenerationPath(), fmt.Sprint(i+2))
	}
	p, ok := recv(ch, time.Second)
	if !ok || hex(p.Accent) != "#ff0000" {
		t.Fatal("no reload")
	}
	if _, ok := recv(ch, 400*time.Millisecond); ok {
		t.Fatal("not debounced")
	}

	write(t, OmarchyColorsPath(), `accent = `)
	write(t, OmarchyGenerationPath(), "9")
	if _, ok := recv(ch, 400*time.Millisecond); ok {
		t.Fatal("emitted on parse error")
	}
	write(t, OmarchyColorsPath(), `accent = "#00ff00"`)
	write(t, OmarchyGenerationPath(), "10")
	if p, ok := recv(ch, time.Second); !ok || hex(p.Accent) != "#00ff00" {
		t.Fatal("no reload after recovery")
	}
}

func TestWatchMissingOmarchy(t *testing.T) {
	setupDirs(t)
	ctx, cancel := context.WithCancel(context.Background())
	ch, err := Watch(ctx)
	if err != nil {
		t.Fatal(err)
	}
	cancel()
	if _, ok := <-ch; ok {
		t.Fatal("expected close")
	}
}
