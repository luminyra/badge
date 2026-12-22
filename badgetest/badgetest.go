// Package badgetest checks that a badge.Store keeps the contract of
// github.com/luminyra/badge: atomic writes, tenants that never mix, bounded
// and sorted lookups, and one consistent view per check. It also compares
// every answer of an Authorizer on that store with a naive evaluator, on
// random models and facts. badge runs it against its memory store, SQLite
// and PostgreSQL.
package badgetest

import (
	"context"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/luminyra/badge"
)

// Harness supplies the stores under test.
type Harness struct {
	// New returns an empty store.
	New func(t *testing.T) badge.Store
	// Rounds is how many random models are compared with the reference
	// evaluator. Zero means 25.
	Rounds int
}

// Run runs the suite.
func Run(t *testing.T, h Harness) {
	tests := []struct {
		name string
		fn   func(*testing.T, Harness)
	}{
		{"Write", testWrite},
		{"ByObject", testByObject},
		{"BySubject", testBySubject},
		{"Order", testOrder},
		{"ManyLookups", testManyLookups},
		{"Forget", testForget},
		{"Tenants", testTenants},
		{"HostileIDs", testHostileIDs},
		{"ConsistentView", testConsistentView},
		{"Canceled", testCanceled},
		{"ViewError", testViewError},
		{"Reference", testReference},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) { tt.fn(t, h) })
	}
}

func facts(t *testing.T, list ...string) []badge.Fact {
	t.Helper()
	out := make([]badge.Fact, len(list))
	for i, s := range list {
		f, err := badge.ParseFact(s)
		if err != nil {
			t.Fatal(err)
		}
		out[i] = f
	}
	return out
}

func write(t *testing.T, s badge.Store, tenant string, c badge.Changes) {
	t.Helper()
	if err := s.Write(t.Context(), tenant, c); err != nil {
		t.Fatalf("write: %v", err)
	}
}

func byObject(t *testing.T, s badge.Store, tenant string, limit int, lookups ...badge.ByObject) (out [][]badge.Ref) {
	t.Helper()
	err := s.View(t.Context(), tenant, func(v badge.View) (err error) {
		out, err = v.ByObject(t.Context(), lookups, limit)
		return err
	})
	if err != nil || len(out) != len(lookups) {
		t.Fatalf("ByObject: %d results for %d lookups, %v", len(out), len(lookups), err)
	}
	return out
}

func bySubject(t *testing.T, s badge.Store, tenant string, limit int, lookups ...badge.BySubject) (out [][]string) {
	t.Helper()
	err := s.View(t.Context(), tenant, func(v badge.View) (err error) {
		out, err = v.BySubject(t.Context(), lookups, limit)
		return err
	})
	if err != nil || len(out) != len(lookups) {
		t.Fatalf("BySubject: %d results for %d lookups, %v", len(out), len(lookups), err)
	}
	return out
}

func text(refs []badge.Ref) string {
	s := make([]string, len(refs))
	for i, r := range refs {
		s[i] = r.String()
	}
	return strings.Join(s, " ")
}

// all returns the subjects of doc:1#viewer.
func all(t *testing.T, s badge.Store, tenant string) string {
	t.Helper()
	l := badge.ByObject{Object: badge.Object("doc", "1"), Relation: "viewer"}
	objects, sets := l, l
	objects.Want, sets.Want = badge.WantObjects, badge.WantSets
	out := byObject(t, s, tenant, 100, objects, sets)
	return text(append(out[0], out[1]...))
}

func expect(t *testing.T, what string, got, want any) {
	t.Helper()
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("%s: got %v, want %v", what, got, want)
	}
}

func testWrite(t *testing.T, h Harness) {
	s := h.New(t)
	expect(t, "empty store", all(t, s, "acme"), "")
	add := facts(t, "doc:1#viewer@user:bob", "doc:1#viewer@user:ann", "doc:1#viewer@group:eng#member")
	write(t, s, "acme", badge.Changes{Add: add})
	expect(t, "added", all(t, s, "acme"), "user:ann user:bob group:eng#member")
	write(t, s, "acme", badge.Changes{Add: append(add, add[0])})
	expect(t, "added again", all(t, s, "acme"), "user:ann user:bob group:eng#member")
	write(t, s, "acme", badge.Changes{
		Remove: facts(t, "doc:1#viewer@user:bob", "doc:1#viewer@user:nobody", "doc:2#viewer@user:ann", "doc:1#viewer@group:eng"),
		Add:    facts(t, "doc:1#viewer@user:cat"),
	})
	expect(t, "replaced", all(t, s, "acme"), "user:ann user:cat group:eng#member")
	write(t, s, "acme", badge.Changes{})
	write(t, s, "acme", badge.Changes{Remove: facts(t, "doc:1#viewer@user:ann", "doc:1#viewer@user:cat", "doc:1#viewer@group:eng#member")})
	expect(t, "removed", all(t, s, "acme"), "")
	// More facts than one statement takes.
	var many []badge.Fact
	for i := range 1203 {
		many = append(many, badge.Fact{Object: badge.Object("doc", fmt.Sprint(i)), Relation: "viewer", Subject: badge.Object("user", "ann")})
	}
	ann := badge.BySubject{ObjectType: "doc", Relation: "viewer", Subject: badge.Object("user", "ann")}
	write(t, s, "acme", badge.Changes{Add: many})
	expect(t, "many added", len(bySubject(t, s, "acme", 5000, ann)[0]), 1203)
	write(t, s, "acme", badge.Changes{Remove: many[1:]})
	expect(t, "many removed", bySubject(t, s, "acme", 5000, ann)[0], []string{"0"})
}

