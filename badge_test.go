package badge_test

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"slices"
	"strings"
	"testing"

	"github.com/luminyra/badge"
)

func fact(t testing.TB, s string) badge.Fact {
	t.Helper()
	f, err := badge.ParseFact(s)
	if err != nil {
		t.Fatal(err)
	}
	return f
}

func setup(t testing.TB, limits badge.Limits, facts ...string) badge.Tenant {
	t.Helper()
	az, err := badge.New(driveModel(t), &badge.Memory{}, limits)
	if err != nil {
		t.Fatal(err)
	}
	acme := az.Tenant("acme")
	for _, f := range facts {
		if err := acme.Add(t.Context(), fact(t, f)); err != nil {
			t.Fatal(err)
		}
	}
	return acme
}

func user(id string, roles ...string) badge.Caller {
	return badge.Caller{Subject: badge.Object("user", id), Roles: roles}
}

var plan = badge.Object("document", "plan")

func TestCheck(t *testing.T) {
	acme := setup(t, badge.Limits{},
		"document:plan#parent@folder:eng", "folder:eng#parent@folder:root", "folder:root#owner@user:ann",
		"folder:eng#viewer@group:core#member", "group:core#member@group:leads#member", "group:leads#member@user:cat", "document:plan#editor@user:dan")
	tests := []struct {
		caller badge.Caller
		action string
		object badge.Ref
		want   bool
	}{
		{user("ann"), "edit", plan, true},
		{user("ann"), "view", plan, true},
		{user("ann"), "owner", plan, false},
		{user("cat"), "view", plan, true},
		{user("cat"), "edit", plan, false},
		{user("cat"), "member", badge.Object("group", "core"), true},
		{user("dan"), "view", plan, true},
		{user("dan"), "view", badge.Object("folder", "eng"), false},
		{user("eve"), "view", plan, false},
		{user("eve", "auditor"), "view", plan, true},                               // through its folder
		{user("eve", "auditor"), "view", badge.Object("document", "loose"), false}, // has no folder
		{user("eve", "auditor"), "edit", plan, false},
		{user("eve", "admin"), "edit", badge.Object("document", "loose"), true},
		{user("eve", "Admin", "root", ""), "view", plan, false},
		{badge.Caller{Subject: badge.Object("folder", "eng")}, "parent", plan, true},
		{badge.Caller{Subject: badge.Object("folder", "eng")}, "view", plan, false},
	}
	for _, tt := range tests {
		got, err := acme.Check(t.Context(), tt.caller, tt.action, tt.object)
		if got != tt.want || err != nil {
			t.Errorf("Check(%v, %s, %s) = %v, %v", tt.caller, tt.action, tt.object, got, err)
		}
		err = acme.Require(t.Context(), tt.caller, tt.action, tt.object)
		if tt.want != (err == nil) || !tt.want && !errors.Is(err, badge.ErrDenied) {
			t.Errorf("Require(%v, %s, %s) = %v", tt.caller, tt.action, tt.object, err)
		}
	}
}

