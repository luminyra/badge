package badge

import (
	"errors"
	"slices"
	"strings"
)

// Type declares a kind of object: a document, a folder, a group, or a user.
// A type whose objects are only ever subjects, such as a user, needs no
// relations.
type Type struct {
	// Name is a lower-case letter followed by up to 63 lower-case letters,
	// digits and underscores, as are the names of relations and
	// permissions.
	Name string
	// Relations are what facts state about objects of the type.
	Relations []Relation
	// Permissions are what follows from the facts.
	Permissions []Permission
}

// Relation declares a relation that facts can give a subject to an object.
type Relation struct {
	// Name is unique among the relations and permissions of the type.
	Name string
	// Subjects are the kinds of subject the relation accepts: "user" for
	// one object of a type, or "group#member" for everyone who has a
	// relation or permission on one.
	Subjects []string
}

// Permission declares a permission: the union of its entries.
type Permission struct {
	// Name is unique among the relations and permissions of the type.
	Name string
	// Any are the entries, each of which is enough:
	//
	//   - "editor", a relation or another permission of the same type;
	//   - "parent.view", the relation or permission view on any object that
	//     the relation parent names. The relation may accept only objects,
	//     not sets, and every type it accepts must have view.
	Any []string
}

// Role declares what holders of a role may do. The caller's roles come with
// each request, usually from an access token; badge does not store them.
type Role struct {
	// Name is the role as the identity provider spells it: up to 128 bytes
	// of printable UTF-8 without spaces.
	Name string
	// Grants are permissions, such as "document.view", that the role gives
	// on every object of the type in the tenant of the request.
	Grants []string
	// Inherits are roles whose grants this one has too.
	Inherits []string
}

// Model is a validated set of types and roles. It is immutable and safe for
// concurrent use. Create one with [NewModel].
type Model struct {
	types map[string][]int // the nodes of each type, relations first
	index map[target]int
	nodes []node
	// reach[n] holds n and every node whose members n includes.
	reach   []bitset
	roles   map[string]*role
	granted bitset // nodes that some role grants
}

// target is a relation or permission of a type.
type target struct{ typ, name string }

func (t target) String() string { return t.typ + "." + t.name }

// node is a relation or permission of the model, with the ways into it and
// out of it.
type node struct {
	target
	relation bool

	// Of a relation: the plain types and the sets it accepts.
	plain []string
	sets  []int
	// Of a permission: its entries.
	rules []rule

	// The reverse: permissions of the type that include this node, relations
	// that accept it as a set, and entries that reach it through a relation.
	includedBy []int
	acceptedBy []int
	throughBy  []through
}

// rule is an entry of a permission.
type rule struct {
	text string
	// local is the included node, or -1 for an entry through a relation.
	local int
	// via is the relation of the entry, and to the node it leads to on each
	// type the relation accepts.
	via int
	to  map[string]int
}

type through struct{ via, permission int }

type role struct {
	inherits []string
	direct   bitset // nodes granted by the role itself
	all      bitset // and by those it inherits
}

// NewModel validates types and roles and returns the model they form. Every
// name an entry refers to must be declared, permissions of one type must not
// include each other in a circle, and neither may roles. A permission may
// refer to itself through a relation, as in a folder whose view includes
// "parent.view". The returned error matches [ErrInvalid] and lists every
// problem found.
func NewModel(types []Type, roles ...Role) (*Model, error) {
	b := &builder{m: &Model{types: map[string][]int{}, index: map[target]int{}, roles: map[string]*role{}}}
	b.declare(types)
	b.connect(types)
	if len(b.errs) == 0 {
		b.localCycles()
	}
	b.declareRoles(roles)
	if len(b.errs) > 0 {
		return nil, errors.Join(b.errs...)
	}
	b.m.close()
	return b.m, nil
}

type builder struct {
	m    *Model
	errs []error
}

func (b *builder) fail(format string, args ...any) {
	b.errs = append(b.errs, fail(ErrInvalid, format, args...))
}

