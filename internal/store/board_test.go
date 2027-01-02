package store

import (
	"errors"
	"fmt"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/mlloyd5/mola/internal/secret"
)

func worker(run string, seq, branch int) Author {
	return Author{RunID: run, Seq: seq, Branch: branch, Step: "s", Agent: "a"}
}

var boardOperator = Author{Branch: -1}

func wantErr(t *testing.T, err, want error) {
	t.Helper()
	if !errors.Is(err, want) {
		t.Fatalf("got %v, want %v", err, want)
	}
}

func bodies(t *testing.T, s *Store, r Reader, f MessageFilter) (string, bool) {
	t.Helper()
	list, more, err := s.Messages(t.Context(), r, f)
	wantErr(t, err, nil)
	var out []string
	for _, m := range list {
		out = append(out, m.Body)
	}
	return strings.Join(out, ","), more
}

func state(t *testing.T, s *Store, topic, key string) string {
	t.Helper()
	list, err := s.Pieces(t.Context(), Reader{}, topic)
	wantErr(t, err, nil)
	for _, c := range list {
		if c.Key == key {
			return c.State
		}
	}
	return "none"
}

// Agents are separate processes, so each one here has its own connection.
func TestOnePieceHasOneOwner(t *testing.T) {
	s, path := openT(t)
	started(t, s, "r1")
	var wg sync.WaitGroup
	errs := make([]error, 8)
	for i := range errs {
		wg.Go(func() {
			own, err := Open(path)
			if err != nil {
				errs[i] = err
				return
			}
			defer own.Close()
			errs[i] = own.ClaimPiece(t.Context(), worker("r1", 1, i), "t", "k", time.Hour)
		})
	}
	wg.Wait()
	won := 0
	for _, err := range errs {
		if err == nil {
			won++
		} else {
			wantErr(t, err, ErrTaken)
		}
	}
	if won != 1 {
		t.Fatal(won, "owners:", errs)
	}
}

func TestPieceFromClaimToReopen(t *testing.T) {
	ctx := t.Context()
	s, _ := openT(t)
	started(t, s, "r1")
	a, b := worker("r1", 1, 0), worker("r1", 1, 1)
	_, err := s.FinishPiece(ctx, a, "t", "k", "early")
	if err == nil {
		t.Fatal("finished a piece that nobody claimed")
	}
	wantErr(t, s.ClaimPiece(ctx, a, "t", "k", time.Hour), nil)
	wantErr(t, s.ClaimPiece(ctx, a, "t", "k", time.Hour), nil) // renewed
	_, err = s.FinishPiece(ctx, b, "t", "k", "not mine")
	wantErr(t, err, ErrTaken)
	if _, err := s.ReopenPiece(ctx, b, "t", "k", "why"); err == nil {
		t.Fatal("reopened a piece that isn't done")
	}
	id, err := s.FinishPiece(ctx, a, "t", "k", "result")
	wantErr(t, err, nil)
	wantErr(t, s.ClaimPiece(ctx, b, "t", "k", time.Hour), ErrDone)
	_, err = s.FinishPiece(ctx, a, "t", "k", "again")
	wantErr(t, err, ErrDone)
	if got := state(t, s, "t", "k"); got != "done" {
		t.Fatal(got)
	}
	// Refused calls left nothing behind.
	if got, _ := bodies(t, s, Reader{}, MessageFilter{Topic: "t", Limit: 9}); got != "result" {
		t.Fatal(got)
	}
	_, err = s.ReopenPiece(ctx, b, "t", "k", "misses a case")
	wantErr(t, err, nil)
	list, _, err := s.Messages(ctx, Reader{}, MessageFilter{Topic: "t", Kind: "objection", Limit: 9})
	wantErr(t, err, nil)
	if len(list) != 1 || list[0].ReplyTo != id || list[0].Piece != "k" || list[0].Branch != 1 {
		t.Fatalf("%+v", list)
	}
	wantErr(t, s.ClaimPiece(ctx, b, "t", "k", time.Hour), nil)
}

