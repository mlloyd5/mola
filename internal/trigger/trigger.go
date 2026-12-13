// Package trigger turns trigger configs into pollers that emit events. Every
// poller is cursor-based: Poll gets the last stored cursor and returns new
// events plus the cursor to store next.
package trigger

import (
	"context"
	"crypto/sha256"
	"encoding/hex"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	"github.com/robfig/cron/v3"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/event"
	"github.com/mlloyd5/mola/internal/proc"
)

type Poller interface {
	Poll(ctx context.Context, cursor string) (events []event.Event, next string, err error)
	// Interval is how often to poll.
	Interval() time.Duration
}

// New builds a poller for t. It returns (nil, nil) for manual triggers.
func New(t config.Trigger, projectDir string, defaultEvery time.Duration) (Poller, error) {
	every := t.Every.D()
	if every == 0 {
		every = defaultEvery
	}
	switch t.Type {
	case "manual":
		return nil, nil
	case "cron":
		sched, err := cron.ParseStandard(t.Schedule)
		if err != nil {
			return nil, fmt.Errorf("cron schedule %q: %w", t.Schedule, err)
		}
		return &Cron{Schedule: sched, Backfill: t.Backfill, Now: time.Now}, nil
	case "script":
		return &Script{Command: t.Command, Dir: projectDir, Every: every}, nil
	case "github_pr":
		state := t.State
		if state == "" {
			state = "open"
		}
		return &GitHubPR{Repos: t.Repos, State: state, Backfill: t.Backfill, Every: every, Dir: projectDir}, nil
	}
	return nil, fmt.Errorf("unknown trigger type %q", t.Type)
}

// Cron fires once per scheduled time. Missed times collapse into one event.
type Cron struct {
	Schedule cron.Schedule
	Backfill bool
	Now      func() time.Time
}

func (c *Cron) Interval() time.Duration { return 15 * time.Second }

func (c *Cron) Poll(_ context.Context, cursor string) ([]event.Event, string, error) {
	now := c.Now()
	if cursor == "" {
		if !c.Backfill {
			return nil, now.Format(time.RFC3339), nil // start counting from now
		}
		cursor = now.Add(-time.Second).Format(time.RFC3339)
	}
	last, err := time.Parse(time.RFC3339, cursor)
	if err != nil {
		return nil, "", fmt.Errorf("bad cron cursor %q: %w", cursor, err)
	}
	var due time.Time
	for n := c.Schedule.Next(last); !n.After(now); n = c.Schedule.Next(n) {
		due = n
	}
	if due.IsZero() {
		return nil, cursor, nil
	}
	ev := event.Event{
		ID:   "cron:" + due.Format(time.RFC3339),
		Data: map[string]any{"scheduled_at": due.Format(time.RFC3339), "fired_at": now.Format(time.RFC3339)},
	}
	return []event.Event{ev}, due.Format(time.RFC3339), nil
}

// Script runs a command (via sh -c, in the project dir) that prints events as
// a JSON array or JSON lines. Each event object should carry an "id"; if not,
// its content hash is used. MOLA_CURSOR holds the stored cursor; an object
// {"_cursor": "..."} sets the next one.
type Script struct {
	Command string
	Dir     string
	Every   time.Duration
}

func (s *Script) Interval() time.Duration { return s.Every }

func (s *Script) Poll(ctx context.Context, cursor string) ([]event.Event, string, error) {
	r, err := proc.Run(ctx, proc.Cmd{Name: "sh", Args: []string{"-c", s.Command}, Dir: s.Dir,
		Env: []string{"MOLA_CURSOR=" + cursor}, Timeout: 5 * time.Minute})
	if err != nil {
		return nil, cursor, fmt.Errorf("trigger script: %w", err)
	}
	if r.ExitCode != 0 {
		return nil, cursor, fmt.Errorf("trigger script exited %d: %s", r.ExitCode, strings.TrimSpace(r.Stderr))
	}
	items, err := parseItems(r.Stdout)
	if err != nil {
		return nil, cursor, fmt.Errorf("trigger script output: %w", err)
	}
	next := cursor
	var evs []event.Event
	for _, it := range items {
		if c, ok := it["_cursor"]; ok && len(it) == 1 {
			next = fmt.Sprint(c)
			continue
		}
		evs = append(evs, event.Event{ID: itemID(it), Data: it})
	}
	return evs, next, nil
}

func parseItems(out string) ([]map[string]any, error) {
	out = strings.TrimSpace(out)
	if out == "" {
		return nil, nil
	}
	if strings.HasPrefix(out, "[") {
		var arr []map[string]any
		err := json.Unmarshal([]byte(out), &arr)
		return arr, err
	}
	var items []map[string]any
	dec := json.NewDecoder(strings.NewReader(out))
	for dec.More() {
		var m map[string]any
		if err := dec.Decode(&m); err != nil {
			return nil, err
		}
		items = append(items, m)
	}
	return items, nil
}

func itemID(m map[string]any) string {
	if id, ok := m["id"]; ok {
		return fmt.Sprint(id)
	}
	b, _ := json.Marshal(m) // map keys are sorted, so this is stable
	h := sha256.Sum256(b)
	return "sha256:" + hex.EncodeToString(h[:8])
}

// GitHubPR watches PRs in repos via the gh CLI and emits an event whenever a
// PR's updatedAt moves (new commits, comments, reviews, state changes).
type GitHubPR struct {
	Repos    []string
	State    string
	Backfill bool
	Every    time.Duration
	Dir      string
}

func (g *GitHubPR) Interval() time.Duration { return g.Every }

const prFields = "number,title,url,state,author,isDraft,headRefName,baseRefName,createdAt,updatedAt,mergedAt,body"

func (g *GitHubPR) Poll(ctx context.Context, cursor string) ([]event.Event, string, error) {
	cur := map[string]string{} // repo -> max updatedAt seen
	if cursor != "" {
		if err := json.Unmarshal([]byte(cursor), &cur); err != nil {
			return nil, cursor, fmt.Errorf("bad github_pr cursor: %w", err)
		}
	}
	var evs []event.Event
	for _, repo := range g.Repos {
		r, err := proc.Run(ctx, proc.Cmd{Name: "gh", Args: []string{"pr", "list", "--repo", repo, "--state", g.State,
			"--limit", "50", "--search", "sort:updated-desc", "--json", prFields}, Dir: g.Dir, Timeout: time.Minute})
		if err != nil {
			return nil, cursor, fmt.Errorf("gh pr list %s: %w", repo, err)
		}
		if r.ExitCode != 0 {
			return nil, cursor, fmt.Errorf("gh pr list %s: %s", repo, strings.TrimSpace(r.Stderr))
		}
		var prs []map[string]any
		if err := json.Unmarshal([]byte(r.Stdout), &prs); err != nil {
			return nil, cursor, fmt.Errorf("gh pr list %s: %w", repo, err)
		}
		since, known := cur[repo]
		maxSeen := since
		for _, pr := range prs {
			upd, _ := pr["updatedAt"].(string)
			if upd > maxSeen {
				maxSeen = upd
			}
			if (!known && !g.Backfill) || upd <= since {
				continue
			}
			pr["repo"] = repo
			evs = append(evs, event.Event{ID: fmt.Sprintf("%s#%v@%s", repo, pr["number"], upd), Data: pr})
		}
		if maxSeen == "" {
			maxSeen = time.Now().UTC().Format(time.RFC3339)
		}
		cur[repo] = maxSeen
	}
	b, _ := json.Marshal(cur)
	return evs, string(b), nil
}
