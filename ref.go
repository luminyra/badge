package badge

import (
	"strings"
	"unicode"
	"unicode/utf8"
)

// MaxID is the longest object ID, subject ID or tenant, in bytes.
const MaxID = 256

// Ref names an object, or a set of subjects defined by an object.
//
// Without a Relation it is one object, such as the document "document:plan"
// or the user "user:ann": users are objects too. With a Relation it is the
// set of subjects that have that relation or permission on the object, such
// as "group:eng#member", the members of a group.
//
// Refs are comparable. Their IDs are compared byte for byte: badge folds
// neither case nor Unicode forms, so use identifiers that have one spelling.
type Ref struct {
	// Type is a type that the model declares.
	Type string
	// ID identifies the object within its type and tenant: 1 to [MaxID]
	// bytes of printable UTF-8 without spaces or "#". It may not be "*",
	// which badge does not treat as a wildcard.
	ID string
	// Relation is the relation or permission that defines a set, or empty.
	Relation string
}

// Object returns the reference to an object or a user: typ:id.
func Object(typ, id string) Ref { return Ref{Type: typ, ID: id} }

// Set returns the reference to the subjects that have a relation or
// permission on an object: typ:id#relation.
func Set(typ, id, relation string) Ref { return Ref{Type: typ, ID: id, Relation: relation} }

// ParseRef parses the form that [Ref.String] returns. It checks the form
// but not that a model declares the names.
func ParseRef(s string) (Ref, error) {
	typ, rest, ok := strings.Cut(s, ":")
	if !ok {
		return Ref{}, fail(ErrInvalid, "reference %s: want type:id or type:id#relation", show(s))
	}
	id, relation, isSet := strings.Cut(rest, "#")
	r := Ref{Type: typ, ID: id, Relation: relation}
	if isSet && relation == "" {
		return Ref{}, fail(ErrInvalid, "reference %s: empty relation", show(s))
	}
	if err := r.validate(); err != nil {
		return Ref{}, err
	}
	return r, nil
}

// String returns r as type:id, or type:id#relation for a set.
func (r Ref) String() string {
	if r.Relation == "" {
		return r.Type + ":" + r.ID
	}
	return r.Type + ":" + r.ID + "#" + r.Relation
}

// MarshalText encodes r like [Ref.String], whether or not it is valid, so
// that a record of a refused request can always be written.
func (r Ref) MarshalText() ([]byte, error) { return []byte(r.String()), nil }

// UnmarshalText decodes r like [ParseRef].
func (r *Ref) UnmarshalText(b []byte) error {
	got, err := ParseRef(string(b))
	if err == nil {
		*r = got
	}
	return err
}

// object returns r without its relation.
func (r Ref) object() Ref { return Ref{Type: r.Type, ID: r.ID} }

// validate checks the form of r.
func (r Ref) validate() error {
	if !validName(r.Type) {
		return fail(ErrInvalid, "type %s in a reference", show(r.Type))
	}
	if !validID(r.ID) {
		return fail(ErrInvalid, "ID %s of type %s", show(r.ID), r.Type)
	}
	if r.Relation != "" && !validName(r.Relation) {
		return fail(ErrInvalid, "relation %s in a reference", show(r.Relation))
	}
	return nil
}

// Fact states that a subject has a relation to an object, as in
// "document:plan#viewer@group:eng#member": the members of group eng are
// viewers of document plan. A fact holds within one tenant; it does not
// name the tenant, because every call that reads or writes facts is made
// on a [Tenant].
type Fact struct {
	// Object is what the fact is about. It has no Relation.
	Object Ref
	// Relation is a relation of the object's type.
	Relation string
	// Subject is an object, such as a user or a parent folder, or a set.
	Subject Ref
}

// ParseFact parses the form that [Fact.String] returns. It checks the form
// but not that a model allows the fact.
func ParseFact(s string) (Fact, error) {
	object, rest, ok := strings.Cut(s, "#")
	relation, subject, ok2 := strings.Cut(rest, "@")
	if !ok || !ok2 {
		return Fact{}, fail(ErrInvalid, "fact %s: want object#relation@subject", show(s))
	}
	o, err := ParseRef(object)
	if err != nil {
		return Fact{}, err
	}
	u, err := ParseRef(subject)
	if err != nil {
		return Fact{}, err
	}
	f := Fact{Object: o, Relation: relation, Subject: u}
	if err := f.validate(); err != nil {
		return Fact{}, err
	}
	return f, nil
}

// String returns f as object#relation@subject.
func (f Fact) String() string {
	return f.Object.String() + "#" + f.Relation + "@" + f.Subject.String()
}

// MarshalText encodes f like [Fact.String].
func (f Fact) MarshalText() ([]byte, error) { return []byte(f.String()), nil }

// UnmarshalText decodes f like [ParseFact].
func (f *Fact) UnmarshalText(b []byte) error {
	got, err := ParseFact(string(b))
	if err == nil {
		*f = got
	}
	return err
}

// validate checks the form of f.
func (f Fact) validate() error {
	if err := f.Object.validate(); err != nil {
		return err
	}
	if f.Object.Relation != "" {
		return fail(ErrInvalid, "the object of a fact is the set %s", f.Object)
	}
	if !validName(f.Relation) {
		return fail(ErrInvalid, "relation %s of a fact", show(f.Relation))
	}
	return f.Subject.validate()
}

// validName reports whether s can name a type, relation or permission.
func validName(s string) bool {
	if s == "" || len(s) > 64 || s[0] < 'a' || s[0] > 'z' {
		return false
	}
	for i := range len(s) {
		if c := s[i]; (c < 'a' || c > 'z') && (c < '0' || c > '9') && c != '_' {
			return false
		}
	}
	return true
}

// validID reports whether s can identify an object or a tenant.
func validID(s string) bool {
	if s == "" || len(s) > MaxID || s == "*" || !utf8.ValidString(s) {
		return false
	}
	for _, r := range s {
		if r == '#' || r == ' ' || !unicode.IsPrint(r) {
			return false
		}
	}
	return true
}