func testByObject(t *testing.T, h Harness) {
	s := h.New(t)
	write(t, s, "acme", badge.Changes{Add: facts(t,
		"doc:1#viewer@user:a", "doc:1#viewer@user:b", "doc:1#viewer@user:c", "doc:1#viewer@robot:r", "doc:1#viewer@zebra:z",
		"doc:1#viewer@group:x#member", "doc:1#viewer@group:y#member", "doc:1#viewer@group:x#admin",
		"doc:1#editor@user:d", "doc:2#viewer@user:e", "file:1#viewer@user:f")})
	l := func(object, relation string, want badge.Want, subject string) badge.ByObject {
		o, err := badge.ParseRef(object)
		if err != nil {
			t.Fatal(err)
		}
		b := badge.ByObject{Object: o, Relation: relation, Want: want}
		if typ, ok := strings.CutSuffix(subject, ":"); ok {
			b.Subject.Type = typ
		} else if subject != "" {
			if b.Subject, err = badge.ParseRef(subject); err != nil {
				t.Fatal(err)
			}
		}
		return b
	}
	lookups := []badge.ByObject{
		l("doc:1", "viewer", badge.WantSets, ""),
		l("doc:1", "viewer", badge.WantSubject, "user:b"),
		l("doc:1", "viewer", badge.WantObjects, ""),
		l("doc:1", "viewer", badge.WantObjects, "user:"),
		l("doc:1", "viewer", badge.WantObjects, "zebra:"),
		l("doc:1", "viewer", badge.WantObjects, "use:"),
		l("doc:1", "viewer", badge.WantSubject, "group:x"),
		l("doc:1", "viewer", badge.WantSubject, "group:x#admin"),
		l("doc:1", "editor", badge.WantObjects, ""),
		l("doc:1", "editor", badge.WantSets, ""),
		l("doc:3", "viewer", badge.WantObjects, ""),
		l("file:1", "viewer", badge.WantObjects, ""),
	}
	want := []string{
		"group:x#admin group:x#member group:y#member", "user:b", "robot:r user:a user:b user:c zebra:z",
		"user:a user:b user:c", "zebra:z", "", "", "group:x#admin", "user:d", "", "", "user:f",
	}
	for _, limit := range []int{1, 2, 100} {
		for i, refs := range byObject(t, s, "acme", limit, lookups...) {
			w := strings.Fields(want[i])
			expect(t, fmt.Sprintf("lookup %d, limit %d", i, limit), text(refs), strings.Join(w[:min(limit, len(w))], " "))
		}
	}
	byObject(t, s, "acme", 1) // no lookups
}

func testBySubject(t *testing.T, h Harness) {
	s := h.New(t)
	write(t, s, "acme", badge.Changes{Add: facts(t,
		"doc:3#viewer@user:a", "doc:1#viewer@user:a", "doc:2#viewer@user:a", "doc:1#viewer@user:b", "doc:4#editor@user:a", "file:9#viewer@user:a",
		"doc:5#viewer@group:x#member", "doc:6#viewer@group:y#member", "doc:5#viewer@group:y#member", "doc:7#viewer@group:x#admin", "doc:8#viewer@group:x")})
	l := func(typ, relation, subjectType, id, set string) badge.BySubject {
		return badge.BySubject{ObjectType: typ, Relation: relation, Subject: badge.Set(subjectType, id, set)}
	}
	lookups := []badge.BySubject{
		l("doc", "viewer", "user", "", ""), l("doc", "viewer", "user", "a", ""), l("doc", "viewer", "user", "b", ""),
		l("doc", "editor", "user", "a", ""), l("file", "viewer", "user", "a", ""), l("doc", "viewer", "user", "c", ""),
		l("doc", "viewer", "group", "", "member"), l("doc", "viewer", "group", "x", "member"), l("doc", "viewer", "group", "", ""),
	}
	want := []string{"1 2 3", "1 2 3", "1", "4", "9", "", "5 6", "5", "8"}
	for _, limit := range []int{1, 2, 100} {
		for i, ids := range bySubject(t, s, "acme", limit, lookups...) {
			w := strings.Fields(want[i])
			expect(t, fmt.Sprintf("lookup %d, limit %d", i, limit), strings.Join(ids, " "), strings.Join(w[:min(limit, len(w))], " "))
		}
	}
	bySubject(t, s, "acme", 1) // no lookups
}

