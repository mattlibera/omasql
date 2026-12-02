package secrets

import (
	"context"
	"errors"
	"os"
	"strings"
	"testing"
	"time"

	"github.com/zalando/go-keyring"

	"github.com/mattlibera/omasql/internal/config"
)

func TestMain(m *testing.M) {
	keyring.MockInit()
	os.Exit(m.Run())
}

func conn(pw string) config.Connection { return config.Connection{ID: "x", Password: pw} }

func TestResolve(t *testing.T) {
	ctx := context.Background()
	if pw, err := Resolve(ctx, conn("none"), Keyring()); pw != "" || err != nil {
		t.Error("none")
	}
	if _, err := Resolve(ctx, conn("prompt"), Keyring()); !errors.Is(err, ErrNeedsPrompt) {
		t.Error("prompt")
	}
	if _, err := Resolve(ctx, conn("keyring"), Keyring()); !errors.Is(err, ErrNeedsPrompt) {
		t.Error("keyring miss should prompt")
	}
	_ = Keyring().Set("x", "s3cret")
	if pw, _ := Resolve(ctx, conn("keyring"), Keyring()); pw != "s3cret" {
		t.Error("keyring hit")
	}
	if pw, err := Resolve(ctx, conn("cmd:printf 'p@ss\\n'"), Keyring()); pw != "p@ss" || err != nil {
		t.Errorf("cmd: %q %v", pw, err)
	}
	if _, err := Resolve(ctx, conn("cmd:echo nope >&2; exit 3"), Keyring()); err == nil || !strings.Contains(err.Error(), "nope") {
		t.Errorf("cmd failure: %v", err)
	}
}

func TestResolveCmdTimeout(t *testing.T) {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	start := time.Now()
	if _, err := Resolve(ctx, conn("cmd:sleep 30"), Keyring()); err == nil {
		t.Fatal("expected error")
	}
	if time.Since(start) > 2*time.Second {
		t.Fatal("did not time out promptly")
	}
}
