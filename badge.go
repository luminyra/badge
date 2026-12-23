package badge

import (
	"context"
	"errors"
	"fmt"
	"slices"
)

// Limits bound the work of one check, explanation or listing, whatever the
// facts look like. A field that is zero takes its default; none may be more
// than a million.
type Limits struct {
	// Depth is the longest chain of facts followed. The default is 32.
	Depth int
	// Breadth is how many facts are followed from one relation of one
	// object. The members of a group do not count unless they are sets
	// themselves, so it bounds the groups an object is shared with and the
	// parents it has, not the size of a group. The default is 1000.
	Breadth int
	// Nodes is how many relations of objects are looked up in the store.
	// The default is 10,000.
	Nodes int
}

const (
	// MaxQueries is the most queries that [Tenant.CheckEach] accepts.
	MaxQueries = 1000
	// MaxRoles is the most roles that a [Caller] may have.
	MaxRoles = 256
	// MaxChanges is the most facts that one write may add and remove.
	MaxChanges = 10_000
	// DefaultListLimit is the length of a listing asked for with a limit
	// of zero.
	DefaultListLimit = 1000

	maxLimit = 1_000_000
)

// Authorizer answers whether subjects may act on objects, from a model and
// the facts of a store. It keeps no state of its own and is safe for
// concurrent use. Everything it does happens in a tenant: see
// [Authorizer.Tenant].
type Authorizer struct {
	model  *Model
	store  Store
	limits Limits
}

// New returns an Authorizer for a model and the facts in store.
func New(model *Model, store Store, limits Limits) (*Authorizer, error) {
	if model == nil || store == nil {
		return nil, fail(ErrInvalid, "nil model or store")
	}
	for _, l := range []struct {
		value  *int
		preset int
	}{{&limits.Depth, 32}, {&limits.Breadth, 1000}, {&limits.Nodes, 10_000}} {
		if *l.value < 0 || *l.value > maxLimit {
			return nil, fail(ErrInvalid, "limits %+v", limits)
		}
		if *l.value == 0 {
			*l.value = l.preset
		}
	}
	return &Authorizer{model: model, store: store, limits: limits}, nil
}

// Using returns an Authorizer with the same model and limits on another
// store. Use it with [SQL.WithTx] to read and write facts in a transaction:
//
//	az.Using(store.WithTx(tx)).Tenant("acme").Add(ctx, fact)
func (a *Authorizer) Using(store Store) *Authorizer {
	return &Authorizer{model: a.model, store: store, limits: a.limits}
}

// Tenant returns the view of one tenant: its facts are the only ones that
// its methods read or write. The ID has the form of a [Ref.ID]; with a
// malformed or empty one, every method fails and every check is a denial.
func (a *Authorizer) Tenant(id string) Tenant { return Tenant{az: a, id: id} }

// Tenant checks, lists and writes within one tenant. No method takes facts
// or answers from another. Get one from [Authorizer.Tenant]; the zero value
// denies everything.
type Tenant struct {
	az *Authorizer
	id string
}

// Caller is who asks: a subject and the roles that come with the request.
type Caller struct {
	// Subject is one object, usually a user.
	Subject Ref
	// Roles are the caller's roles in this tenant, as the identity provider
	// states them, at most [MaxRoles]. Roles that the model does not
	// declare grant nothing; they are not an error, because the provider
	// may know roles that this service does not.
	Roles []string
}

// Query asks whether a caller may take an action on an object. The action
// is a permission or a relation of the object's type.
type Query struct {
	Action string
	Object Ref
}

func (t Tenant) validate() error {
	if t.az == nil || t.az.store == nil {
		return fail(ErrInvalid, "tenant without an authorizer or store")
	}
	if !validID(t.id) {
		return fail(ErrInvalid, "tenant %s", show(t.id))
	}
	return nil
}

func (m *Model) caller(c Caller) error {
	if len(c.Roles) > MaxRoles {
		return fail(ErrInvalid, "%d roles; at most %d", len(c.Roles), MaxRoles)
	}
	return m.object(c.Subject)
}