// declare adds the nodes of every type.
func (b *builder) declare(types []Type) {
	add := func(typ, name, kind string, relation bool) {
		t := target{typ, name}
		if !validName(name) {
			b.fail("%s name %s of type %s", kind, show(name), typ)
		}
		if _, ok := b.m.index[t]; ok {
			b.fail("type %s declares %s twice", typ, show(name))
			return
		}
		b.m.index[t] = len(b.m.nodes)
		b.m.types[typ] = append(b.m.types[typ], len(b.m.nodes))
		b.m.nodes = append(b.m.nodes, node{target: t, relation: relation})
	}
	for _, t := range types {
		if !validName(t.Name) {
			b.fail("type name %s", show(t.Name))
		}
		if _, ok := b.m.types[t.Name]; ok {
			b.fail("type %s is declared twice", show(t.Name))
			continue
		}
		b.m.types[t.Name] = nil
		for _, r := range t.Relations {
			add(t.Name, r.Name, "relation", true)
		}
		for _, p := range t.Permissions {
			add(t.Name, p.Name, "permission", false)
		}
	}
}

// connect resolves what relations accept and permissions include.
func (b *builder) connect(types []Type) {
	seen := map[target]bool{}
	// first returns the node of a declaration, unless the declaration was
	// refused because it repeats another.
	first := func(typ, name string) (int, bool) {
		t := target{typ, name}
		id, ok := b.m.index[t]
		ok = ok && !seen[t]
		seen[t] = true
		return id, ok
	}
	for _, t := range types {
		for _, r := range t.Relations {
			if id, ok := first(t.Name, r.Name); ok {
				b.relation(id, r)
			}
		}
	}
	for _, t := range types {
		for _, p := range t.Permissions {
			if id, ok := first(t.Name, p.Name); ok {
				b.permission(id, p)
			}
		}
	}
}

func (b *builder) relation(id int, r Relation) {
	n := &b.m.nodes[id]
	if len(r.Subjects) == 0 {
		b.fail("relation %s accepts no subjects", n)
	}
	for i, s := range r.Subjects {
		if slices.Contains(r.Subjects[:i], s) {
			b.fail("relation %s lists subject %s twice", n, show(s))
			continue
		}
		typ, name, isSet := strings.Cut(s, "#")
		if _, ok := b.m.types[typ]; !ok {
			b.fail("relation %s accepts %s, whose type is not declared", n, show(s))
			continue
		}
		if !isSet {
			n.plain = append(n.plain, typ)
			continue
		}
		set, ok := b.m.index[target{typ, name}]
		if !ok {
			b.fail("relation %s accepts %s, but type %s has no such relation or permission", n, show(s), typ)
			continue
		}
		n.sets = append(n.sets, set)
		b.m.nodes[set].acceptedBy = append(b.m.nodes[set].acceptedBy, id)
	}
}

func (b *builder) permission(id int, p Permission) {
	n := &b.m.nodes[id]
	if len(p.Any) == 0 {
		b.fail("permission %s has no entries", n)
	}
	for i, text := range p.Any {
		if slices.Contains(p.Any[:i], text) {
			b.fail("permission %s lists %s twice", n, show(text))
			continue
		}
		first, name, isVia := strings.Cut(text, ".")
		via, ok := b.m.index[target{n.typ, first}]
		if !ok {
			b.fail("permission %s includes %s, but type %s has no %s", n, show(text), n.typ, show(first))
			continue
		}
		if !isVia {
			n.rules = append(n.rules, rule{text: text, local: via, via: -1})
			b.m.nodes[via].includedBy = append(b.m.nodes[via].includedBy, id)
			continue
		}
		rel := &b.m.nodes[via]
		if !rel.relation || len(rel.sets) > 0 {
			b.fail("permission %s includes %s, but %s is not a relation that accepts only objects", n, show(text), rel)
			continue
		}
		r := rule{text: text, local: -1, via: via, to: map[string]int{}}
		for _, typ := range rel.plain {
			to, ok := b.m.index[target{typ, name}]
			if !ok {
				b.fail("permission %s includes %s, but type %s, which %s accepts, has no %s", n, show(text), typ, rel, show(name))
				continue
			}
			r.to[typ] = to
			b.m.nodes[to].throughBy = append(b.m.nodes[to].throughBy, through{via: via, permission: id})
		}
		n.rules = append(n.rules, r)
	}
}

