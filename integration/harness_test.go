package integration

import (
	"context"
	"database/sql"
	"errors"
	"fmt"
	"strings"
	"testing"

	"github.com/luminyra/badge"
	"github.com/luminyra/badge/badgetest"
)

// database opens one database for a test.
type database struct {
	dialect badge.Dialect
	open    func(t *testing.T) *sql.DB
	// table returns a name for a table of the test's own.
	table func(t *testing.T, db *sql.DB) string
	// failing makes inserts of the subject user:bad fail.
	failing []string
	rounds  int
}

func (d database) store(t *testing.T) (*badge.SQL, *sql.DB) {
	t.Helper()
	db := d.open(t)
	s, err := badge.NewSQL(db, badge.SQLConfig{Dialect: d.dialect, Table: d.table(t, db)})
	if err != nil {
		t.Fatal(err)
	}
	for range 2 { // creating it again changes nothing
		if err := s.CreateTables(t.Context()); err != nil {
			t.Fatal(err)
		}
	}
	return s, db
}

func (d database) run(t *testing.T) {
	t.Run("Contract", func(t *testing.T) {
		badgetest.Run(t, badgetest.Harness{Rounds: d.rounds, New: func(t *testing.T) badge.Store {
			s, _ := d.store(t)
			return s
		}})
	})
	t.Run("Transactions", d.testTransactions)
	t.Run("Savepoint", d.testSavepoint)
	t.Run("Errors", d.testErrors)
	t.Run("OneQueryPerLevel", d.testQueries)
	t.Run("FilterQuery", d.testFilterQuery)
}

