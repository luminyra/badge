// Package badge decides whether a subject may take an action on an object,
// and says why. It is embedded in a service: the model of types,
// permissions and roles is Go code, the facts are rows in the service's own
// database, and a check is a function call.
//
// # Model
//
// [NewModel] takes [Type] declarations. A [Relation] is what a fact can
// state, such as who owns a document or which folder it is in. A
// [Permission] is a union of relations, of other permissions, and of
// permissions on another object reached through a relation: a document's
// view may include "parent.view". A [Role] grants permissions on every
// object of a type and may inherit other roles. Mistakes such as an entry
// that names nothing or roles that inherit each other in a circle are errors
// when the model is built.
//
// # Facts
//
// A [Fact] gives a subject a relation to an object. The subject is one
// object, such as a user, or a set, such as the members of a group. A
// [Store] keeps facts: [Memory], or [SQL] on PostgreSQL and SQLite, which can
// write them in the caller's transaction.
//
// # Tenants
//
// Facts are written and checks are made on a [Tenant]. Neither a [Fact] nor
// a [Ref] can name a tenant, and a [View] of a store reads one tenant only,
// so no fact of one tenant can take part in an answer about another.
//
// # Answers
//
// [Tenant.Check] and [Tenant.Require] answer one question and
// [Tenant.CheckEach] many at once. [Tenant.Explain] returns the chain of
// facts and rules behind an answer. [Tenant.Objects] lists what a caller has
// access to and [Tenant.Subjects] who has access to an object. The caller's
// roles come with each call and are not stored.
//
// Every failure is a denial with an error: a name the model does not know,
// malformed input, a store that fails, or a search beyond its [Limits].
package badge
