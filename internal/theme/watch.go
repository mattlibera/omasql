package theme

import (
	"context"
	"os"
	"path/filepath"
	"time"

	"github.com/fsnotify/fsnotify"
)

const debounce = 150 * time.Millisecond

// Watch emits a reloaded Palette when Omarchy bumps theme.generation or the
// user theme.toml changes. Parent directories are watched because files are
// replaced rather than edited. Parse errors are swallowed so the UI keeps the
// previous palette. The channel closes when ctx is done.
func Watch(ctx context.Context) (<-chan Palette, error) {
	w, err := fsnotify.NewWatcher()
	if err != nil {
		return nil, err
	}
	gen := OmarchyGenerationPath()
	user := UserThemePath()
	for _, d := range []string{filepath.Dir(gen), filepath.Dir(user)} {
		if _, err := os.Stat(d); err == nil {
			_ = w.Add(d)
		}
	}
	out := make(chan Palette, 1)
	go func() {
		defer close(out)
		defer w.Close()
		var timer <-chan time.Time
		for {
			select {
			case <-ctx.Done():
				return
			case ev, ok := <-w.Events:
				if !ok {
					return
				}
				if ev.Name == gen || ev.Name == user {
					timer = time.After(debounce)
				}
			case <-w.Errors:
			case <-timer:
				timer = nil
				p, _, err := LoadErr()
				if err != nil {
					continue
				}
				select {
				case out <- p:
				case <-ctx.Done():
					return
				}
			}
		}
	}()
	return out, nil
}
