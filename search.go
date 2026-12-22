package badge

import (
	"context"
	"fmt"
	"maps"
	"slices"
)

// lookupChunk is how many lookups one call of a View answers.
const lookupChunk = 200

// point is a relation or permission of one object.
type point struct {
	node int
	id   string
}

// origin is how a search came to a point: from the point it started at, by
// entry rule of a permission, or by a fact whose subject is a set if rule
// is negative.
type origin struct {
	from point
	rule int
	root bool
}

// lookup is a relation of an object whose facts a search needs.
type lookup struct {
	relation point
	// entries are the permission entries that go through the relation. Without
	// any, the lookup is for the subjects of the relation itself.
	entries []entry
	// tried is the index of the lookup in search.tried, or -1.
	tried int
}

// entry is an entry, by its number, of a permission on an object.
type entry struct {
	at   point
	rule int
}

// search walks from an action on an object towards the subjects that have
// it, one level of facts at a time. It looks for one subject, or collects
// all of a type. Every step adds subjects and none takes any away, so a path
// that is found holds whatever else a limit cuts off.
type search struct {
	m       *Model
	object  Ref
	action  string
	subject Ref // without an ID when collecting
	// goal holds the nodes where the search can succeed. Points that lead
	// to none of them are not visited.
	goal   bitset
	leads  bitset // relations that accept the subject itself
	grants bitset // permissions that the caller's roles grant

	limits Limits
	budget *int // lookups left to all searches of the call
	nodes  int  // lookups made
	depth  int
	seen   map[point]origin
	next   []*lookup
	// through finds the lookups in next that permission entries share.
	through map[point]*lookup
	spent   bool   // no lookups are left
	limit   string // the limit that cut the search short, if any

	allowed bool
	byRole  bool  // hit is granted by a role, not by a fact
	hit     point // where the search succeeded

	explain bool
	tried   []Attempt
	omitted int

	collecting bool
	most       int  // subjects to collect
	full       bool // there are more
	found      map[string]struct{}
	visited    bitset
}

// budget returns the lookups that one call may make.
func (t Tenant) budget() *int { return new(t.az.limits.Nodes * 10) }

// search prepares a search for a query. It fails when the model does not
// know the query's names.
func (t Tenant) search(subject Ref, leads, grants bitset, q Query, budget *int) (*search, error) {
	m := t.az.model
	if err := m.object(q.Object); err != nil {
		return nil, err
	}
	if _, err := m.lookup(q.Object.Type, q.Action); err != nil {
		return nil, err
	}
	goal := slices.Clone(leads)
	goal.or(grants)
	return &search{m: m, object: q.Object, action: q.Action, subject: subject, goal: goal, leads: leads, grants: grants,
		limits: t.az.limits, budget: budget, seen: map[point]origin{}, through: map[point]*lookup{}}, nil
}

// collect makes s gather every subject of its type, up to limit.
func (s *search) collect(limit int) {
	s.collecting, s.most = true, limit
	s.limits.Breadth = max(s.limits.Breadth, limit)
	s.found, s.visited = map[string]struct{}{}, newBitset(len(s.m.nodes))
}

// done reports whether s needs to look no further.
func (s *search) done() bool { return s.allowed || s.full }

// err returns why a search that did not succeed is not conclusive.
func (s *search) err() error {
	if s.allowed || s.limit == "" {
		return nil
	}
	return fail(ErrLimit, "%s while evaluating %s on %s", s.limit, s.action, s.object)
}

func (s *search) list() SubjectList {
	l := SubjectList{IDs: slices.Sorted(maps.Keys(s.found))}
	for name, r := range s.m.roles {
		if r.all.intersects(s.visited) {
			l.Roles = append(l.Roles, name)
		}
	}
	slices.Sort(l.Roles)
	return l
}

// start visits the object of the query.
func (s *search) start() {
	s.visit(point{s.m.index[target{s.object.Type, s.action}], s.object.ID}, origin{root: true})
}

