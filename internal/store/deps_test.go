package store

import (
	"database/sql"
	"testing"

	_ "modernc.org/sqlite"
)

// TestSQLiteOpens proves the pure-Go SQLite driver resolves and runs.
func TestSQLiteOpens(t *testing.T) {
	db, err := sql.Open("sqlite", ":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer db.Close()
	var one int
	if err := db.QueryRow("select 1").Scan(&one); err != nil {
		t.Fatal(err)
	}
	if one != 1 {
		t.Errorf("select 1 returned %d", one)
	}
}
