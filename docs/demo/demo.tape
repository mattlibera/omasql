# The README demo. Record with `make demo` (needs vhs and ttyd).
# Runs in an isolated environment from docs/demo/setup.sh: a seeded SQLite
# shop, no Docker discovery, the Tokyo Night palette.

Output docs/demo.gif
Require omasql

Set Shell "bash"
Set FontFamily "JetBrainsMono Nerd Font"
Set FontSize 15
Set Width 1400
Set Height 800
Set Padding 14
Set Theme "TokyoNight"
Set TypingSpeed 40ms
Set Framerate 20
Set PlaybackSpeed 1.0

Hide
Type "export D=/tmp/omasql-demo DOCKER_HOST=unix:///tmp/omasql-demo/no-docker.sock HOME=/tmp/omasql-demo XDG_CONFIG_HOME=/tmp/omasql-demo/config XDG_STATE_HOME=/tmp/omasql-demo/state XDG_DATA_HOME=/tmp/omasql-demo/data COLORTERM=truecolor && clear" Enter
Type "omasql" Enter
Sleep 1.5s
Show

# Saved connections; connect. The first table previews instantly.
Sleep 1.5s
Enter
Sleep 1.5s

# Move through tables: each one previews as you go.
Down
Sleep 700ms
Down
Sleep 1.2s
Enter
Sleep 800ms

# Filter on the value under the cursor (f, then enter).
Right
Right
Sleep 500ms
Type "f"
Sleep 1.2s
Enter
Sleep 1.5s

# Follow the foreign key to the customer (gd), then jump back (ctrl+o).
Left
Sleep 400ms
Type "gd"
Sleep 2s
Ctrl+O
Sleep 1.2s

# Stage an edit and a delete, review them, commit in one transaction.
Right
Type "i"
Sleep 400ms
Ctrl+U
Type "delivered"
Sleep 400ms
Enter
Sleep 700ms
Down
Down
Type "dd"
Sleep 1.2s
Type "c"
Sleep 2.5s
Type "y"
Sleep 1.5s

# A one-off query from anywhere with ":".
Type ":"
Sleep 300ms
Type "SELECT c.country, count(*) AS orders, round(sum(o.total), 2) AS revenue FROM orders o JOIN customers c ON c.id = o.customer_id GROUP BY 1 ORDER BY 3 DESC"
Sleep 500ms
Enter
Sleep 2.5s

# Manual commit: writes open a transaction (badge in the header); D rolls back.
Ctrl+T
Sleep 800ms
Type ":"
Type "UPDATE products SET price = price * 0.9 WHERE stock > 40"
Sleep 400ms
Enter
Sleep 2.5s
Type "D"
Sleep 1.2s
Type "y"
Sleep 2s