// Check reports whether the caller may take action on object. The answer is
// true only if facts or roles allow it. When anything is unknown, malformed
// or beyond the [Limits], or the store fails, it is false with an error.
//
// Check does not know which objects exist: a role that grants an action
// grants it on every ID.
func (t Tenant) Check(ctx context.Context, caller Caller, action string, object Ref) (bool, error) {
	ok, err := t.CheckEach(ctx, caller, []Query{{Action: action, Object: object}})
	return len(ok) == 1 && ok[0] && err == nil, err
}

// Require returns nil if the caller may take action on object, an error
// matching [ErrDenied] if not, and any other error if it could not tell.
func (t Tenant) Require(ctx context.Context, caller Caller, action string, object Ref) error {
	ok, err := t.Check(ctx, caller, action, object)
	if err != nil {
		return err
	}
	if !ok {
		return fail(ErrDenied, "%s may not %s %s", caller.Subject, action, object)
	}
	return nil
}

// CheckEach answers up to [MaxQueries] queries of one caller from one view
// of the facts, sharing lookups between them. Result i answers queries[i]
// and is what [Tenant.Check] would return, except that all queries together
// may look up only ten times Limits.Nodes. A query that fails is a denial:
// its result is false, and the returned error joins the failures. The other
// results stand.
func (t Tenant) CheckEach(ctx context.Context, caller Caller, queries []Query) ([]bool, error) {
	out := make([]bool, len(queries))
	if err := t.validate(); err != nil {
		return out, err
	}
	if len(queries) > MaxQueries {
		return out, fail(ErrInvalid, "%d queries; at most %d", len(queries), MaxQueries)
	}
	m := t.az.model
	if err := m.caller(caller); err != nil {
		return out, err
	}
	var errs []error
	refuse := func(i int, err error) {
		if len(queries) > 1 {
			err = fmt.Errorf("query %d: %w", i, err)
		}
		errs = append(errs, err)
	}
	budget := t.budget()
	leads := m.accepting(caller.Subject.Type)
	grants := m.grants(caller.Roles)
	searches := make([]*search, len(queries))
	var running []*search
	for i, q := range queries {
		s, err := t.search(caller.Subject, leads, grants, q, budget)
		if err != nil {
			refuse(i, err)
			continue
		}
		searches[i] = s
		running = append(running, s)
	}
	if err := t.run(ctx, running); err != nil {
		return out, errors.Join(append(errs, err)...)
	}
	for i, s := range searches {
		if s == nil {
			continue
		}
		if err := s.err(); err != nil {
			refuse(i, err)
			continue
		}
		out[i] = s.allowed
	}
	return out, errors.Join(errs...)
}

// SubjectList is who has access to an object: see [Tenant.Subjects].
type SubjectList struct {
	// IDs are the subjects, sorted, whom facts give access.
	IDs []string
	// Roles are the roles, sorted, whose holders have access too. badge
	// does not know who holds them; ask the identity provider.
	Roles []string
}

// Subjects returns the subjects of a type, such as "user", that may take
// action on object, directly or through sets and other objects, and the
// roles that allow it. A limit of zero means [DefaultListLimit], and the
// most is a million. When there are more subjects than limit, or one of
// [Limits] ends the search, Subjects returns what it found, all of it
// correct, with an error matching [ErrLimit].
//
// The cost is one query per level of nesting, like a check that finds
// nothing, plus reading every member of every group involved.
func (t Tenant) Subjects(ctx context.Context, action string, object Ref, subjectType string, limit int) (SubjectList, error) {
	if err := t.validate(); err != nil {
		return SubjectList{}, err
	}
	m := t.az.model
	if _, ok := m.types[subjectType]; !ok {
		return SubjectList{}, fail(ErrUnknown, "type %s", show(subjectType))
	}
	limit, err := listLimit(limit)
	if err != nil {
		return SubjectList{}, err
	}
	s, err := t.search(Ref{Type: subjectType}, m.accepting(subjectType), m.granted, Query{action, object}, t.budget())
	if err != nil {
		return SubjectList{}, err
	}
	s.collect(limit)
	if err := t.run(ctx, []*search{s}); err != nil {
		return SubjectList{}, err
	}
	return s.list(), s.err()
}

func listLimit(limit int) (int, error) {
	if limit < 0 || limit > maxLimit {
		return 0, fail(ErrInvalid, "limit %d", limit)
	}
	if limit == 0 {
		return DefaultListLimit, nil
	}
	return limit, nil
}