func TestOnePieceAtATime(t *testing.T) {
	ctx := t.Context()
	s, _ := openT(t)
	started(t, s, "r1")
	a, b := worker("r1", 1, 0), worker("r1", 1, 1)
	n, err := s.AddPieces(ctx, boardOperator, "t", []string{"x", "y", "z", "x"})
	if wantErr(t, err, nil); n != 3 {
		t.Fatal(n)
	}
	if _, err := s.FinishPiece(ctx, boardOperator, "t", "x", "never claimed"); err == nil {
		t.Fatal("finished a piece that was only added")
	}
	wantErr(t, s.ClaimPiece(ctx, a, "t", "x", time.Hour), nil)
	wantErr(t, s.ClaimPiece(ctx, a, "t", "y", time.Hour), ErrHolding)
	if got := state(t, s, "t", "y"); got != "free" {
		t.Fatal("a refused claim left", got)
	}
	wantErr(t, s.ClaimPiece(ctx, a, "t", "x", time.Hour), nil) // renewed
	wantErr(t, s.ClaimPiece(ctx, a, "other", "y", time.Hour), nil)
	wantErr(t, s.ReleasePiece(ctx, b, "t", "x"), ErrTaken)

	// What was given back is nobody's any more.
	wantErr(t, s.ReleasePiece(ctx, a, "t", "x"), nil)
	if _, err := s.FinishPiece(ctx, a, "t", "x", "after all"); err == nil {
		t.Fatal("finished a released piece")
	}
	if err := s.ReleasePiece(ctx, a, "t", "x"); err == nil {
		t.Fatal("released it twice")
	}
	wantErr(t, s.ClaimPiece(ctx, a, "t", "y", time.Hour), nil)
	_, err = s.FinishPiece(ctx, a, "t", "y", "done")
	wantErr(t, err, nil)
	wantErr(t, s.ReleasePiece(ctx, a, "t", "y"), ErrDone)
	wantErr(t, s.ClaimPiece(ctx, a, "t", "z", time.Hour), nil)

	// The same after a piece was reopened, and adding changes nothing.
	_, err = s.ReopenPiece(ctx, b, "t", "y", "wrong")
	wantErr(t, err, nil)
	if _, err := s.FinishPiece(ctx, a, "t", "y", "again"); err == nil {
		t.Fatal("finished a reopened piece without a claim")
	}
	if n, err := s.AddPieces(ctx, b, "t", []string{"y", "z"}); n != 0 || err != nil || state(t, s, "t", "z") != "claimed" || state(t, s, "t", "y") != "free" {
		t.Fatal(n, err)
	}
	// Anyone may be behind the operator.
	wantErr(t, s.ClaimPiece(ctx, boardOperator, "t", "x", time.Hour), nil)
	wantErr(t, s.ClaimPiece(ctx, boardOperator, "t", "y", time.Hour), nil)
}

