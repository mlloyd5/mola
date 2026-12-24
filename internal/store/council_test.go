package store

import (
	"errors"
	"maps"
	"testing"
	"time"
)

func TestCouncilClaims(t *testing.T) {
	ctx := t.Context()
	s, err := Open(":memory:")
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	check := func(err error) {
		t.Helper()
		if err != nil {
			t.Fatal(err)
		}
	}
	claim := func(name string, when CouncilWhen, attempts int, want bool) {
		t.Helper()
		n, ok, err := s.ClaimCouncil(ctx, "k", "t-1", name, when)
		check(err)
		if ok != want || n != attempts {
			t.Fatalf("claim %s: %v after %d attempts", name, ok, n)
		}
	}
	read := func() CouncilRecord {
		t.Helper()
		r, ok, err := s.Council(ctx, "k")
		check(err)
		if !ok {
			t.Fatal("no record")
		}
		return r
	}
	if _, ok, err := s.Council(ctx, "k"); ok || err != nil {
		t.Fatal(ok, err)
	}

	claim("a", CouncilDue, 0, true)
	claim("b", CouncilAgain, 0, false)
	if r := read(); !r.Judging || r.Verdict != nil {
		t.Fatalf("%+v", r)
	}
	check(s.RenewCouncil(ctx, "k", "a"))
	check(s.ReleaseCouncil(ctx, "k", "a")) // interrupted
	claim("a", CouncilDue, 0, true)
	check(s.FailCouncil(ctx, "k", "a", "r1", "rate limited", time.Now().Add(time.Hour)))
	if r := read(); r.Judging || r.Verdict != nil || r.Error != "rate limited" || r.Attempts != 1 || r.RetryAt.IsZero() || r.RunID != "r1" {
		t.Fatalf("%+v", r)
	}
	claim("b", CouncilDue, 0, false) // not yet
	claim("b", CouncilNow, 1, true)
	check(s.FailCouncil(ctx, "k", "b", "r2", "down", time.Now().Add(-time.Second)))
	claim("c", CouncilDue, 2, true)
	check(s.FailCouncil(ctx, "k", "c", "r3", "down", time.Time{}))
	claim("d", CouncilDue, 0, false) // given up
	claim("d", CouncilNow, 3, true)

	// A claim that wasn't renewed can be taken over, and then can't save.
	if _, err := s.db.Exec(`UPDATE council_verdicts SET claimed_until = 1`); err != nil {
		t.Fatal(err)
	}
	claim("e", CouncilNow, 3, true)
	if err := s.SaveVerdict(ctx, "k", "d", "r4", map[string]string{"effort": "hard"}); !errors.Is(err, ErrCouncilClaim) {
		t.Fatal(err)
	}
	easy := map[string]string{"effort": "easy"}
	check(s.SaveVerdict(ctx, "k", "e", "r5", easy))
	if r := read(); !maps.Equal(r.Verdict, easy) || r.Judging || r.Error != "" || r.RunID != "r5" {
		t.Fatalf("%+v", r)
	}

	// A judged ticket is judged again only when asked, and a failure then
	// leaves the verdict alone.
	claim("f", CouncilNow, 0, false)
	claim("f", CouncilAgain, 0, true)
	check(s.FailCouncil(ctx, "k", "f", "r6", "down", time.Now()))
	if r := read(); !maps.Equal(r.Verdict, easy) || r.Error != "" || r.RunID != "r5" || r.Judging {
		t.Fatalf("%+v", r)
	}
	claim("g", CouncilAgain, 0, true)
	check(s.SaveVerdict(ctx, "k", "g", "r7", map[string]string{}))
	if r := read(); r.Verdict == nil || len(r.Verdict) != 0 {
		t.Fatalf("a split isn't the same as no verdict: %+v", r)
	}
}
