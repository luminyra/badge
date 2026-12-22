package badge

import "context"

// Store keeps the facts of every tenant. [Memory] and [SQL] implement it;
// package badgetest checks other implementations.
//
// The tenant is an argument of every call and never part of what a call
// returns, so what is read under one tenant cannot name another. An
// implementation must keep it that way: every read and write is restricted
// to the tenant it is given.
type Store interface {
	// View calls fn once with the facts of one tenant and returns its error. All
	// reads of fn see the same state, unless the implementation documents
	// otherwise. The View is valid until fn returns.
	View(ctx context.Context, tenant string, fn func(View) error) error
	// Write applies all of c or none of it: first the facts to remove, then
	// those to add. Adding a fact that is there and removing one that is
	// not have no effect. The facts are valid and none is in both lists.
	Write(ctx context.Context, tenant string, c Changes) error
	// Forget removes every fact that has object as its object or its
	// subject, including sets the object defines, and returns their number.
	Forget(ctx context.Context, tenant string, object Ref) (int64, error)
}

// Changes are facts to write together.
type Changes struct {
	Add    []Fact
	Remove []Fact
}

// View reads the facts of one tenant. A search asks for everything it needs
// at one distance from its start in a few calls, so an implementation
// should answer a call with one query, not one per lookup. A View is used
// by one goroutine.
type View interface {
	// ByObject returns the subjects that each lookup selects: result i
	// answers lookups[i] with at most limit subjects, sorted by Relation,
	// Type and ID, without duplicates.
	ByObject(ctx context.Context, lookups []ByObject, limit int) ([][]Ref, error)
	// BySubject returns the IDs of the objects that each lookup selects:
	// result i answers lookups[i] with at most limit IDs, sorted, without
	// duplicates.
	BySubject(ctx context.Context, lookups []BySubject, limit int) ([][]string, error)
}

// Want is the kind of subject a [ByObject] lookup selects.
type Want uint8

const (
	// WantSubject selects one subject, if the fact is there.
	WantSubject Want = iota
	// WantObjects selects the subjects without a Relation; only those of
	// Subject.Type if it is set.
	WantObjects
	// WantSets selects the subjects with a Relation.
	WantSets
)

// ByObject looks up the subjects of facts with a given object and relation.
type ByObject struct {
	Object   Ref
	Relation string
	Want     Want
	Subject  Ref
}

// BySubject looks up the objects of facts with a given relation and subject.
type BySubject struct {
	ObjectType string
	Relation   string
	// Subject is the subject. When its ID is empty, the lookup selects every
	// subject with its Type and Relation.
	Subject Ref
}
