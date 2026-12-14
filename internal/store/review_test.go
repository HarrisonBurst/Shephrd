package store

import (
	"database/sql"
	"io/fs"
	"path/filepath"
	"testing"
)

func TestReviewUpgrade(t *testing.T) {
	names, err := fs.Glob(migrations, "migrations/*.sql")
	if err != nil {
		t.Fatal(err)
	}
	for _, n := range []int{8, 9, 10, 11} {
		path := filepath.Join(t.TempDir(), "home.db")
		db, err := sql.Open("sqlite", path)
		if err != nil {
			t.Fatal(err)
		}
		if _, err = db.Exec(`CREATE TABLE schema_migrations(version INTEGER PRIMARY KEY, applied_at TEXT NOT NULL)`); err != nil {
			t.Fatal(err)
		}
		for i, name := range names[:n] {
			data, err := migrations.ReadFile(name)
			if err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(string(data)); err != nil {
				t.Fatal(err)
			}
			if _, err = db.Exec(`INSERT INTO schema_migrations VALUES(?,'then')`, i+1); err != nil {
				t.Fatal(err)
			}
		}
		if err = db.Close(); err != nil {
			t.Fatal(err)
		}
		for range 2 {
			s, err := Open(t.Context(), path)
			if err != nil {
				t.Fatal(n, err)
			}
			if _, err = s.Exec(`SELECT read_rev FROM inbox_items,inbox_viewers,coordination_receipts,main_review LIMIT 0`); err != nil {
				t.Fatal(err)
			}
			if err = s.Close(); err != nil {
				t.Fatal(err)
			}
		}
	}
}
