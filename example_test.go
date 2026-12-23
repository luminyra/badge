package badge_test

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"log"

	"github.com/luminyra/badge"
)

// newModel declares documents in folders, shared with users and groups.
func newModel() (*badge.Model, error) {
	return badge.NewModel([]badge.Type{
		{Name: "user"},
		{Name: "group", Relations: []badge.Relation{
			{Name: "member", Subjects: []string{"user", "group#member"}},
		}},
		{Name: "folder",
			Relations: []badge.Relation{
				{Name: "viewer", Subjects: []string{"user", "group#member"}},
			},
			Permissions: []badge.Permission{
				{Name: "view", Any: []string{"viewer"}},
			}},
		{Name: "document",
			Relations: []badge.Relation{
				{Name: "parent", Subjects: []string{"folder"}},
				{Name: "owner", Subjects: []string{"user"}},
				{Name: "editor", Subjects: []string{"user", "group#member"}},
			},
			Permissions: []badge.Permission{
				{Name: "edit", Any: []string{"owner", "editor"}},
				{Name: "view", Any: []string{"edit", "parent.view"}},
			}},
	},
		badge.Role{Name: "support", Grants: []string{"document.view"}},
		badge.Role{Name: "admin", Grants: []string{"document.edit"}, Inherits: []string{"support"}},
	)
}

// newTenant returns a tenant with a few facts.
func newTenant(ctx context.Context) badge.Tenant {
	model, err := newModel()
	if err != nil {
		log.Fatal(err)
	}
	az, err := badge.New(model, &badge.Memory{}, badge.Limits{})
	if err != nil {
		log.Fatal(err)
	}
	plan, eng, core := badge.Object("document", "plan"), badge.Object("folder", "eng"), badge.Object("group", "core")
	acme := az.Tenant("acme")
	err = acme.Add(ctx,
		badge.Fact{Object: plan, Relation: "owner", Subject: badge.Object("user", "ann")},
		badge.Fact{Object: plan, Relation: "parent", Subject: eng},
		badge.Fact{Object: eng, Relation: "viewer", Subject: badge.Set("group", "core", "member")},
		badge.Fact{Object: core, Relation: "member", Subject: badge.Object("user", "bob")},
	)
	if err != nil {
		log.Fatal(err)
	}
	return acme
}

func Example() {
	ctx := context.Background()
	acme := newTenant(ctx)
	plan := badge.Object("document", "plan")
	bob := badge.Caller{Subject: badge.Object("user", "bob")}

	for _, action := range []string{"view", "edit"} {
		ok, err := acme.Check(ctx, bob, action, plan)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(action, ok)
	}

	why, err := acme.Explain(ctx, bob, "view", plan)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(why)
	// Output:
	// view true
	// edit false
	// user:bob may view document:plan in tenant acme
	//   document:plan#view includes parent.view, and there is document:plan#parent@folder:eng
	//   folder:eng#view includes viewer
	//   folder:eng#viewer has group:core#member
	//   group:core#member has user:bob
}

func ExampleNewModel() {
	_, err := badge.NewModel([]badge.Type{{Name: "user"}},
		badge.Role{Name: "admin", Inherits: []string{"editor"}},
		badge.Role{Name: "editor", Inherits: []string{"admin"}},
	)
	fmt.Println(err)
	// Output: badge: invalid: roles inherit each other: admin -> editor -> admin
}

