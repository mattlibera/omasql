# Window titles and new windows — design (short)

## Why

Several connections at once (local next to prod, or flipping between
servers while multitasking) is handled by running several omasql instances
and letting Hyprland/tmux manage them, instead of in-app tabs. That only
works if the windows can be told apart and a second one can be opened.

## Decided

- Separate instances, not tabs (tabs would mean moving ~20 per-connection
  fields and routing every async message; the window manager already does
  this). Cross-connection features (copy a row prod → local, compare) are a
  later, deliberate feature if wanted.
- Already safe with several instances: history appends (O_APPEND), saved
  queries are one file each, notifications focus their own window by pid.

## Approaches

1. **Dynamic terminal title + a way to open a second window (chosen).**
2. In-app tabs. Rejected for now, see above.
3. A second launcher entry "omasql (new window)". Rejected: clutters the
   launcher for every user; a keybinding does the job.

## Behaviour

- Window title (bubbletea `View.WindowTitle`, i.e. OSC 2):
  - not connected: `omasql`
  - connected: `<connection name> · <database> — omasql`; database
    (schema on Postgres) omitted when none is selected.
  - non-local env prefixes the upper-cased env: `PRODUCTION · shop · laravel — omasql`,
    `STAGING · …`. A session read-only override doesn't change the title.
  - Most specific first, so truncated titles (Hyprland, tmux `#{pane_title}`)
    still show which connection it is.
- Desktop entry gains a standard `[Desktop Action new-window]`
  (`Exec=omarchy-launch-tui omasql`) for launchers that show actions
  (Omarchy's Quickshell menu currently doesn't).
- README documents a second binding next to the existing one:
  `o.bind("SUPER + SHIFT + CTRL + D", "Database (new window)", { tui = "omasql" })`
  (no `focus`, so always a new window); the existing suggestion moves from
  `SUPER + SHIFT + D` (Omarchy's Docker binding when lazydocker is
  installed) to `SUPER + ALT + D`, and that tmux shows the title via `#{pane_title}` /
  `set -g set-titles on`.

## Left to the builder

- Where the title string is built (a small pure function, unit-tested).