func model(t *testing.T) *badge.Model {
	t.Helper()
	m, err := badge.NewModel([]badge.Type{
		{Name: "user"},
		{Name: "group", Relations: []badge.Relation{{Name: "member", Subjects: []string{"user", "group#member"}}}},
		{Name: "folder",
			Relations: []badge.Relation{
				{Name: "parent", Subjects: []string{"folder"}},
				{Name: "viewer", Subjects: []string{"user", "group#member"}},
			},
			Permissions: []badge.Permission{{Name: "view", Any: []string{"viewer", "parent.view"}}}},
		{Name: "document",
			Relations: []badge.Relation{
				{Name: "parent", Subjects: []string{"folder"}},
				{Name: "owner", Subjects: []string{"user"}},
			},
			Permissions: []badge.Permission{{Name: "view", Any: []string{"owner", "parent.view"}}}},
	}, badge.Role{Name: "auditor", Grants: []string{"document.view"}})
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func authorizer(t *testing.T, s badge.Store) *badge.Authorizer {
	t.Helper()
	az, err := badge.New(model(t), s, badge.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	return az
}

func fact(t *testing.T, s string) badge.Fact {
	t.Helper()
	f, err := badge.ParseFact(s)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func user(id string) badge.Caller { return badge.Caller{Subject: badge.Object("user", id)} }

// testTransactions checks that a resource and its owner's fact commit and
// roll back together, and that a check in the transaction sees the fact.
func (d database) testTransactions(t *testing.T) {
	s, db := d.store(t)
	az, ctx := authorizer(t, s), t.Context()
	documents := d.table(t, db) + "_documents"
	if _, err := db.ExecContext(ctx, "CREATE TABLE "+documents+" (id TEXT PRIMARY KEY)"); err != nil {
		t.Fatal(err)
	}
	for _, commit := range []bool{false, true} {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			t.Fatal(err)
		}
		if _, err := tx.ExecContext(ctx, "INSERT INTO "+documents+" (id) VALUES ('plan')"); err != nil {
			t.Fatal(err)
		}
		plan := badge.Object("document", "plan")
		in := az.Using(s.WithTx(tx)).Tenant("acme")
		if err := in.Add(ctx, fact(t, "document:plan#owner@user:ann")); err != nil {
			t.Fatal(err)
		}
		if ok, err := in.Check(ctx, user("ann"), "view", plan); !ok || err != nil {
			t.Fatalf("inside the transaction: %v, %v", ok, err)
		}
		if commit {
			err = tx.Commit()
		} else {
			err = tx.Rollback()
		}
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := az.Tenant("acme").Check(ctx, user("ann"), "view", plan); ok != commit || err != nil {
			t.Fatalf("after commit=%v: %v, %v", commit, ok, err)
		}
		var n int
		if err := db.QueryRowContext(ctx, "SELECT count(*) FROM "+documents).Scan(&n); err != nil || n == 1 != commit {
			t.Fatalf("after commit=%v: %d documents, %v", commit, n, err)
		}
	}
}

// testSavepoint checks that a write that fails half way leaves nothing in a
// transaction that the caller commits anyway, or in one of its own.
func (d database) testSavepoint(t *testing.T) {
	s, db := d.store(t)
	ctx := t.Context()
	az := authorizer(t, s)
	acme := az.Tenant("acme")
	if err := acme.Add(ctx, fact(t, "group:g#member@user:old")); err != nil {
		t.Fatal(err)
	}
	table := strings.Fields(strings.TrimPrefix(s.Schema()[0], "CREATE TABLE IF NOT EXISTS "))[0]
	for _, stmt := range d.failing {
		if _, err := db.ExecContext(ctx, strings.ReplaceAll(stmt, "TABLE", table)); err != nil {
			t.Fatal(err)
		}
	}
	bad := badge.Changes{
		Remove: []badge.Fact{fact(t, "group:g#member@user:old")},
		Add:    []badge.Fact{fact(t, "group:g#member@user:bad")},
	}
	if err := acme.Write(ctx, bad); err == nil {
		t.Fatal("the write succeeded")
	}
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	in := az.Using(s.WithTx(tx)).Tenant("acme")
	if err := in.Write(ctx, bad); err == nil {
		t.Fatal("the write succeeded")
	}
	if err := in.Add(ctx, fact(t, "group:g#member@user:new")); err != nil {
		t.Fatal(err)
	}
	if err := tx.Commit(); err != nil {
		t.Fatal(err)
	}
	facts, err := acme.Facts(ctx, badge.Object("group", "g"), 0)
	if err != nil || fmt.Sprint(facts) != "[group:g#member@user:new group:g#member@user:old]" {
		t.Fatalf("facts %v, %v", facts, err)
	}
}

// testErrors checks that a database that fails is a denial with an error.
func (d database) testErrors(t *testing.T) {
	db := d.open(t)
	for _, table := range []string{"1x", "a.b.c", "x;", "a-b"} {
		if _, err := badge.NewSQL(db, badge.SQLConfig{Dialect: d.dialect, Table: table}); !errors.Is(err, badge.ErrInvalid) {
			t.Fatalf("table %q: %v", table, err)
		}
	}
	s, err := badge.NewSQL(db, badge.SQLConfig{Dialect: d.dialect, Table: d.table(t, db) + "_missing"})
	if err != nil {
		t.Fatal(err)
	}
	ctx := t.Context()
	doc := badge.Object("document", "plan")
	check := func(what string, az *badge.Authorizer) {
		t.Helper()
		acme := az.Tenant("acme")
		if ok, err := acme.Check(ctx, user("ann"), "view", doc); ok || err == nil {
			t.Fatalf("%s: check %v, %v", what, ok, err)
		}
		if err := acme.Require(ctx, user("ann"), "view", doc); err == nil || errors.Is(err, badge.ErrDenied) {
			t.Fatalf("%s: require %v", what, err)
		}
		if list, err := acme.Objects(ctx, user("ann"), "view", "document", 0); err == nil || len(list.IDs) > 0 || list.Every {
			t.Fatalf("%s: objects %v, %v", what, list, err)
		}
		if err := acme.Add(ctx, fact(t, "document:plan#owner@user:ann")); err == nil {
			t.Fatalf("%s: added", what)
		}
		if err := acme.Remove(ctx, fact(t, "document:plan#owner@user:ann")); err == nil {
			t.Fatalf("%s: removed", what)
		}
		if _, err := acme.Forget(ctx, doc); err == nil {
			t.Fatalf("%s: forgot", what)
		}
	}
	az := authorizer(t, s)
	check("without a table", az)
	check("nil transaction", az.Using(s.WithTx(nil)))
	tx, err := db.BeginTx(ctx, nil)
	if err != nil {
		t.Fatal(err)
	}
	if err := tx.Rollback(); err != nil {
		t.Fatal(err)
	}
	check("finished transaction", az.Using(s.WithTx(tx)))
	if err := db.Close(); err != nil {
		t.Fatal(err)
	}
	check("closed database", az)
	if err := s.CreateTables(ctx); err == nil {
		t.Fatal("created a table in a closed database")
	}
}

// counting counts the calls of views, each of which is one query.
type counting struct {
	badge.Store
	views, calls int
}

func (c *counting) View(ctx context.Context, tenant string, fn func(badge.View) error) error {
	c.views++
	return c.Store.View(ctx, tenant, func(v badge.View) error { return fn(&countingView{v, c}) })
}

type countingView struct {
	badge.View
	c *counting
}

func (v *countingView) ByObject(ctx context.Context, l []badge.ByObject, limit int) ([][]badge.Ref, error) {
	v.c.calls++
	return v.View.ByObject(ctx, l, limit)
}

// testQueries checks that a page of documents shared through many groups
// costs one query per level.
func (d database) testQueries(t *testing.T) {
	s, _ := d.store(t)
	c := &counting{Store: s}
	acme, ctx := authorizer(t, c).Tenant("acme"), t.Context()
	var facts []badge.Fact
	var queries []badge.Query
	for i := range 50 {
		facts = append(facts, fact(t, fmt.Sprintf("document:%d#parent@folder:f", i)))
		queries = append(queries, badge.Query{Action: "view", Object: badge.Object("document", fmt.Sprint(i))})
	}
	for i := range 90 {
		facts = append(facts, fact(t, fmt.Sprintf("folder:f#viewer@group:%d#member", i)))
	}
	facts = append(facts, fact(t, "group:42#member@user:ann"))
	if err := acme.Add(ctx, facts...); err != nil {
		t.Fatal(err)
	}
	ok, err := acme.CheckEach(ctx, user("ann"), queries)
	if err != nil || !ok[0] || !ok[49] {
		t.Fatalf("got %v, %v", ok, err)
	}
	if c.views != 1 || c.calls != 3 {
		t.Fatalf("%d views and %d queries for three levels", c.views, c.calls)
	}
}

// testFilterQuery combines a listing with a query of the service's own, as
// the README shows.
func (d database) testFilterQuery(t *testing.T) {
	s, db := d.store(t)
	acme, ctx := authorizer(t, s).Tenant("acme"), t.Context()
	table := d.table(t, db) + "_documents"
	for _, stmt := range []string{
		"CREATE TABLE " + table + " (tenant TEXT, id TEXT, title TEXT)",
		"INSERT INTO " + table + " VALUES ('acme', '1', 'Plan'), ('acme', '2', 'Pay'), ('acme', '3', 'Menu'), ('other', '1', 'Secret')",
	} {
		if _, err := db.ExecContext(ctx, stmt); err != nil {
			t.Fatal(err)
		}
	}
	if err := acme.Add(ctx, fact(t, "document:1#owner@user:ann"), fact(t, "document:3#owner@user:ann")); err != nil {
		t.Fatal(err)
	}
	for _, tt := range []struct {
		caller badge.Caller
		want   string
	}{
		{user("ann"), "[Menu Plan]"},
		{user("bob"), "[]"},
		{badge.Caller{Subject: badge.Object("user", "bob"), Roles: []string{"auditor"}}, "[Menu Pay Plan]"},
	} {
		list, err := acme.Objects(ctx, tt.caller, "view", "document", 0)
		if err != nil {
			t.Fatal(err)
		}
		query, ids := "SELECT title FROM "+table+" WHERE tenant = $1 AND ($2 OR id = ANY($3)) ORDER BY title LIMIT 20", any(list.IDs)
		if d.dialect == badge.SQLite {
			query = strings.Replace(query, "= ANY($3)", "IN (SELECT value FROM json_each($3))", 1)
			ids = `["` + strings.Join(list.IDs, `","`) + `"]`
		}
		rows, err := db.QueryContext(ctx, query, "acme", list.Every, ids)
		if err != nil {
			t.Fatal(err)
		}
		titles := []string{}
		for rows.Next() {
			var title string
			if err := rows.Scan(&title); err != nil {
				t.Fatal(err)
			}
			titles = append(titles, title)
		}
		if err := rows.Err(); err != nil || fmt.Sprint(titles) != tt.want {
			t.Fatalf("%+v: got %v, %v, want %s", tt.caller, titles, err, tt.want)
		}
	}
}
