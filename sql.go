package badge

import (
	"cmp"
	"context"
	"database/sql"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strconv"
	"strings"
)

// Dialect is the database a [SQL] store talks to.
type Dialect uint8

const (
	// Postgres is PostgreSQL.
	Postgres Dialect = iota + 1
	// SQLite is SQLite 3.25 or later.
	SQLite
)

// SQLConfig configures a [SQL] store.
type SQLConfig struct {
	// Dialect is required.
	Dialect Dialect
	// Table is the table of facts. It may be qualified by a schema, as in
	// "auth.badge_facts", and consists of ASCII letters, digits and
	// underscores. Empty means "badge_facts".
	Table string
}

// SQL is a [Store] in a table of PostgreSQL or SQLite. It is safe for
// concurrent use, except that one returned by WithTx is as safe as its
// transaction.
//
// Each View runs in a read-only transaction of its own, on PostgreSQL at
// the isolation level repeatable read, so everything a check reads is one
// snapshot of the committed facts. Each Write is a transaction too.
type SQL struct {
	db       *sql.DB
	tx       *sql.Tx
	postgres bool
	table    string
	index    string
}

var _ Store = (*SQL)(nil)

var tablePattern = regexp.MustCompile(`^[A-Za-z_][A-Za-z0-9_]*(\.[A-Za-z_][A-Za-z0-9_]*)?$`)

// NewSQL returns a store that keeps facts in db. Create its table with
// [SQL.CreateTables], or add [SQL.Schema] to your migrations.
func NewSQL(db *sql.DB, cfg SQLConfig) (*SQL, error) {
	if db == nil {
		return nil, fail(ErrInvalid, "nil database")
	}
	if cfg.Dialect != Postgres && cfg.Dialect != SQLite {
		return nil, fail(ErrInvalid, "dialect %d", cfg.Dialect)
	}
	table := cmp.Or(cfg.Table, "badge_facts")
	if !tablePattern.MatchString(table) {
		return nil, fail(ErrInvalid, "table name %s", show(table))
	}
	return &SQL{db: db, postgres: cfg.Dialect == Postgres, table: table,
		index: table[strings.IndexByte(table, '.')+1:] + "_subject"}, nil
}

// WithTx returns a store that reads and writes in tx, so that facts commit or
// roll back with the caller's other changes. Its reads see what tx sees,
// including its own writes: when tx is a PostgreSQL transaction at the
// default level read committed, each query of a check sees the facts
// committed by the time it starts, so begin tx at repeatable read if a check
// needs one snapshot. The caller commits tx.
func (s *SQL) WithTx(tx *sql.Tx) *SQL {
	in := *s
	in.db, in.tx = nil, tx
	return &in
}

// Schema returns the DDL of the table and its index, one statement per
// element.
func (s *SQL) Schema() []string {
	text, options := "TEXT NOT NULL", " WITHOUT ROWID"
	if s.postgres {
		// Compare bytes, as Go does, whatever the database's collation.
		text, options = `TEXT COLLATE "C" NOT NULL`, ""
	}
	return []string{
		`CREATE TABLE IF NOT EXISTS ` + s.table + ` (
	tenant           ` + text + `,
	object_type      ` + text + `,
	object_id        ` + text + `,
	relation         ` + text + `,
	subject_type     ` + text + `,
	subject_id       ` + text + `,
	subject_relation ` + text + `,
	PRIMARY KEY (tenant, object_type, object_id, relation, subject_relation, subject_type, subject_id)
)` + options,
		`CREATE INDEX IF NOT EXISTS ` + s.index + ` ON ` + s.table +
			` (tenant, subject_type, subject_id, subject_relation, object_type, relation, object_id)`,
	}
}

// CreateTables creates the table and its index if they do not exist.
func (s *SQL) CreateTables(ctx context.Context) error {
	return s.update(ctx, func(tx *sql.Tx) error {
		for _, stmt := range s.Schema() {
			if _, err := tx.ExecContext(ctx, stmt); err != nil {
				return fmt.Errorf("badge: create tables: %w", err)
			}
		}
		return nil
	})
}

