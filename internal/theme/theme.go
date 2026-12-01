// Package theme reads the Omarchy colors.toml and builds lipgloss styles.
package theme

import (
	"errors"
	"fmt"
	"image/color"
	"io"
	"os"
	"path/filepath"
	"regexp"

	"charm.land/lipgloss/v2"
	"github.com/BurntSushi/toml"
)

type Palette struct {
	Mode                                            string
	Accent, Selection, Muted                        color.Color
	Background, DarkBackground, LighterBackground   color.Color
	Foreground, DarkForeground                      color.Color
	Red, Yellow, Orange, Green, Cyan, Blue, Magenta color.Color
}

type Source string

const (
	SourceOmarchy Source = "omarchy"
	SourceUser    Source = "user"
	SourceANSI    Source = "ansi"
)

// ANSI uses the terminal's own 16 colours, which match any terminal theme.
func ANSI() Palette {
	a := func(n int) color.Color { return lipgloss.ANSIColor(n) }
	return Palette{
		Mode: "dark", Accent: a(4), Selection: a(8), Muted: a(8),
		Background: lipgloss.NoColor{}, DarkBackground: lipgloss.NoColor{}, LighterBackground: a(8),
		Foreground: lipgloss.NoColor{}, DarkForeground: a(8),
		Red: a(1), Green: a(2), Yellow: a(3), Blue: a(4), Magenta: a(5), Cyan: a(6), Orange: a(9),
	}
}

var hexRe = regexp.MustCompile(`^#[0-9a-fA-F]{6}$`)

// Parse reads colors.toml. Missing keys fall back to ANSI() individually.
func Parse(r io.Reader) (Palette, error) {
	var raw map[string]any
	if _, err := toml.NewDecoder(r).Decode(&raw); err != nil {
		return Palette{}, err
	}
	p := ANSI()
	var bad error
	set := func(dst *color.Color, key string) {
		v, ok := raw[key].(string)
		if !ok || v == "" {
			return
		}
		if !hexRe.MatchString(v) {
			bad = fmt.Errorf("%s: %q is not a #rrggbb colour", key, v)
			return
		}
		*dst = lipgloss.Color(v)
	}
	if m, ok := raw["mode"].(string); ok && m != "" {
		p.Mode = m
	}
	set(&p.Accent, "accent")
	set(&p.Selection, "selection")
	set(&p.Muted, "muted")
	set(&p.Background, "background")
	set(&p.DarkBackground, "dark_background")
	set(&p.LighterBackground, "lighter_background")
	set(&p.Foreground, "foreground")
	set(&p.DarkForeground, "dark_foreground")
	set(&p.Red, "red")
	set(&p.Yellow, "yellow")
	set(&p.Orange, "orange")
	set(&p.Green, "green")
	set(&p.Cyan, "cyan")
	set(&p.Blue, "blue")
	set(&p.Magenta, "magenta")
	if bad != nil {
		return Palette{}, bad
	}
	return p, nil
}

func stateDir() string {
	if d := os.Getenv("XDG_STATE_HOME"); d != "" {
		return d
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".local", "state")
}

func configDir() string {
	if d := os.Getenv("XDG_CONFIG_HOME"); d != "" {
		return d
	}
	h, _ := os.UserHomeDir()
	return filepath.Join(h, ".config")
}

func OmarchyCurrentDir() string     { return filepath.Join(stateDir(), "omarchy", "current") }
func OmarchyColorsPath() string     { return filepath.Join(OmarchyCurrentDir(), "theme", "colors.toml") }
func OmarchyGenerationPath() string { return filepath.Join(OmarchyCurrentDir(), "theme.generation") }
func UserThemePath() string         { return filepath.Join(configDir(), "omasql", "theme.toml") }

func loadFile(path string) (Palette, error) {
	f, err := os.Open(path)
	if err != nil {
		return Palette{}, err
	}
	defer f.Close()
	return Parse(f)
}

// Load tries Omarchy, then the user theme, then ANSI.
func Load() (Palette, Source) {
	p, src, _ := LoadErr()
	return p, src
}

// LoadErr is Load that also reports a parse error from an existing file.
func LoadErr() (Palette, Source, error) {
	var firstErr error
	for _, c := range []struct {
		path string
		src  Source
	}{{OmarchyColorsPath(), SourceOmarchy}, {UserThemePath(), SourceUser}} {
		p, err := loadFile(c.path)
		if err == nil {
			return p, c.src, nil
		}
		if !errors.Is(err, os.ErrNotExist) && firstErr == nil {
			firstErr = fmt.Errorf("%s: %w", c.path, err)
		}
	}
	return ANSI(), SourceANSI, firstErr
}

// Named maps a connection colour name to a palette colour.
func (p Palette) Named(name string) color.Color {
	switch name {
	case "red":
		return p.Red
	case "yellow":
		return p.Yellow
	case "orange":
		return p.Orange
	case "green":
		return p.Green
	case "cyan":
		return p.Cyan
	case "blue":
		return p.Blue
	case "magenta", "purple":
		return p.Magenta
	}
	return p.Accent
}
