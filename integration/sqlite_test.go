package integration

import (
	"database/sql"
	"fmt"
	"path/filepath"
	"strings"
	"testing"

	"github.com/luminyra/badge"
	_ "modernc.org/sqlite"
)

func sqlite(rounds, conns int, pragmas string) database {
	return database{
		dialect: badge.SQLite,
		rounds:  rounds,
		open: func(t *testing.T) *sql.DB {
			db, err := sql.Open("sqlite", "file:"+filepath.Join(t.TempDir(), "badge.sqlite")+"?_pragma=busy_timeout(5000)"+pragmas)
			if err != nil {
				t.Fatal(err)
			}
			db.SetMaxOpenConns(conns)
			t.Cleanup(func() { _ = db.Close() })
			return db
		},
		table: func(*testing.T, *sql.DB) string { return "badge_facts" },
		failing: []string{`CREATE TRIGGER refuse BEFORE INSERT ON TABLE WHEN NEW.subject_id = 'bad'
			BEGIN SELECT RAISE(ABORT, 'refused'); END`},
	}
}

func TestSQLite(t *testing.T)    { sqlite(12, 1, "").run(t) }
func TestSQLiteWAL(t *testing.T) { sqlite(3, 8, "&_pragma=journal_mode(WAL)").run(t) }

// TestSQLitePlan checks that lookups by object search the primary key.
func TestSQLitePlan(t *testing.T) {
	_, db := sqlite(1, 1, "").store(t)
	const columns = "(tenant=? AND object_type=? AND object_id=? AND relation=? AND subject_relation"
	for where, want := range map[string]string{
		"f.subject_relation = ''": columns + "=?",
		"f.subject_relation > ''": columns + ">?",
	} {
		rows, err := db.QueryContext(t.Context(), `EXPLAIN QUERY PLAN SELECT f.* FROM (VALUES (1, 'a', 'b', 'c')) AS k CROSS JOIN badge_facts f
			WHERE f.tenant = 't' AND f.object_type = k.column2 AND f.object_id = k.column3 AND f.relation = k.column4 AND `+where)
		if err != nil {
			t.Fatal(err)
		}
		var plan strings.Builder
		for rows.Next() {
			var a, b, c int
			var detail string
			if err := rows.Scan(&a, &b, &c, &detail); err != nil {
				t.Fatal(err)
			}
			fmt.Fprintln(&plan, detail)
		}
		if err := rows.Err(); err != nil || !strings.Contains(plan.String(), want) {
			t.Fatalf("%s: %v\n%s", where, err, plan.String())
		}
	}
}
