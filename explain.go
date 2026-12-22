package badge

import (
	"context"
	"fmt"
	"slices"
	"strings"
)

// maxAttempts is how many attempts an Explanation lists.
const maxAttempts = 1000

// Explanation is the reason for the answer to one check. Its String is for
// people; its JSON form, with references and facts as strings, suits an
// audit record. It names subjects, objects and roles, so treat it with the
// same care as the facts.
type Explanation struct {
	Tenant  string   `json:"tenant"`
	Subject Ref      `json:"subject"`
	Roles   []string `json:"roles,omitempty"`
	Action  string   `json:"action"`
	Object  Ref      `json:"object"`
	Allowed bool     `json:"allowed"`
	// Steps lead from the action on the object to the caller when Allowed.
	// Each step is about the set where the one before it ended, and any of
	// them can be checked on its own: against the model, a fact or a role.
	Steps []Step `json:"steps,omitempty"`
	// Tried lists what was looked up when not Allowed, nearest first. It is
	// empty when nothing in the model leads from the action to a subject of
	// the caller's type.
	Tried []Attempt `json:"tried,omitempty"`
	// Omitted is how many lookups Tried leaves out after the first 1000.
	Omitted int `json:"omitted,omitempty"`
	// UnknownRoles are the caller's roles that the model does not declare.
	UnknownRoles []string `json:"unknownRoles,omitempty"`
	// Error is why the check failed, if it did not reach an answer.
	Error string `json:"error,omitempty"`
}

// Step is one link of the chain that allows an action: an entry of a
// permission (Rule), with a Fact if the entry goes through a relation; a
// Fact alone, whose subject is the next set or the caller; or the Roles
// that grant the permission.
type Step struct {
	// Set is the relation or permission of an object that the step shows
	// the caller to have.
	Set Ref `json:"set"`
	// Rule is the entry of Set's permission that the chain goes through.
	Rule string `json:"rule,omitempty"`
	// Fact is the fact that the chain goes through.
	Fact *Fact `json:"fact,omitempty"`
	// Roles start with a role of the caller and end with the one it
	// inherits, directly or not, that grants Set; one role if it grants Set
	// itself.
	Roles []string `json:"roles,omitempty"`
}

// Attempt is a relation of an object that was looked up without success.
type Attempt struct {
	Set Ref `json:"set"`
	// Depth is how many facts lie between the object of the check and Set.
	Depth int `json:"depth"`
	// Via is the fact that led to the object of Set, nil at depth 0.
	Via *Fact `json:"via,omitempty"`
	// Followed is how many facts about Set led on to other sets or objects.
	Followed int `json:"followed"`
}

// Explain checks like [Tenant.Check] and returns the reason. With an error,
// the Explanation still describes the request and carries the error's text,
// so that every refusal can be recorded. Explain costs what a check does.
func (t Tenant) Explain(ctx context.Context, caller Caller, action string, object Ref) (Explanation, error) {
	e := Explanation{Tenant: t.id, Subject: caller.Subject, Action: action, Object: object}
	err := t.explain(ctx, caller, &e)
	if err != nil {
		e.Error = err.Error()
	}
	return e, err
}

func (t Tenant) explain(ctx context.Context, caller Caller, e *Explanation) error {
	if err := t.validate(); err != nil {
		return err
	}
	m := t.az.model
	if err := m.caller(caller); err != nil {
		return err
	}
	for _, r := range caller.Roles {
		e.Roles = append(e.Roles, r)
		if m.roles[r] == nil {
			e.UnknownRoles = append(e.UnknownRoles, r)
		}
	}
	s, err := t.search(caller.Subject, m.accepting(caller.Subject.Type), m.grants(caller.Roles), Query{e.Action, e.Object}, t.budget())
	if err != nil {
		return err
	}
	s.explain = true
	if err := t.run(ctx, []*search{s}); err != nil {
		return err
	}
	e.Allowed = s.allowed
	if s.allowed {
		e.Steps = s.steps(caller.Roles)
		return nil
	}
	e.Tried, e.Omitted = s.tried, s.omitted
	return s.err()
}

