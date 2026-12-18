package server

import (
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/store"
)

// Three echo agents vote on effort, repeating the ticket's title,
// acceptance criteria and description.
func newCouncilBoard(t *testing.T) *board {
	return newBoardWith(t, map[string]string{
		"mola.yaml": `agents: {echo: {harness: echo}}
tickets:
  council: {flow: triage, step: vote, fields: {effort: [easy, hard]}}
routes:
  - {match: {council: {effort: easy}}, flow: fix}
  - {match: {}, flow: plan}
`,
		"flows/triage.yaml": `trigger: {type: council}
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
	})
}

func councilTicket(revision, title, acceptance, description string) issue {
	return issue{"id": "x-1", "title": title, "acceptance_criteria": acceptance, "description": description,
		"issue_type": "task", "status": "open", "priority": 1, "revision": revision, "updated_at": "day " + revision,
		"labels": []string{"approved"}}
}

func TestCouncilRoutesTickets(t *testing.T) {
	b := newCouncilBoard(t)
	b.set(councilTicket("1", "Easy", " easy", "hard"))
	// No verdict yet: the first rule holds the ticket, so the catch-all
	// must not take it.
	if b.run("fix")+b.run("plan") != 0 {
		t.Fatal("routed before the council judged")
	}
	if n, err := b.srv.Triage(t.Context()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if n, err := b.srv.Triage(t.Context()); err != nil || n != 0 {
		t.Fatal("judged the same revision twice", n, err)
	}
	if b.run("plan") != 0 || b.run("fix") != 1 {
		t.Fatal("want one run, in fix")
	}
	runs, err := b.srv.Engine.Store.ListRuns(t.Context(), "fix", 1)
	b.check(err)
	if !strings.Contains(runs[0].Event, `"council":{"effort":"easy"}`) {
		t.Fatal(runs[0].Event)
	}

	// An edit is a new revision, judged again. A split council matches no
	// council rule, so the ticket falls through to the catch-all.
	b.set(councilTicket("2", "easy", "medium", "hard"))
	if b.run("fix")+b.run("plan") != 0 {
		t.Fatal("routed an edited ticket on the old verdict")
	}
	if n, err := b.srv.Triage(t.Context()); err != nil || n != 1 {
		t.Fatal(n, err)
	}
	if b.run("fix") != 0 || b.run("plan") != 1 {
		t.Fatal("want the split ticket in plan")
	}
	v, ok, err := b.srv.Engine.Store.Verdict(t.Context(), runsEvent(t, b, "plan"))
	if err != nil || !ok || len(v) != 0 {
		t.Fatal(v, ok, err)
	}
}

// A majority for a value the config doesn't allow is no verdict.
func TestCouncilIgnoresUnlistedValues(t *testing.T) {
	b := newCouncilBoard(t)
	b.set(councilTicket("1", "medium", "medium", "easy"))
	if _, err := b.srv.Triage(t.Context()); err != nil {
		t.Fatal(err)
	}
	if b.run("fix") != 0 || b.run("plan") != 1 {
		t.Fatal("want the ticket in plan")
	}
	councils, err := b.srv.Engine.Store.ListRuns(t.Context(), "triage", 5)
	if err != nil || len(councils) != 1 || councils[0].Status != store.StatusSucceeded {
		t.Fatal(councils, err)
	}
}

func runsEvent(t *testing.T, b *board, flow string) string {
	t.Helper()
	runs, err := b.srv.Engine.Store.ListRuns(t.Context(), flow, 1)
	b.check(err)
	if len(runs) != 1 {
		t.Fatal("no run in", flow)
	}
	return runs[0].EventID
}