// visit handles a point the first time the search comes to it: it succeeds
// if a role grants the point, and otherwise goes on to the points that the
// model includes, and notes what must be looked up.
func (s *search) visit(p point, o origin) {
	if s.done() {
		return
	}
	if _, ok := s.seen[p]; ok || !s.m.reach[p.node].intersects(s.goal) {
		return
	}
	if s.spent && !s.grants.has(p.node) {
		return // it would need a lookup
	}
	s.seen[p] = o
	if s.collecting {
		s.visited.set(p.node)
	} else if s.grants.has(p.node) {
		s.allowed, s.byRole, s.hit = true, true, p
		return
	}
	n := &s.m.nodes[p.node]
	if n.relation {
		s.want(p, p)
		return
	}
	for i, r := range n.rules {
		if r.local >= 0 {
			s.visit(point{r.local, p.id}, origin{from: p, rule: i})
			continue
		}
		useful := false
		for _, to := range r.to {
			useful = useful || s.m.reach[to].intersects(s.goal)
		}
		if s.done() || !useful {
			continue
		}
		via := point{r.via, p.id}
		l := s.through[via]
		if l == nil {
			if l = s.want(via, p); l == nil {
				continue
			}
			s.through[via] = l
		}
		l.entries = append(l.entries, entry{p, i})
	}
}

// want notes a lookup of a relation that the visit of from needs. It
// returns nil when the limits allow no more.
func (s *search) want(relation, from point) *lookup {
	if s.nodes >= s.limits.Nodes || *s.budget <= 0 {
		s.spent, s.limit = true, fmt.Sprintf("more than %d lookups", s.nodes)
		return nil
	}
	s.nodes++
	*s.budget--
	l := &lookup{relation: relation, tried: -1}
	if s.explain {
		if len(s.tried) < maxAttempts {
			l.tried = len(s.tried)
			s.tried = append(s.tried, Attempt{Set: s.ref(relation), Depth: s.depth, Via: s.via(from)})
		} else {
			s.omitted++
		}
	}
	s.next = append(s.next, l)
	return l
}

// ref returns p as a set.
func (s *search) ref(p point) Ref {
	n := &s.m.nodes[p.node]
	return Ref{Type: n.typ, ID: p.id, Relation: n.name}
}

// lookups returns what l needs from the store.
func (s *search) lookups(l *lookup) []ByObject {
	n := &s.m.nodes[l.relation.node]
	b := ByObject{Object: Ref{Type: n.typ, ID: l.relation.id}, Relation: n.name}
	if len(l.entries) > 0 {
		b.Want = WantObjects
		return []ByObject{b}
	}
	var out []ByObject
	if s.leads.has(l.relation.node) {
		b.Subject = s.subject
		if s.collecting {
			b.Want = WantObjects
		}
		out = append(out, b)
	}
	if slices.ContainsFunc(n.sets, func(set int) bool { return s.m.reach[set].intersects(s.goal) }) {
		out = append(out, ByObject{Object: b.Object, Relation: b.Relation, Want: WantSets})
	}
	return out
}

// feed goes on with the subjects that a lookup returned.
func (s *search) feed(l *lookup, want Want, subjects []Ref) {
	if len(subjects) > s.limits.Breadth {
		s.limit = fmt.Sprintf("more than %d facts of %s", s.limits.Breadth, s.ref(l.relation))
		subjects = subjects[:s.limits.Breadth]
	}
	followed := 0
	for _, u := range subjects {
		if s.done() {
			break
		}
		if s.follow(l, want, u) {
			followed++
		}
	}
	if l.tried >= 0 {
		s.tried[l.tried].Followed += followed
	}
}