func TestClaimEndsWithTimeStepOrRun(t *testing.T) {
	ctx := t.Context()
	s, _ := openT(t)
	started(t, s, "r1")
	started(t, s, "r2")
	a, other := worker("r1", 1, 0), worker("r2", 1, 0)
	expire := func() {
		t.Helper()
		_, err := s.db.Exec("UPDATE board_claims SET expires=unixepoch()-1")
		wantErr(t, err, nil)
	}

	wantErr(t, s.ClaimPiece(ctx, a, "t", "late", time.Hour), nil)
	expire()
	if _, err := s.FinishPiece(ctx, a, "t", "late", "nobody else took it"); err != nil {
		t.Fatal(err)
	}
	wantErr(t, s.ClaimPiece(ctx, a, "t", "slow", time.Hour), nil)
	expire()
	wantErr(t, s.ClaimPiece(ctx, other, "t", "slow", time.Hour), nil)
	_, err := s.FinishPiece(ctx, a, "t", "slow", "too late")
	wantErr(t, err, ErrTaken)

	wantErr(t, s.ReleasePiece(ctx, other, "t", "slow"), nil)
	wantErr(t, s.ClaimPiece(ctx, a, "t", "step", time.Hour), nil)
	wantErr(t, s.ClaimPiece(ctx, other, "t", "step", time.Hour), ErrTaken)
	wantErr(t, s.StartStep(ctx, "r1", 2, "s", "prompt", 1, time.Now()), nil)
	if got := state(t, s, "t", "step"); got != "free" {
		t.Fatal(got)
	}
	wantErr(t, s.ClaimPiece(ctx, other, "t", "step", time.Hour), nil)

	// A process that outlives its step can't write.
	if _, err := s.Post(ctx, a, Message{Topic: "t", Kind: "note", Body: "ghost"}); err == nil {
		t.Fatal("posted after the step")
	}
	if err := s.ClaimPiece(ctx, a, "t", "ghost", time.Hour); err == nil || state(t, s, "t", "ghost") != "none" {
		t.Fatal("claimed after the step", err)
	}

	end := time.Now()
	wantErr(t, s.FinishRun(ctx, &Run{ID: "r2", Status: StatusFailed, FinishedAt: &end}), nil)
	if got := state(t, s, "t", "step"); got != "free" {
		t.Fatal(got)
	}
	wantErr(t, s.ClaimPiece(ctx, boardOperator, "t", "step", time.Hour), nil)
	wantErr(t, s.ClaimPiece(ctx, worker("r1", 2, -1), "t", "step", time.Hour), ErrTaken)
}

func TestMessagesArePaged(t *testing.T) {
	ctx := t.Context()
	s, _ := openT(t)
	for i := 1; i <= 5; i++ {
		_, err := s.Post(ctx, boardOperator, Message{Topic: "t", Kind: MessageKinds[i%2], Body: fmt.Sprint(i)})
		wantErr(t, err, nil)
	}
	_, err := s.Post(ctx, boardOperator, Message{Topic: "other", Kind: "note", Body: "x"})
	wantErr(t, err, nil)
	zero, two, five := int64(0), int64(2), int64(5)
	for _, c := range []struct {
		f    MessageFilter
		want string
		more bool
	}{
		{MessageFilter{Limit: 2}, "4,5", true},
		{MessageFilter{Limit: 5}, "1,2,3,4,5", false},
		{MessageFilter{Limit: 2, Since: &zero}, "1,2", true},
		{MessageFilter{Limit: 9, Since: &two}, "3,4,5", false},
		{MessageFilter{Limit: 9, Since: &five}, "", false},
		{MessageFilter{Limit: 9, Kind: "note"}, "2,4", false},
	} {
		c.f.Topic = "t"
		if got, more := bodies(t, s, Reader{}, c.f); got != c.want || more != c.more {
			t.Errorf("%+v: %s %v", c.f, got, more)
		}
	}
	topics, err := s.Topics(ctx, Reader{}, 9)
	wantErr(t, err, nil)
	if len(topics) != 2 || topics[0].Name != "other" || topics[1].Messages != 5 || topics[1].Last == "" {
		t.Fatalf("%+v", topics)
	}
}

