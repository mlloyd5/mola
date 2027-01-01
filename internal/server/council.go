package server

import (
	"cmp"
	"context"
	"crypto/rand"
	"errors"
	"fmt"
	"maps"
	"slices"
	"strconv"
	"strings"
	"time"
	"unicode"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/engine"
	"github.com/mlloyd5/mola/internal/store"
	"github.com/mlloyd5/mola/internal/ticket"
)

// councilRetries is how long to wait after each run in a row that gave no
// verdict. After one more, the ticket waits for the operator: a broken prompt
// must not cost a run on every poll.
var councilRetries = []time.Duration{5 * time.Minute, time.Hour}

// Verdicts reads the council's verdicts from st, for everything that decides
// routes.
func Verdicts(st *store.Store) ticket.Verdicts {
	return func(ctx context.Context, key string) (ticket.Verdict, error) {
		r, ok, err := st.Council(ctx, key)
		if err != nil || !ok {
			return ticket.Verdict{}, err
		}
		v := ticket.Verdict{Fields: r.Verdict, Tries: r.Attempts}
		switch {
		case r.Verdict != nil:
		case r.Judging:
			v.Note = "it is judging the ticket now"
		case r.Error == "": // interrupted
		case strings.HasPrefix(r.Error, limitRefused):
			v.Stuck, v.Note = true, r.Error
		case r.RetryAt.IsZero():
			v.Stuck = true
			v.Note = fmt.Sprintf("it gave no verdict in %s, so Mola stopped trying; mola triage tries again (%s)", tries(r.Attempts), r.Error)
		default:
			v.Note = fmt.Sprintf("it gave no verdict in %s and tries again after %s (%s)", tries(r.Attempts), r.RetryAt.Format("Jan 2 15:04"), r.Error)
		}
		return v, nil
	}
}

// limitRefused starts the reason for a run that the council's limits per
// ticket didn't allow. Trying again doesn't help until they change.
const limitRefused = "the council's limits refused another run"

func tries(n int) string {
	if n == 1 {
		return "1 try"
	}
	return fmt.Sprintf("%d tries", n)
}

// NoVerdict is a council run that settled nothing, because too few agents
// answered or because Mola refused to run it. It isn't a split: the ticket
// goes on waiting for the council.
type NoVerdict struct {
	Ticket string
	Run    *store.Run // nil if it never started
	Reason string
	// Down means that no agent answered: there is an outage, or something in
	// the ticket makes them all fail.
	Down bool
}

func (e *NoVerdict) Error() string {
	return fmt.Sprintf("the council gave no verdict on %s: %s", e.Ticket, e.Reason)
}

// Outage says that a sweep ended early, because no agent answered on two
// tickets in a row, with Left more waiting.
type Outage struct{ Left int }

func (e *Outage) Error() string {
	return fmt.Sprintf("no agent answered on two tickets in a row, so the council stopped with %d more waiting", e.Left)
}

// Triage runs the council on the open tickets that a rule holds for its
// verdict, one at a time. It returns how many it judged, and an error that
// joins what went wrong with each of the others, mostly a *NoVerdict. With
// store.CouncilDue it leaves a ticket whose council failed until the wait after
// that is over.
//
// If the daily cap is used up, the sweep ends with a store.ErrDailyCap.
//
// Two tickets in a row that no agent answers look like an outage and end the
// sweep with an *Outage, so as not to use up every ticket's tries. One doesn't,
// because its own text may be the reason. Tickets with the fewest failures go
// first, so the ones that always fail can't keep the council from the others.
func (s *Server) Triage(ctx context.Context, src ticket.Source, when store.CouncilWhen) (int, error) {
	if s.Engine.Project.Tickets.Council == nil {
		return 0, nil
	}
	open, err := src.List(ctx, "open")
	if err == nil {
		err = ticket.Judge(ctx, s.Engine.Project, Verdicts(s.Engine.Store), open)
	}
	if err != nil {
		return 0, err
	}
	waiting := slices.DeleteFunc(open, func(t ticket.Ticket) bool {
		return ticket.Decide(s.Engine.Project, t, true).State != ticket.Triaging
	})
	today := time.Now()
	slices.SortStableFunc(waiting, func(a, b ticket.Ticket) int {
		// One that the cap has stopped today ends the sweep, so it goes last.
		if x, y := s.stoppedToday(a.ID, today) != nil, s.stoppedToday(b.ID, today) != nil; x != y {
			if x {
				return 1
			}
			return -1
		}
		return cmp.Compare(a.Council.Tries, b.Council.Tries)
	})
	n, down := 0, 0
	var failed []error
	for i, t := range waiting {
		_, run, err := s.triageOne(ctx, src, t.ID, when)
		if ctx.Err() != nil {
			return n, ctx.Err()
		}
		var none *NoVerdict
		if errors.As(err, &none) && none.Down {
			down++
		} else if run != nil {
			down = 0
		}
		if err != nil {
			failed = append(failed, err)
		} else if run != nil {
			n++
		}
		if errors.Is(err, store.ErrDailyCap) {
			break // for the other tickets as well
		}
		if left := len(waiting) - i - 1; down == 2 && left > 0 {
			failed = append(failed, &Outage{left})
			break
		}
	}
	return n, errors.Join(failed...)
}

