<img align="right" src="https://images.luminyra.dev/luminyra/github/badge/logo-v5.webp" alt="A staff pass on a coral lanyard." width="96" height="96">

# badge

[![Go Reference](https://pkg.go.dev/badge/github.com/luminyra/badge.svg)](https://pkg.go.dev/github.com/luminyra/badge)
[![CI](https://github.com/luminyra/badge/actions/workflows/ci.yml/badge.svg)](https://github.com/luminyra/badge/actions/workflows/ci.yml)
[![Go Report Card](https://goreportcard.com/badge/github.com/luminyra/badge)](https://goreportcard.com/report/github.com/luminyra/badge)
[![Go 1.27+](https://img.shields.io/badge/Go-1.27%2B-00ADD8?logo=go&logoColor=white)](https://go.dev/doc/devel/release)

badge decides whether a user may do something to an object, and says why. Like the staff badge that opens some doors and not others, it takes who is asking, looks at what they belong to, and answers for one door at a time. It is a library inside your service: the model is Go code, the facts are rows in your own database, and a check is a function call.

- **Relations and roles in one model.** Ann owns a document, a folder is shared with a group, a document is as visible as its folder, and support staff may read everything. Declare it once in Go; mistakes such as a misspelled permission or roles that inherit each other in a circle fail when the model is built.
- **Tenants that cannot mix.** Every check and every write is made on a `Tenant`. Facts have no tenant field to get wrong, and a store's reads are bound to one tenant.
- **No by default.** An unknown name, malformed input, a failing database or a search that grows too large is a denial with an error, never an allow.
- **Answers with reasons.** `Explain` returns the chain of rules, facts and roles behind an answer, as text to read or JSON for an audit record.
- **Lists.** Ask which documents a user may see, to filter a query, or who can see a document. Check a page of rows in one call.
- **Your database, your transaction.** Facts live in PostgreSQL or SQLite, or in memory, and can commit together with the row they are about.

<p align="center"><img src="https://images.luminyra.dev/luminyra/github/badge/cover.webp" alt="A green light glows on the door reader beside a staff pass." width="640"></p>

## Contents

- [When to use it](#when-to-use-it) · [Install](#install) · [Getting started](#getting-started)
- [Common tasks](#common-tasks) · [How it works](#how-it-works) · [Guarantees and limits](#guarantees-and-limits) · [API at a glance](#api-at-a-glance) · [Development](#development)

## When to use it

Use badge when access depends on relations between things your service stores: who owns a document, which folder it is in, which group it is shared with, and which role the caller has in the organization. If roles alone decide, a `switch` on the role is simpler and enough.

badge does not authenticate anyone. It takes a subject and roles that something else verified, usually from an access token.

Something else fits better when:

- several services must share one set of permissions, or the facts outgrow the service's database: run [OpenFGA](https://openfga.dev) or [SpiceDB](https://authzed.com/spicedb), servers built on the ideas of Google's Zanzibar, with consistency tokens and caches that badge does not have;
- you want to write policies as data in a choice of models and load them at run time: [Casbin](https://casbin.org);
- decisions depend on attributes of the request, such as the time, the network or an amount, or must be analyzed formally: [Cedar](https://www.cedarpolicy.com).

badge's permissions are unions: each entry adds access. There is no exclusion ("everyone but the blocked") and no intersection ("members who are also approved"), and no way to share with everyone (`user:*` is refused). Keep such rules in your own code, next to the check.

## Install

```sh
go get github.com/luminyra/badge@main
```

There is no tagged version yet, so this installs the current state of the main branch. Requires Go 1.27 or later. badge imports only the standard library; bring your own database driver.

## Getting started

```go
package main

import (
	"context"
	"fmt"
	"log"

	"github.com/luminyra/badge"
)

func main() {
	model, err := badge.NewModel([]badge.Type{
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
	if err != nil {
		log.Fatal(err)
	}
	az, err := badge.New(model, &badge.Memory{}, badge.Limits{})
	if err != nil {
		log.Fatal(err)
	}

	ctx := context.Background()
	acme := az.Tenant("acme")
	plan, eng, core := badge.Object("document", "plan"), badge.Object("folder", "eng"), badge.Object("group", "core")
	err = acme.Add(ctx,
		badge.Fact{Object: plan, Relation: "owner", Subject: badge.Object("user", "ann")},
		badge.Fact{Object: plan, Relation: "parent", Subject: eng},
		badge.Fact{Object: eng, Relation: "viewer", Subject: badge.Set("group", "core", "member")},
		badge.Fact{Object: core, Relation: "member", Subject: badge.Object("user", "bob")},
	)
	if err != nil {
		log.Fatal(err)
	}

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
}
```

```text
view true
edit false
user:bob may view document:plan in tenant acme
  document:plan#view includes parent.view, and there is document:plan#parent@folder:eng
  folder:eng#view includes viewer
  folder:eng#viewer has group:core#member
  group:core#member has user:bob
```

Build the model and the `Authorizer` once and share them; both are safe for concurrent use.

<a href="https://images.luminyra.dev/luminyra/github/badge/demo.webp"><img src="https://images.luminyra.dev/luminyra/github/badge/demo.webp" alt="Bob belongs to core, which can view the eng folder. The plan document inherits that access, so Bob can view it but cannot edit it." width="960"></a>

## Common tasks

### Declare the model

A **relation** is what facts state. `Subjects` lists what it accepts: `"user"` for one user, `"group#member"` for all members of a group. Users are objects too, of a type you declare.

A **permission** follows from facts. It holds if any entry of `Any` does:

| Entry | Means |
| --- | --- |
| `"owner"` | the relation `owner` of the same object |
| `"edit"` | another permission of the same object |
| `"parent.view"` | `view` on any object that the relation `parent` names |

A type may refer to itself through a relation, as in folders whose `view` includes `parent.view`. Permissions of one object may not include each other in a circle.

A **role** grants permissions on every object of a type in the tenant. What the permission leads to counts as well: a role that grants `document.edit` also allows `view` where `view` includes `edit`, and one that grants `folder.view` allows `view` on documents in any folder.

`NewModel` returns all problems it finds as one error. Actions may name permissions or relations, so `Check(ctx, bob, "member", core)` works too. Prefer permissions in checks: you can then change who has them without touching the callers.

### Authorize a request

Take the tenant and the roles from the same verified token. Roles held in one organization must not be used in another, and badge cannot tell where a role came from:

```go
func may(az *badge.Authorizer, action string, object badge.Ref) func(context.Context, Principal) error {
	return func(ctx context.Context, p Principal) error {
		caller := badge.Caller{Subject: badge.Object("user", p.Subject), Roles: p.OrgRoles}
		return az.Tenant(p.Org).Require(ctx, caller, action, object)
	}
}
```

| `Require` returns | Meaning | Typical answer |
| --- | --- | --- |
| `nil` | allowed | go on |
| an error matching `ErrDenied` | evaluated, and nothing allows it | 403, or 404 to hide that the object exists |
| any other error | not evaluated to the end: the store failed, a name is unknown, the input is malformed, or a limit was reached | 500 or 503, and look into it |

`Check` returns the same as `(bool, error)`. Roles that the model does not declare grant nothing and are no error, because an identity provider may know roles that your service does not; `Explain` lists them in `UnknownRoles`. A service without organizations uses one constant tenant.

A role applies to every ID, also to one that does not exist, so load the object before or after the check as you would anyway.

### Write facts with the object they are about

```go
db, err := sql.Open("pgx", dsn)
store, err := badge.NewSQL(db, badge.SQLConfig{Dialect: badge.Postgres})
err = store.CreateTables(ctx) // or add store.Schema() to your migrations
az, err := badge.New(model, store, badge.Limits{})
```

`WithTx` binds the store to your transaction and `Using` binds the authorizer to that store, so a document and the fact that names its owner commit together or not at all:

```go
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
```

With SQLite and a single connection, use only the `WithTx` store while the transaction is open; another store would wait for the connection that you hold.

- `Add` and `Remove` may be repeated: adding a fact that is there and removing one that is not change nothing. `Write` does both in one step, for example to move a document to another folder.
- A fact that the model does not allow is refused, also by `Remove`, so that a misspelled revocation does not pass for one that worked.
- Call `Forget` when an object or a user is deleted. It removes every fact that names it on either side, so nobody inherits access if the ID is used again.
- `Facts` returns the facts about one object, for a sharing dialog.
- badge does not check who may write. Do that first, with a permission such as `share`.

### Filter a list

To show the documents a caller may view, ask for their IDs and put them in your query:

```go
list, err := acme.Objects(ctx, caller, "view", "document", 1000)
if err != nil {
	return err // also when there are more than 1000
}
rows, err := db.QueryContext(ctx, `
	SELECT id, title FROM documents
	WHERE tenant = $1 AND ($2 OR id = ANY($3))
	ORDER BY updated_at DESC LIMIT 20`, "acme", list.Every, list.IDs)
```

`Every` is true when a role grants the action on all documents; badge cannot name them, because it knows only the objects that facts mention. Keep the condition on the tenant: `Every` means every one in this tenant. On SQLite, pass the IDs as a JSON array and write `id IN (SELECT value FROM json_each($3))`.

This suits callers with access to up to a few thousand objects. When it may be more, turn it around: read a page of rows, check them in one call, and read on until the page is full.

```go
queries := make([]badge.Query, len(page))
for i, doc := range page {
	queries[i] = badge.Query{Action: "view", Object: badge.Object("document", doc.ID)}
}
ok, err := acme.CheckEach(ctx, caller, queries) // ok[i] answers queries[i]
```

That costs few queries, but reads many pages for a caller who may see almost nothing. Neither way is free: a page ordered by your columns and filtered by nested groups needs either the IDs or the filtering.

### See who has access

```go
list, err := acme.Subjects(ctx, "view", plan, "user", 100)
// list.IDs:   [ann bob]        users with access through facts
// list.Roles: [admin support]  roles whose holders have access too
```

badge does not know who holds a role; ask your identity provider. When there are more subjects than the limit, `Subjects` returns the ones it found with an error matching `ErrLimit`. `Objects` does the same.

### Keep a record

`Explain` runs the same evaluation as `Check`. When the answer is yes, `Steps` lead from the action to the caller, and each step can be checked on its own. When it is no, `Tried` lists what was looked up:

```text
user:eve may not view document:plan in tenant acme
  document:plan#owner: no match
  document:plan#editor: no match
  document:plan#parent: 1 fact followed
    folder:eng#viewer: 1 fact followed
      group:core#member: no match
```

As JSON, references and facts are strings:

```json
{"tenant":"acme","subject":"user:eve","roles":["admin"],"action":"view","object":"document:plan","allowed":true,
 "steps":[{"set":"document:plan#view","roles":["admin","support"]}]}
```

If there is more than one reason to allow, `Explain` gives one with the fewest facts. A failed check is explained too, with the failure in `Error`. The record names users and objects, and an explanation shown to a caller tells them about groups and folders they may not know; keep it for operators.

## How it works

A check walks from the object towards the caller. It expands the permission into relations using the model alone, and stops there if one of the caller's roles grants a permission on the way: such a check reads nothing. Otherwise it goes level by level. At each level it asks the store, for all the relations it has reached, whether the caller is a subject, and which sets and parent objects they name; those form the next level. Relations that cannot lead to the caller's type or roles are never read.

One level is one SQL query for up to 200 relations, whether one check or a page of them is running. So a document in a folder shared with the caller's group takes three queries, between a `BEGIN` and a `ROLLBACK`. The members of a group are not read: the query looks up the caller among them in an index. An object already visited is not visited again, so groups or folders that contain each other in a circle end the walk instead of trapping it.

`Objects` walks the other way, from the caller through their groups and folders to the objects. `Subjects` walks like a check, but reads all members of every group it meets.

What each call costs:

| Call | Queries | Rows read |
| --- | --- | --- |
| `Check`, `Explain` | none if a role decides; else one per level and 200 relations | the sets and parents on the way |
| `CheckEach` | the same, shared by all queries | the same for all |
| `Subjects` | like a check that finds nothing | also every member of every group on the way |
| `Objects` | one per level and 200 groups, folders or objects on the way | everything the caller reaches |

If a role grants a permission on parent objects, such as `folder.view`, `Objects` for documents looks for documents in any folder, which can read all document facts of the tenant.

The SQL store keeps facts in one table with a primary key that starts at the object and an index that starts at the subject. On PostgreSQL the database stops reading a relation at the breadth limit; on SQLite it may read all sets or parents of a relation and return only the first ones.

## Guarantees and limits

**Consistency.** Each call to the SQL store reads in a read-only transaction of its own, at repeatable read on PostgreSQL, so a check, a whole `CheckEach`, an explanation or a listing sees one snapshot of the committed facts. A change counts for every check that starts after it commits; nothing is cached. With `WithTx`, reads use your transaction and see its own writes; at PostgreSQL's default level, read committed, each query of a check may then see newer facts than the one before, so begin the transaction at repeatable read if that matters. If you read from a replica, checks are as old as the replica. A check does not lock anything: access may be revoked between the check and what you do next.

**Atomic writes.** A `Write` applies as a whole. In your transaction it runs under a savepoint, so a failed one leaves nothing behind even if you commit. Transactions that change the same facts in different orders can deadlock, and PostgreSQL then aborts one of them; retry it.

**Limits.** `Limits` bound each check and listing. Reaching one is an `ErrLimit` and a denial, unless an allowing chain was found within the limits.

| Limit | Default | Bounds |
| --- | --- | --- |
| `Depth` | 32 | facts in one chain |
| `Breadth` | 1000 | sets or parents followed from one relation of one object; in listings, at least the limit you ask for |
| `Nodes` | 10,000 | relations of objects looked up; a `CheckEach` may use ten times as many in all |

Also fixed: 1000 queries in a `CheckEach`, 256 roles, 10,000 facts in a write, and 256 bytes in an ID. IDs are printable UTF-8 without spaces or `#`, compared byte for byte, so `Ann` and `ann` are two users.

**Changing the model.** Facts that a new model no longer allows are ignored, and count again if the model allows them later. `Forget` removes them with their object. To remove a whole tenant, delete its rows from the table.

## API at a glance

| Task | API |
| --- | --- |
| Declare | `NewModel`, `Type`, `Relation`, `Permission`, `Role` |
| Set up | `New`, `Limits`, `Authorizer.Tenant`, `Authorizer.Using` |
| Name things | `Object`, `Set`, `Ref`, `Fact`, `ParseRef`, `ParseFact` |
| Check | `Tenant.Check`, `Tenant.Require`, `Tenant.CheckEach`, `Caller`, `Query` |
| Explain | `Tenant.Explain`, `Explanation`, `Step`, `Attempt` |
| List | `Tenant.Objects`, `Tenant.Subjects`, `Tenant.Facts` |
| Write | `Tenant.Add`, `Tenant.Remove`, `Tenant.Write`, `Tenant.Forget`, `Changes` |
| Store | `Memory`, `NewSQL`, `SQL.WithTx`, `SQL.Schema`, `SQL.CreateTables`, `Store`, `View` |
| Test a store | `badgetest.Run` |
| Errors | `ErrDenied`, `ErrInvalid`, `ErrUnknown`, `ErrLimit` |

## Development

```sh
make check        # formatting, tidy, vet, go fix, race tests with the coverage gate, fuzzing
make integration  # the SQL store against a disposable PostgreSQL in Docker
make bench        # checks and listings on the memory store
```

The tests build random models with random facts, full of nested and circular groups, and compare `Check`, `CheckEach`, `Objects` and `Subjects` with a naive evaluator that applies every rule to every fact until nothing changes. Every explanation is verified link by link against the model and the facts. The same suite, `badgetest.Run`, runs on the memory store, SQLite and PostgreSQL; run it on a `Store` of your own. The SQL store is tested with `modernc.org/sqlite` and `pgx`.

## Versioning

badge follows [semantic versioning](https://semver.org/). No version has been released; until v1.0, minor releases may change the API and the table. Changes are listed in the [changelog](CHANGELOG.md).

## Contributing

Questions, bug reports and pull requests are welcome. See the [contributing guide](https://github.com/luminyra/.github/blob/main/CONTRIBUTING.md) and [security policy](https://github.com/luminyra/.github/blob/main/SECURITY.md).

badge is released under the [MIT License](LICENSE).