// steps returns the chain from the start of s to where it succeeded.
func (s *search) steps(roles []string) []Step {
	last := Step{Set: s.ref(s.hit)}
	if s.byRole {
		last.Roles = s.m.granting(roles, s.hit.node)
	} else {
		last.Fact = &Fact{Object: last.Set.object(), Relation: last.Set.Relation, Subject: s.subject}
	}
	steps := []Step{last}
	for p := s.hit; ; {
		o := s.seen[p]
		if o.root {
			break
		}
		step := Step{Set: s.ref(o.from), Fact: s.fact(p, o)}
		if o.rule >= 0 {
			step.Rule = s.m.nodes[o.from.node].rules[o.rule].text
		}
		steps = append(steps, step)
		p = o.from
	}
	slices.Reverse(steps)
	return steps
}

// fact returns the fact that led to p, or nil if a rule alone did.
func (s *search) fact(p point, o origin) *Fact {
	from, to := s.ref(o.from), s.ref(p)
	if o.rule < 0 {
		return &Fact{Object: from.object(), Relation: from.Relation, Subject: to}
	}
	r := s.m.nodes[o.from.node].rules[o.rule]
	if r.local >= 0 {
		return nil
	}
	return &Fact{Object: from.object(), Relation: s.m.nodes[r.via].name, Subject: to.object()}
}

// via returns the last fact on the way to p, or nil at the start.
func (s *search) via(p point) *Fact {
	for {
		o := s.seen[p]
		if o.root {
			return nil
		}
		if f := s.fact(p, o); f != nil {
			return f
		}
		p = o.from
	}
}

// String returns the explanation as lines of text, the answer first.
func (e Explanation) String() string {
	var b strings.Builder
	verb := "may not"
	if e.Allowed {
		verb = "may"
	}
	fmt.Fprintf(&b, "%s %s %s %s in tenant %s", plain(e.Subject), verb, word(e.Action), plain(e.Object), word(e.Tenant))
	if e.Error != "" {
		fmt.Fprintf(&b, ": %s", e.Error)
	}
	for _, s := range e.Steps {
		switch {
		case len(s.Roles) > 0:
			fmt.Fprintf(&b, "\n  %s is granted by role %s", s.Set, strings.Join(s.Roles, ", which inherits "))
		case s.Rule != "" && s.Fact != nil:
			fmt.Fprintf(&b, "\n  %s includes %s, and there is %s", s.Set, s.Rule, s.Fact)
		case s.Rule != "":
			fmt.Fprintf(&b, "\n  %s includes %s", s.Set, s.Rule)
		default:
			fmt.Fprintf(&b, "\n  %s has %s", s.Set, s.Fact.Subject)
		}
	}
	if e.Allowed {
		return b.String()
	}
	for _, a := range e.Tried {
		fmt.Fprintf(&b, "\n%s  %s: ", strings.Repeat("  ", a.Depth), a.Set)
		switch a.Followed {
		case 0:
			b.WriteString("no match")
		case 1:
			b.WriteString("1 fact followed")
		default:
			fmt.Fprintf(&b, "%d facts followed", a.Followed)
		}
	}
	if e.Omitted > 0 {
		fmt.Fprintf(&b, "\n  and %d more lookups", e.Omitted)
	}
	if len(e.Tried) == 0 && e.Error == "" {
		b.WriteString("\n  no relation leads there from the subject's type, and no role grants it")
	}
	return b.String()
}

// plain returns r as it is if it is well formed and quoted if not.
func plain(r Ref) string {
	if r.validate() != nil {
		return show(r.String())
	}
	return r.String()
}

// word returns a name or tenant as it is if it is well formed and quoted if
// not.
func word(s string) string {
	if !validID(s) {
		return show(s)
	}
	return s
}