// TestRefusals checks that whatever is wrong with a request or the store,
// every method fails, and every check is a denial that is not ErrDenied.
func TestRefusals(t *testing.T) {
	az, err := badge.New(driveModel(t), &badge.Memory{}, badge.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	acme := az.Tenant("acme")
	admin := user("root", "admin") // would be allowed
	canceled, cancel := context.WithCancel(t.Context())
	cancel()
	broken := errors.New("disk on fire")
	tests := []struct {
		name   string
		ctx    context.Context
		tenant badge.Tenant
		caller badge.Caller
		action string
		object badge.Ref
		want   error
	}{
		{"zero tenant", nil, badge.Tenant{}, admin, "view", plan, badge.ErrInvalid},
		{"zero authorizer", nil, (&badge.Authorizer{}).Tenant("acme"), admin, "view", plan, badge.ErrInvalid},
		{"nil store", nil, az.Using(nil).Tenant("acme"), admin, "view", plan, badge.ErrInvalid},
		{"empty tenant", nil, az.Tenant(""), admin, "view", plan, badge.ErrInvalid},
		{"malformed tenant", nil, az.Tenant("a b"), admin, "view", plan, badge.ErrInvalid},
		{"wildcard tenant", nil, az.Tenant("*"), admin, "view", plan, badge.ErrInvalid},
		{"empty subject", nil, acme, badge.Caller{Roles: admin.Roles}, "view", plan, badge.ErrInvalid},
		{"empty subject ID", nil, acme, user("", "admin"), "view", plan, badge.ErrInvalid},
		{"wildcard subject", nil, acme, user("*", "admin"), "view", plan, badge.ErrInvalid},
		{"set as subject", nil, acme, badge.Caller{Subject: badge.Set("group", "eng", "member"), Roles: admin.Roles}, "view", plan, badge.ErrInvalid},
		{"unknown subject type", nil, acme, badge.Caller{Subject: badge.Object("robot", "1"), Roles: admin.Roles}, "view", plan, badge.ErrUnknown},
		{"too many roles", nil, acme, user("root", slices.Repeat([]string{"admin"}, badge.MaxRoles+1)...), "view", plan, badge.ErrInvalid},
		{"unknown action", nil, acme, admin, "veiw", plan, badge.ErrUnknown},
		{"empty action", nil, acme, admin, "", plan, badge.ErrUnknown},
		{"unknown type", nil, acme, admin, "view", badge.Object("documents", "plan"), badge.ErrUnknown},
		{"empty object", nil, acme, admin, "view", badge.Ref{}, badge.ErrInvalid},
		{"set as object", nil, acme, admin, "view", badge.Set("document", "plan", "viewer"), badge.ErrInvalid},
		{"canceled", canceled, acme, user("ann"), "view", plan, context.Canceled},
		{"canceled, no lookup needed", canceled, acme, admin, "edit", plan, context.Canceled},
		{"failing store", nil, az.Using(failing{err: broken}).Tenant("acme"), user("ann"), "view", plan, broken},
		{"store that fails to read", nil, az.Using(failing{readErr: broken}).Tenant("acme"), user("ann"), "view", plan, broken},
		{"store that answers too little", nil, az.Using(failing{}).Tenant("acme"), user("ann"), "view", plan, nil},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			ctx := tt.ctx
			if ctx == nil {
				ctx = t.Context()
			}
			verify := func(what string, err error) {
				t.Helper()
				if err == nil || errors.Is(err, badge.ErrDenied) || tt.want != nil && !errors.Is(err, tt.want) {
					t.Errorf("%s: %v, want %v", what, err, tt.want)
				}
			}
			ok, err := tt.tenant.Check(ctx, tt.caller, tt.action, tt.object)
			verify("Check", err)
			each, err := tt.tenant.CheckEach(ctx, tt.caller, []badge.Query{{Action: tt.action, Object: tt.object}, {Action: tt.action, Object: tt.object}})
			verify("CheckEach", err)
			if ok || !slices.Equal(each, []bool{false, false}) {
				t.Errorf("allowed: %v, %v", ok, each)
			}
			verify("Require", tt.tenant.Require(ctx, tt.caller, tt.action, tt.object))
			e, err := tt.tenant.Explain(ctx, tt.caller, tt.action, tt.object)
			verify("Explain", err)
			if e.Allowed || e.Error != err.Error() || !strings.Contains(e.String(), "may not") {
				t.Errorf("explained as %+v", e)
			}
			if _, err := json.Marshal(e); err != nil {
				t.Errorf("record: %v", err)
			}
			if strings.Contains(tt.name, "object") {
				return
			}
			list, err := tt.tenant.Objects(ctx, tt.caller, tt.action, tt.object.Type, 0)
			verify("Objects", err)
			if list.Every || len(list.IDs) > 0 {
				t.Errorf("listed %+v", list)
			}
		})
	}
	for _, tenant := range []badge.Tenant{{}, az.Tenant(""), az.Using(failing{err: broken}).Tenant("acme"), az.Using(failing{readErr: broken}).Tenant("acme")} {
		ctx, owner := t.Context(), fact(t, "document:plan#owner@user:ann")
		if l, err := tenant.Subjects(ctx, "view", plan, "user", 0); err == nil || len(l.IDs)+len(l.Roles) > 0 {
			t.Errorf("Subjects: %v, %v", l, err)
		}
		if l, err := tenant.Facts(ctx, plan, 0); err == nil || len(l) > 0 {
			t.Errorf("Facts: %v, %v", l, err)
		}
		if tenant.Add(ctx, owner) == nil || tenant.Remove(ctx, owner) == nil {
			t.Error("wrote")
		}
		if _, err := tenant.Forget(ctx, plan); err == nil {
			t.Error("forgot")
		}
	}
}

