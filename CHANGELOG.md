# Changelog

All notable changes to this project are documented in this file. The format
is based on [Keep a Changelog](https://keepachangelog.com/en/1.1.0/), and this
project adheres to [Semantic Versioning](https://semver.org/spec/v2.0.0.html).

## [Unreleased]

## [0.1.0] - 2026-12-23

Released as `v0.1.0`.

### Added

- `NewModel` builds a `Model` from Go declarations of types, relations, permissions and roles, and reports every mistake: names that are not declared, permissions that include each other, roles that inherit each other in a circle. A permission is a union of relations, other permissions, and permissions of the objects a relation names, as in `parent.view`.
- `Fact` gives a subject, one object or a set such as `group:eng#member`, a relation to an object. `ParseFact`, `ParseRef` and text encoding use the form `document:plan#viewer@group:eng#member`.
- `Authorizer.Tenant` returns the `Tenant` on which all checks, listings and writes are made. Facts and references cannot name a tenant, and a store's `View` reads only one.
- `Tenant.Check`, `Tenant.Require` and `Tenant.CheckEach` answer for a `Caller`, a subject with the roles its token states. Anything unknown, malformed, failed or beyond `Limits` is a denial with an error; `ErrDenied` marks a plain denial.
- `Tenant.Explain` returns the chain of rules, facts and roles that allows an action, or what was looked up without success, as text and as JSON for an audit record.
- `Tenant.Objects` lists the objects a caller has access to and `Tenant.Subjects` the subjects and roles with access to an object, both with a limit. `Tenant.Facts` returns the facts about an object itself.
- `Tenant.Add`, `Tenant.Remove` and `Tenant.Write` change facts, all or none; `Tenant.Forget` removes every fact that names an object.
- `Memory` keeps facts in memory. `SQL` keeps them in PostgreSQL or SQLite, reads each check from one snapshot with one query per level for up to 200 lookups, and writes in the caller's `*sql.Tx` with `SQL.WithTx`.
- Package `badgetest` checks a `Store`, and compares every kind of answer on it with a naive evaluator on random models and facts.