// View implements [Store].
func (s *SQL) View(ctx context.Context, tenant string, fn func(View) error) error {
	tx := s.tx
	if tx == nil {
		opts := &sql.TxOptions{ReadOnly: true}
		if s.postgres {
			opts.Isolation = sql.LevelRepeatableRead
		}
		var err error
		if tx, err = s.begin(ctx, opts); err != nil {
			return err
		}
		defer func() { _ = tx.Rollback() }() // nothing was written
	}
	return fn(&sqlView{s: s, tx: tx, tenant: tenant})
}

// Write implements [Store].
func (s *SQL) Write(ctx context.Context, tenant string, c Changes) error {
	return s.update(ctx, func(tx *sql.Tx) error {
		// Writers that take rows in one order rarely wait for each other in
		// a circle.
		for chunk := range slices.Chunk(sortFacts(c.Remove), 500) {
			q := s.query()
			q.add("DELETE FROM ", s.table, " WHERE tenant = ", q.arg(tenant),
				" AND (object_type, object_id, relation, subject_type, subject_id, subject_relation) IN (VALUES ")
			for i, f := range chunk {
				q.row(i, "", f.Object.Type, f.Object.ID, f.Relation, f.Subject.Type, f.Subject.ID, f.Subject.Relation)
			}
			q.add(")")
			if _, err := tx.ExecContext(ctx, q.text.String(), q.args...); err != nil {
				return fmt.Errorf("badge: remove facts: %w", err)
			}
		}
		for chunk := range slices.Chunk(sortFacts(c.Add), 500) {
			q := s.query()
			q.add("INSERT INTO ", s.table,
				" (tenant, object_type, object_id, relation, subject_type, subject_id, subject_relation) VALUES ")
			for i, f := range chunk {
				q.row(i, "", tenant, f.Object.Type, f.Object.ID, f.Relation, f.Subject.Type, f.Subject.ID, f.Subject.Relation)
			}
			q.add(" ON CONFLICT DO NOTHING")
			if _, err := tx.ExecContext(ctx, q.text.String(), q.args...); err != nil {
				return fmt.Errorf("badge: add facts: %w", err)
			}
		}
		return nil
	})
}

// Forget implements [Store].
func (s *SQL) Forget(ctx context.Context, tenant string, object Ref) (n int64, err error) {
	err = s.update(ctx, func(tx *sql.Tx) error {
		q := s.query()
		q.add("DELETE FROM ", s.table, " WHERE tenant = ", q.arg(tenant),
			" AND object_type = ", q.arg(object.Type), " AND object_id = ", q.arg(object.ID),
			" OR tenant = ", q.arg(tenant),
			" AND subject_type = ", q.arg(object.Type), " AND subject_id = ", q.arg(object.ID))
		res, err := tx.ExecContext(ctx, q.text.String(), q.args...)
		if err == nil {
			n, err = res.RowsAffected()
		}
		if err != nil {
			return fmt.Errorf("badge: forget object: %w", err)
		}
		return nil
	})
	if err != nil {
		return 0, err
	}
	return n, nil
}

func sortFacts(facts []Fact) []Fact {
	return slices.SortedFunc(slices.Values(facts), func(a, b Fact) int {
		return cmp.Or(compareRefs(a.Object, b.Object), cmp.Compare(a.Relation, b.Relation), compareRefs(a.Subject, b.Subject))
	})
}

func (s *SQL) begin(ctx context.Context, opts *sql.TxOptions) (*sql.Tx, error) {
	if s.db == nil {
		return nil, fail(ErrInvalid, "nil transaction")
	}
	tx, err := s.db.BeginTx(ctx, opts)
	if err != nil {
		return nil, fmt.Errorf("badge: begin: %w", err)
	}
	return tx, nil
}