// Old messages can be found by ticket, though the agents never named it.
func TestMessagesOfATicket(t *testing.T) {
	ctx := t.Context()
	s, _ := openT(t)
	started(t, s, "plain")
	for id, event := range map[string]string{"r1": `{"issue":"demo-1"}`, "odd": `{"issue":7`} {
		wantErr(t, s.CreateRun(ctx, &Run{ID: id, Flow: "f", Event: event, Status: StatusRunning, StartedAt: time.Now()}), nil)
		wantErr(t, s.StartStep(ctx, id, 1, "s", "prompt", 1, time.Now()), nil)
	}
	post := func(by Author, m Message) int64 {
		t.Helper()
		m.Kind = "note"
		id, err := s.Post(ctx, by, m)
		wantErr(t, err, nil)
		return id
	}
	first := post(worker("r1", 1, 0), Message{Topic: "a", Body: "run's"})
	post(worker("r1", 1, 0), Message{Topic: "a", Body: "named", Ticket: "demo-2"})
	post(worker("plain", 1, 0), Message{Topic: "a", Body: "reply", ReplyTo: first})
	post(boardOperator, Message{Topic: "b", Body: "elsewhere", Ticket: "demo-1"})
	post(worker("plain", 1, 0), Message{Topic: "a", Body: "none"})
	post(worker("odd", 1, 0), Message{Topic: "a", Body: "odd"})
	by := worker("r1", 1, 0)
	wantErr(t, s.ClaimPiece(ctx, by, "b", "k", time.Hour), nil)
	_, err := s.FinishPiece(ctx, by, "b", "k", "done")
	wantErr(t, err, nil)
	_, err = s.ReopenPiece(ctx, worker("plain", 1, 0), "b", "k", "why")
	wantErr(t, err, nil)
	for _, c := range []struct{ topic, ticket, want string }{
		{"", "demo-1", "run's,reply,elsewhere,done,why"},
		{"a", "demo-1", "run's,reply"},
		{"", "demo-2", "named"},
		{"", "demo-3", ""},
	} {
		if got, _ := bodies(t, s, Reader{}, MessageFilter{Topic: c.topic, Ticket: c.ticket, Limit: 9}); got != c.want {
			t.Errorf("%+v: %s", c, got)
		}
	}
	if _, _, err := s.Messages(ctx, Reader{}, MessageFilter{Limit: 9}); err == nil {
		t.Error("read every message")
	}
}

func TestBoardRefuses(t *testing.T) {
	ctx := t.Context()
	s, _ := openT(t)
	s.Secrets = secret.New(nil, nil)
	key := "AKIA" + "Q3EGRZ7TPLX2MNVB"
	for name, m := range map[string]Message{
		"secret": {Topic: "t", Kind: "note", Body: "use " + key},
		"empty":  {Topic: "t", Kind: "note", Body: " \n"},
		"long":   {Topic: "t", Kind: "note", Body: strings.Repeat("x", MaxMessage+1)},
		"binary": {Topic: "t", Kind: "note", Body: "\xff"},
		"kind":   {Topic: "t", Kind: "order", Body: "x"},
		"topic":  {Topic: "a b", Kind: "note", Body: "x"},
		"ticket": {Topic: "t", Kind: "note", Body: "x", Ticket: "a\nb"},
		"reply":  {Topic: "t", Kind: "note", Body: "x", ReplyTo: 7},
		"itself": {Topic: "t", Kind: "note", Body: "x", ReplyTo: 1},
		"hidden": {Topic: key, Kind: "note", Body: "x"},
	} {
		if _, err := s.Post(ctx, boardOperator, m); err == nil {
			t.Error("posted:", name)
		} else if strings.Contains(err.Error(), key) {
			t.Error("the error has the secret")
		}
	}
	for _, k := range []string{"", " k", "a\nb", key} {
		if s.ClaimPiece(ctx, boardOperator, "t", k, time.Hour) == nil {
			t.Errorf("claimed %q", k)
		}
	}
	if _, err := s.AddPieces(ctx, boardOperator, key, []string{"k"}); err == nil || s.ClaimPiece(ctx, boardOperator, key, "k", time.Hour) == nil {
		t.Error("a secret is the name of a topic")
	}
	wantErr(t, s.SetSeen(ctx, worker("r1", 1, 0), key, 0), nil)
	if _, any, err := s.Seen(ctx, worker("r1", 1, 0), key); any || err != nil {
		t.Error("reading a topic stored its name", err)
	}
	for _, d := range []time.Duration{0, MaxClaim + time.Second} {
		if s.ClaimPiece(ctx, boardOperator, "t", "k", d) == nil {
			t.Error("claimed for", d)
		}
	}
	if topics, err := s.Topics(ctx, Reader{}, 9); err != nil || len(topics) != 0 {
		t.Fatal(topics, err)
	}

	// Full topics.
	for q, n := range map[string]int{
		"INSERT INTO messages(topic,kind,body,run_id,seq,branch,step,agent,at) SELECT 'm','note','x','',0,-1,'','','' FROM n":             MaxTopicMessages,
		"INSERT INTO board_claims(topic,key,run_id,seq,branch,step,agent,at,expires) SELECT 'c',i,'',0,-1,'','','',unixepoch()+99 FROM n": MaxTopicClaims,
	} {
		_, err := s.db.Exec(fmt.Sprintf("WITH RECURSIVE n(i) AS (SELECT 1 UNION ALL SELECT i+1 FROM n WHERE i<%d) ", n) + q)
		wantErr(t, err, nil)
	}
	if _, err := s.Post(ctx, boardOperator, Message{Topic: "m", Kind: "note", Body: "x"}); err == nil {
		t.Error("posted to a full topic")
	}
	if s.ClaimPiece(ctx, boardOperator, "c", "new", time.Hour) == nil {
		t.Error("claimed in a full topic")
	}
	wantErr(t, s.ClaimPiece(ctx, boardOperator, "c", "1", time.Hour), nil) // not a new one
}

