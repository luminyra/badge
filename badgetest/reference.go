package badgetest

import (
	"fmt"
	"maps"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/luminyra/badge"
)

// world is a random model with facts, and what the naive evaluator needs.
type world struct {
	types []badge.Type
	roles []badge.Role
	facts []badge.Fact
	// objects are all objects that facts name, and one of each type that
	// none does.
	objects []badge.Ref
}

const unnamed = "unnamed"

// holds computes, without using a store, every set that the caller is in:
// it applies every fact and every entry of the model until nothing changes.
func (w *world) holds(caller badge.Caller) map[badge.Ref]bool {
	in := map[badge.Ref]bool{}
	held := map[string]bool{}
	for _, r := range caller.Roles {
		held[r] = true
	}
	for {
		before := len(in) + len(held)
		for _, r := range w.roles {
			if !held[r.Name] {
				continue
			}
			for _, i := range r.Inherits {
				held[i] = true
			}
			for _, g := range r.Grants {
				typ, name, _ := strings.Cut(g, ".")
				for _, o := range w.objects {
					if o.Type == typ {
						in[badge.Set(typ, o.ID, name)] = true
					}
				}
			}
		}
		for _, f := range w.facts {
			if f.Subject == caller.Subject || in[f.Subject] {
				in[badge.Set(f.Object.Type, f.Object.ID, f.Relation)] = true
			}
		}
		for _, t := range w.types {
			for _, p := range t.Permissions {
				for _, o := range w.objects {
					if o.Type != t.Name {
						continue
					}
					for _, entry := range p.Any {
						first, name, via := strings.Cut(entry, ".")
						ok := in[badge.Set(o.Type, o.ID, first)] && !via
						for _, f := range w.facts {
							ok = ok || via && f.Object == o && f.Relation == first && in[badge.Set(f.Subject.Type, f.Subject.ID, name)]
						}
						if ok {
							in[badge.Set(o.Type, o.ID, p.Name)] = true
						}
					}
				}
			}
		}
		if len(in)+len(held) == before {
			return in
		}
	}
}

// names returns the relations and permissions of a type.
func names(t badge.Type) (out []string) {
	for _, r := range t.Relations {
		out = append(out, r.Name)
	}
	for _, p := range t.Permissions {
		out = append(out, p.Name)
	}
	return out
}

// generate returns a random model of a few types that share the names of
// their relations and permissions, so that most entries are valid.
func generate(r *rand.Rand) *world {
	w := &world{types: []badge.Type{{Name: "user"}, {Name: "robot"}}}
	objects := []string{"alpha", "beta", "gamma"}[:1+r.IntN(3)]
	some := func(from []string, atLeast int) []string {
		from = slices.Clone(from)
		r.Shuffle(len(from), func(i, j int) { from[i], from[j] = from[j], from[i] })
		return from[:atLeast+r.IntN(len(from)-atLeast+1)]
	}
	members := []string{"r0", "r1", "up", "p0", "p1", "p2"}
	for _, o := range objects {
		var sets []string
		for _, s := range objects {
			for _, m := range members {
				sets = append(sets, s+"#"+m)
			}
		}
		sets = append(some(sets, 0), "user", "robot")
		t := badge.Type{Name: o, Relations: []badge.Relation{
			{Name: "r0", Subjects: append(some([]string{"robot", objects[0]}, 0), "user")},
			{Name: "r1", Subjects: some(sets, 1)},
			{Name: "up", Subjects: some(objects, 1)},
		}}
		entries := []string{"r0", "r1", "up"}
		for i := range 3 {
			from := slices.Clone(entries)
			for _, m := range members {
				from = append(from, "up."+m)
			}
			name := fmt.Sprintf("p%d", i)
			any := some(from, 1)
			t.Permissions = append(t.Permissions, badge.Permission{Name: name, Any: any[:min(len(any), 3)]})
			entries = append(entries, name)
		}
		w.types = append(w.types, t)
	}
	var grants []string
	for _, o := range objects {
		grants = append(grants, o+".p0", o+".p1", o+".p2")
	}
	var roles []string
	for i := range 4 {
		role := badge.Role{Name: fmt.Sprintf("role:%d", i), Grants: some(grants, 0)}
		role.Grants = role.Grants[:min(len(role.Grants), 1)]
		if i > 0 {
			role.Inherits = some(roles, 0)
		}
		roles = append(roles, role.Name)
		w.roles = append(w.roles, role)
	}
	// Few IDs, so that sets nest and circles are common.
	id := func() string { return fmt.Sprint(r.IntN(4)) }
	seen := map[badge.Fact]bool{}
	for range 5 + r.IntN(40) {
		t := w.types[2+r.IntN(len(objects))]
		rel := t.Relations[r.IntN(len(t.Relations))]
		typ, set, _ := strings.Cut(rel.Subjects[r.IntN(len(rel.Subjects))], "#")
		f := badge.Fact{Object: badge.Object(t.Name, id()), Relation: rel.Name, Subject: badge.Set(typ, id(), set)}
		if !seen[f] {
			seen[f] = true
			w.facts = append(w.facts, f)
		}
	}
	named := map[badge.Ref]bool{}
	for _, t := range w.types {
		named[badge.Object(t.Name, unnamed)] = true
	}
	for _, f := range w.facts {
		named[f.Object], named[badge.Object(f.Subject.Type, f.Subject.ID)] = true, true
	}
	w.objects = slices.SortedFunc(maps.Keys(named), func(a, b badge.Ref) int { return strings.Compare(a.String(), b.String()) })
	return w
}