// update runs fn in a transaction of its own, or under a savepoint of the
// store's transaction, so that a failed fn leaves nothing behind even if
// the caller commits anyway.
func (s *SQL) update(ctx context.Context, fn func(tx *sql.Tx) error) error {
	if s.tx != nil {
		if _, err := s.tx.ExecContext(ctx, "SAVEPOINT badge"); err != nil {
			return fmt.Errorf("badge: savepoint: %w", err)
		}
		err := fn(s.tx)
		if err != nil {
			if _, rerr := s.tx.ExecContext(ctx, "ROLLBACK TO SAVEPOINT badge"); rerr != nil {
				return errors.Join(err, fmt.Errorf("badge: roll back to savepoint: %w", rerr))
			}
		}
		if _, rerr := s.tx.ExecContext(ctx, "RELEASE SAVEPOINT badge"); rerr != nil {
			return errors.Join(err, fmt.Errorf("badge: release savepoint: %w", rerr))
		}
		return err
	}
	tx, err := s.begin(ctx, nil)
	if err != nil {
		return err
	}
	defer func() { _ = tx.Rollback() }() // no effect after the commit
	if err := fn(tx); err != nil {
		return err
	}
	if err := tx.Commit(); err != nil {
		return fmt.Errorf("badge: commit: %w", err)
	}
	return nil
}

// sqlView reads the facts of one tenant in one transaction.
type sqlView struct {
	s      *SQL
	tx     *sql.Tx
	tenant string
}

// part is a kind of lookup that one SELECT answers for many keys. Its
// condition compares the columns of the facts f with those of the key k,
// whose first column is the lookup's number.
type part struct {
	columns  string // of f, in the order they are returned
	where    string
	order    string
	distinct string
	keys     []partKey
}

type partKey struct {
	i      int
	values []string
}

func (v *sqlView) ByObject(ctx context.Context, lookups []ByObject, limit int) ([][]Ref, error) {
	const columns = "f.subject_type, f.subject_id, f.subject_relation"
	const order = "f.subject_relation, f.subject_type, f.subject_id"
	const object = "f.object_type = k.column2 AND f.object_id = k.column3 AND f.relation = k.column4 AND "
	one := &part{columns: columns, order: order, where: object + "f.subject_relation = k.column7 AND f.subject_type = k.column5 AND f.subject_id = k.column6"}
	objects := &part{columns: columns, order: order, where: object + "f.subject_relation = ''"}
	typed := &part{columns: columns, order: order, where: object + "f.subject_relation = '' AND f.subject_type = k.column5"}
	sets := &part{columns: columns, order: order, where: object + "f.subject_relation > ''"}
	for i, l := range lookups {
		key := partKey{i, []string{l.Object.Type, l.Object.ID, l.Relation}}
		p := one
		switch {
		case l.Want == WantSets:
			p = sets
		case l.Want == WantObjects && l.Subject.Type == "":
			p = objects
		case l.Want == WantObjects:
			p = typed
			key.values = append(key.values, l.Subject.Type)
		default:
			key.values = append(key.values, l.Subject.Type, l.Subject.ID, l.Subject.Relation)
		}
		p.keys = append(p.keys, key)
	}
	out := make([][]Ref, len(lookups))
	err := v.read(ctx, limit, "i, subject_relation, subject_type, subject_id", func(rows *sql.Rows) error {
		var i int
		var r Ref
		if err := rows.Scan(&i, &r.Type, &r.ID, &r.Relation); err != nil {
			return err
		}
		out[i] = append(out[i], r)
		return nil
	}, one, objects, typed, sets)
	return out, err
}

