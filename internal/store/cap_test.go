package store

import (
	"context"
	"errors"
	"fmt"
	"math"
	"sync"
	"testing"
	"time"
)

// spender starts and ends calls of one run.
type spender struct {
	*testing.T
	s   *Store
	seq int
}

func newSpender(t *testing.T) *spender {
	s, _ := openT(t)
	started(t, s, "r")
	return &spender{T: t, s: s}
}

func (p *spender) call(agent string, cap float64) Invocation {
	p.seq++
	return Invocation{RunID: "r", Seq: p.seq, Branch: -1, Step: "s", Agent: agent, Harness: "claude-code", Cap: cap}
}

func (p *spender) start(i Invocation) Invocation {
	p.Helper()
	if err := p.s.StartInvocation(p.Context(), i); err != nil {
		p.Fatal(err)
	}
	return i
}

func (p *spender) end(i Invocation) {
	p.Helper()
	i.Outcome = "ok"
	if err := p.s.EndInvocation(p.Context(), i); err != nil {
		p.Fatal(err)
	}
}

func (p *spender) spent(i Invocation, usd float64) {
	p.Helper()
	p.start(i)
	i.Cost, i.Known = usd, true
	p.end(i)
}

// refused expects the cap to stop a call, without a trace.
func (p *spender) refused(i Invocation, counted, need float64) {
	p.Helper()
	before := p.today()
	var e *CapError
	if err := p.s.StartInvocation(p.Context(), i); !errors.As(err, &e) || !errors.Is(err, ErrDailyCap) || !near(e.Counted, counted) || !near(e.Need, need) || e.Cap != i.Cap {
		p.Fatalf("%v, want $%v counted and $%v needed", err, counted, need)
	}
	if p.today() != before {
		p.Fatal("the refused call counts")
	}
}

func (p *spender) today() Spending {
	p.Helper()
	s, err := p.s.Today(p.Context())
	if err != nil {
		p.Fatal(err)
	}
	return s
}

func (p *spender) want(known, reserved float64) {
	p.Helper()
	if s := p.today(); !near(s.Known, known) || !near(s.Reserved, reserved) {
		p.Fatalf("%+v, want %v and %v", s, known, reserved)
	}
}

func near(a, b float64) bool { return math.Abs(a-b) < 1e-9 }

func TestDailyCap(t *testing.T) {
	p := newSpender(t)
	p.spent(p.call("a", 3), 0.5)
	p.want(0.5, 0)
	first := p.start(p.call("a", 3)) // reserves $1 while it runs
	p.want(0.5, 1)
	p.start(p.call("a", 3))
	p.refused(p.call("a", 3), 2.5, 1)
	p.start(p.call("a", 0)) // without a cap nothing is refused
	first.Cost, first.Known = 4, true
	p.end(first) // above its reservation, and above the cap
	p.want(4.5, 2)
	p.refused(p.call("b", 5), 6.5, 1)
	// What costs nothing goes on.
	free := p.call("e", 3)
	free.Harness, free.Free = "echo", true
	p.start(free)
	p.want(4.5, 2)
}

func TestRoomForExactlyTheCap(t *testing.T) {
	p := newSpender(t)
	for range 10 {
		p.spent(p.call("a", 2), 0.1)
	}
	p.start(p.call("a", 2))
	p.refused(p.call("a", 2), 2, 1)
}