func TestWhoSeesWhichMessages(t *testing.T) {
	ctx := t.Context()
	s, _ := openT(t)
	for _, id := range []string{"r1", "r2", "hold"} {
		wantErr(t, s.CreateRun(ctx, &Run{ID: id, Flow: "f", Status: StatusRunning, StartedAt: time.Now(), Profile: Profile{Holdout: id == "hold"}}), nil)
		wantErr(t, s.StartStep(ctx, id, 1, "s", "prompt", 1, time.Now()), nil)
		by := worker(id, 1, -1)
		_, err := s.Post(ctx, by, Message{Topic: "t", Kind: "note", Body: id})
		wantErr(t, err, nil)
		wantErr(t, s.ClaimPiece(ctx, by, "t", id, time.Hour), nil)
	}
	_, err := s.Post(ctx, boardOperator, Message{Topic: "t", Kind: "note", Body: "op"})
	wantErr(t, err, nil)
	for _, c := range []struct {
		r      Reader
		want   string
		pieces int
	}{
		{Reader{}, "r1,r2,hold,op", 3},
		{Reader{RunID: "r1"}, "r1,r2,op", 2},
		{Reader{RunID: "hold"}, "r1,r2,hold,op", 3},
		{Reader{RunID: "r1", OwnOnly: true}, "r1", 2},
	} {
		if got, _ := bodies(t, s, c.r, MessageFilter{Topic: "t", Limit: 9}); got != c.want {
			t.Errorf("%+v sees %s", c.r, got)
		}
		p, err := s.Pieces(ctx, c.r, "t")
		wantErr(t, err, nil)
		topics, err := s.Topics(ctx, c.r, 9)
		wantErr(t, err, nil)
		if len(p) != c.pieces || len(topics) != 1 || topics[0].Messages != strings.Count(c.want, ",")+1 {
			t.Errorf("%+v: %+v %+v", c.r, p, topics)
		}
	}
}

// An agent that may not read a message doesn't learn its ticket by answering it.
func TestReplyKeepsATicketHidden(t *testing.T) {
	ctx := t.Context()
	s, _ := openT(t)
	for _, id := range []string{"r1", "hold"} {
		wantErr(t, s.CreateRun(ctx, &Run{ID: id, Flow: "f", Status: StatusRunning, StartedAt: time.Now(), Profile: Profile{Holdout: id == "hold"}}), nil)
		wantErr(t, s.StartStep(ctx, id, 1, "s", "prompt", 1, time.Now()), nil)
	}
	reader, alone := worker("r1", 1, 0), worker("r1", 1, 0)
	alone.OwnOnly = true
	for _, c := range []struct {
		name     string
		from, by Author
		want     string
	}{
		{"seen", boardOperator, reader, "demo-1"},
		{"memory off", boardOperator, alone, ""},
		{"its own", reader, alone, "demo-1"},
		{"holdout", worker("hold", 1, 0), reader, ""},
		{"operator", worker("hold", 1, 0), boardOperator, "demo-1"},
	} {
		id, err := s.Post(ctx, c.from, Message{Topic: "t", Kind: "note", Body: "x", Ticket: "demo-1"})
		wantErr(t, err, nil)
		_, err = s.Post(ctx, c.by, Message{Topic: "t", Kind: "note", Body: "re", ReplyTo: id})
		wantErr(t, err, nil)
		list, _, err := s.Messages(ctx, Reader{}, MessageFilter{Topic: "t", Limit: 1})
		wantErr(t, err, nil)
		if list[0].ReplyTo != id || list[0].Ticket != c.want {
			t.Errorf("%s: %+v", c.name, list[0])
		}
	}
}