// localCycles rejects permissions that include each other on one object.
func (b *builder) localCycles() {
	next := func(id int) (out []int) {
		for _, r := range b.m.nodes[id].rules {
			if r.local >= 0 {
				out = append(out, r.local)
			}
		}
		return out
	}
	if c := findCycle(len(b.m.nodes), next); c != nil {
		names := make([]string, len(c))
		for i, id := range c {
			names[i] = b.m.nodes[id].String()
		}
		b.fail("permissions include each other: %s", strings.Join(names, " -> "))
	}
}

func (b *builder) declareRoles(roles []Role) {
	order := map[string]int{}
	for i, r := range roles {
		if !validID(r.Name) || len(r.Name) > 128 {
			b.fail("role name %s", show(r.Name))
		}
		if _, ok := b.m.roles[r.Name]; ok {
			b.fail("role %s is declared twice", show(r.Name))
			continue
		}
		order[r.Name] = i
		ro := &role{inherits: slices.Clone(r.Inherits), direct: newBitset(len(b.m.nodes))}
		for _, g := range r.Grants {
			typ, name, _ := strings.Cut(g, ".")
			id, ok := b.m.index[target{typ, name}]
			if !ok || b.m.nodes[id].relation {
				b.fail("role %s grants %s, which is not a permission such as document.view", show(r.Name), show(g))
				continue
			}
			ro.direct.set(id)
		}
		b.m.roles[r.Name] = ro
	}
	for _, r := range roles {
		for _, in := range r.Inherits {
			if _, ok := order[in]; !ok {
				b.fail("role %s inherits %s, which is not declared", show(r.Name), show(in))
			}
		}
	}
	if len(b.errs) > 0 {
		return
	}
	next := func(i int) (out []int) {
		for _, in := range roles[i].Inherits {
			out = append(out, order[in])
		}
		return out
	}
	if c := findCycle(len(roles), next); c != nil {
		names := make([]string, len(c))
		for i, id := range c {
			names[i] = roles[id].Name
		}
		b.fail("roles inherit each other: %s", strings.Join(names, " -> "))
	}
}

// close computes what the search looks up: reach, and the grants of roles.
func (m *Model) close() {
	m.reach = make([]bitset, len(m.nodes))
	for id := range m.nodes {
		m.reach[id] = closure(len(m.nodes), id, m.members)
	}
	m.granted = newBitset(len(m.nodes))
	var resolve func(r *role) bitset
	resolve = func(r *role) bitset {
		if r.all == nil {
			r.all = slices.Clone(r.direct)
			for _, in := range r.inherits {
				r.all.or(resolve(m.roles[in]))
			}
		}
		return r.all
	}
	for _, r := range m.roles {
		m.granted.or(resolve(r))
	}
}

// members returns the nodes whose members node id includes directly.
func (m *Model) members(id int) []int {
	n := &m.nodes[id]
	out := slices.Clone(n.sets)
	for _, r := range n.rules {
		if r.local >= 0 {
			out = append(out, r.local)
		}
		for _, to := range r.to {
			out = append(out, to)
		}
	}
	return out
}

// lookup returns the node of a relation or permission.
func (m *Model) lookup(typ, name string) (int, error) {
	if _, ok := m.types[typ]; !ok {
		return 0, fail(ErrUnknown, "type %s", show(typ))
	}
	id, ok := m.index[target{typ, name}]
	if !ok {
		return 0, fail(ErrUnknown, "type %s has no relation or permission %s", typ, show(name))
	}
	return id, nil
}

// object checks a reference to one object of a declared type.
func (m *Model) object(r Ref) error {
	if err := r.validate(); err != nil {
		return err
	}
	if r.Relation != "" {
		return fail(ErrInvalid, "%s is a set, not an object", r)
	}
	if _, ok := m.types[r.Type]; !ok {
		return fail(ErrUnknown, "type %s", show(r.Type))
	}
	return nil
}