// triageOne judges a ticket if it is still waiting for the council. An earlier
// ticket's run may have taken long enough for it to have been edited, closed
// or judged by another process since it was listed.
func (s *Server) triageOne(ctx context.Context, src ticket.Source, id string, when store.CouncilWhen) (map[string]string, *store.Run, error) {
	t, err := src.Show(ctx, id)
	if err != nil {
		return nil, nil, err
	}
	ts := []ticket.Ticket{t}
	if err := ticket.Judge(ctx, s.Engine.Project, Verdicts(s.Engine.Store), ts); err != nil {
		return nil, nil, err
	}
	if t.Status != "open" || ticket.Decide(s.Engine.Project, ts[0], true).State != ticket.Triaging {
		return nil, nil, nil
	}
	return s.Judge(ctx, src, t, when)
}

// Judge runs the council on t as it reads now and saves its verdict, unless
// when doesn't allow it or another process is already judging t: then the
// run is nil, and so is the error. A run that settles nothing returns a
// *NoVerdict and leaves an earlier verdict as it was.
func (s *Server) Judge(ctx context.Context, src ticket.Source, t ticket.Ticket, when store.CouncilWhen) (map[string]string, *store.Run, error) {
	p, st := s.Engine.Project, s.Engine.Store
	c := p.Tickets.Council
	if c == nil {
		return nil, nil, errNoCouncil
	}
	// The run would be refused, which must not count as an attempt.
	if err := s.Engine.CheckConfig(p.Flows[c.Flow]); err != nil {
		return nil, nil, err
	}
	if err := s.Engine.Room(ctx, p.Flows[c.Flow]); err != nil {
		return nil, nil, err
	}
	began := time.Now()
	if err := s.stoppedToday(t.ID, began); err != nil && when == store.CouncilDue {
		return nil, nil, err
	}
	council, err := p.CouncilHash()
	if err != nil {
		return nil, nil, err
	}
	key, claim := ticket.CouncilKey(council, t), rand.Text()
	attempts, ok, err := st.ClaimCouncil(ctx, key, t.ID, claim, when)
	if err != nil || !ok {
		return nil, nil, err
	}
	stop := s.renew(ctx, key, claim)
	fl := p.Flows[c.Flow]
	run, state, err := s.Engine.RunStep(ctx, fl, t.CouncilEvent(src.EventID(t)), c.Step)
	stop()
	// The outcome is recorded even if ctx ends meanwhile.
	saveCtx := context.WithoutCancel(ctx)
	if ctx.Err() != nil {
		// An interrupted council hasn't judged anything.
		return nil, run, errors.Join(ctx.Err(), st.ReleaseCouncil(saveCtx, key, claim))
	}
	verdict, why := map[string]string(nil), ""
	if err == nil {
		verdict, why = Verdict(c, fl.Step(c.Step).Parallel, state)
	} else {
		why = err.Error()
	}
	if verdict == nil && run != nil && run.HitDailyCap() {
		// Tomorrow it can judge, so this isn't a failed attempt either. Until
		// then other flows could make and take room again and again, and each
		// round would pay for some judges and use up a run of the ticket.
		if s.capped == nil {
			s.capped = map[string]capped{}
		}
		s.capped[t.ID] = capped{began.Format(time.DateOnly), &dailyCap{run.Error}}
		return nil, run, errors.Join(s.capped[t.ID].err, st.ReleaseCouncil(saveCtx, key, claim))
	}
	if verdict == nil {
		none, retry := s.noVerdict(t.ID, run, state, why, attempts)
		id := ""
		if run != nil {
			id = run.ID
		}
		return nil, run, errors.Join(none, st.FailCouncil(saveCtx, key, claim, id, none.Reason, retry))
	}
	if err := st.SaveVerdict(saveCtx, key, claim, run.ID, verdict); err != nil {
		return nil, run, err
	}
	s.Log.Info("council judged ticket", "ticket", t.ID, "run", run.ID, "status", run.Status, "verdict", verdict)
	return verdict, run, nil
}

// noVerdict explains a run that settled nothing, after attempts others that
// didn't either, and says when to try again: never, if retry is zero.
func (s *Server) noVerdict(id string, run *store.Run, state *engine.StepState, why string, attempts int) (none *NoVerdict, retry time.Time) {
	none = &NoVerdict{Ticket: id, Run: run}
	refused := run != nil && state == nil && strings.HasPrefix(run.Error, store.ErrBudget.Error())
	none.Down = run != nil && !refused && (state == nil || state.Votes == nil)
	// Waiting doesn't raise a limit, and each refusal is one more run in the
	// history.
	if !refused && attempts < len(councilRetries) {
		retry = time.Now().Add(councilRetries[attempts])
	}
	switch {
	case refused:
		why = fmt.Sprintf("%s; give its flow a new limits.objective_group, then run mola triage %s (%s)", limitRefused, id, run.Error)
	case none.Down:
		if run.Error != "" {
			why = run.Error
		}
	case state != nil:
		if i := slices.IndexFunc(state.Branches, func(b engine.BranchResult) bool { return b.Error != "" }); i >= 0 {
			why += "; one failed with: " + state.Branches[i].Error
		}
	}
	none.Reason = oneLine(s.Engine.Store.Secrets.Redact(why))
	return none, retry
}

