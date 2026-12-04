package db

// TxEffect is what a statement does to the editor connection's transaction.
type TxEffect int

const (
	EffRead           TxEffect = iota // reads; never starts a transaction
	EffSession                        // session statements (SET, USE, KILL, savepoints): no effect
	EffWrite                          // writes; joins (or, in manual mode, starts) a transaction
	EffBegin                          // BEGIN, START TRANSACTION, SET autocommit = 0
	EffEnd                            // COMMIT, ROLLBACK
	EffImplicitCommit                 // MySQL: commits an open transaction first, runs outside one
	EffNoTx                           // Postgres: can't run inside a transaction block
)

func (e TxEffect) String() string {
	return [...]string{"read", "session", "write", "begin", "end", "implicit-commit", "no-tx"}[e]
}

// mysqlImplicit are first words of MySQL/MariaDB statements that commit
// an open transaction (DDL and administrative statements).
var mysqlImplicit = map[string]bool{"CREATE": true, "ALTER": true, "DROP": true, "TRUNCATE": true, "RENAME": true,
	"GRANT": true, "REVOKE": true, "LOCK": true, "ANALYZE": true, "OPTIMIZE": true, "REPAIR": true, "CHECK": true,
	"FLUSH": true, "LOAD": true, "CACHE": true, "RESET": true, "INSTALL": true, "UNINSTALL": true}

// Effect classifies stmt's effect on a transaction for dialect d.
func Effect(d Dialect, stmt string) TxEffect {
	w := words(stmt)
	for len(w) > 0 && (w[0] == "(" || w[0] == ")") {
		w = w[1:]
	}
	if len(w) == 0 {
		return EffSession
	}
	pg := d == Postgres
	at := func(i int, s string) bool { return i < len(w) && w[i] == s }
	has := func(s string) bool {
		for _, x := range w {
			if x == s {
				return true
			}
		}
		return false
	}
	switch w[0] {
	case "BEGIN", "START":
		return EffBegin
	case "COMMIT", "END", "ABORT":
		if !pg && w[0] != "COMMIT" {
			break
		}
		return EffEnd
	case "ROLLBACK":
		if has("TO") {
			return EffSession
		}
		return EffEnd
	case "SAVEPOINT", "RELEASE", "USE", "KILL", "SHOW", "HELP", "LISTEN", "UNLISTEN", "DEALLOCATE":
		return EffSession
	case "SET":
		i := 1
		if at(i, "SESSION") || at(i, "LOCAL") || at(i, "GLOBAL") {
			i++
		}
		if !pg && at(i, "AUTOCOMMIT") {
			if at(i+1, "0") || at(i+1, "OFF") || at(i+1, "FALSE") {
				return EffBegin
			}
			return EffImplicitCommit
		}
		if !pg && at(1, "PASSWORD") {
			return EffImplicitCommit
		}
		return EffSession
	case "RESET":
		if pg {
			return EffSession
		}
	}
	if pg {
		switch {
		case w[0] == "VACUUM",
			(w[0] == "CREATE" || w[0] == "DROP") && (at(1, "DATABASE") || at(1, "TABLESPACE")),
			(w[0] == "CREATE" || w[0] == "DROP") && has("INDEX") && has("CONCURRENTLY"),
			w[0] == "REINDEX" && (has("CONCURRENTLY") || at(1, "DATABASE") || at(1, "SYSTEM")),
			w[0] == "ALTER" && at(1, "SYSTEM"),
			w[0] == "DISCARD" && at(1, "ALL"):
			return EffNoTx
		}
	} else if mysqlImplicit[w[0]] {
		temporary := (w[0] == "CREATE" || w[0] == "DROP") && at(1, "TEMPORARY")
		if !temporary && !(w[0] == "LOAD" && at(1, "DATA")) && !((w[0] == "CHECK" || w[0] == "ANALYZE") && !at(1, "TABLE")) {
			return EffImplicitCommit
		}
	}
	if k, _ := classifyWords(w); k == KindRead {
		return EffRead
	}
	return EffWrite
}

// TxPlan simulates stmts starting from open (manual: writes auto-begin).
// commitsAt is the first statement that would implicitly commit an open
// transaction, noTxAt the first that can't run inside one while open;
// -1 when there is none.
func TxPlan(d Dialect, stmts []string, open, manual bool) (commitsAt, noTxAt int) {
	commitsAt, noTxAt = -1, -1
	for i, s := range stmts {
		switch Effect(d, s) {
		case EffBegin:
			open = true
		case EffEnd:
			open = false
		case EffWrite:
			open = open || manual
		case EffImplicitCommit:
			if open && commitsAt < 0 {
				commitsAt = i
			}
			open = false
		case EffNoTx:
			if open && noTxAt < 0 {
				noTxAt = i
			}
		}
	}
	return commitsAt, noTxAt
}