func (v *sqlView) BySubject(ctx context.Context, lookups []BySubject, limit int) ([][]string, error) {
	const object = "f.object_type = k.column2 AND f.relation = k.column3 AND f.subject_type = k.column4 AND f.subject_relation = k.column5"
	one := &part{columns: "f.object_id", order: "f.object_id", where: object + " AND f.subject_id = k.column6"}
	anyID := &part{columns: "f.object_id", order: "f.object_id", where: object, distinct: "DISTINCT "}
	for i, l := range lookups {
		key := partKey{i, []string{l.ObjectType, l.Relation, l.Subject.Type, l.Subject.Relation}}
		p := anyID
		if l.Subject.ID != "" {
			p = one
			key.values = append(key.values, l.Subject.ID)
		}
		p.keys = append(p.keys, key)
	}
	out := make([][]string, len(lookups))
	err := v.read(ctx, limit, "i, object_id", func(rows *sql.Rows) error {
		var i int
		var id string
		if err := rows.Scan(&i, &id); err != nil {
			return err
		}
		out[i] = append(out[i], id)
		return nil
	}, one, anyID)
	return out, err
}

// read answers all parts with one query of at most limit rows per key.
func (v *sqlView) read(ctx context.Context, limit int, order string, scan func(*sql.Rows) error, parts ...*part) error {
	q := v.s.query()
	for _, p := range parts {
		if len(p.keys) == 0 {
			continue
		}
		if q.text.Len() > 0 {
			q.add(" UNION ALL ")
		}
		bare := strings.ReplaceAll(p.columns, "f.", "")
		if v.s.postgres {
			// The database stops reading a key's facts at the limit.
			q.add("SELECT k.column1 AS i, ", p.columns, " FROM ")
			q.keys(p)
			q.add(" CROSS JOIN LATERAL (SELECT ", p.distinct, p.columns, " FROM ", v.s.table, " f WHERE f.tenant = ", q.arg(v.tenant),
				" AND ", p.where, " ORDER BY ", p.order, " LIMIT ", strconv.Itoa(limit), ") f")
			continue
		}
		// SQLite has no lateral joins. CROSS JOIN makes it look up the
		// facts of each key rather than a key for each fact.
		q.add("SELECT i, ", bare, " FROM (SELECT f.*, row_number() OVER (PARTITION BY i ORDER BY ", p.order,
			") AS n FROM (SELECT ", p.distinct, "k.column1 AS i, ", p.columns, " FROM ")
		q.keys(p)
		q.add(" CROSS JOIN ", v.s.table, " f WHERE f.tenant = ", q.arg(v.tenant), " AND ", p.where,
			") f) WHERE n <= ", strconv.Itoa(limit))
	}
	if q.text.Len() == 0 {
		return nil
	}
	q.add(" ORDER BY ", order)
	rows, err := v.tx.QueryContext(ctx, q.text.String(), q.args...)
	if err != nil {
		return fmt.Errorf("badge: read facts: %w", err)
	}
	defer rows.Close()
	for rows.Next() {
		if err := scan(rows); err != nil {
			return fmt.Errorf("badge: read facts: %w", err)
		}
	}
	if err := rows.Err(); err != nil {
		return fmt.Errorf("badge: read facts: %w", err)
	}
	return nil
}

// query builds a statement whose values are all arguments.
type query struct {
	postgres bool
	text     strings.Builder
	args     []any
}

func (s *SQL) query() *query { return &query{postgres: s.postgres} }

func (q *query) add(parts ...string) {
	for _, p := range parts {
		q.text.WriteString(p)
	}
}

// arg adds an argument and returns its placeholder. PostgreSQL infers the
// type of an argument from its use, which the cast settles everywhere.
func (q *query) arg(v string) string {
	q.args = append(q.args, v)
	if q.postgres {
		return "$" + strconv.Itoa(len(q.args)) + "::text"
	}
	return "?"
}

// row adds row i of a VALUES list, led by first.
func (q *query) row(i int, first string, values ...string) {
	if i > 0 {
		q.add(", ")
	}
	q.add("(", first)
	for j, v := range values {
		if j > 0 {
			q.add(", ")
		}
		q.add(q.arg(v))
	}
	q.add(")")
}

// keys adds the keys of p as a table named k.
func (q *query) keys(p *part) {
	q.add("(VALUES ")
	for i, k := range p.keys {
		q.row(i, strconv.Itoa(k.i)+", ", k.values...)
	}
	q.add(") AS k")
}