// failing is a store that fails in one way or another.
type failing struct{ err, readErr error }

func (f failing) View(_ context.Context, _ string, fn func(badge.View) error) error {
	if f.err != nil {
		return f.err
	}
	return fn(f)
}
func (f failing) Write(context.Context, string, badge.Changes) error {
	return errors.Join(f.err, f.readErr)
}
func (f failing) Forget(context.Context, string, badge.Ref) (int64, error) {
	return 0, errors.Join(f.err, f.readErr)
}
func (f failing) ByObject(context.Context, []badge.ByObject, int) ([][]badge.Ref, error) {
	return nil, f.readErr
}
func (f failing) BySubject(context.Context, []badge.BySubject, int) ([][]string, error) {
	return nil, f.readErr
}

// lying is a store that answers every lookup with somebody else's facts.
type lying struct{ failing }

func (lying) View(_ context.Context, _ string, fn func(badge.View) error) error { return fn(lying{}) }
func (lying) ByObject(_ context.Context, lookups []badge.ByObject, _ int) ([][]badge.Ref, error) {
	return slices.Repeat([][]badge.Ref{{badge.Object("user", "bob"), badge.Object("robot", "r"), badge.Set("group", "g", "boss")}}, len(lookups)), nil
}

// TestLyingStore checks that an answer about another subject is not taken
// for one about the caller.
func TestLyingStore(t *testing.T) {
	az, err := badge.New(driveModel(t), lying{}, badge.Limits{})
	if err != nil {
		t.Fatal(err)
	}
	if ok, err := az.Tenant("acme").Check(t.Context(), user("ann"), "view", plan); ok || err != nil {
		t.Errorf("Check = %v, %v", ok, err)
	}
	if l, err := az.Tenant("acme").Subjects(t.Context(), "view", plan, "user", 0); !slices.Equal(l.IDs, []string{"bob"}) || err != nil {
		t.Errorf("Subjects = %v, %v", l, err)
	}
}

func TestCheckEach(t *testing.T) {
	acme := setup(t, badge.Limits{}, "document:plan#owner@user:ann")
	got, err := acme.CheckEach(t.Context(), user("ann"), []badge.Query{
		{Action: "edit", Object: plan}, {Action: "fly", Object: plan}, {Action: "view", Object: badge.Object("document", "x")},
		{Action: "view", Object: badge.Object("document", "a b")}, {Action: "view", Object: plan}, {Action: "edit", Object: plan},
	})
	if !slices.Equal(got, []bool{true, false, false, false, true, true}) {
		t.Fatalf("got %v", got)
	}
	if !errors.Is(err, badge.ErrUnknown) || !errors.Is(err, badge.ErrInvalid) || !strings.Contains(err.Error(), "query 1: ") || !strings.Contains(err.Error(), "query 3: ") {
		t.Fatalf("got %v", err)
	}
	if got, err := acme.CheckEach(t.Context(), user("ann"), nil); len(got) != 0 || err != nil {
		t.Fatalf("no queries: %v, %v", got, err)
	}
	got, err = acme.CheckEach(t.Context(), user("ann", "admin"), slices.Repeat([]badge.Query{{Action: "view", Object: plan}}, badge.MaxQueries+1))
	if !errors.Is(err, badge.ErrInvalid) || slices.Contains(got, true) {
		t.Fatalf("too many queries: %v", err)
	}
}

// chain returns facts that nest n groups, user:ann in the innermost.
func chain(n int) []string {
	out := []string{"document:plan#viewer@group:1#member", fmt.Sprintf("group:%d#member@user:ann", n)}
	for i := 1; i < n; i++ {
		out = append(out, fmt.Sprintf("group:%d#member@group:%d#member", i, i+1))
	}
	return out
}

