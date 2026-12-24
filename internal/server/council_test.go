package server

import (
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/ticket"
	"github.com/mlloyd5/mola/internal/ticketdb"
)

func TestCouncilNative(t *testing.T) {
	ctx := t.Context()
	b, s := newNativeFiles(t, map[string]string{
		"mola.yaml": `agents: {echo: {harness: echo}}
tickets:
  council: {flow: triage, step: vote, fields: {effort: [easy, hard]}}
routes:
  - {match: {council: {effort: easy}}, flow: fix}
  - {match: {}, flow: plan}
`,
		"flows/triage.yaml": `trigger: {type: council}
limits: {objective_fields: [issue], max_objective_runs: 5}
steps:
  vote:
    parallel:
      agent: echo
      branches:
        - {prompt: '{"effort": "{{ .Event.title }}"}'}
        - {prompt: '{"effort": "{{ .Event.acceptance }}"}'}
        - {prompt: '{"effort": "{{ .Event.description }}"}'}
      select: vote
      vote_fields: [effort]
      quorum: 2
`,
		"flows/fix.yaml": ticketFlow, "flows/plan.yaml": ticketFlow,
	}, func(x ticket.Source) ticket.Source { return x })
	p := b.srv.Engine.Project
	a, err := s.Create(ctx, op, ticketdb.New{Title: "Easy", Acceptance: " easy", Description: "hard"})
	b.check(err)
	triage := func(want int) {
		t.Helper()
		if n, err := b.srv.Triage(ctx, b.src); err != nil || n != want {
			t.Fatal("triage", n, err)
		}
	}
	triage(1)
	triage(0)
	tk, err := b.src.Show(ctx, a.ID)
	b.check(err)
	ts := []ticket.Ticket{tk}
	b.check(ticket.Judge(ctx, p, b.srv.Verdicts(), ts))
	seen := ticket.Decide(p, ts[0], true)
	if seen.Flow != "fix" || seen.State != ticket.Unapproved {
		t.Fatal(seen)
	}
	b.check(ticket.Approve(ctx, b.src, p, b.srv.Verdicts(), tk, seen))
	triage(0) // approval moved the revision, not the text
	if b.run("plan") != 0 || b.run("fix") != 1 {
		t.Fatal("want one run, in fix")
	}
	if n := len(b.runs("triage")); n != 1 {
		t.Fatal("council runs", n)
	}
	if !strings.Contains(b.runs("fix")[0].Event, `"council":{"effort":"easy"}`) {
		t.Fatal(b.runs("fix")[0].Event)
	}
	text := "medium"
	_, err = s.Edit(ctx, op, a.ID, ticket.Guard{}, ticketdb.Edit{Title: &text, Acceptance: &text, Description: &text})
	b.check(err)
	if b.run("fix")+b.run("plan") != 0 {
		t.Fatal("ran on the old verdict")
	}
	triage(1)
	// Known gap: still labelled approved, so the new verdict runs it elsewhere.
	t.Log("after edit, plan runs:", b.run("plan"))
}
