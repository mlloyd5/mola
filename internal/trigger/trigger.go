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
	"regexp"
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
	case "manual", config.TriggerCouncil: // the council runs from the triage loop
		return nil, nil
	case "cron":
		sched, err := schedule(t.Schedule)
		if err != nil {
			return nil, err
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

func schedule(s string) (cron.Schedule, error) {
	// The parser panics on a time zone alone.
	if strings.HasPrefix(s, "TZ=") || strings.HasPrefix(s, "CRON_TZ=") {
		if !strings.Contains(s, " ") {
			return nil, fmt.Errorf("cron schedule %q: no fields after the time zone", s)
		}
	}
	sched, err := cron.ParseStandard(s)
	if err != nil {
		return nil, fmt.Errorf("cron schedule %q: %w", s, err)
	}
	return sched, nil
}

// Check finds what would keep a trigger from ever starting its flow, without
// asking GitHub or running a script. Only mola validate refuses that: someone
// may start the flow by hand.
func Check(t config.Trigger) error {
	switch t.Type {
	case "cron":
		sched, err := schedule(t.Schedule)
		if err != nil {
			return err
		}
		if sched.Next(time.Now()).IsZero() {
			return fmt.Errorf("cron schedule %q: there is no such day", t.Schedule)
		}
	case "github_pr":
		if prStates[t.State] == "" {
			return fmt.Errorf("github_pr state must be open, closed, merged or all, not %q", t.State)
		}
		for _, repo := range t.Repos {
			if !repoName.MatchString(repo) {
				return fmt.Errorf("github_pr repos: %q must have the form owner/name", repo)
			}
		}
	}
	return nil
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
	for n := c.Schedule.Next(last); !n.IsZero() && !n.After(now); n = c.Schedule.Next(n) {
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
		if it == nil { // null, which jq prints when it finds nothing
			continue
		}
		if c, ok := it["_cursor"]; ok && len(it) == 1 {
			// A number as the script wrote it, not as 1.766666666e+09.
			if json.Unmarshal(c, &next) != nil {
				next = string(c)
			}
			continue
		}
		data := make(map[string]any, len(it))
		for k, raw := range it {
			var v any
			if err := json.Unmarshal(raw, &v); err != nil {
				return nil, cursor, fmt.Errorf("trigger script output: %w", err)
			}
			data[k] = v
		}
		evs = append(evs, event.Event{ID: itemID(data), Data: data})
	}
	return evs, next, nil
}

func parseItems(out string) ([]map[string]json.RawMessage, error) {
	out = strings.TrimSpace(out)
	if out == "" {
		return nil, nil
	}
	if strings.HasPrefix(out, "[") {
		var arr []map[string]json.RawMessage
		err := json.Unmarshal([]byte(out), &arr)
		return arr, err
	}
	var items []map[string]json.RawMessage
	dec := json.NewDecoder(strings.NewReader(out))
	for dec.More() {
		var m map[string]json.RawMessage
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

// The end cursor is opaque. Stop only below the previous timestamp, never
// between equal timestamps, including ties that straddle pages.
const prQuery = `query($owner:String!,$name:String!,$after:String){
 repository(owner:$owner,name:$name){
 pullRequests(first:100,after:$after,states:[STATES],orderBy:{field:UPDATED_AT,direction:DESC}){
 nodes{number title url state author{login} isDraft headRefName headRefOid baseRefName createdAt updatedAt mergedAt body}
 pageInfo{hasNextPage endCursor}
 }}}`

// prStates are the values of state, with what GitHub calls them.
var prStates = map[string]string{"": "OPEN", "open": "OPEN", "merged": "MERGED", "closed": "CLOSED,MERGED", "all": "OPEN,CLOSED,MERGED"}

var repoName = regexp.MustCompile(`^[^/\s]+/[^/\s]+$`)

type prPage struct {
	Nodes    []map[string]any
	PageInfo struct {
		HasNextPage bool
		EndCursor   string
	}
}

func (g *GitHubPR) page(ctx context.Context, repo, after string) (*prPage, error) {
	owner, name, ok := strings.Cut(repo, "/")
	states := prStates[g.State]
	if !ok || owner == "" || name == "" || states == "" {
		return nil, fmt.Errorf("invalid repository or state")
	}
	args := []string{"api", "graphql", "-f", "query=" + strings.Replace(prQuery, "STATES", states, 1), "-f", "owner=" + owner, "-f", "name=" + name}
	if after != "" {
		args = append(args, "-f", "after="+after)
	}
	r, err := proc.Run(ctx, proc.Cmd{Name: "gh", Args: args, Dir: g.Dir, Timeout: time.Minute})
	if err != nil {
		return nil, err
	}
	if r.ExitCode != 0 {
		return nil, fmt.Errorf("gh api: %s", strings.TrimSpace(r.Stderr))
	}
	var response struct {
		Data struct {
			Repository struct{ PullRequests *prPage }
		}
		Errors []json.RawMessage
	}
	if err = json.Unmarshal([]byte(r.Stdout), &response); err != nil {
		return nil, err
	}
	page := response.Data.Repository.PullRequests
	if len(response.Errors) > 0 || page == nil || page.Nodes == nil {
		return nil, fmt.Errorf("incomplete GitHub response")
	}
	return page, nil
}

func (g *GitHubPR) Poll(ctx context.Context, cursor string) ([]event.Event, string, error) {
	// Preserve legacy repo -> timestamp cursors. The additional key records
	// boundary IDs even when the first poll intentionally skipped backfill.
	cur := map[string]string{}
	if cursor != "" {
		if err := json.Unmarshal([]byte(cursor), &cur); err != nil || cur == nil {
			return nil, cursor, fmt.Errorf("invalid github_pr cursor")
		}
	}
	var evs []event.Event
	for _, repo := range g.Repos {
		since, known := cur[repo]
		boundary := map[string]bool{}
		key := "boundary:" + repo
		if cur[key] != "" {
			if err := json.Unmarshal([]byte(cur[key]), &boundary); err != nil || boundary == nil {
				return nil, cursor, fmt.Errorf("bad github_pr boundary")
			}
		}
		maxSeen := since
		latest := boundary
		seen := map[string]bool{}
		after := ""
		for {
			page, err := g.page(ctx, repo, after)
			if err != nil {
				return nil, cursor, fmt.Errorf("github_pr %s: %w", repo, err)
			}
			stop := false
			for _, pr := range page.Nodes {
				upd, _ := pr["updatedAt"].(string)
				if _, err = time.Parse(time.RFC3339, upd); err != nil || pr["number"] == nil {
					return nil, cursor, fmt.Errorf("invalid GitHub PR")
				}
				if upd < since {
					stop = true
					break
				}
				id := fmt.Sprintf("%s#%v@%s", repo, pr["number"], upd)
				if upd > maxSeen {
					maxSeen = upd
					latest = map[string]bool{}
				}
				skip := seen[id] || (upd == since && boundary[id]) || (!known && !g.Backfill)
				seen[id] = true
				if upd == maxSeen {
					latest[id] = true
				}
				if skip {
					continue
				}
				pr["repo"] = repo
				evs = append(evs, event.Event{ID: id, Data: pr})
			}
			if stop || !page.PageInfo.HasNextPage {
				break
			}
			next := page.PageInfo.EndCursor
			if next == "" || next == after {
				return nil, cursor, fmt.Errorf("GitHub pagination stalled")
			}
			after = next
		}
		if maxSeen == "" {
			maxSeen = time.Now().UTC().Format(time.RFC3339)
		}
		b, _ := json.Marshal(latest)
		cur[repo], cur[key] = maxSeen, string(b)
	}
	b, _ := json.Marshal(cur)
	return evs, string(b), nil
}
