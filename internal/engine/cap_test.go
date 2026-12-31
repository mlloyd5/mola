package engine

import (
	"errors"
	"os"
	"path/filepath"
	"strings"
	"testing"

	"github.com/mlloyd5/mola/internal/config"
	"github.com/mlloyd5/mola/internal/store"
)

// withSettings gives the test a settings.yaml of its own and returns its path.
func withSettings(t *testing.T, text string) string {
	t.Helper()
	path := filepath.Join(t.TempDir(), "config", "settings.yaml")
	t.Setenv("MOLA_SETTINGS", path)
	if text != "" {
		must(t, os.MkdirAll(filepath.Dir(path), 0o700))
		must(t, os.WriteFile(path, []byte(text), 0o600))
	}
	return path
}

// priced puts a claude on PATH whose calls cost usd.
func priced(t *testing.T, usd string) {
	t.Helper()
	bin := t.TempDir()
	must(t, os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\ncat >/dev/null\necho '{\"type\":\"result\",\"subtype\":\"success\",\"result\":\"ok\",\"total_cost_usd\":"+usd+"}'\n"), 0o700))
	t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
}

const claudeAgents = "agents: {a: {harness: claude-code}, b: {harness: claude-code}, free: {harness: echo}, p: {pool: [a, b]}}\n"

func TestDailyCapEndsARun(t *testing.T) {
	file := withSettings(t, "project_usd_per_day: 1.5\n")
	priced(t, "0.4")
	e, fl := setupProject(t, claudeAgents, "trigger: {type: manual}\nsteps:\n  x: {agent: a, prompt: hi, next: x}\n")
	r, steps := runFlow(t, e, fl, map[string]any{"issue": "t-1"})
	// Two calls fit. Before the third, 0.8 + 1 is too much.
	if r.Status != store.StatusLimit || len(steps) != 3 || !r.HitDailyCap() || r.CostUSD != 0.8 {
		t.Fatalf("%+v %d", r, len(steps))
	}
	for _, want := range []string{"$0.80 of $1.50", "may need $1.00", "project_usd_per_day in " + file, "restart mola serve", "mola ticket release t-1"} {
		if !strings.Contains(r.Error, want) {
			t.Errorf("%q lacks %q", r.Error, want)
		}
	}
	// Agents that cost nothing go on, and so do steps without one.
	fl.Step("x").Agent, fl.Step("x").Next = "free", config.Done
	r, _ = runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	// Without a ticket there is none to release.
	fl.Step("x").Agent = "b"
	if r, _ = runFlow(t, e, fl, nil); !r.HitDailyCap() || strings.Contains(r.Error, "release") {
		t.Fatal(r.Error)
	}
	// A lower cap counts at once, a higher one after a restart.
	must(t, os.WriteFile(file, []byte("project_usd_per_day: 50\n"), 0o600))
	if r, _ = runFlow(t, e, fl, nil); !r.HitDailyCap() || !strings.Contains(r.Error, "of $1.50") {
		t.Fatal(r.Error)
	}
	p, err := config.Load(e.Project.Dir)
	must(t, err)
	e.Project = p
	r, _ = runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
	must(t, os.WriteFile(file, []byte("project_usd_per_day: 1\n"), 0o600))
	if r, _ = runFlow(t, e, fl, nil); !strings.Contains(r.Error, "of $1.00") {
		t.Fatal(r.Error)
	}
}

func TestDailyCapCoversBranchesAndJudge(t *testing.T) {
	withSettings(t, "project_usd_per_day: 2\n")
	priced(t, "0.6")
	e, fl := setupProject(t, claudeAgents, "steps:\n  x: {parallel: {agent: a, count: 2, prompt: hi, select: judge, judge: b}}\n")
	r, _ := runFlow(t, e, fl, nil)
	calls, err := e.Store.Invocations(t.Context(), r.ID)
	must(t, err)
	if !r.HitDailyCap() || len(calls) != 2 { // the judge is refused
		t.Fatalf("%+v %+v", r, calls)
	}
}

func TestWithoutCapNothingIsRefused(t *testing.T) {
	priced(t, "400")
	e, fl := setupProject(t, claudeAgents, "limits: {max_cost_usd: 5000}\nsteps:\n  x: {agent: a, prompt: hi}\n")
	for range 3 {
		must(t, e.Room(t.Context(), fl))
		r, _ := runFlow(t, e, fl, nil)
		wantSucceeded(t, r)
	}
}

// The cap says nothing about a pool's members: no reward, not even a loss.
func TestDailyCapSettlesNoRewards(t *testing.T) {
	withSettings(t, "project_usd_per_day: 1.5\n")
	priced(t, "0.6")
	e, fl := setupProject(t, claudeAgents, "steps:\n  x: {agent: p, prompt: hi, next: x}\n")
	r, _ := runFlow(t, e, fl, nil)
	ps, err := e.Store.RunPulls(t.Context(), r.ID)
	must(t, err)
	if !r.HitDailyCap() || len(ps) == 0 {
		t.Fatalf("%+v %+v", r, ps)
	}
	for _, p := range ps {
		if p.Reward != nil {
			t.Errorf("%+v", p)
		}
	}
}

func TestRoom(t *testing.T) {
	const agents = `agents:
  a: {harness: claude-code}
  dear: {harness: claude-code, limits: {usd: 4}}
  free: {harness: echo}
  p: {pool: [a, dear]}
`
	for _, c := range []struct {
		name, flow string
		spend      float64 // of $10 before
		need       float64 // 0 if there is room
	}{
		{"one call", "steps: {x: {agent: a, prompt: hi}}", 9, 0},
		{"no room for one call", "steps: {x: {agent: a, prompt: hi}}", 9.5, 1},
		{"dearest agent", "steps: {x: {agent: a, prompt: hi, next: y}, y: {agent: dear, prompt: hi}}", 6.5, 4},
		{"dearest member", "steps: {x: {agent: p, prompt: hi}}", 6.5, 4},
		{"judge", "steps: {x: {parallel: {agent: a, count: 2, prompt: hi, select: judge, judge: dear}}}", 6.5, 6},
		{"all branches", "steps: {x: {parallel: {agent: a, count: 3, prompt: hi}}}", 7.5, 3},
		{"room for all branches", "steps: {x: {parallel: {agent: a, count: 3, prompt: hi}}}", 7, 0},
		{"branches of different agents", "steps: {x: {parallel: {prompt: hi, branches: [{agent: a}, {agent: p}, {agent: free}]}}}", 5.5, 5},
		{"branches above the cap", "steps: {x: {parallel: {agent: dear, count: 3, prompt: hi}}}", 0, 0},
		{"branches above what is left", "steps: {x: {parallel: {agent: dear, count: 3, prompt: hi}}}", 0.1, 10},
		{"max_cost_usd", "limits: {max_cost_usd: 7}\nsteps: {x: {agent: a, prompt: hi}}", 3.5, 7},
		{"room for max_cost_usd", "limits: {max_cost_usd: 6}\nsteps: {x: {agent: a, prompt: hi}}", 3.5, 0},
		{"max_cost_usd below a call", "limits: {max_cost_usd: 0.5}\nsteps: {x: {agent: a, prompt: hi}}", 9.4, 1},
		{"max_cost_usd above the cap", "limits: {max_cost_usd: 70}\nsteps: {x: {agent: a, prompt: hi}}", 0, 0},
		{"free agent", "limits: {max_cost_usd: 7}\nsteps: {x: {agent: free, prompt: hi}}", 30, 0},
		{"no agent", "limits: {max_cost_usd: 7}\nsteps: {x: {shell: 'true'}}", 30, 0},
	} {
		t.Run(c.name, func(t *testing.T) {
			withSettings(t, "project_usd_per_day: 10\n")
			e, fl := setupProject(t, agents, c.flow+"\n")
			if c.spend > 0 {
				spend(t, e, c.spend)
			}
			err := e.Room(t.Context(), fl)
			if c.need == 0 {
				must(t, err)
				return
			}
			var capped *store.CapError
			if !errors.As(err, &capped) || capped.Need != c.need || !strings.Contains(err.Error(), "A running mola serve goes on after midnight; otherwise run this again") {
				t.Fatal(err)
			}
		})
	}
}

// One dear call raises what its agent reserves. Whoever is stopped by that has to
// learn why, since the cap itself looks far away.
func TestDearCallExplainsItself(t *testing.T) {
	withSettings(t, "project_usd_per_day: 20\n")
	priced(t, "15")
	e, fl := setupProject(t, claudeAgents, "limits: {max_cost_usd: 100}\nsteps:\n  x: {agent: a, prompt: hi, next: x}\n")
	const why = "Mola reserves $15.00 for each call by a because one of them cost that much or more in the last 30 days"
	if r, _ := runFlow(t, e, fl, nil); !r.HitDailyCap() || !strings.Contains(r.Error, why) {
		t.Fatal(r.Error)
	}
	fl.Limits.MaxCostUSD = 1
	if err := e.Room(t.Context(), fl); err == nil || !strings.Contains(err.Error(), why) {
		t.Fatal(err)
	}
	// With a limit of its own the agent reserves that.
	usd := 2.0
	a := e.Project.Agents["a"]
	a.Limits.USD = &usd
	e.Project.Agents["a"] = a
	must(t, e.Room(t.Context(), fl))
}

// spend records a call by another agent that cost usd today.
func spend(t *testing.T, e *Engine, usd float64) {
	t.Helper()
	ctx := t.Context()
	must(t, e.Store.CreateRun(ctx, &store.Run{ID: "spent", Flow: "other", Event: "{}", Status: store.StatusRunning}))
	call := store.Invocation{RunID: "spent", Seq: 1, Branch: -1, Step: "s", Agent: "other", Harness: "x", Outcome: "ok", Cost: usd, Known: true}
	must(t, e.Store.StartInvocation(ctx, call))
	must(t, e.Store.EndInvocation(ctx, call))
}

func TestSettingsFileIsAControlFile(t *testing.T) {
	for _, c := range []struct {
		name, settings, agent, script string
		violation                     bool
	}{
		{"changed", "project_usd_per_day: 5\n", "access: edit", `echo "project_usd_per_day: 500" >"$MOLA_SETTINGS"`, true},
		{"removed", "project_usd_per_day: 5\n", "access: edit", `rm "$MOLA_SETTINGS"`, true},
		{"created", "", "access: full", `mkdir -p "$(dirname "$OWNERS_FILE")"; echo >"$OWNERS_FILE"`, true},
		{"left alone", "project_usd_per_day: 5\n", "access: edit", `cat "$MOLA_SETTINGS" >/dev/null`, false},
		{"without access", "project_usd_per_day: 5\n", "timeout: 1m", `echo >"$MOLA_SETTINGS"`, false},
	} {
		t.Run(c.name, func(t *testing.T) {
			file := withSettings(t, c.settings)
			t.Setenv("OWNERS_FILE", file) // MOLA_SETTINGS names an empty one if there is none
			e, fl := limitedProject(t, c.agent, c.script, oneCall)
			r, _ := runFlow(t, e, fl, nil)
			if !c.violation {
				wantSucceeded(t, r)
				return
			}
			if call := onlyCall(t, e, r.ID); call.Outcome != "violation" || !strings.Contains(call.Detail, "control files: ") || !strings.Contains(call.Detail, filepath.Join(filepath.Base(filepath.Dir(file)), "settings.yaml")) {
				t.Fatalf("%+v", call)
			}
		})
	}
}

// mola.yaml can only be stricter, so an agent's env can't move the settings or
// hide the run from a mola that the agent starts.
func TestAgentEnvKeepsRunAndSettings(t *testing.T) {
	const env = `env: {HOME: /nowhere, XDG_CONFIG_HOME: /nowhere, MOLA_SETTINGS: /nowhere/s.yaml, MOLA_RUN_ID: "", MOLA_PROJECT: /nowhere, OTHER: kept}`
	for _, settings := range []string{"project_usd_per_day: 5\n", ""} {
		file := withSettings(t, settings)
		bin := t.TempDir()
		must(t, os.WriteFile(filepath.Join(bin, "claude"), []byte("#!/bin/sh\ncat >/dev/null\nprintf '{\"type\":\"result\",\"subtype\":\"success\",\"result\":\"%s|%s|%s|%s|%s\"}' \"$HOME\" \"$OTHER\" \"$MOLA_RUN_ID\" \"$MOLA_PROJECT\" \"$MOLA_SETTINGS\"\n"), 0o700))
		t.Setenv("PATH", bin+":"+os.Getenv("PATH"))
		if settings == "" {
			t.Setenv("MOLA_SETTINGS", "") // no file in the usual place either
			t.Setenv("HOME", t.TempDir())
			t.Setenv("XDG_CONFIG_HOME", "")
			t.Setenv("MOLA_PROJECTS", "")
			file = os.DevNull // not the project's own file
		}
		e, fl := setupProject(t, "agents: {a: {harness: claude-code, "+env+"}}\n", "steps: {x: {agent: a, prompt: hi}}\n")
		r, steps := runFlow(t, e, fl, nil)
		wantSucceeded(t, r)
		if want := strings.Join([]string{"/nowhere", "kept", r.ID, e.Project.Dir, file}, "|"); steps[0].Output != want {
			t.Errorf("%q\nwant %q", steps[0].Output, want)
		}
	}
}

// What an agent gets if the owner has no settings: a file that sets nothing. A
// mola with it has to work, also with an agent whose control files it compares.
func TestNoSettingsIsAnEmptyFile(t *testing.T) {
	t.Setenv("MOLA_SETTINGS", os.DevNull)
	e, fl := limitedProject(t, "access: edit", "echo x >>main.go", oneCall)
	must(t, e.Project.CheckSettings())
	if s, err := e.Project.SettingsNow(); err != nil || s.USDPerDay != nil {
		t.Fatal(s, err)
	}
	r, _ := runFlow(t, e, fl, nil)
	wantSucceeded(t, r)
}

// A mola that a step starts from another directory has to find the same
// settings, or it would have no cap.
func TestStepsGetTheSettingsByAnAbsolutePath(t *testing.T) {
	home := t.TempDir()
	must(t, os.WriteFile(filepath.Join(home, "settings.yaml"), []byte("project_usd_per_day: 5\n"), 0o600))
	t.Chdir(home)
	for _, c := range []struct{ name, value, other string }{
		{"MOLA_SETTINGS", "settings.yaml", "MOLA_PROJECTS"},
		{"MOLA_PROJECTS", "projects.yaml", "MOLA_SETTINGS"},
	} {
		t.Setenv(c.name, c.value)
		t.Setenv(c.other, "")
		e, fl := setup(t, "steps: {x: {shell: 'cd / && echo \"$"+c.name+"\"'}}\n")
		_, steps := runFlow(t, e, fl, nil)
		got := strings.TrimSpace(steps[0].Output)
		t.Setenv(c.name, got)
		if path, err := config.SettingsPath(); err != nil || !filepath.IsAbs(got) || path != e.Project.SettingsFile() || filepath.Base(got) != c.value {
			t.Errorf("%s=%q leads to %s, want %s (%v)", c.name, got, path, e.Project.SettingsFile(), err)
		}
	}
}