// testOrder checks that IDs are compared and sorted by their bytes.
func testOrder(t *testing.T, h Harness) {
	s := h.New(t)
	ids := []string{"b", "B", "a", "é", "e\u0301", "10", "9", "a-b", "ab", "文"}
	var c badge.Changes
	for _, id := range ids {
		c.Add = append(c.Add,
			badge.Fact{Object: badge.Object("doc", "1"), Relation: "viewer", Subject: badge.Object("user", id)},
			badge.Fact{Object: badge.Object("doc", id), Relation: "reader", Subject: badge.Object("user", "u")})
	}
	write(t, s, "acme", c)
	slices.Sort(ids)
	var got []string
	for _, r := range byObject(t, s, "acme", 100, badge.ByObject{Object: badge.Object("doc", "1"), Relation: "viewer", Want: badge.WantObjects})[0] {
		got = append(got, r.ID)
	}
	expect(t, "subjects", got, ids)
	for _, id := range []string{"u", ""} {
		expect(t, "objects", bySubject(t, s, "acme", 100, badge.BySubject{ObjectType: "doc", Relation: "reader", Subject: badge.Object("user", id)})[0], ids)
	}
}

// testManyLookups checks that results stay with their lookups in a call as
// large as a search makes.
func testManyLookups(t *testing.T, h Harness) {
	s := h.New(t)
	var c badge.Changes
	var up []badge.ByObject
	var down []badge.BySubject
	for i := range 200 {
		id := fmt.Sprint(i)
		o, u := badge.Object("doc", id), badge.Object("user", "u"+id)
		if i%3 != 0 {
			c.Add = append(c.Add, badge.Fact{Object: o, Relation: "viewer", Subject: u})
		}
		up = append(up, badge.ByObject{Object: o, Relation: "viewer", Want: badge.Want(i % 2), Subject: u})
		down = append(down, badge.BySubject{ObjectType: "doc", Relation: "viewer", Subject: u})
	}
	write(t, s, "acme", c)
	subjects, objects := byObject(t, s, "acme", 10, up...), bySubject(t, s, "acme", 10, down...)
	for i := range 200 {
		want, wantID := fmt.Sprintf("user:u%d", i), fmt.Sprint(i)
		if i%3 == 0 {
			want, wantID = "", ""
		}
		expect(t, "subjects", text(subjects[i]), want)
		expect(t, "objects", strings.Join(objects[i], " "), wantID)
	}
}

func testForget(t *testing.T, h Harness) {
	s := h.New(t)
	c := badge.Changes{Add: facts(t, "doc:1#viewer@user:ann", "doc:1#viewer@group:eng#member", "doc:1#viewer@group:eng#admin",
		"group:eng#member@user:ann", "group:eng#member@group:eng#admin", "group:eng2#member@user:eng", "doc:1#viewer@user:eng")}
	write(t, s, "acme", c)
	write(t, s, "other", c)
	n, err := s.Forget(t.Context(), "acme", badge.Object("group", "eng"))
	if err != nil || n != 4 {
		t.Fatalf("forgot %d, %v", n, err)
	}
	expect(t, "after Forget", all(t, s, "acme"), "user:ann user:eng")
	expect(t, "other tenant", all(t, s, "other"), "user:ann user:eng group:eng#admin group:eng#member")
	eng := badge.BySubject{ObjectType: "group", Relation: "member", Subject: badge.Object("user", "eng")}
	expect(t, "similar ID", bySubject(t, s, "acme", 9, eng)[0], []string{"eng2"})
	if n, err := s.Forget(t.Context(), "acme", badge.Object("group", "eng")); n != 0 || err != nil {
		t.Fatalf("forgot again %d, %v", n, err)
	}
	if n, err := s.Forget(t.Context(), "nobody", badge.Object("group", "eng")); n != 0 || err != nil {
		t.Fatalf("forgot in an empty tenant %d, %v", n, err)
	}
}

