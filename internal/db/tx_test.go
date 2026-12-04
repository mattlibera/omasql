package db

import "testing"

func TestEffect(t *testing.T) {
	for _, tc := range []struct {
		d    Dialect
		stmt string
		want TxEffect
	}{
		{MySQL, "SELECT 1", EffRead},
		{MySQL, "START REPLICA", EffImplicitCommit},
		{MySQL, "START SLAVE", EffImplicitCommit},
		{MySQL, "STOP REPLICA", EffImplicitCommit},
		{MySQL, "ANALYZE LOCAL TABLE t", EffImplicitCommit},
		{MySQL, "ANALYZE NO_WRITE_TO_BINLOG TABLE t", EffImplicitCommit},
		{MySQL, "SET STATEMENT max_statement_time=1 FOR UPDATE t SET a = 1", EffWrite},
		{MySQL, "SET STATEMENT max_statement_time=1 FOR SELECT 1", EffRead},
		{MySQL, "SET autocommit = 'OFF'", EffBegin},
		{MySQL, "SET @@session.autocommit = 0", EffBegin},
		{MySQL, "SET names utf8mb4, autocommit = 0", EffBegin},
		{MySQL, "SET autocommit = 'ON'", EffImplicitCommit},
		{MySQL, "SET GLOBAL autocommit = 0", EffSession},
		{MySQL, "SET @x = 1, @autocommit = 0", EffSession},
		{MySQL, "SET @x=1", EffSession},
		{MySQL, "SET NAMES utf8mb4", EffSession},
		{MySQL, "USE a", EffSession},
		{MySQL, "KILL 3", EffSession},
		{MySQL, "SAVEPOINT a", EffSession},
		{MySQL, "ROLLBACK TO SAVEPOINT a", EffSession},
		{MySQL, "UPDATE t SET a=1", EffWrite},
		{MySQL, "CALL p()", EffWrite},
		{MySQL, "CREATE TEMPORARY TABLE x (a int)", EffWrite},
		{MySQL, "BEGIN", EffBegin},
		{MySQL, "START TRANSACTION", EffBegin},
		{MySQL, "SET autocommit = 0", EffBegin},
		{MySQL, "COMMIT", EffEnd},
		{MySQL, "ROLLBACK", EffEnd},
		{MySQL, "ALTER TABLE t ADD c int", EffImplicitCommit},
		{MySQL, "TRUNCATE t", EffImplicitCommit},
		{MySQL, "GRANT SELECT ON a.* TO u", EffImplicitCommit},
		{MySQL, "OPTIMIZE TABLE t", EffImplicitCommit},
		{MySQL, "FLUSH PRIVILEGES", EffImplicitCommit},
		{MySQL, "LOCK TABLES t WRITE", EffImplicitCommit},
		{MySQL, "SET autocommit=1", EffImplicitCommit},
		{MySQL, "ANALYZE SELECT 1", EffRead},
		{MySQL, "ANALYZE TABLE t", EffImplicitCommit},
		{Postgres, "ALTER TABLE t ADD c int", EffWrite},
		{Postgres, "TRUNCATE t", EffWrite},
		{Postgres, "DROP TABLE t", EffWrite},
		{Postgres, "END", EffEnd},
		{Postgres, "ABORT", EffEnd},
		{Postgres, "VACUUM", EffNoTx},
		{Postgres, "CREATE INDEX CONCURRENTLY i ON t(a)", EffNoTx},
		{Postgres, "DROP DATABASE x", EffNoTx},
		{Postgres, "ALTER SYSTEM SET a = 1", EffNoTx},
		{Postgres, "REINDEX TABLE CONCURRENTLY t", EffNoTx},
		{Postgres, "SET search_path TO a", EffSession},
		{Postgres, "REINDEX SCHEMA public", EffNoTx},
	} {
		if got := Effect(tc.d, tc.stmt); got != tc.want {
			t.Errorf("Effect(%v, %q) = %v, want %v", tc.d, tc.stmt, got, tc.want)
		}
	}
}

func TestTxPlan(t *testing.T) {
	upd := "UPDATE t SET a=1"
	for _, tc := range []struct {
		d             Dialect
		stmts         []string
		open, manual  bool
		commits, noTx int
	}{
		{MySQL, []string{upd, "TRUNCATE t"}, false, true, 1, -1},
		{MySQL, []string{upd, "TRUNCATE t"}, false, false, -1, -1},
		{MySQL, []string{"TRUNCATE t"}, true, false, 0, -1},
		{MySQL, []string{"COMMIT", "TRUNCATE t"}, true, false, -1, -1},
		{Postgres, []string{"VACUUM"}, true, false, -1, 0},
		{Postgres, []string{upd, "VACUUM"}, false, true, -1, 1},
		{MySQL, []string{"BEGIN"}, true, false, 0, -1},
		{MySQL, []string{"START TRANSACTION"}, true, false, 0, -1},
		{MySQL, []string{"SET autocommit = 0"}, true, false, -1, -1},
		{Postgres, []string{"BEGIN"}, true, false, -1, -1},
	} {
		c, n := TxPlan(tc.d, tc.stmts, tc.open, tc.manual)
		if c != tc.commits || n != tc.noTx {
			t.Errorf("TxPlan(%q, open=%v, manual=%v) = %d, %d; want %d, %d", tc.stmts, tc.open, tc.manual, c, n, tc.commits, tc.noTx)
		}
	}
}

// Under SET autocommit = 0 a deadlock ends the transaction and the next
// one starts at once; the deadlock notice must survive the restart.
func TestTxRestartKeepsLost(t *testing.T) {
	s := &Session{}
	s.txSet(true, false, "")
	s.autocommitOff = true
	s.txRestart("deadlock")
	if st := s.Tx(); !st.Open || st.Lost != "deadlock" || len(st.Writes) != 0 {
		t.Errorf("%+v", st)
	}
	s.autocommitOff = false
	s.txSet(true, false, "")
	s.txRestart("gone")
	if st := s.Tx(); st.Open || st.Lost != "gone" {
		t.Errorf("without autocommit=0: %+v", st)
	}
}