// fact checks that the model allows a fact.
func (m *Model) fact(f Fact) error {
	if err := f.validate(); err != nil {
		return err
	}
	id, err := m.lookup(f.Object.Type, f.Relation)
	if err != nil {
		return err
	}
	n := &m.nodes[id]
	if !n.relation {
		return fail(ErrInvalid, "%s is a permission; facts state relations", n)
	}
	if !m.accepts(id, f.Subject) {
		return fail(ErrInvalid, "relation %s does not accept the subject %s", n, f.Subject)
	}
	return nil
}

// accepts reports whether relation id may have subject s.
func (m *Model) accepts(id int, s Ref) bool {
	n := &m.nodes[id]
	if s.Relation == "" {
		return slices.Contains(n.plain, s.Type)
	}
	set, ok := m.index[target{s.Type, s.Relation}]
	return ok && slices.Contains(n.sets, set)
}

// accepting returns the relations that accept single objects of type typ.
func (m *Model) accepting(typ string) bitset {
	out := newBitset(len(m.nodes))
	for id := range m.nodes {
		if slices.Contains(m.nodes[id].plain, typ) {
			out.set(id)
		}
	}
	return out
}

// grants returns the nodes that the roles grant. Roles the model does not
// declare grant nothing.
func (m *Model) grants(roles []string) bitset {
	out := newBitset(len(m.nodes))
	for _, name := range roles {
		if r, ok := m.roles[name]; ok {
			out.or(r.all)
		}
	}
	return out
}

// granting returns the roles from one of roles down to the inherited one
// that grants node id itself.
func (m *Model) granting(roles []string, id int) []string {
	var path func(name string) []string
	path = func(name string) []string {
		r := m.roles[name]
		if r == nil || !r.all.has(id) {
			return nil
		}
		if r.direct.has(id) {
			return []string{name}
		}
		for _, in := range r.inherits {
			if rest := path(in); rest != nil {
				return append([]string{name}, rest...)
			}
		}
		return nil
	}
	for _, name := range roles {
		if p := path(name); p != nil {
			return p
		}
	}
	return nil
}

// closure returns start and every node that next leads to from it.
func closure(n, start int, next func(int) []int) bitset {
	seen := newBitset(n)
	seen.set(start)
	todo := []int{start}
	for len(todo) > 0 {
		id := todo[len(todo)-1]
		todo = todo[:len(todo)-1]
		for _, to := range next(id) {
			if !seen.has(to) {
				seen.set(to)
				todo = append(todo, to)
			}
		}
	}
	return seen
}

// findCycle returns the nodes of a cycle, the first repeated at the end, or
// nil.
func findCycle(n int, next func(int) []int) []int {
	const active, done = 1, 2
	state := make([]int, n)
	var path []int
	var visit func(id int) []int
	visit = func(id int) []int {
		if state[id] == active {
			return append(slices.Clone(path[slices.Index(path, id):]), id)
		}
		if state[id] == done {
			return nil
		}
		state[id] = active
		path = append(path, id)
		for _, to := range next(id) {
			if c := visit(to); c != nil {
				return c
			}
		}
		path = path[:len(path)-1]
		state[id] = done
		return nil
	}
	for id := range n {
		if c := visit(id); c != nil {
			return c
		}
	}
	return nil
}

// bitset is a set of nodes.
type bitset []uint64

func newBitset(n int) bitset { return make(bitset, (n+63)/64) }

func (b bitset) set(i int)      { b[i/64] |= 1 << (i % 64) }
func (b bitset) has(i int) bool { return b[i/64]&(1<<(i%64)) != 0 }

func (b bitset) or(o bitset) {
	for i := range b {
		b[i] |= o[i]
	}
}

func (b bitset) intersects(o bitset) bool {
	for i := range b {
		if b[i]&o[i] != 0 {
			return true
		}
	}
	return false
}