func TestLimits(t *testing.T) {
	groups := func(n int) (out []string) {
		for i := range n {
			out = append(out, fmt.Sprintf("document:plan#viewer@group:%03d#member", i))
		}
		return append(out, fmt.Sprintf("group:%03d#member@user:ann", n-1))
	}
	tests := []struct {
		name   string
		limits badge.Limits
		facts  []string
		check  bool // Check allows; else it fails with ErrLimit
		list   bool // Objects lists the document; else it fails too
	}{
		{"depth fits", badge.Limits{Depth: 5}, chain(4), true, true},
		{"too deep", badge.Limits{Depth: 5}, chain(5), false, false},
		{"default depth", badge.Limits{}, chain(31), true, true},
		{"beyond the default depth", badge.Limits{}, chain(32), false, false},
		{"breadth fits", badge.Limits{Breadth: 10}, groups(10), true, true},
		{"too broad", badge.Limits{Breadth: 10}, groups(11), false, true},
		{"nodes fit", badge.Limits{Nodes: 14}, groups(10), true, true},
		{"too many nodes", badge.Limits{Nodes: 13}, groups(10), false, true},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			acme := setup(t, tt.limits, tt.facts...)
			ok, err := acme.Check(t.Context(), user("ann"), "view", plan)
			if ok != tt.check || errors.Is(err, badge.ErrLimit) == tt.check {
				t.Errorf("Check = %v, %v", ok, err)
			}
			e, err := acme.Explain(t.Context(), user("ann"), "view", plan)
			if e.Allowed != tt.check || errors.Is(err, badge.ErrLimit) == tt.check || (e.Error == "") != tt.check {
				t.Errorf("Explain = %v, %v", e, err)
			}
			subjects, err := acme.Subjects(t.Context(), "view", plan, "user", 5)
			if (len(subjects.IDs) == 1) != tt.check || errors.Is(err, badge.ErrLimit) == tt.check {
				t.Errorf("Subjects = %v, %v", subjects, err)
			}
			objects, err := acme.Objects(t.Context(), user("ann"), "view", "document", 5)
			if (len(objects.IDs) == 1) != tt.list || errors.Is(err, badge.ErrLimit) == tt.list {
				t.Errorf("Objects = %v, %v", objects, err)
			}
			// What a limit cuts off does not take away what was found.
			if err := acme.Add(t.Context(), fact(t, "document:plan#owner@user:ann")); err != nil {
				t.Fatal(err)
			}
			if ok, err := acme.Check(t.Context(), user("ann"), "view", plan); !ok || err != nil {
				t.Errorf("Check of the owner = %v, %v", ok, err)
			}
		})
	}
	for _, l := range []badge.Limits{{Depth: -1}, {Breadth: -1}, {Nodes: -1}, {Nodes: 1 << 40}} {
		if _, err := badge.New(driveModel(t), &badge.Memory{}, l); !errors.Is(err, badge.ErrInvalid) {
			t.Errorf("limits %+v: %v", l, err)
		}
	}
	if _, err := badge.New(nil, &badge.Memory{}, badge.Limits{}); !errors.Is(err, badge.ErrInvalid) {
		t.Errorf("nil model: %v", err)
	}
	if _, err := badge.New(driveModel(t), nil, badge.Limits{}); !errors.Is(err, badge.ErrInvalid) {
		t.Errorf("nil store: %v", err)
	}
}

// TestWalkLimits runs the walk from the caller into its own limits.
func TestWalkLimits(t *testing.T) {
	var facts []string
	for i := range 20 {
		facts = append(facts, fmt.Sprintf("group:%02d#member@user:ann", i), fmt.Sprintf("document:%02d#viewer@group:%02d#member", i, i))
	}
	for _, limits := range []badge.Limits{{Breadth: 5}, {Nodes: 12}} {
		list, err := setup(t, limits, facts...).Objects(t.Context(), user("ann"), "view", "document", 5)
		if !errors.Is(err, badge.ErrLimit) || len(list.IDs) == 0 || len(list.IDs) > 5 {
			t.Errorf("limits %+v: %v, %v", limits, list, err)
		}
	}
}