func TestReservations(t *testing.T) {
	p := newSpender(t)
	reserve := func(limit, cap, want float64) {
		t.Helper()
		if got, err := p.s.Reserve(t.Context(), Invocation{Agent: "a", Limit: limit, Cap: cap}); err != nil || !near(got, want) {
			t.Fatal(got, err, "want", want)
		}
	}
	reserve(0, 0, 1)
	reserve(0.2, 20, 1)
	reserve(3, 20, 3)
	reserve(3, 2, 2)       // a cap below it must not stop everything
	reserve(0, 0.25, 0.25) // not even below $1
	p.spent(p.call("other", 0), 9)
	unknown := p.start(p.call("a", 0))
	unknown.Cost = 8 // but not known
	p.end(unknown)
	reserve(0, 20, 1)
	p.spent(p.call("a", 0), 5)
	p.spent(p.call("a", 0), 2)
	reserve(0, 20, 5)
	reserve(7, 20, 7)
	reserve(2, 20, 2) // the agent's CLI keeps the limit, whatever was before it
	reserve(0, 4, 4)
	for days, want := range map[int]float64{ReserveDays - 1: 5, ReserveDays + 1: 1} {
		if _, err := p.s.db.Exec("UPDATE invocations SET started_at=?", time.Now().AddDate(0, 0, -days).UTC().Format(time.RFC3339Nano)); err != nil {
			t.Fatal(err)
		}
		reserve(0, 20, want)
	}
	if got, err := p.s.Reserve(t.Context(), Invocation{Agent: "a", Limit: 7, Free: true}); err != nil || got != 0 {
		t.Fatal(got, err)
	}
}

func TestCapBelowOneCall(t *testing.T) {
	p := newSpender(t)
	p.spent(p.call("a", 0.5), 0.2)
	p.refused(p.call("a", 0.5), 0.2, 0.5)
	p = newSpender(t)
	p.start(p.call("a", 0.5)) // one call always fits into an unused day
}

func TestWhatACallCountsAs(t *testing.T) {
	for _, c := range []struct {
		name            string
		call            Invocation
		known, reserved float64
	}{
		{"known", Invocation{Cost: 0.3, Known: true, Input: 5}, 0.3, 0},
		{"unknown", Invocation{Input: 5}, 0, 2},
		{"unknown, but at least", Invocation{Cost: 3}, 3, 0},
		{"unknown, partly", Invocation{Cost: 0.5}, 0.5, 1.5},
		{"0 with input", Invocation{Known: true, Input: 5}, 0, 2},
		{"0 with output", Invocation{Known: true, Output: 5}, 0, 2},
		{"0 with cached input", Invocation{Known: true, CacheRead: 5}, 0, 2},
		{"0 without tokens", Invocation{Known: true}, 0, 0},
		// mola.yaml has the prices, so the project can't lower what counts.
		{"0 by the project's prices", Invocation{Known: true, Estimated: true, Input: 5}, 0, 1},
		{"little by the project's prices", Invocation{Cost: 0.2, Known: true, Estimated: true, Input: 5}, 0.2, 0.8},
		{"much by the project's prices", Invocation{Cost: 1.5, Known: true, Estimated: true, Input: 5}, 1.5, 0},
		{"estimated without tokens", Invocation{Known: true, Estimated: true}, 0, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			p := newSpender(t)
			i := p.call("a", 0)
			i.Limit = 2
			p.start(i)
			p.want(0, 2)
			i.Cost, i.Known, i.Estimated, i.Input, i.Output, i.CacheRead = c.call.Cost, c.call.Known, c.call.Estimated, c.call.Input, c.call.Output, c.call.CacheRead
			p.end(i)
			p.want(c.known, c.reserved)
		})
	}
	// Nobody knows what a call had cost when its worker disappeared.
	p := newSpender(t)
	p.start(p.call("a", 0))
	at := time.Now()
	if err := p.s.FinishRun(t.Context(), &Run{ID: "r", Status: StatusFailed, FinishedAt: &at}); err != nil {
		t.Fatal(err)
	}
	p.want(0, 1)
}

// Calls that an older Mola wrote have no reservation.
func TestCallsOfAnOlderMolaReserveADollar(t *testing.T) {
	p := newSpender(t)
	for i, harness := range []string{"claude-code", "codex", "echo"} {
		if _, err := p.s.db.Exec(`INSERT INTO invocations(run_id,seq,branch_index,step,agent,harness,model,prompt_sha256,agent_sha256,reward_mode,cost_weight,started_at)
 VALUES('r',?,-1,'s','a',?,'','','','',0,?)`, i, harness, now()); err != nil {
			t.Fatal(err)
		}
	}
	p.want(0, 2)
	if _, err := p.s.db.Exec("UPDATE invocations SET outcome='ok', cost_known=1, cost_estimated=1, cost_usd=0.25, input_tokens=5 WHERE harness='codex'"); err != nil {
		t.Fatal(err)
	}
	p.want(0.25, 1.75)
}

