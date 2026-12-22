//go:build integration

package integration

import (
	"database/sql"
	"fmt"
	"os"
	"sync"
	"sync/atomic"
	"testing"

	_ "github.com/jackc/pgx/v5/stdlib"
	"github.com/luminyra/badge"
)

var tables atomic.Int64

func postgres() database {
	return database{
		dialect: badge.Postgres,
		rounds:  40,
		open: func(t *testing.T) *sql.DB {
			dsn := os.Getenv("POSTGRES_DSN")
			if dsn == "" {
				t.Skip("set POSTGRES_DSN or run make integration")
			}
			db, err := sql.Open("pgx", dsn)
			if err != nil {
				t.Fatal(err)
			}
			db.SetMaxOpenConns(16)
			t.Cleanup(func() { _ = db.Close() })
			return db
		},
		// Each call names a table of its own, so tests share one database.
		table: func(t *testing.T, db *sql.DB) string {
			if _, err := db.ExecContext(t.Context(), "CREATE SCHEMA IF NOT EXISTS auth"); err != nil {
				t.Fatal(err)
			}
			return fmt.Sprintf("auth.badge_%d", tables.Add(1))
		},
		failing: []string{
			`CREATE OR REPLACE FUNCTION refuse() RETURNS trigger LANGUAGE plpgsql AS
				$$ BEGIN IF NEW.subject_id = 'bad' THEN RAISE 'refused'; END IF; RETURN NEW; END $$`,
			`CREATE TRIGGER refuse BEFORE INSERT ON TABLE FOR EACH ROW EXECUTE FUNCTION refuse()`,
		},
	}
}

func TestPostgres(t *testing.T) { postgres().run(t) }

// TestPostgresSwap moves a document back and forth between two folders
// while others check it. The caller may view whichever folder it is in, a
// fact that moves too, so a check that read the parent before a move and the
// folder's viewers after it would be denied. None is: a check reads one
// snapshot.
func TestPostgresSwap(t *testing.T) {
	s, _ := postgres().store(t)
	acme, ctx := authorizer(t, s).Tenant("acme"), t.Context()
	in := func(folder string) badge.Fact { return fact(t, "document:plan#parent@folder:"+folder) }
	seen := func(folder string) badge.Fact { return fact(t, "folder:"+folder+"#viewer@user:ann") }
	if err := acme.Add(ctx, in("a"), seen("a")); err != nil {
		t.Fatal(err)
	}
	stop := make(chan struct{})
	var wg sync.WaitGroup
	for range 8 {
		wg.Go(func() {
			for {
				select {
				case <-stop:
					return
				default:
				}
				if ok, err := acme.Check(ctx, user("ann"), "view", badge.Object("document", "plan")); !ok || err != nil {
					t.Errorf("check: %v, %v", ok, err)
					return
				}
			}
		})
	}
	from, to := "a", "b"
	for range 100 {
		err := acme.Write(ctx, badge.Changes{
			Remove: []badge.Fact{in(from), seen(from)}, Add: []badge.Fact{in(to), seen(to)}})
		if err != nil {
			t.Fatal(err)
		}
		from, to = to, from
	}
	close(stop)
	wg.Wait()
}

// TestPostgresConcurrentWrites adds overlapping facts in different orders
// from many goroutines: none is lost, none fails.
func TestPostgresConcurrentWrites(t *testing.T) {
	s, _ := postgres().store(t)
	acme, ctx := authorizer(t, s).Tenant("acme"), t.Context()
	var wg sync.WaitGroup
	for w := range 16 {
		wg.Go(func() {
			var facts []badge.Fact
			for i := range 100 {
				facts = append(facts, fact(t, fmt.Sprintf("group:g#member@user:%d", (i*7+w*13)%100)))
			}
			if err := acme.Add(ctx, facts...); err != nil {
				t.Errorf("add: %v", err)
			}
		})
	}
	wg.Wait()
	facts, err := acme.Facts(ctx, badge.Object("group", "g"), 0)
	if err != nil || len(facts) != 100 {
		t.Fatalf("%d facts, %v", len(facts), err)
	}
}