// TestCheckEachBudget checks that many queries share ten times Nodes.
func TestCheckEachBudget(t *testing.T) {
	acme := setup(t, badge.Limits{Nodes: 8}, "document:0#owner@user:ann")
	queries := make([]badge.Query, 100)
	for i := range queries {
		queries[i] = badge.Query{Action: "view", Object: badge.Object("document", fmt.Sprint(i))}
	}
	got, err := acme.CheckEach(t.Context(), user("ann"), queries)
	if !got[0] || !errors.Is(err, badge.ErrLimit) || strings.Contains(err.Error(), "query 5:") || !strings.Contains(err.Error(), "query 99:") {
		t.Fatalf("got %v, %v", got[0], err)
	}
}

func TestCycles(t *testing.T) {
	acme := setup(t, badge.Limits{},
		"group:a#member@group:b#member", "group:b#member@group:c#member", "group:c#member@group:a#member", "group:b#member@user:ann",
		"group:self#member@group:self#member", "document:plan#viewer@group:self#member", "document:plan#viewer@group:a#member",
		"folder:x#parent@folder:y", "folder:y#parent@folder:x", "document:plan#parent@folder:x", "folder:y#owner@user:bob")
	for caller, want := range map[string]bool{"ann": true, "bob": true, "eve": false} {
		if ok, err := acme.Check(t.Context(), user(caller), "view", plan); ok != want || err != nil {
			t.Errorf("%s: %v, %v", caller, ok, err)
		}
		list, err := acme.Objects(t.Context(), user(caller), "view", "document", 0)
		if (len(list.IDs) == 1) != want || err != nil {
			t.Errorf("%s: %v, %v", caller, list, err)
		}
	}
	list, err := acme.Subjects(t.Context(), "view", plan, "user", 0)
	if !slices.Equal(list.IDs, []string{"ann", "bob"}) || err != nil {
		t.Errorf("subjects %v, %v", list, err)
	}
}

func TestLists(t *testing.T) {
	ctx := t.Context()
	acme := setup(t, badge.Limits{}, "document:a#owner@user:ann", "document:b#viewer@group:g#member", "group:g#member@user:ann",
		"group:g#member@user:bob", "group:g#member@user:cat", "document:c#parent@folder:f", "document:d#owner@user:bob")
	if l, err := acme.Objects(ctx, user("ann"), "view", "document", 2); !slices.Equal(l.IDs, []string{"a", "b"}) || l.Every || err != nil {
		t.Errorf("got %v, %v", l, err)
	}
	if l, err := acme.Objects(ctx, user("ann"), "view", "document", 1); len(l.IDs) != 1 || !errors.Is(err, badge.ErrLimit) {
		t.Errorf("cut at 1: %v, %v", l, err)
	}
	if l, err := acme.Objects(ctx, user("eve", "admin"), "edit", "document", 1); !l.Every || l.IDs != nil || err != nil {
		t.Errorf("admin: %v, %v", l, err)
	}
	if l, err := acme.Objects(ctx, user("eve", "auditor"), "view", "document", 0); l.Every || !slices.Equal(l.IDs, []string{"c"}) || err != nil {
		t.Errorf("auditor: %v, %v", l, err)
	}
	if l, err := acme.Subjects(ctx, "view", badge.Object("document", "b"), "user", 3); !slices.Equal(l.IDs, []string{"ann", "bob", "cat"}) ||
		!slices.Equal(l.Roles, []string{"admin", "manager"}) || err != nil {
		t.Errorf("got %v, %v", l, err)
	}
	if l, err := acme.Subjects(ctx, "view", badge.Object("document", "b"), "user", 2); len(l.IDs) != 2 || !errors.Is(err, badge.ErrLimit) {
		t.Errorf("cut at 2: %v, %v", l, err)
	}
	for _, limit := range []int{-1, 1 << 40} {
		if _, err := acme.Objects(ctx, user("ann"), "view", "document", limit); !errors.Is(err, badge.ErrInvalid) {
			t.Errorf("limit %d: %v", limit, err)
		}
		if _, err := acme.Subjects(ctx, "view", plan, "user", limit); !errors.Is(err, badge.ErrInvalid) {
			t.Errorf("limit %d: %v", limit, err)
		}
		if _, err := acme.Facts(ctx, plan, limit); !errors.Is(err, badge.ErrInvalid) {
			t.Errorf("limit %d: %v", limit, err)
		}
	}
	if _, err := acme.Subjects(ctx, "view", plan, "robot", 0); !errors.Is(err, badge.ErrUnknown) {
		t.Errorf("unknown type: %v", err)
	}
	if _, err := acme.Subjects(ctx, "fly", plan, "user", 0); !errors.Is(err, badge.ErrUnknown) {
		t.Errorf("unknown action: %v", err)
	}
}