func testTenants(t *testing.T, h Harness) {
	s := h.New(t)
	tenants := []string{"acme", "Acme", "acme2", "acm", "a%", "_cme"}
	for i, tenant := range tenants {
		write(t, s, tenant, badge.Changes{Add: facts(t, fmt.Sprintf("doc:1#viewer@user:u%d", i))})
	}
	for i, tenant := range tenants {
		expect(t, tenant, all(t, s, tenant), fmt.Sprintf("user:u%d", i))
		expect(t, tenant+" by any subject", bySubject(t, s, tenant, 9,
			badge.BySubject{ObjectType: "doc", Relation: "viewer", Subject: badge.Object("user", "u0")},
			badge.BySubject{ObjectType: "doc", Relation: "viewer", Subject: badge.Object("user", "")}),
			map[bool][][]string{true: {{"1"}, {"1"}}, false: {nil, {"1"}}}[i == 0])
	}
	write(t, s, "acme", badge.Changes{Remove: facts(t, "doc:1#viewer@user:u1", "doc:1#viewer@user:u0")})
	expect(t, "Acme after a write to acme", all(t, s, "Acme"), "user:u1")
}

func testHostileIDs(t *testing.T, h Harness) {
	s := h.New(t)
	for _, id := range []string{"'; DROP TABLE badge_facts; --", `"\`, "a:b@c", "?", "$1", "%s", "%", strings.Repeat("x", badge.MaxID), "𝕏"} {
		id = strings.ReplaceAll(id, " ", "_")
		f := badge.Fact{Object: badge.Object("doc", id), Relation: "viewer", Subject: badge.Object("user", id)}
		if _, err := badge.ParseFact(f.String()); err != nil {
			t.Fatal(err)
		}
		write(t, s, id, badge.Changes{Add: []badge.Fact{f}})
		got := bySubject(t, s, id, 9, badge.BySubject{ObjectType: "doc", Relation: "viewer", Subject: f.Subject})
		expect(t, id, got, [][]string{{id}})
	}
}

func testConsistentView(t *testing.T, h Harness) {
	s := h.New(t)
	write(t, s, "acme", badge.Changes{Add: facts(t, "doc:1#viewer@user:ann")})
	written := make(chan error, 1)
	err := s.View(t.Context(), "acme", func(v badge.View) error {
		read := func() string {
			out, err := v.ByObject(t.Context(), []badge.ByObject{{Object: badge.Object("doc", "1"), Relation: "viewer", Want: badge.WantObjects}}, 9)
			if err != nil {
				t.Error(err)
				return ""
			}
			return text(out[0])
		}
		before := read()
		c := badge.Changes{Remove: facts(t, "doc:1#viewer@user:ann"), Add: facts(t, "doc:1#viewer@user:bob")}
		go func() { written <- s.Write(context.WithoutCancel(t.Context()), "acme", c) }()
		// The write either waits for the view or goes ahead unseen.
		select {
		case err := <-written:
			written <- err
		case <-time.After(100 * time.Millisecond):
		}
		if after := read(); before != "user:ann" || after != before {
			t.Errorf("one view read %q and then %q", before, after)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	if err := <-written; err != nil {
		t.Fatal(err)
	}
	expect(t, "after the write", all(t, s, "acme"), "user:bob")
}

func testCanceled(t *testing.T, h Harness) {
	s := h.New(t)
	ctx, cancel := context.WithCancel(t.Context())
	cancel()
	c := badge.Changes{Add: facts(t, "doc:1#viewer@user:ann")}
	if err := s.Write(ctx, "acme", c); !errors.Is(err, context.Canceled) {
		t.Fatalf("write: %v", err)
	}
	if _, err := s.Forget(ctx, "acme", c.Add[0].Object); !errors.Is(err, context.Canceled) {
		t.Fatalf("forget: %v", err)
	}
	if err := s.View(ctx, "acme", func(badge.View) error { return nil }); !errors.Is(err, context.Canceled) {
		t.Fatalf("view: %v", err)
	}
	err := s.View(t.Context(), "acme", func(v badge.View) error {
		if _, err := v.ByObject(ctx, []badge.ByObject{{Object: c.Add[0].Object, Relation: "viewer"}}, 1); !errors.Is(err, context.Canceled) {
			t.Errorf("ByObject: %v", err)
		}
		if _, err := v.BySubject(ctx, []badge.BySubject{{ObjectType: "doc", Relation: "viewer"}}, 1); !errors.Is(err, context.Canceled) {
			t.Errorf("BySubject: %v", err)
		}
		return nil
	})
	if err != nil {
		t.Fatal(err)
	}
	expect(t, "after canceled writes", all(t, s, "acme"), "")
}

func testViewError(t *testing.T, h Harness) {
	want := errors.New("stop")
	if err := h.New(t).View(t.Context(), "acme", func(badge.View) error { return want }); !errors.Is(err, want) {
		t.Fatalf("got %v", err)
	}
}