// With memory off, an agent still finds the pieces that others named.
func TestPiecesOfOthersWithoutMemory(t *testing.T) {
	ctx := t.Context()
	s, _ := openT(t)
	started(t, s, "r1")
	started(t, s, "r2")
	_, err := s.AddPieces(ctx, boardOperator, "t", []string{"free", "taken"})
	wantErr(t, err, nil)
	wantErr(t, s.ClaimPiece(ctx, worker("r1", 1, 0), "t", "taken", time.Hour), nil)
	wantErr(t, s.ClaimPiece(ctx, worker("r2", 1, 0), "t", "own", time.Hour), nil)
	list, err := s.Pieces(ctx, Reader{RunID: "r2", OwnOnly: true}, "t")
	wantErr(t, err, nil)
	if len(list) != 3 || list[0].State != "free" || list[1].RunID != "r2" || list[2].State != "claimed" || list[2].Author != (Author{Branch: -1}) || list[2].At != "" || list[2].Expires != "" || list[1].Expires == "" {
		t.Fatalf("%+v", list)
	}

	// Nor does a refusal tell which message has the result.
	id, err := s.FinishPiece(ctx, worker("r1", 1, 0), "t", "taken", "result")
	wantErr(t, err, nil)
	for off, want := range map[bool]bool{true: false, false: true} {
		by := worker("r2", 1, 1)
		by.OwnOnly = off
		err = s.ClaimPiece(ctx, by, "t", "taken", time.Hour)
		if wantErr(t, err, ErrDone); strings.Contains(err.Error(), fmt.Sprint("message ", id)) != want {
			t.Error(off, err)
		}
	}

	// Nor does the agent's own objection to it.
	by := worker("r2", 1, 1)
	by.OwnOnly = true
	_, err = s.ReopenPiece(ctx, by, "t", "taken", "why")
	wantErr(t, err, nil)
	for off, want := range map[bool]int64{true: 0, false: id} {
		list, _, err := s.Messages(ctx, Reader{RunID: "r2", OwnOnly: off}, MessageFilter{Topic: "t", Kind: "objection", Limit: 9})
		if wantErr(t, err, nil); len(list) != 1 || list[0].ReplyTo != want {
			t.Errorf("%v: want a reply to %d: %+v", off, want, list)
		}
	}
}

// A claim lasts its whole time from when it is written.
func TestClaimLastsItsTime(t *testing.T) {
	t.Parallel()
	ctx := t.Context()
	s, path := openT(t)
	for time.Now().Nanosecond() < 850e6 { // the second is nearly over
		time.Sleep(10 * time.Millisecond)
	}
	wantErr(t, s.ClaimPiece(ctx, boardOperator, "t", "late", time.Second), nil)
	time.Sleep(300 * time.Millisecond)
	if got := state(t, s, "t", "late"); got != "claimed" {
		t.Error("after 0.3 of 1 second:", got)
	}

	other, err := Open(path)
	wantErr(t, err, nil)
	defer other.Close()
	tx, err := other.db.Begin()
	wantErr(t, err, nil)
	_, err = tx.Exec("DELETE FROM messages")
	wantErr(t, err, nil)
	claimed := make(chan error, 1)
	go func() { claimed <- s.ClaimPiece(ctx, boardOperator, "t", "waited", time.Second) }()
	time.Sleep(2500 * time.Millisecond)
	wantErr(t, tx.Commit(), nil)
	wantErr(t, <-claimed, nil)
	if got := state(t, s, "t", "waited"); got != "claimed" {
		t.Error("after waiting for another writer:", got)
	}
}