// follow goes on with one subject and reports whether it led on. Facts that
// the model no longer allows lead nowhere.
func (s *search) follow(l *lookup, want Want, u Ref) bool {
	n := &s.m.nodes[l.relation.node]
	switch {
	case len(l.entries) > 0:
		led := false
		for _, e := range l.entries {
			if to, ok := s.m.nodes[e.at.node].rules[e.rule].to[u.Type]; ok && u.Relation == "" {
				led = true
				s.visit(point{to, u.ID}, origin{from: e.at, rule: e.rule})
			}
		}
		return led
	case want == WantSets:
		set, ok := s.m.index[target{u.Type, u.Relation}]
		if !ok || !slices.Contains(n.sets, set) {
			return false
		}
		s.visit(point{set, u.ID}, origin{from: l.relation, rule: -1})
		return true
	case s.collecting:
		if u.Relation != "" || u.Type != s.subject.Type {
			return false
		}
		if _, ok := s.found[u.ID]; !ok && len(s.found) == s.most {
			s.full, s.limit = true, fmt.Sprintf("more than %d subjects", s.most)
		} else {
			s.found[u.ID] = struct{}{}
		}
	case u == s.subject:
		s.allowed, s.hit = true, l.relation
	}
	return false
}

// run advances the searches together, one level of facts at a time, until
// each has succeeded, has nothing left to look up or is out of depth. What
// several of them need at one level is read once. A search that needs no
// facts, such as one that a role decides, costs no access to the store.
func (t Tenant) run(ctx context.Context, searches []*search) error {
	waiting := false
	for _, s := range searches {
		s.start()
		waiting = waiting || !s.done() && len(s.next) > 0
	}
	if !waiting {
		return ctx.Err()
	}
	return t.az.store.View(ctx, t.id, func(v View) error {
		for depth := 1; ; depth++ {
			more, err := level(ctx, v, searches, depth, t.az.limits)
			if err != nil || !more {
				return err
			}
		}
	})
}

type waiter struct {
	s *search
	l *lookup
}

// level reads what the searches wait for and lets them go on. It reports
// false when none waits for anything.
func level(ctx context.Context, v View, searches []*search, depth int, limits Limits) (bool, error) {
	// Lookups of the subject itself come first: a hit saves the rest.
	var direct, rest []ByObject
	waiters := map[ByObject][]waiter{}
	breadth := limits.Breadth
	for _, s := range searches {
		next := s.next
		s.next, s.depth = nil, depth
		clear(s.through)
		if s.done() || len(next) == 0 {
			continue
		}
		if depth > limits.Depth {
			s.limit = fmt.Sprintf("more than %d facts in a chain", limits.Depth)
			continue
		}
		breadth = max(breadth, s.limits.Breadth)
		for _, l := range next {
			for _, b := range s.lookups(l) {
				if _, ok := waiters[b]; !ok {
					if b.Want == WantSubject {
						direct = append(direct, b)
					} else {
						rest = append(rest, b)
					}
				}
				waiters[b] = append(waiters[b], waiter{s, l})
			}
		}
	}
	all := append(direct, rest...)
	for chunk := range slices.Chunk(all, lookupChunk) {
		chunk = slices.DeleteFunc(slices.Clone(chunk), func(b ByObject) bool {
			return !slices.ContainsFunc(waiters[b], func(w waiter) bool { return !w.s.done() })
		})
		if len(chunk) == 0 {
			continue
		}
		subjects, err := byObject(ctx, v, chunk, breadth+1)
		if err != nil {
			return false, err
		}
		for i, b := range chunk {
			for _, w := range waiters[b] {
				w.s.feed(w.l, b.Want, subjects[i])
			}
		}
	}
	return len(all) > 0, nil
}

// byObject calls v and checks that it answered every lookup.
func byObject(ctx context.Context, v View, lookups []ByObject, limit int) ([][]Ref, error) {
	out, err := v.ByObject(ctx, lookups, limit)
	if err == nil && len(out) != len(lookups) {
		err = fmt.Errorf("badge: the store answered %d of %d lookups", len(out), len(lookups))
	}
	if err != nil {
		return nil, err
	}
	return out, nil
}
