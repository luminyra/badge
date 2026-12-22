package badge

import (
	"context"
	"fmt"
	"maps"
	"slices"
)

// ObjectList is what a caller has access to: see [Tenant.Objects].
type ObjectList struct {
	// Every reports that a role grants the action on every object of the
	// type in the tenant. IDs is then empty: badge knows the objects that
	// facts name, not all that exist.
	Every bool
	// IDs are the objects, sorted, that the caller has access to.
	IDs []string
}

// Objects returns the objects of a type on which the caller may take
// action, to filter a query with:
//
//	WHERE tenant = $1 AND ($2 OR id = ANY($3)) -- tenant, list.Every, list.IDs
//
// A limit of zero means [DefaultListLimit], and the most is a million. When
// there are more objects than limit, or one of [Limits] ends the search,
// Objects returns what it found, all of it correct, with an error matching
// [ErrLimit].
//
// Objects walks from the caller to the objects, so its cost grows with what
// the caller has access to, not with the number of objects: one query per
// level of nesting for each 200 groups, folders and roles on the way. For
// callers with access to more objects than fit in a query, read a page of
// rows first and filter it with [Tenant.CheckEach].
func (t Tenant) Objects(ctx context.Context, caller Caller, action, objectType string, limit int) (ObjectList, error) {
	if err := t.validate(); err != nil {
		return ObjectList{}, err
	}
	m := t.az.model
	if err := m.caller(caller); err != nil {
		return ObjectList{}, err
	}
	node, err := m.lookup(objectType, action)
	if err != nil {
		return ObjectList{}, err
	}
	if limit, err = listLimit(limit); err != nil {
		return ObjectList{}, err
	}
	c := &climb{m: m, target: node, relevant: m.reach[node], limits: t.az.limits, most: limit,
		seen: map[point]struct{}{}, every: newBitset(len(m.nodes)), found: map[string]struct{}{}}
	for id := range m.nodes {
		if m.nodes[id].relation && slices.Contains(m.nodes[id].plain, caller.Subject.Type) {
			c.want(id, id, caller.Subject)
		}
	}
	grants := m.grants(caller.Roles)
	for id := range m.nodes {
		if grants.has(id) {
			c.reachEvery(id)
		}
	}
	if err := ctx.Err(); err != nil {
		return ObjectList{}, err
	}
	if c.all {
		return ObjectList{Every: true}, nil
	}
	if len(c.next) > 0 {
		if err := t.az.store.View(ctx, t.id, func(v View) error { return c.run(ctx, v) }); err != nil {
			return ObjectList{}, err
		}
	}
	list := ObjectList{IDs: slices.Sorted(maps.Keys(c.found))}
	if c.limit != "" {
		return list, fail(ErrLimit, "%s while listing objects of type %s", c.limit, objectType)
	}
	return list, nil
}

// climb walks from a caller up to the objects of the target node: the
// reverse of a search.
type climb struct {
	m        *Model
	target   int
	relevant bitset // nodes that the target includes
	limits   Limits
	most     int

	seen  map[point]struct{}
	every bitset // nodes that the caller has on every object
	next  []ascent
	nodes int
	spent bool   // no lookups are left
	limit string // the limit that cut the walk short, if any

	all   bool // the target is in every
	full  bool // there are more than most objects
	found map[string]struct{}
}

// ascent is a lookup of the objects that a subject has a relation to, each
// of which then has node to.
type ascent struct {
	by BySubject
	to int
}

func (c *climb) done() bool { return c.all || c.full }

// want notes the lookup of the facts of relation via with the given
// subject. They give the caller node to on their objects.
func (c *climb) want(via, to int, subject Ref) {
	if c.done() || !c.relevant.has(to) {
		return
	}
	if c.nodes >= c.limits.Nodes {
		c.spent, c.limit = true, fmt.Sprintf("more than %d lookups", c.nodes)
		return
	}
	c.nodes++
	n := &c.m.nodes[via]
	c.next = append(c.next, ascent{by: BySubject{ObjectType: n.typ, Relation: n.name, Subject: subject}, to: to})
}

// reach handles a node that the caller has on one object.
func (c *climb) reach(p point) {
	if c.done() || !c.relevant.has(p.node) || c.every.has(p.node) {
		return
	}
	if _, ok := c.seen[p]; ok {
		return
	}
	if p.node == c.target {
		if len(c.found) == c.most {
			c.full, c.limit = true, fmt.Sprintf("more than %d objects", c.most)
			return
		}
		c.found[p.id] = struct{}{}
	}
	if !c.spent { // else p is only of use if it is the target
		c.seen[p] = struct{}{}
	}
	n := &c.m.nodes[p.node]
	for _, id := range n.includedBy {
		c.reach(point{id, p.id})
	}
	c.follow(p.node, p.id)
}

// reachEvery handles a node that the caller has on every object of its type.
func (c *climb) reachEvery(id int) {
	if c.done() || !c.relevant.has(id) || c.every.has(id) {
		return
	}
	c.every.set(id)
	if id == c.target {
		c.all = true
		return
	}
	for _, up := range c.m.nodes[id].includedBy {
		c.reachEvery(up)
	}
	c.follow(id, "")
}

// follow notes the lookups that lead on from a node on one object, or on
// every object if id is empty.
func (c *climb) follow(node int, id string) {
	n := &c.m.nodes[node]
	for _, r := range n.acceptedBy {
		c.want(r, r, Ref{Type: n.typ, ID: id, Relation: n.name})
	}
	for _, th := range n.throughBy {
		c.want(th.via, th.permission, Ref{Type: n.typ, ID: id})
	}
}

// run reads one level of facts after another.
func (c *climb) run(ctx context.Context, v View) error {
	breadth := max(c.limits.Breadth, c.most)
	for depth := 1; len(c.next) > 0 && !c.done(); depth++ {
		next := c.next
		c.next = nil
		if depth > c.limits.Depth {
			c.limit = fmt.Sprintf("more than %d facts in a chain", c.limits.Depth)
			return nil
		}
		for chunk := range slices.Chunk(next, lookupChunk) {
			if c.done() {
				break
			}
			lookups := make([]BySubject, len(chunk))
			for i, a := range chunk {
				lookups[i] = a.by
			}
			objects, err := v.BySubject(ctx, lookups, breadth+1)
			if err == nil && len(objects) != len(lookups) {
				err = fmt.Errorf("badge: the store answered %d of %d lookups", len(objects), len(lookups))
			}
			if err != nil {
				return err
			}
			for i, ids := range objects {
				if len(ids) > breadth {
					c.limit = fmt.Sprintf("more than %d facts with one subject", breadth)
					ids = ids[:breadth]
				}
				for _, id := range ids {
					c.reach(point{chunk[i].to, id})
				}
			}
		}
	}
	return nil
}