// Facts returns the facts about object itself, for example to show whom a
// document is shared with and to remove an entry. It does not follow them,
// and leaves out facts that the model no longer allows. A limit of zero
// means [DefaultListLimit]; when there are more facts, Facts returns the
// first ones with an error matching [ErrLimit].
func (t Tenant) Facts(ctx context.Context, object Ref, limit int) ([]Fact, error) {
	if err := t.validate(); err != nil {
		return nil, err
	}
	m := t.az.model
	if err := m.object(object); err != nil {
		return nil, err
	}
	limit, err := listLimit(limit)
	if err != nil {
		return nil, err
	}
	var lookups []ByObject
	for _, id := range m.types[object.Type] {
		n := &m.nodes[id]
		for _, typ := range n.plain {
			lookups = append(lookups, ByObject{Object: object, Relation: n.name, Want: WantObjects, Subject: Ref{Type: typ}})
		}
		if len(n.sets) > 0 {
			lookups = append(lookups, ByObject{Object: object, Relation: n.name, Want: WantSets})
		}
	}
	if len(lookups) == 0 {
		return nil, nil
	}
	var facts []Fact
	more := false
	err = t.az.store.View(ctx, t.id, func(v View) error {
		subjects, err := byObject(ctx, v, lookups, limit+1)
		if err != nil {
			return err
		}
		for i, some := range subjects {
			for _, s := range some {
				f := Fact{Object: object, Relation: lookups[i].Relation, Subject: s}
				if m.fact(f) == nil {
					facts = append(facts, f)
				}
			}
			// More than fit were read, so some may be missing.
			more = more || len(some) > limit
		}
		return nil
	})
	if err != nil {
		return nil, err
	}
	if len(facts) > limit || more {
		return facts[:min(limit, len(facts))], fail(ErrLimit, "%s has more than %d facts", object, limit)
	}
	return facts, nil
}

// Add records facts, all or none. A fact that is there already stays as it
// is. Every fact must be one the model allows.
func (t Tenant) Add(ctx context.Context, facts ...Fact) error {
	return t.Write(ctx, Changes{Add: facts})
}

// Remove deletes facts, all or none. A fact that is not there is no error,
// but one the model does not allow is, so that a misspelled revocation does
// not pass for one that worked.
func (t Tenant) Remove(ctx context.Context, facts ...Fact) error {
	return t.Write(ctx, Changes{Remove: facts})
}

// Write removes and adds facts, all or none, for example to move a document
// from one folder to another. A fact may not be in both lists. At most
// [MaxChanges] facts fit in one call.
//
// Write does not check that anyone may make the change: decide that first,
// with [Tenant.Require].
func (t Tenant) Write(ctx context.Context, c Changes) error {
	if err := t.validate(); err != nil {
		return err
	}
	if n := len(c.Add) + len(c.Remove); n > MaxChanges {
		return fail(ErrInvalid, "%d changes; at most %d", n, MaxChanges)
	}
	removed := make(map[Fact]bool, len(c.Remove))
	for _, f := range c.Remove {
		if err := t.az.model.fact(f); err != nil {
			return err
		}
		removed[f] = true
	}
	for _, f := range c.Add {
		if err := t.az.model.fact(f); err != nil {
			return err
		}
		if removed[f] {
			return fail(ErrInvalid, "fact %s is both added and removed", f)
		}
	}
	if len(c.Add)+len(c.Remove) == 0 {
		return nil
	}
	return t.az.store.Write(ctx, t.id, Changes{Add: slices.Clone(c.Add), Remove: slices.Clone(c.Remove)})
}

// Forget removes every fact that names object, on either side, and returns
// their number. Call it when an object or a user is deleted, so that nobody
// inherits access if the ID is used again. Among them are facts that the
// model no longer allows, as long as it declares the type of object.
func (t Tenant) Forget(ctx context.Context, object Ref) (int64, error) {
	if err := t.validate(); err != nil {
		return 0, err
	}
	if err := t.az.model.object(object); err != nil {
		return 0, err
	}
	return t.az.store.Forget(ctx, t.id, object)
}
