package badge

import (
	"cmp"
	"context"
	"maps"
	"slices"
	"sync"
)

// Memory is a [Store] that keeps facts in memory, for tests, examples and
// facts that are derived at start. It is safe for concurrent use, and its
// zero value is empty and ready. A write waits until running views end, so a
// function passed to View must not write to the same store.
type Memory struct {
	mu      sync.RWMutex
	tenants map[string]*memoryTenant
}

var _ Store = (*Memory)(nil)

// memoryTenant holds each fact twice: under its object and relation, and
// under its subject.
type memoryTenant struct {
	subjects map[Ref][]Ref          // object#relation to its sorted subjects
	objects  map[BySubject][]string // to sorted object IDs
}

// View implements [Store]. All reads see the same state.
func (m *Memory) View(ctx context.Context, tenant string, fn func(View) error) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.RLock()
	defer m.mu.RUnlock()
	t := m.tenants[tenant]
	if t == nil {
		t = &memoryTenant{}
	}
	return fn(memoryView{t})
}

// Write implements [Store].
func (m *Memory) Write(ctx context.Context, tenant string, c Changes) error {
	if err := ctx.Err(); err != nil {
		return err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.tenants[tenant]
	if t == nil {
		t = &memoryTenant{subjects: map[Ref][]Ref{}, objects: map[BySubject][]string{}}
		if m.tenants == nil {
			m.tenants = map[string]*memoryTenant{}
		}
		m.tenants[tenant] = t
	}
	for _, f := range c.Remove {
		t.remove(f)
	}
	for _, f := range c.Add {
		set, by := f.keys()
		insert(t.subjects, set, f.Subject, compareRefs)
		insert(t.objects, by, f.Object.ID, cmp.Compare[string])
	}
	return nil
}

// Forget implements [Store].
func (m *Memory) Forget(ctx context.Context, tenant string, object Ref) (int64, error) {
	if err := ctx.Err(); err != nil {
		return 0, err
	}
	m.mu.Lock()
	defer m.mu.Unlock()
	t := m.tenants[tenant]
	if t == nil {
		return 0, nil
	}
	var drop []Fact
	for set, subjects := range t.subjects {
		for _, s := range subjects {
			if set.object() == object || s.object() == object {
				drop = append(drop, Fact{Object: set.object(), Relation: set.Relation, Subject: s})
			}
		}
	}
	for _, f := range drop {
		t.remove(f)
	}
	return int64(len(drop)), nil
}

func (t *memoryTenant) remove(f Fact) {
	set, by := f.keys()
	remove(t.subjects, set, f.Subject, compareRefs)
	remove(t.objects, by, f.Object.ID, cmp.Compare[string])
}

// keys returns where a memoryTenant keeps f.
func (f Fact) keys() (Ref, BySubject) {
	return Ref{Type: f.Object.Type, ID: f.Object.ID, Relation: f.Relation},
		BySubject{ObjectType: f.Object.Type, Relation: f.Relation, Subject: f.Subject}
}

func insert[K, V comparable](m map[K][]V, key K, v V, compare func(a, b V) int) {
	s := m[key]
	if i, found := slices.BinarySearchFunc(s, v, compare); !found {
		m[key] = slices.Insert(s, i, v)
	}
}

func remove[K, V comparable](m map[K][]V, key K, v V, compare func(a, b V) int) {
	s := m[key]
	i, found := slices.BinarySearchFunc(s, v, compare)
	if !found {
		return
	}
	if len(s) == 1 {
		delete(m, key)
		return
	}
	m[key] = slices.Delete(s, i, i+1)
}

// compareRefs orders references by relation, type and ID, which puts single
// objects before sets.
func compareRefs(a, b Ref) int {
	return cmp.Or(cmp.Compare(a.Relation, b.Relation), cmp.Compare(a.Type, b.Type), cmp.Compare(a.ID, b.ID))
}

type memoryView struct{ t *memoryTenant }

func (v memoryView) ByObject(ctx context.Context, lookups []ByObject, limit int) ([][]Ref, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([][]Ref, len(lookups))
	for i, l := range lookups {
		all := v.t.subjects[Ref{Type: l.Object.Type, ID: l.Object.ID, Relation: l.Relation}]
		// The first subject at or after a reference, in sorted order.
		from := func(r Ref) int { i, _ := slices.BinarySearchFunc(all, r, compareRefs); return i }
		switch l.Want {
		case WantSubject:
			if _, found := slices.BinarySearchFunc(all, l.Subject, compareRefs); found {
				out[i] = []Ref{l.Subject}
			}
			continue
		case WantObjects:
			all = all[:from(Ref{Relation: "\x00"})]
			if typ := l.Subject.Type; typ != "" {
				all = all[from(Ref{Type: typ}):]
				all = all[:from(Ref{Type: typ + "\x00"})]
			}
		case WantSets:
			all = all[from(Ref{Relation: "\x00"}):]
		}
		out[i] = slices.Clone(all[:min(limit, len(all))])
	}
	return out, nil
}

func (v memoryView) BySubject(ctx context.Context, lookups []BySubject, limit int) ([][]string, error) {
	if err := ctx.Err(); err != nil {
		return nil, err
	}
	out := make([][]string, len(lookups))
	for i, l := range lookups {
		ids := v.t.objects[l]
		if l.Subject.ID == "" {
			found := map[string]struct{}{}
			for key, some := range v.t.objects {
				key.Subject.ID = ""
				if key == l {
					for _, id := range some {
						found[id] = struct{}{}
					}
				}
			}
			ids = slices.Sorted(maps.Keys(found))
		}
		out[i] = slices.Clone(ids[:min(limit, len(ids))])
	}
	return out, nil
}