func testReference(t *testing.T, h Harness) {
	rounds := h.Rounds
	if rounds == 0 {
		rounds = 25
	}
	s := h.New(t)
	for i := range rounds {
		if !Compare(t, s, fmt.Sprintf("round-%d", i), uint64(i)) {
			t.Fatalf("round %d differs", i)
		}
	}
}

// Compare builds a random model and facts from seed, writes them to s under
// two tenants derived from tenant, with different facts in each, and checks
// every kind of answer in both against the naive evaluator. It reports
// whether all agree. The tenants must be empty.
func Compare(t *testing.T, s badge.Store, tenant string, seed uint64) bool {
	t.Helper()
	r := rand.New(rand.NewPCG(seed, 1))
	w := generate(r)
	model, err := badge.NewModel(w.types, w.roles...)
	if err != nil {
		t.Errorf("model %+v: %v", w.types, err)
		return false
	}
	az, err := badge.New(model, s, badge.Limits{})
	if err != nil {
		t.Error(err)
		return false
	}
	// The second tenant has the same model and objects but half the facts.
	other := *w
	other.facts = slices.Clone(w.facts[:len(w.facts)/2])
	worlds := map[string]*world{tenant + "-a": w, tenant + "-b": &other}
	for id, w := range worlds {
		if err := az.Tenant(id).Add(t.Context(), w.facts...); err != nil {
			t.Error(err)
			return false
		}
	}
	for _, id := range slices.Sorted(maps.Keys(worlds)) {
		c := &comparison{t: t, r: r, w: worlds[id], az: az.Tenant(id)}
		c.run()
		if c.failed {
			t.Logf("seed %d tenant %s\ntypes %+v\nroles %+v\nfacts %v", seed, id, w.types, w.roles, worlds[id].facts)
			return false
		}
	}
	return true
}

type comparison struct {
	t      *testing.T
	r      *rand.Rand
	w      *world
	az     badge.Tenant
	failed bool
}

func (c *comparison) errorf(format string, args ...any) {
	c.t.Helper()
	c.failed = true
	c.t.Errorf(format, args...)
}

func (c *comparison) run() {
	var all []badge.Query
	for _, o := range c.w.objects {
		for _, t := range c.w.types {
			if t.Name != o.Type {
				continue
			}
			for _, n := range names(t) {
				all = append(all, badge.Query{Action: n, Object: o})
			}
		}
	}
	callers := []badge.Caller{
		{Subject: badge.Object("user", fmt.Sprint(c.r.IntN(4)))},
		{Subject: badge.Object("user", unnamed), Roles: []string{"unheard-of", fmt.Sprintf("role:%d", c.r.IntN(4))}},
		{Subject: badge.Object("robot", fmt.Sprint(c.r.IntN(4))), Roles: []string{fmt.Sprintf("role:%d", c.r.IntN(2))}},
		{Subject: badge.Object("alpha", fmt.Sprint(c.r.IntN(4)))},
	}
	for _, caller := range callers {
		c.caller(caller, all)
	}
	for range 6 {
		c.subjects(all[c.r.IntN(len(all))])
	}
}

func (c *comparison) caller(caller badge.Caller, all []badge.Query) {
	ctx := c.t.Context()
	want := c.w.holds(caller)
	holds := func(q badge.Query) bool { return want[badge.Set(q.Object.Type, q.Object.ID, q.Action)] }
	got, err := c.az.CheckEach(ctx, caller, all)
	if err != nil {
		c.errorf("CheckEach %+v: %v", caller, err)
		return
	}
	for i, q := range all {
		if got[i] != holds(q) {
			c.errorf("CheckEach %+v %v: got %v", caller, q, got[i])
		}
	}
	for range 4 {
		q := all[c.r.IntN(len(all))]
		if ok, err := c.az.Check(ctx, caller, q.Action, q.Object); err != nil || ok != holds(q) {
			c.errorf("Check %+v %v: got %v, %v", caller, q, ok, err)
		}
	}
	for range 12 {
		q := all[c.r.IntN(len(all))]
		e, err := c.az.Explain(ctx, caller, q.Action, q.Object)
		if err != nil || e.Allowed != holds(q) {
			c.errorf("Explain %+v %v: got %v, %v", caller, q, e.Allowed, err)
			continue
		}
		if err := c.w.verify(e); err != nil {
			c.errorf("%v\n%s", err, e)
		}
	}
	for _, t := range c.w.types {
		for _, action := range names(t) {
			list, err := c.az.Objects(ctx, caller, action, t.Name, 0)
			if err != nil {
				c.errorf("Objects %+v %s.%s: %v", caller, t.Name, action, err)
				continue
			}
			// A role that grants the action on an object without facts
			// grants it on every object.
			every := want[badge.Set(t.Name, unnamed, action)]
			var ids []string
			for _, o := range c.w.objects {
				if !every && o.Type == t.Name && want[badge.Set(t.Name, o.ID, action)] {
					ids = append(ids, o.ID)
				}
			}
			if list.Every != every || !slices.Equal(list.IDs, ids) {
				c.errorf("Objects %+v %s.%s: got %+v, want %v %v", caller, t.Name, action, list, every, ids)
			}
		}
	}
}