func TestFacts(t *testing.T) {
	ctx := t.Context()
	acme := setup(t, badge.Limits{}, "document:plan#viewer@group:g#member", "document:plan#viewer@user:ann", "document:plan#owner@user:bob", "group:g#member@user:cat")
	facts, err := acme.Facts(ctx, plan, 3)
	if want := "[document:plan#owner@user:bob document:plan#viewer@user:ann document:plan#viewer@group:g#member]"; fmt.Sprint(facts) != want || err != nil {
		t.Errorf("got %v, %v", facts, err)
	}
	facts, err = acme.Facts(ctx, plan, 1)
	if len(facts) != 1 || !errors.Is(err, badge.ErrLimit) {
		t.Errorf("cut at 1: %v, %v", facts, err)
	}
	if facts, err := acme.Facts(ctx, badge.Object("user", "ann"), 0); facts != nil || err != nil {
		t.Errorf("user: %v, %v", facts, err)
	}
	if _, err := acme.Facts(ctx, badge.Object("robot", "x"), 0); !errors.Is(err, badge.ErrUnknown) {
		t.Errorf("unknown type: %v", err)
	}
	if n, err := acme.Forget(ctx, badge.Object("group", "g")); n != 2 || err != nil {
		t.Errorf("forgot %d, %v", n, err)
	}
	if _, err := acme.Forget(ctx, badge.Object("robot", "x")); !errors.Is(err, badge.ErrUnknown) {
		t.Errorf("forgot an unknown type: %v", err)
	}
	if _, err := acme.Forget(ctx, badge.Set("group", "g", "member")); !errors.Is(err, badge.ErrInvalid) {
		t.Errorf("forgot a set: %v", err)
	}
}

func TestWriteErrors(t *testing.T) {
	acme := setup(t, badge.Limits{})
	good := fact(t, "document:plan#owner@user:ann")
	tests := []struct {
		name string
		fact badge.Fact
		want error
	}{
		{"zero", badge.Fact{}, badge.ErrInvalid},
		{"set as object", badge.Fact{Object: badge.Set("document", "plan", "viewer"), Relation: "owner", Subject: good.Subject}, badge.ErrInvalid},
		{"malformed relation", badge.Fact{Object: plan, Relation: "own er", Subject: good.Subject}, badge.ErrInvalid},
		{"malformed subject", badge.Fact{Object: plan, Relation: "owner", Subject: badge.Object("user", "")}, badge.ErrInvalid},
		{"unknown type", fact(t, "file:plan#owner@user:ann"), badge.ErrUnknown},
		{"unknown relation", fact(t, "document:plan#boss@user:ann"), badge.ErrUnknown},
		{"permission", fact(t, "document:plan#view@user:ann"), badge.ErrInvalid},
		{"subject type", fact(t, "document:plan#owner@folder:x"), badge.ErrInvalid},
		{"subject set", fact(t, "document:plan#owner@group:x#member"), badge.ErrInvalid},
		{"unknown subject set", fact(t, "document:plan#viewer@group:x#boss"), badge.ErrInvalid},
	}
	for _, tt := range tests {
		if err := acme.Add(t.Context(), good, tt.fact); !errors.Is(err, tt.want) {
			t.Errorf("%s: added with %v", tt.name, err)
		}
		if err := acme.Remove(t.Context(), good, tt.fact); !errors.Is(err, tt.want) {
			t.Errorf("%s: removed with %v", tt.name, err)
		}
	}
	if err := acme.Write(t.Context(), badge.Changes{Add: []badge.Fact{good}, Remove: []badge.Fact{good}}); !errors.Is(err, badge.ErrInvalid) {
		t.Errorf("added and removed: %v", err)
	}
	if err := acme.Add(t.Context(), slices.Repeat([]badge.Fact{good}, badge.MaxChanges+1)...); !errors.Is(err, badge.ErrInvalid) {
		t.Errorf("too many: %v", err)
	}
	if err := acme.Add(t.Context()); err != nil {
		t.Errorf("nothing to add: %v", err)
	}
	if facts, err := acme.Facts(t.Context(), plan, 0); len(facts) > 0 || err != nil {
		t.Errorf("left %v, %v", facts, err)
	}
}