// capped is a council run that the daily cap ended.
type capped struct {
	day string
	err error
}

// stoppedToday returns the store.ErrDailyCap that ended the ticket's council on
// the day of at, or nil.
func (s *Server) stoppedToday(ticket string, at time.Time) error {
	if c := s.capped[ticket]; c.day == at.Format(time.DateOnly) {
		return c.err
	}
	return nil
}

// dailyCap is the store.ErrDailyCap that ended a run.
type dailyCap struct{ text string }

func (e *dailyCap) Error() string { return e.text }
func (e *dailyCap) Unwrap() error { return store.ErrDailyCap }

var errNoCouncil = errors.New("no tickets.council in mola.yaml")

// renew keeps claim until stop, so that a run may take as long as its limits
// allow while a crash frees the ticket within a minute or so.
func (s *Server) renew(ctx context.Context, key, claim string) (stop func()) {
	ctx, cancel := context.WithCancel(ctx)
	done := make(chan struct{})
	go func() {
		defer close(done)
		tick := time.NewTicker(store.HeartbeatInterval)
		defer tick.Stop()
		for {
			select {
			case <-ctx.Done():
				return
			case <-tick.C:
				if err := s.Engine.Store.RenewCouncil(ctx, key, claim); err != nil && ctx.Err() == nil {
					s.Log.Warn("council claim", "err", err)
				}
			}
		}
	}()
	return func() { cancel(); <-done }
}

// oneLine shortens a run's error for a table or a list. The error may quote
// an agent, so it also replaces what could control a terminal.
func oneLine(s string) string {
	r := []rune(strings.Join(strings.Fields(s), " "))
	for i := range r {
		if !unicode.IsPrint(r[i]) {
			r[i] = '?'
		}
	}
	if len(r) > 200 {
		return string(r[:200]) + "…"
	}
	return string(r)
}

// Verdict keeps the fields where a quorum of branches agreed on one of the
// allowed values. It returns nil, and why, when the votes that are missing
// could have changed the outcome: agents that failed or gave no usable answer
// haven't split, they haven't voted.
//
// The run's own status doesn't matter. A split fails a step with no else, and
// a cost limit can stop a run whose votes are all in.
func Verdict(c *config.Council, pa *config.Parallel, st *engine.StepState) (verdict map[string]string, why string) {
	if st == nil || st.Votes == nil {
		return nil, "no agent answered"
	}
	verdict = map[string]string{}
	n := len(pa.Resolved())
	for _, f := range slices.Sorted(maps.Keys(c.Fields)) {
		v := st.Votes[f]
		if v.Count < pa.Quorum {
			if v.Count+n-v.Cast >= pa.Quorum {
				return nil, fmt.Sprintf("only %d of %d agents gave a value for %s", v.Cast, n, f)
			}
			continue // split
		}
		if a, ok := allowedValue(c.Fields[f], v.Value); ok {
			verdict[f] = a
		}
	}
	return verdict, ""
}

// allowedValue finds the allowed value that a vote gave. YAML reads values
// like true and 1 as text, but agents answer with JSON's own types.
func allowedValue(allowed []string, vote any) (string, bool) {
	i := slices.IndexFunc(allowed, func(a string) bool {
		switch v := vote.(type) {
		case string:
			return a == strings.ToLower(strings.TrimSpace(v))
		case float64:
			n, err := strconv.ParseFloat(a, 64)
			return err == nil && n == v
		case bool:
			return a == strconv.FormatBool(v)
		}
		return false
	})
	if i < 0 {
		return "", false
	}
	return allowed[i], true
}

func (s *Server) triageLoop(ctx context.Context, src ticket.Source) {
	every, flow := s.Engine.Project.Settings.PollInterval.D(), s.Engine.Project.Tickets.Council.Flow
	s.Log.Info("triaging tickets", "flow", flow, "every", every)
	note := s.noter(ctx, flow, every)
	defer note(nil)
	t := time.NewTicker(every)
	defer t.Stop()
	for {
		_, err := s.Triage(ctx, src, store.CouncilDue)
		if err != nil && ctx.Err() == nil {
			s.Log.Error("triage failed", "err", err)
		}
		// Other failures belong to a ticket, which shows them.
		if !errors.Is(err, store.ErrDailyCap) {
			note(nil)
		} else if ctx.Err() == nil {
			note(err)
		}
		select {
		case <-ctx.Done():
			return
		case <-t.C:
		}
	}
}