func (c *comparison) subjects(q badge.Query) {
	set := badge.Set(q.Object.Type, q.Object.ID, q.Action)
	var roles []string
	for _, r := range c.w.roles {
		if c.w.holds(badge.Caller{Subject: badge.Object("user", unnamed), Roles: []string{r.Name}})[set] {
			roles = append(roles, r.Name)
		}
	}
	for _, typ := range []string{"user", "alpha"} {
		var ids []string
		for _, o := range c.w.objects {
			if o.Type == typ && c.w.holds(badge.Caller{Subject: o})[set] {
				ids = append(ids, o.ID)
			}
		}
		list, err := c.az.Subjects(c.t.Context(), q.Action, q.Object, typ, 0)
		if err != nil || !slices.Equal(list.IDs, ids) || !slices.Equal(list.Roles, roles) {
			c.errorf("Subjects %s of %s: got %+v, %v, want %v %v", typ, set, list, err, ids, roles)
		}
	}
}

// verify checks an explanation link by link against the model as declared
// and the facts, without evaluating anything else.
func (w *world) verify(e badge.Explanation) error {
	if !e.Allowed {
		for _, a := range e.Tried {
			if a.Via != nil && !slices.Contains(w.facts, *a.Via) {
				return fmt.Errorf("tried by way of %s, which is not a fact", a.Via)
			}
			if a.Depth == 0 && a.Via != nil || a.Depth > 0 && (a.Via == nil || a.Via.Subject.ID != a.Set.ID) {
				return fmt.Errorf("tried %+v", a)
			}
		}
		if len(e.Steps) > 0 || len(e.Tried) > 0 && e.Tried[0].Set.ID != e.Object.ID {
			return fmt.Errorf("denied with steps %v, tried %v", e.Steps, e.Tried)
		}
		return nil
	}
	at := badge.Set(e.Object.Type, e.Object.ID, e.Action)
	for i, s := range e.Steps {
		last := i == len(e.Steps)-1
		if s.Set != at {
			return fmt.Errorf("step %d is about %s, not %s", i, s.Set, at)
		}
		if s.Fact != nil && (!slices.Contains(w.facts, *s.Fact) || s.Fact.Object != badge.Object(at.Type, at.ID)) {
			return fmt.Errorf("step %d relies on %s", i, s.Fact)
		}
		switch {
		case len(s.Roles) > 0:
			if !last || s.Fact != nil || s.Rule != "" || !slices.Contains(e.Roles, s.Roles[0]) {
				return fmt.Errorf("step %d by role is malformed: %+v", i, s)
			}
			for j, name := range s.Roles {
				k := slices.IndexFunc(w.roles, func(r badge.Role) bool { return r.Name == name })
				if j+1 < len(s.Roles) && !slices.Contains(w.roles[k].Inherits, s.Roles[j+1]) ||
					j+1 == len(s.Roles) && !slices.Contains(w.roles[k].Grants, at.Type+"."+at.Relation) {
					return fmt.Errorf("step %d: role %s does not lead on", i, name)
				}
			}
			return nil
		case s.Rule != "":
			if !w.declares(at.Type, at.Relation, s.Rule) {
				return fmt.Errorf("step %d: %s has no entry %s", i, at, s.Rule)
			}
			first, name, via := strings.Cut(s.Rule, ".")
			if via != (s.Fact != nil) || via && (s.Fact.Relation != first || s.Fact.Subject.Relation != "") {
				return fmt.Errorf("step %d: entry %s with fact %v", i, s.Rule, s.Fact)
			}
			if via {
				at = badge.Set(s.Fact.Subject.Type, s.Fact.Subject.ID, name)
			} else {
				at.Relation = first
			}
		default:
			if s.Fact == nil || s.Fact.Relation != at.Relation {
				return fmt.Errorf("step %d: fact %v for %s", i, s.Fact, at)
			}
			if last {
				if s.Fact.Subject != e.Subject {
					return fmt.Errorf("the last step ends at %s", s.Fact.Subject)
				}
				return nil
			}
			at = s.Fact.Subject
		}
	}
	return fmt.Errorf("the steps end at %s", at)
}

func (w *world) declares(typ, permission, entry string) bool {
	for _, t := range w.types {
		for _, p := range t.Permissions {
			if t.Name == typ && p.Name == permission && slices.Contains(p.Any, entry) {
				return true
			}
		}
	}
	return false
}