// TestStaleFacts checks that facts written under an older model count for
// nothing once the model no longer allows them.
func TestStaleFacts(t *testing.T) {
	store := &badge.Memory{}
	types := func(viewers ...string) []badge.Type {
		return []badge.Type{
			{Name: "user"}, {Name: "robot"},
			{Name: "group", Relations: []badge.Relation{{Name: "member", Subjects: []string{"user"}}, {Name: "guest", Subjects: []string{"user"}}}},
			{Name: "folder", Relations: []badge.Relation{{Name: "viewer", Subjects: []string{"user"}}}},
			{Name: "shelf", Relations: []badge.Relation{{Name: "viewer", Subjects: []string{"user"}}}},
			{Name: "document",
				Relations:   []badge.Relation{{Name: "viewer", Subjects: viewers[1:]}, {Name: "parent", Subjects: viewers[:1]}},
				Permissions: []badge.Permission{{Name: "view", Any: []string{"viewer", "parent.viewer"}}}},
		}
	}
	tenant := func(types []badge.Type) badge.Tenant {
		m, err := badge.NewModel(types)
		if err != nil {
			t.Fatal(err)
		}
		az, err := badge.New(m, store, badge.Limits{})
		if err != nil {
			t.Fatal(err)
		}
		return az.Tenant("acme")
	}
	ctx := t.Context()
	before := tenant(types("shelf", "user", "robot", "group#guest"))
	for _, f := range []string{"document:plan#viewer@user:ann", "document:plan#viewer@robot:r", "document:plan#viewer@group:g#guest", "group:g#guest@user:bob",
		"group:g#member@user:cat", "document:plan#parent@shelf:s", "shelf:s#viewer@user:dan"} {
		if err := before.Add(ctx, fact(t, f)); err != nil {
			t.Fatal(err)
		}
	}
	after := tenant(types("folder", "user", "group#member"))
	robot := badge.Caller{Subject: badge.Object("robot", "r")}
	for _, tt := range []struct {
		caller     badge.Caller
		old, fresh bool
	}{{user("ann"), true, true}, {robot, true, false}, {user("bob"), true, false}, {user("cat"), false, false}, {user("dan"), true, false}} {
		for tenant, want := range map[badge.Tenant]bool{before: tt.old, after: tt.fresh} {
			ok, err := tenant.Check(ctx, tt.caller, "view", plan)
			if ok != want || err != nil {
				t.Errorf("%v: %v, %v, want %v", tt.caller, ok, err, want)
			}
			if l, err := tenant.Objects(ctx, tt.caller, "view", "document", 0); (len(l.IDs) == 1) != want || err != nil {
				t.Errorf("%v: %v, %v, want %v", tt.caller, l, err, want)
			}
		}
	}
	if facts, err := after.Facts(ctx, plan, 0); fmt.Sprint(facts) != "[document:plan#viewer@user:ann]" || err != nil {
		t.Errorf("facts %v, %v", facts, err)
	}
	if n, err := after.Forget(ctx, plan); n != 4 || err != nil {
		t.Errorf("forgot %d, %v", n, err)
	}
}

