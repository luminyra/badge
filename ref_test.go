package badge_test

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"

	"github.com/luminyra/badge"
)

func TestParse(t *testing.T) {
	long := strings.Repeat("x", badge.MaxID)
	for _, s := range []string{
		"document:plan#viewer@user:ann", "document:plan#viewer@group:eng#member", "document:a:b#viewer@user:ann@example.com",
		"document:a@b#viewer@user:auth0|1", "t:" + long + "#r@u:1", "document:计划#viewer@user:李",
	} {
		f, err := badge.ParseFact(s)
		if err != nil || f.String() != s {
			t.Errorf("ParseFact(%q) = %v, %v", s, f, err)
		}
	}
	f, err := badge.ParseFact("document:a:b@c#viewer@user:ann@example.com")
	want := badge.Fact{Object: badge.Object("document", "a:b@c"), Relation: "viewer", Subject: badge.Object("user", "ann@example.com")}
	if err != nil || f != want {
		t.Errorf("got %+v, %v", f, err)
	}
	for _, s := range []string{
		"", "document", "document:", ":plan", "document:plan", "document:plan#viewer", "document:plan@user:ann", "document:plan#@user:ann",
		"document:plan#viewer@", "document:plan#viewer@ann", "document:plan#viewer@user:ann#", "document:plan#viewer@user:ann#a#b",
		"Document:plan#viewer@user:ann", "document:plan#view er@user:ann", "document:my plan#viewer@user:ann", "document:plan#viewer@user:*",
		"document:plan#viewer@user:a\x00b", "document:plan#viewer@user:a\nb", "document:plan#viewer@user:a\u200bb", "document:plan#viewer@user:\xff",
		"document:" + long + "x#viewer@user:ann", "document:plan#viewer@user:ann#Member", "document:plan#viewer@us-er:ann",
	} {
		f, err := badge.ParseFact(s)
		if !errors.Is(err, badge.ErrInvalid) || f != (badge.Fact{}) {
			t.Errorf("ParseFact(%q) = %v, %v", s, f, err)
		}
	}
	for _, s := range []string{"user", "user:", "user:a#", "user:a#b#c", "user:a b"} {
		if r, err := badge.ParseRef(s); !errors.Is(err, badge.ErrInvalid) || r != (badge.Ref{}) {
			t.Errorf("ParseRef(%q) = %v, %v", s, r, err)
		}
	}
	// An error repeats only the start of a long value, cut between characters.
	_, err = badge.ParseRef(strings.Repeat("é", 1<<16))
	if len(err.Error()) > 250 || strings.Contains(err.Error(), `\x`) {
		t.Errorf("error of %d bytes: %.300s", len(err.Error()), err)
	}
}

func TestJSON(t *testing.T) {
	type record struct {
		Ref  badge.Ref
		Fact badge.Fact
	}
	in := record{badge.Set("group", "eng", "member"), badge.Fact{Object: badge.Object("document", "plan"), Relation: "owner", Subject: badge.Object("user", "ann")}}
	b, err := json.Marshal(in)
	if err != nil || string(b) != `{"Ref":"group:eng#member","Fact":"document:plan#owner@user:ann"}` {
		t.Fatalf("got %s, %v", b, err)
	}
	var out record
	if err := json.Unmarshal(b, &out); err != nil || out != in {
		t.Fatalf("got %+v, %v", out, err)
	}
	for _, s := range []string{`{"Ref":"group"}`, `{"Fact":"group:eng"}`} {
		if err := json.Unmarshal([]byte(s), &out); err == nil {
			t.Errorf("decoded %s", s)
		}
	}
	if out != in {
		t.Errorf("a failed decoding changed %+v", out)
	}
}

func FuzzParse(f *testing.F) {
	f.Add("document:plan#viewer@group:eng#member")
	f.Add("a:b:c@d#e@f:g@h")
	f.Add("a:\xff#b@c:d")
	f.Fuzz(func(t *testing.T, s string) {
		if fact, err := badge.ParseFact(s); err == nil {
			if fact.String() != s {
				t.Fatalf("%q became %q", s, fact)
			}
		} else if !errors.Is(err, badge.ErrInvalid) || fact != (badge.Fact{}) {
			t.Fatalf("%q: %v, %v", s, fact, err)
		}
		if ref, err := badge.ParseRef(s); err == nil && ref.String() != s {
			t.Fatalf("%q became %q", s, ref)
		}
	})
}
