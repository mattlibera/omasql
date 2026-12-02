package notify

import (
	"context"
	"errors"
	"os"
	"slices"
	"strings"
	"testing"
)

func fake(paths []string, env map[string]string, outputs map[string]string, parents map[int]int) (*System, *[][]string) {
	var calls [][]string
	return &System{
		Run: func(_ context.Context, name string, args ...string) ([]byte, error) {
			calls = append(calls, append([]string{name}, args...))
			if o, ok := outputs[name+" "+strings.Join(args, " ")]; ok {
				return []byte(o), nil
			}
			return nil, nil
		},
		LookPath: func(p string) (string, error) {
			if slices.Contains(paths, p) {
				return "/usr/bin/" + p, nil
			}
			return "", errors.New("not found")
		},
		Getenv: func(k string) string { return env[k] },
		ProcParent: func(pid int) (int, error) {
			if p, ok := parents[pid]; ok {
				return p, nil
			}
			return 1, nil
		},
		Pid: 100,
	}, &calls
}

func TestArgsPrefersOmarchy(t *testing.T) {
	s, _ := fake([]string{"omarchy-notification-send", "notify-send"}, nil, nil, nil)
	name, args, ok := s.Args(Note{Title: "Query finished", Body: "-1 rows", Window: "0xabc"})
	if !ok || name != "omarchy-notification-send" {
		t.Fatal(name)
	}
	want := []string{"--app-name", "omasql", "-g", glyph, "-u", "normal", "Query finished", "-1 rows",
		"--exec", "hyprctl", "dispatch", `hl.dsp.focus({ window = "address:0xabc" })`}
	if !slices.Equal(args, want) {
		t.Fatalf("%q", args)
	}
	_, args, _ = s.Args(Note{Title: "Query failed", Failed: true})
	if args[5] != "critical" || slices.Contains(args, "--exec") {
		t.Fatalf("%q", args)
	}
}

func TestArgsFallsBackToNotifySend(t *testing.T) {
	s, _ := fake([]string{"notify-send"}, nil, nil, nil)
	name, args, ok := s.Args(Note{Title: "t", Body: "--hint=x"})
	if !ok || name != "notify-send" || !slices.Equal(args, []string{"-a", "omasql", "-u", "normal", "--", "t", "--hint=x"}) {
		t.Fatalf("%s %q", name, args)
	}
	s, calls := fake(nil, nil, nil, nil)
	if err := s.Send(context.Background(), Note{Title: "t"}); err != nil || len(*calls) != 0 {
		t.Fatal("no notifier should be a silent no-op")
	}
}

func TestWindow(t *testing.T) {
	clients := `[{"address":"0xother","pid":5},{"address":"0xmine","pid":20}]`
	out := map[string]string{"hyprctl clients -j": clients, "hyprctl activewindow -j": `{"address":"0xother"}`}
	env := map[string]string{"HYPRLAND_INSTANCE_SIGNATURE": "x"}
	s, _ := fake(nil, env, out, map[int]int{100: 50, 50: 20})
	addr, active, ok := s.Window(context.Background())
	if !ok || addr != "0xmine" || active {
		t.Fatal(addr, active, ok)
	}
	out["hyprctl activewindow -j"] = `{"address":"0xmine"}`
	if _, active, _ := s.Window(context.Background()); !active {
		t.Fatal("should be active")
	}
	// Not a descendant of any window (tmux): unknown.
	s, _ = fake(nil, env, out, map[int]int{100: 1})
	if _, _, ok := s.Window(context.Background()); ok {
		t.Fatal("should be unknown")
	}
	// Outside Hyprland: unknown, and hyprctl is never run.
	s, calls := fake(nil, nil, out, nil)
	if _, _, ok := s.Window(context.Background()); ok || len(*calls) != 0 {
		t.Fatal("outside hyprland")
	}
}

func TestProcParent(t *testing.T) {
	p, err := procParent(os.Getpid())
	if err != nil || p != os.Getppid() {
		t.Fatal(p, err)
	}
}