func TestDayStart(t *testing.T) {
	berlin, err := time.LoadLocation("Europe/Berlin")
	if err != nil {
		t.Skip(err)
	}
	for _, c := range []struct {
		now  time.Time
		want string
	}{
		{time.Date(2026, 7, 9, 12, 0, 0, 0, time.UTC), "2026-07-09T00:00:00"},
		{time.Date(2026, 1, 9, 0, 30, 0, 0, berlin), "2026-01-08T23:00:00"},
		// Days of 23 and 25 hours.
		{time.Date(2026, 3, 29, 23, 59, 0, 0, berlin), "2026-03-28T23:00:00"},
		{time.Date(2026, 10, 25, 23, 59, 0, 0, berlin), "2026-10-24T22:00:00"},
	} {
		if got := dayStart(c.now); got != c.want {
			t.Error(got, "want", c.want)
		}
	}
}

func TestOnlyTodaysCallsCount(t *testing.T) {
	p := newSpender(t)
	day := time.Date(2026, 7, 9, 0, 0, 0, 0, time.FixedZone("", 7200))
	for i, c := range []struct {
		at  time.Time
		usd float64
	}{{day.Add(-time.Nanosecond), 1}, {day, 10}, {day.Add(time.Nanosecond), 100}, {day.Add(500 * time.Millisecond), 1000}} {
		p.spent(p.call("a", 0), c.usd)
		if _, err := p.s.db.Exec("UPDATE invocations SET started_at=? WHERE seq=?", c.at.UTC().Format(ts), i+1); err != nil {
			t.Fatal(err)
		}
	}
	for _, c := range []struct {
		now  time.Time
		want float64
	}{{day.Add(time.Hour), 1110}, {day.Add(23 * time.Hour), 1110}, {day.Add(24 * time.Hour), 0}} {
		if s, err := readSpending(t.Context(), p.s.db, c.now); err != nil || s.Known != c.want {
			t.Fatal(s, err, "want", c.want)
		}
	}
}

// Every process that starts calls has the database open for itself.
func TestDailyCapBetweenProcesses(t *testing.T) {
	first, path := openT(t)
	started(t, first, "r")
	var wg sync.WaitGroup
	var mu sync.Mutex
	ok := 0
	for w := range 6 {
		wg.Go(func() {
			s, err := Open(path)
			if err != nil {
				t.Error(err)
				return
			}
			defer s.Close()
			for n := range 4 {
				err := s.StartInvocation(context.WithoutCancel(t.Context()), Invocation{RunID: "r", Seq: w, Branch: n, Step: "s", Agent: fmt.Sprint(w), Harness: "claude-code", Cap: 5})
				if err != nil && !errors.Is(err, ErrDailyCap) {
					t.Error(err)
				}
				if err == nil {
					mu.Lock()
					ok++
					mu.Unlock()
				}
			}
		})
	}
	wg.Wait()
	if s, err := first.Today(t.Context()); err != nil || ok != 5 || s.Counted() != 5 {
		t.Fatal(ok, s, err)
	}
}

func TestHitDailyCap(t *testing.T) {
	hit := &CapError{20, 19.5, 1}
	for _, c := range []struct {
		status, text string
		want         bool
	}{
		{StatusLimit, hit.Error(), true},
		{StatusFailed, hit.Error(), false},
		{StatusLimit, "max_steps 3 reached before step daily cap", false},
		{StatusLimit, "", false},
	} {
		if r := (&Run{Status: c.status, Error: c.text}); r.HitDailyCap() != c.want {
			t.Error(c)
		}
	}
}
