// Package secrets resolves connection passwords without ever storing them in config.
package secrets

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"os/exec"
	"strings"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/mattlibera/omasql/internal/config"
)

var (
	ErrNotFound    = errors.New("secret not found")
	ErrNeedsPrompt = errors.New("password must be entered")
)

const service = "omasql"

type Store interface {
	Get(id string) (string, error)
	Set(id, pw string) error
}

type keyringStore struct{}

func Keyring() Store { return keyringStore{} }

func (keyringStore) Get(id string) (string, error) {
	pw, err := keyring.Get(service, id)
	if errors.Is(err, keyring.ErrNotFound) {
		return "", ErrNotFound
	}
	return pw, err
}

func (keyringStore) Set(id, pw string) error { return keyring.Set(service, id, pw) }

// Resolve returns the password for c, or ErrNeedsPrompt when the user must type it.
func Resolve(ctx context.Context, c config.Connection, s Store) (string, error) {
	switch {
	case c.Password == "none":
		return "", nil
	case c.Password == "inline": // discovered/project connections only, never from the file
		return c.Secret, nil
	case c.Password == "prompt":
		return "", ErrNeedsPrompt
	case c.Password == "keyring":
		pw, err := s.Get(c.ID)
		if errors.Is(err, ErrNotFound) {
			return "", ErrNeedsPrompt
		}
		if err != nil {
			return "", fmt.Errorf("keyring: %w", err)
		}
		return pw, nil
	case strings.HasPrefix(c.Password, "cmd:"):
		return runCmd(ctx, strings.TrimPrefix(c.Password, "cmd:"))
	}
	return "", fmt.Errorf("unknown password source %q", c.Password)
}

func runCmd(ctx context.Context, command string) (string, error) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	cmd := exec.CommandContext(ctx, "sh", "-c", command)
	cmd.WaitDelay = time.Second
	var stdout, stderr bytes.Buffer
	cmd.Stdout, cmd.Stderr = &stdout, &stderr
	if err := cmd.Run(); err != nil {
		msg := strings.TrimSpace(stderr.String())
		if ctx.Err() != nil {
			return "", fmt.Errorf("password command timed out")
		}
		if msg != "" {
			return "", fmt.Errorf("password command failed: %s", msg)
		}
		return "", fmt.Errorf("password command failed: %w", err)
	}
	return strings.TrimSuffix(stdout.String(), "\n"), nil
}
