// Package notify sends desktop notifications and works out whether the
// terminal running omasql is the focused window.
//
// On Omarchy, notifications go through `omarchy-notification-send` (the
// Quickshell notification server), and clicking one focuses the omasql
// window. Elsewhere it falls back to `notify-send`.
package notify

import (
	"context"
	"encoding/json"
	"fmt"
	"os"
	"os/exec"
	"strconv"
	"strings"
	"time"
)

// Note is one notification.
type Note struct {
	Title  string
	Body   string
	Failed bool
	// Window is the Hyprland address of omasql's terminal window, if known;
	// clicking the notification focuses it.
	Window string
}

// Runner runs a command and returns its stdout; swapped out in tests.
type Runner func(ctx context.Context, name string, args ...string) ([]byte, error)

func execRunner(ctx context.Context, name string, args ...string) ([]byte, error) {
	return exec.CommandContext(ctx, name, args...).Output()
}

// System talks to the real desktop.
type System struct {
	Run      Runner
	LookPath func(string) (string, error)
	Getenv   func(string) string
	// ProcParent returns the parent pid of pid (from /proc).
	ProcParent func(pid int) (int, error)
	Pid        int
}

func NewSystem() *System {
	return &System{Run: execRunner, LookPath: exec.LookPath, Getenv: os.Getenv, ProcParent: procParent, Pid: os.Getpid()}
}

const glyph = "\U000F01BC" // nf-md-database

// Args returns the command that sends n, or ok=false when no notifier exists.
func (s *System) Args(n Note) (name string, args []string, ok bool) {
	urgency := "normal"
	if n.Failed {
		urgency = "critical"
	}
	if _, err := s.LookPath("omarchy-notification-send"); err == nil {
		args = []string{"--app-name", "omasql", "-g", glyph, "-u", urgency, n.Title, n.Body}
		if n.Window != "" {
			args = append(args, "--exec", "hyprctl", "dispatch", fmt.Sprintf(`hl.dsp.focus({ window = "address:%s" })`, n.Window))
		}
		return "omarchy-notification-send", args, true
	}
	if _, err := s.LookPath("notify-send"); err == nil {
		return "notify-send", []string{"-a", "omasql", "-u", urgency, "--", n.Title, n.Body}, true
	}
	return "", nil, false
}

// Send delivers n. Having no notifier installed is not an error.
func (s *System) Send(ctx context.Context, n Note) error {
	name, args, ok := s.Args(n)
	if !ok {
		return nil
	}
	ctx, cancel := context.WithTimeout(ctx, 5*time.Second)
	defer cancel()
	_, err := s.Run(ctx, name, args...)
	return err
}

// Window reports omasql's own Hyprland window address and whether it is the
// active window. ok is false outside Hyprland, or when omasql isn't a
// descendant of a window's process (e.g. inside tmux, whose server is
// detached from the terminal).
func (s *System) Window(ctx context.Context) (addr string, active, ok bool) {
	if s.Getenv("HYPRLAND_INSTANCE_SIGNATURE") == "" {
		return "", false, false
	}
	ctx, cancel := context.WithTimeout(ctx, 2*time.Second)
	defer cancel()
	out, err := s.Run(ctx, "hyprctl", "clients", "-j")
	if err != nil {
		return "", false, false
	}
	var clients []struct {
		Address string `json:"address"`
		Pid     int    `json:"pid"`
	}
	if json.Unmarshal(out, &clients) != nil {
		return "", false, false
	}
	byPid := map[int]string{}
	for _, c := range clients {
		byPid[c.Pid] = c.Address
	}
	for pid, i := s.Pid, 0; pid > 1 && i < 64; i++ {
		if a, found := byPid[pid]; found {
			addr = a
			break
		}
		if pid, err = s.ProcParent(pid); err != nil {
			return "", false, false
		}
	}
	if addr == "" {
		return "", false, false
	}
	out, err = s.Run(ctx, "hyprctl", "activewindow", "-j")
	if err != nil {
		return addr, false, false
	}
	var aw struct {
		Address string `json:"address"`
	}
	if json.Unmarshal(out, &aw) != nil {
		return addr, false, false
	}
	return addr, aw.Address == addr, true
}

func procParent(pid int) (int, error) {
	b, err := os.ReadFile(fmt.Sprintf("/proc/%d/stat", pid))
	if err != nil {
		return 0, err
	}
	// comm (field 2) may contain spaces; ppid is the 2nd field after its ')'.
	s := string(b)
	i := strings.LastIndexByte(s, ')')
	if i < 0 {
		return 0, fmt.Errorf("bad stat for %d", pid)
	}
	f := strings.Fields(s[i+1:])
	if len(f) < 2 {
		return 0, fmt.Errorf("bad stat for %d", pid)
	}
	return strconv.Atoi(f[1])
}