func TestExplain(t *testing.T) {
	acme := setup(t, badge.Limits{}, "document:plan#parent@folder:eng", "folder:eng#viewer@group:core#member", "folder:eng#viewer@group:ops#member", "group:core#member@user:ann")
	tests := []struct {
		caller badge.Caller
		action string
		object badge.Ref
		text   string
		json   string
	}{
		{user("ann"), "view", plan, `
user:ann may view document:plan in tenant acme
  document:plan#view includes parent.view, and there is document:plan#parent@folder:eng
  folder:eng#view includes viewer
  folder:eng#viewer has group:core#member
  group:core#member has user:ann`,
			`{"tenant":"acme","subject":"user:ann","action":"view","object":"document:plan","allowed":true,"steps":[` +
				`{"set":"document:plan#view","rule":"parent.view","fact":"document:plan#parent@folder:eng"},` +
				`{"set":"folder:eng#view","rule":"viewer"},` +
				`{"set":"folder:eng#viewer","fact":"folder:eng#viewer@group:core#member"},` +
				`{"set":"group:core#member","fact":"group:core#member@user:ann"}]}`},
		{user("eve", "guest", "admin"), "view", plan, `
user:eve may view document:plan in tenant acme
  document:plan#view includes edit
  document:plan#edit is granted by role admin, which inherits manager`,
			`{"tenant":"acme","subject":"user:eve","roles":["guest","admin"],"action":"view","object":"document:plan","allowed":true,"steps":[` +
				`{"set":"document:plan#view","rule":"edit"},{"set":"document:plan#edit","roles":["admin","manager"]}],"unknownRoles":["guest"]}`},
		{user("eve"), "view", badge.Object("folder", "eng"), `
user:eve may not view folder:eng in tenant acme
  folder:eng#viewer: 2 facts followed
  folder:eng#owner: no match
  folder:eng#parent: no match
    group:core#member: no match
    group:ops#member: no match`, ""},
		{badge.Caller{Subject: badge.Object("folder", "eng")}, "view", plan, `
folder:eng may not view document:plan in tenant acme
  no relation leads there from the subject's type, and no role grants it`,
			`{"tenant":"acme","subject":"folder:eng","action":"view","object":"document:plan","allowed":false}`},
		{user("a\nb"), "x y", plan, `
"user:a\nb" may not "x y" document:plan in tenant acme: badge: invalid: ID "a\nb" of type user`, ""},
	}
	for _, tt := range tests {
		e, err := acme.Explain(t.Context(), tt.caller, tt.action, tt.object)
		if err != nil && e.Error == "" {
			t.Fatal(err)
		}
		if got := "\n" + e.String(); got != tt.text {
			t.Errorf("got %s\nwant %s", got, tt.text)
		}
		b, err := json.Marshal(e)
		if err != nil || tt.json != "" && string(b) != tt.json {
			t.Errorf("got %s, %v\nwant %s", b, err, tt.json)
		}
		var back badge.Explanation
		if err := json.Unmarshal(b, &back); e.Error == "" && (err != nil || !reflect.DeepEqual(back, e)) {
			t.Errorf("read back %+v, %v", back, err)
		}
	}
	// A denial that looked far lists the first lookups and counts the rest.
	var facts []badge.Fact
	for i := range 1500 {
		facts = append(facts, fact(t, fmt.Sprintf("group:%d#member@group:%d#member", i/3, i+1)))
	}
	facts = append(facts, fact(t, "document:big#viewer@group:0#member"))
	if err := acme.Add(t.Context(), facts...); err != nil {
		t.Fatal(err)
	}
	e, err := acme.Explain(t.Context(), user("eve"), "view", badge.Object("document", "big"))
	if err != nil || len(e.Tried) != 1000 || e.Omitted < 500 || !strings.HasSuffix(e.String(), fmt.Sprintf("and %d more lookups", e.Omitted)) || !strings.Contains(e.String(), ": 1 fact followed") {
		t.Errorf("tried %d, omitted %d, %v", len(e.Tried), e.Omitted, err)
	}
}

func TestNewSQLErrors(t *testing.T) {
	if _, err := badge.NewSQL(nil, badge.SQLConfig{Dialect: badge.Postgres}); !errors.Is(err, badge.ErrInvalid) {
		t.Errorf("nil database: %v", err)
	}
}