func ExampleTenant_Explain() {
	ctx := context.Background()
	acme := newTenant(ctx)
	eve := badge.Caller{Subject: badge.Object("user", "eve"), Roles: []string{"admin"}}

	why, err := acme.Explain(ctx, eve, "view", badge.Object("document", "plan"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(why)
	record, err := json.Marshal(why.Steps)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(string(record))

	eve.Roles = nil
	why, err = acme.Explain(ctx, eve, "view", badge.Object("document", "plan"))
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(why)
	// Output:
	// user:eve may view document:plan in tenant acme
	//   document:plan#view is granted by role admin, which inherits support
	// [{"set":"document:plan#view","roles":["admin","support"]}]
	// user:eve may not view document:plan in tenant acme
	//   document:plan#owner: no match
	//   document:plan#editor: no match
	//   document:plan#parent: 1 fact followed
	//     folder:eng#viewer: 1 fact followed
	//       group:core#member: no match
}

// Principal is what the service's authentication knows about a caller.
type Principal struct {
	Subject  string
	Org      string
	OrgRoles []string
}

// may returns an authorization function for a use case. The tenant and the
// roles come from the same token, so roles held in one organization never
// count in another.
func may(az *badge.Authorizer, action string, object badge.Ref) func(context.Context, Principal) error {
	return func(ctx context.Context, p Principal) error {
		caller := badge.Caller{Subject: badge.Object("user", p.Subject), Roles: p.OrgRoles}
		return az.Tenant(p.Org).Require(ctx, caller, action, object)
	}
}

func ExampleTenant_Require() {
	model, err := newModel()
	if err != nil {
		log.Fatal(err)
	}
	az, err := badge.New(model, &badge.Memory{}, badge.Limits{})
	if err != nil {
		log.Fatal(err)
	}
	authorize := may(az, "edit", badge.Object("document", "plan"))
	for _, p := range []Principal{
		{Subject: "eve", Org: "acme", OrgRoles: []string{"admin"}},
		{Subject: "eve", Org: "acme", OrgRoles: []string{"support"}},
		{Subject: "eve"},
	} {
		switch err := authorize(context.Background(), p); {
		case err == nil:
			fmt.Println("200")
		case errors.Is(err, badge.ErrDenied):
			fmt.Println("403", err)
		default:
			fmt.Println("500", err)
		}
	}
	// Output:
	// 200
	// 403 badge: denied: user:eve may not edit document:plan
	// 500 badge: invalid: tenant ""
}

func ExampleTenant_CheckEach() {
	ctx := context.Background()
	acme := newTenant(ctx)
	ann := badge.Caller{Subject: badge.Object("user", "ann")}

	page := []string{"menu", "plan"} // rows of a query of the service
	queries := make([]badge.Query, len(page))
	for i, id := range page {
		queries[i] = badge.Query{Action: "edit", Object: badge.Object("document", id)}
	}
	ok, err := acme.CheckEach(ctx, ann, queries)
	if err != nil {
		log.Fatal(err)
	}
	for i, id := range page {
		fmt.Println(id, ok[i])
	}
	// Output:
	// menu false
	// plan true
}

func ExampleTenant_Objects() {
	ctx := context.Background()
	acme := newTenant(ctx)

	for _, caller := range []badge.Caller{
		{Subject: badge.Object("user", "bob")},
		{Subject: badge.Object("user", "eve"), Roles: []string{"support"}},
	} {
		list, err := acme.Objects(ctx, caller, "view", "document", 100)
		if err != nil {
			log.Fatal(err)
		}
		fmt.Println(caller.Subject, list.Every, list.IDs)
	}
	// Output:
	// user:bob false [plan]
	// user:eve true []
}

func ExampleTenant_Subjects() {
	ctx := context.Background()
	acme := newTenant(ctx)

	list, err := acme.Subjects(ctx, "view", badge.Object("document", "plan"), "user", 100)
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println("users:", list.IDs)
	fmt.Println("holders of the roles:", list.Roles)
	// Output:
	// users: [ann bob]
	// holders of the roles: [admin support]
}

func ExampleTenant_Write() {
	ctx := context.Background()
	acme := newTenant(ctx)
	plan := badge.Object("document", "plan")

	// Move the document to another folder, in one step.
	err := acme.Write(ctx, badge.Changes{
		Remove: []badge.Fact{{Object: plan, Relation: "parent", Subject: badge.Object("folder", "eng")}},
		Add:    []badge.Fact{{Object: plan, Relation: "parent", Subject: badge.Object("folder", "archive")}},
	})
	if err != nil {
		log.Fatal(err)
	}
	facts, err := acme.Facts(ctx, plan, 0)
	if err != nil {
		log.Fatal(err)
	}
	for _, f := range facts {
		fmt.Println(f)
	}
	// Output:
	// document:plan#parent@folder:archive
	// document:plan#owner@user:ann
}

func ExampleParseFact() {
	f, err := badge.ParseFact("document:plan#editor@group:eng#member")
	if err != nil {
		log.Fatal(err)
	}
	fmt.Println(f.Object, f.Relation, f.Subject)

	_, err = badge.ParseFact("document:plan#editor@user:*")
	fmt.Println(err)
	// Output:
	// document:plan editor group:eng#member
	// badge: invalid: ID "*" of type user
}

// Record a document and its owner in one transaction. This needs a database,
// so the example is compiled but not run.
func ExampleAuthorizer_Using() {
	createDocument := func(ctx context.Context, db *sql.DB, az *badge.Authorizer, store *badge.SQL, org, id, owner string) error {
		tx, err := db.BeginTx(ctx, nil)
		if err != nil {
			return err
		}
		defer tx.Rollback()
		if _, err := tx.ExecContext(ctx, "INSERT INTO documents (tenant, id) VALUES ($1, $2)", org, id); err != nil {
			return err
		}
		err = az.Using(store.WithTx(tx)).Tenant(org).Add(ctx, badge.Fact{
			Object: badge.Object("document", id), Relation: "owner", Subject: badge.Object("user", owner)})
		if err != nil {
			return err
		}
		return tx.Commit()
	}
	_ = createDocument
}
