package badge_test

import (
	"errors"
	"strings"
	"testing"

	"github.com/luminyra/badge"
)

// drive is a model like that of a file-sharing service.
func drive() ([]badge.Type, []badge.Role) {
	return []badge.Type{
		{Name: "user"},
		{Name: "group", Relations: []badge.Relation{
			{Name: "member", Subjects: []string{"user", "group#member"}},
		}},
		{Name: "folder",
			Relations: []badge.Relation{
				{Name: "parent", Subjects: []string{"folder"}},
				{Name: "owner", Subjects: []string{"user"}},
				{Name: "viewer", Subjects: []string{"user", "group#member"}},
			},
			Permissions: []badge.Permission{
				{Name: "edit", Any: []string{"owner", "parent.edit"}},
				{Name: "view", Any: []string{"viewer", "edit", "parent.view"}},
			}},
		{Name: "document",
			Relations: []badge.Relation{
				{Name: "parent", Subjects: []string{"folder"}},
				{Name: "owner", Subjects: []string{"user"}},
				{Name: "editor", Subjects: []string{"user", "group#member"}},
				{Name: "viewer", Subjects: []string{"user", "group#member"}},
			},
			Permissions: []badge.Permission{
				{Name: "edit", Any: []string{"owner", "editor", "parent.edit"}},
				{Name: "view", Any: []string{"viewer", "edit", "parent.view"}},
			}},
	}, []badge.Role{
		{Name: "auditor", Grants: []string{"folder.view"}},
		{Name: "manager", Grants: []string{"document.edit"}, Inherits: []string{"auditor"}},
		{Name: "admin", Inherits: []string{"manager"}},
	}
}

func driveModel(t testing.TB) *badge.Model {
	t.Helper()
	types, roles := drive()
	m, err := badge.NewModel(types, roles...)
	if err != nil {
		t.Fatal(err)
	}
	return m
}

