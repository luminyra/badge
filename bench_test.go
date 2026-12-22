package badge_test

import (
	"fmt"
	"testing"

	"github.com/luminyra/badge"
)

// company returns a tenant with 1000 documents in 100 nested folders,
// shared with groups of 100 users.
func company(b *testing.B) badge.Tenant {
	acme := setup(b, badge.Limits{})
	var facts []badge.Fact
	for i := range 1000 {
		facts = append(facts, fact(b, fmt.Sprintf("document:%d#parent@folder:%d", i, i%100)))
	}
	for i := range 100 {
		facts = append(facts, fact(b, fmt.Sprintf("folder:%d#viewer@group:%d#member", i, i%20)))
		if i >= 10 {
			facts = append(facts, fact(b, fmt.Sprintf("folder:%d#parent@folder:%d", i, i/10)))
		}
	}
	for i := range 2000 {
		facts = append(facts, fact(b, fmt.Sprintf("group:%d#member@user:%d", i%20, i)))
	}
	if err := acme.Add(b.Context(), facts...); err != nil {
		b.Fatal(err)
	}
	return acme
}

func BenchmarkCheck(b *testing.B) {
	acme := company(b)
	doc := badge.Object("document", "999")
	for name, caller := range map[string]badge.Caller{"allowed": user("19"), "denied": user("nobody"), "role": user("nobody", "admin")} {
		b.Run(name, func(b *testing.B) {
			b.ReportAllocs()
			for b.Loop() {
				if ok, err := acme.Check(b.Context(), caller, "view", doc); err != nil || ok == (name == "denied") {
					b.Fatal(ok, err)
				}
			}
		})
	}
}

func BenchmarkCheckEach(b *testing.B) {
	acme := company(b)
	queries := make([]badge.Query, 50)
	for i := range queries {
		queries[i] = badge.Query{Action: "view", Object: badge.Object("document", fmt.Sprint(i))}
	}
	b.ReportAllocs()
	for b.Loop() {
		if _, err := acme.CheckEach(b.Context(), user("3"), queries); err != nil {
			b.Fatal(err)
		}
	}
}

func BenchmarkObjects(b *testing.B) {
	acme := company(b)
	b.ReportAllocs()
	for b.Loop() {
		if l, err := acme.Objects(b.Context(), user("3"), "view", "document", 0); err != nil || len(l.IDs) == 0 {
			b.Fatal(l, err)
		}
	}
}

func BenchmarkSubjects(b *testing.B) {
	acme := company(b)
	b.ReportAllocs()
	for b.Loop() {
		if l, err := acme.Subjects(b.Context(), "view", badge.Object("document", "999"), "user", 0); err != nil || len(l.IDs) == 0 {
			b.Fatal(l, err)
		}
	}
}