func TestNewModelErrors(t *testing.T) {
	user := badge.Type{Name: "user"}
	doc := func(relations []badge.Relation, permissions ...badge.Permission) []badge.Type {
		return []badge.Type{user, {Name: "doc", Relations: relations, Permissions: permissions}}
	}
	owner := []badge.Relation{{Name: "owner", Subjects: []string{"user"}}}
	view := badge.Permission{Name: "view", Any: []string{"owner"}}
	role := func(name string, grants, inherits []string) badge.Role {
		return badge.Role{Name: name, Grants: grants, Inherits: inherits}
	}
	tests := []struct {
		name  string
		types []badge.Type
		roles []badge.Role
		want  string
	}{
		{"type name", []badge.Type{{Name: "Doc"}}, nil, `type name "Doc"`},
		{"empty type name", []badge.Type{{}}, nil, `type name ""`},
		{"long type name", []badge.Type{{Name: strings.Repeat("a", 65)}}, nil, "type name"},
		{"type twice", []badge.Type{user, user}, nil, `type "user" is declared twice`},
		{"type twice with relations", []badge.Type{{Name: "a"}, {Name: "a", Relations: owner, Permissions: []badge.Permission{view}}}, nil, "twice"},
		{"relation name", doc([]badge.Relation{{Name: "own-er", Subjects: []string{"user"}}}), nil, `relation name "own-er" of type doc`},
		{"relation twice", doc(append(owner, owner...)), nil, `declares "owner" twice`},
		{"relation and permission", doc(owner, badge.Permission{Name: "owner", Any: []string{"owner"}}), nil, `declares "owner" twice`},
		{"no subjects", doc([]badge.Relation{{Name: "owner"}}), nil, "doc.owner accepts no subjects"},
		{"unknown subject type", doc([]badge.Relation{{Name: "owner", Subjects: []string{"usr"}}}), nil, `"usr", whose type is not declared`},
		{"unknown set", doc([]badge.Relation{{Name: "owner", Subjects: []string{"user#friend"}}}), nil, "has no such relation"},
		{"empty set", doc([]badge.Relation{{Name: "owner", Subjects: []string{"user#"}}}), nil, "has no such relation"},
		{"subject twice", doc([]badge.Relation{{Name: "owner", Subjects: []string{"user", "user"}}}), nil, `subject "user" twice`},
		{"permission name", doc(owner, badge.Permission{Name: "", Any: []string{"owner"}}), nil, "permission name"},
		{"no entries", doc(owner, badge.Permission{Name: "view"}), nil, "doc.view has no entries"},
		{"entry twice", doc(owner, badge.Permission{Name: "view", Any: []string{"owner", "owner"}}), nil, `lists "owner" twice`},
		{"unknown entry", doc(owner, badge.Permission{Name: "view", Any: []string{"editor"}}), nil, `type doc has no "editor"`},
		{"unknown relation", doc(owner, badge.Permission{Name: "view", Any: []string{"parent.view"}}), nil, `type doc has no "parent"`},
		{"through a type without it", doc(owner, badge.Permission{Name: "view", Any: []string{"owner.view"}}), nil, `type user, which doc.owner accepts, has no "view"`},
		{"through a permission", doc(owner, view, badge.Permission{Name: "edit", Any: []string{"view.edit"}}), nil, "is not a relation that accepts only objects"},
		{"through a set", doc([]badge.Relation{{Name: "owner", Subjects: []string{"doc#owner"}}},
			badge.Permission{Name: "view", Any: []string{"owner.view"}}), nil, "is not a relation that accepts only objects"},
		{"permission of itself", doc(owner, badge.Permission{Name: "view", Any: []string{"view"}}), nil, "include each other: doc.view -> doc.view"},
		{"permission cycle", doc(owner, badge.Permission{Name: "a", Any: []string{"b"}}, badge.Permission{Name: "b", Any: []string{"owner", "a"}}), nil,
			"include each other: doc.a -> doc.b -> doc.a"},
		{"role name", doc(owner, view), []badge.Role{role("a b", nil, nil)}, `role name "a b"`},
		{"role twice", doc(owner, view), []badge.Role{role("a", nil, nil), role("a", nil, nil)}, `role "a" is declared twice`},
		{"grant of a relation", doc(owner, view), []badge.Role{role("a", []string{"doc.owner"}, nil)}, `grants "doc.owner"`},
		{"grant without a type", doc(owner, view), []badge.Role{role("a", []string{"view"}, nil)}, `grants "view"`},
		{"unknown parent role", doc(owner, view), []badge.Role{role("a", nil, []string{"b"})}, `inherits "b", which is not declared`},
		{"role of itself", doc(owner, view), []badge.Role{role("a", nil, []string{"a"})}, "inherit each other: a -> a"},
		{"role cycle", doc(owner, view), []badge.Role{role("top", nil, []string{"a"}), role("a", nil, []string{"b"}), role("b", nil, []string{"c"}), role("c", nil, []string{"a"})},
			"inherit each other: a -> b -> c -> a"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			m, err := badge.NewModel(tt.types, tt.roles...)
			if m != nil || !errors.Is(err, badge.ErrInvalid) || !strings.Contains(err.Error(), tt.want) {
				t.Fatalf("got %v, %v; want an error with %q", m, err, tt.want)
			}
		})
	}
	// Every problem is reported, not only the first.
	_, err := badge.NewModel(doc([]badge.Relation{{Name: "owner"}, {Name: "x", Subjects: []string{"nobody"}}}), role("a b", nil, nil))
	for _, want := range []string{"accepts no subjects", "nobody", "a b"} {
		if !strings.Contains(err.Error(), want) {
			t.Fatalf("%v does not mention %q", err, want)
		}
	}
	// Roles that share a parent are no cycle.
	if _, err := badge.NewModel(doc(owner, view), role("top", nil, []string{"a", "b"}), role("a", nil, []string{"c"}), role("b", nil, []string{"c"}), role("c", []string{"doc.view"}, nil)); err != nil {
		t.Fatal(err)
	}
}

// TestModelIsImmutable changes the declaration after the model is built.
func TestModelIsImmutable(t *testing.T) {
	types, roles := drive()
	m, err := badge.NewModel(types, roles...)
	if err != nil {
		t.Fatal(err)
	}
	roles[2].Inherits[0] = "auditor"
	types[3].Permissions[0].Any[0] = "viewer"
	az, err := badge.New(m, &badge.Memory{}, badge.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	admin := badge.Caller{Subject: badge.Object("user", "root"), Roles: []string{"admin"}}
	e, err := az.Tenant("acme").Explain(t.Context(), admin, "edit", badge.Object("document", "plan"))
	if err != nil || !e.Allowed || strings.Join(e.Steps[0].Roles, " ") != "admin manager" {
		t.Fatalf("got %+v, %v", e, err)
	}
}
