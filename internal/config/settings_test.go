package config

import (
	"os"
	"path/filepath"
	"slices"
	"strings"
	"testing"
)

// No test may read the settings of whoever runs it.
func TestMain(m *testing.M) {
	empty, err := os.CreateTemp("", "mola-settings-*.yaml")
	if err != nil {
		panic(err)
	}
	empty.Close()
	os.Setenv("MOLA_SETTINGS", empty.Name())
	code := m.Run()
	os.Remove(empty.Name())
	os.Exit(code)
}

// owner is a home directory with a project and a settings.yaml.
type owner struct {
	t         *testing.T
	home, dir string
}

func newOwner(t *testing.T, settings, project string) *owner {
	t.Helper()
	home := t.TempDir()
	t.Setenv("HOME", home)
	t.Setenv("XDG_CONFIG_HOME", "")
	t.Setenv("MOLA_PROJECTS", "")
	t.Setenv("MOLA_SETTINGS", "")
	o := &owner{t, home, filepath.Join(home, "repos", "shop")}
	o.write(filepath.Join(o.dir, "mola.yaml"), project)
	if settings != "" {
		o.settings(settings)
	}
	return o
}

func (o *owner) write(path, text string) {
	o.t.Helper()
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		o.t.Fatal(err)
	}
	if err := os.WriteFile(path, []byte(text), 0o600); err != nil {
		o.t.Fatal(err)
	}
}

func (o *owner) file() string { return filepath.Join(o.home, ".config", "mola", "settings.yaml") }

func (o *owner) settings(text string) {
	o.t.Helper()
	o.write(o.file(), text)
}

func (o *owner) load() *Project {
	o.t.Helper()
	p, err := Load(o.dir)
	if err != nil {
		o.t.Fatal(err)
	}
	return p
}

// want checks the cap that counts now, 0 for none.
func (o *owner) want(p *Project, usd float64, off bool) {
	o.t.Helper()
	s, err := p.SettingsNow()
	if (err != nil) != off {
		o.t.Fatal(err)
	}
	if s.USDPerDay == nil && usd != 0 || s.USDPerDay != nil && *s.USDPerDay != usd {
		o.t.Fatalf("cap %v, want %v", s.USDPerDay, usd)
	}
}

func TestSettingsPath(t *testing.T) {
	home := t.TempDir()
	t.Setenv("HOME", home)
	for _, c := range []struct{ settings, projects, xdg, want string }{
		{"", "", "", filepath.Join(home, ".config/mola/settings.yaml")},
		{"", "", "/xdg", "/xdg/mola/settings.yaml"},
		{"", "/lists/projects.yaml", "/xdg", "/lists/settings.yaml"},
		{"/own/mine.yaml", "/lists/projects.yaml", "/xdg", "/own/mine.yaml"},
	} {
		t.Setenv("MOLA_SETTINGS", c.settings)
		t.Setenv("MOLA_PROJECTS", c.projects)
		t.Setenv("XDG_CONFIG_HOME", c.xdg)
		if got, err := SettingsPath(); err != nil || got != c.want {
			t.Error(got, err, "want", c.want)
		}
	}
}

func TestNoSettingsFileChangesNothing(t *testing.T) {
	o := newOwner(t, "", "agents: {a: {harness: claude-code}}\n")
	p := o.load()
	o.want(p, 0, false)
	if err := p.CheckSettings(); err != nil {
		t.Error(err)
	}
	if w, err := p.SettingWarnings(); err != nil || w != nil {
		t.Error(w, err)
	}
	for _, empty := range []string{"\n", "# nothing yet\n", "autonomy: {}\nprojects:\n", "projects: {~/repos/shop: }\n"} {
		o.settings(empty)
		o.want(p, 0, false)
		o.want(o.load(), 0, false)
	}
	// A service may have no home directory at all.
	t.Setenv("HOME", "")
	p = o.load()
	o.want(p, 0, false)
	if w, err := p.SettingWarnings(); err != nil || len(w) != 1 || !strings.Contains(w[0], "no home directory") {
		t.Error(w, err)
	}
}

func TestSettingsOfAProject(t *testing.T) {
	for _, c := range []struct {
		name, settings, project string
		want                    float64
		from                    string
	}{
		{"global", "project_usd_per_day: 20", "", 20, "settings.yaml"},
		{"own entry", "project_usd_per_day: 20\nprojects: {~/repos/shop: {project_usd_per_day: 5}}", "", 5, "settings.yaml, ~/repos/shop"},
		{"own entry may be looser", "project_usd_per_day: 20\nprojects: {~/repos/shop: {project_usd_per_day: 50}}", "", 50, "settings.yaml, ~/repos/shop"},
		{"entry inherits", "project_usd_per_day: 20\nprojects: {~/repos/shop: {autonomy: {}}}", "", 20, "settings.yaml"},
		{"another project", "project_usd_per_day: 20\nprojects: {~/repos/shopping: {project_usd_per_day: 5}}", "", 20, "settings.yaml"},
		{"only another project", "projects: {~/repos/shopping: {project_usd_per_day: 5}}", "", 0, "default"},
		{"below an entry", "projects: {~/repos: {project_usd_per_day: 7}}", "", 7, "settings.yaml, ~/repos"},
		{"most specific", "projects: {~/repos/shop: {project_usd_per_day: 5}, ~/repos: {project_usd_per_day: 7}, ~: {project_usd_per_day: 9}}", "", 5, "settings.yaml, ~/repos/shop"},
		{"most specific that sets it", "projects: {~: {project_usd_per_day: 9}, ~/repos/shop: {}, ~/repos: {project_usd_per_day: 7}}", "", 7, "settings.yaml, ~/repos"},
		{"through a link", "projects: {~/link: {project_usd_per_day: 5}}", "", 5, "settings.yaml, ~/link"},
		{"stricter mola.yaml", "project_usd_per_day: 20", "settings: {project_usd_per_day: 3}", 3, "mola.yaml"},
		{"looser mola.yaml", "project_usd_per_day: 20", "settings: {project_usd_per_day: 30}", 20, "settings.yaml"},
		{"looser mola.yaml, own entry", "projects: {~/repos/shop: {project_usd_per_day: 5}}", "settings: {project_usd_per_day: 6}", 5, "settings.yaml, ~/repos/shop"},
		{"mola.yaml alone", "", "settings: {project_usd_per_day: 3, autonomy: {}}", 3, "mola.yaml"},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := newOwner(t, c.settings, c.project+"\n")
			if err := os.Symlink(o.dir, filepath.Join(o.home, "link")); err != nil {
				t.Fatal(err)
			}
			p := o.load()
			if err := p.CheckSettings(); err != nil {
				t.Fatal(err)
			}
			o.want(p, c.want, false)
			v, err := p.SettingValues()
			if err != nil || len(v) != len(ownerKeys) || v[0].From != c.from {
				t.Fatalf("%+v %v", v, err)
			}
			// The same project by another path.
			o.dir = filepath.Join(o.home, "link")
			o.want(o.load(), c.want, false)
		})
	}
}

func TestWorktreesBelowAProjectShareItsEntry(t *testing.T) {
	o := newOwner(t, "projects: {~/repos/shop: {project_usd_per_day: 5}}", "")
	o.dir = filepath.Join(o.dir, ".mola", "worktrees", "x")
	o.write(filepath.Join(o.dir, "mola.yaml"), "")
	o.want(o.load(), 5, false)
}

func TestBadSettings(t *testing.T) {
	for _, c := range []struct{ text, want string }{
		{"autonomy: {}\nusd_per_day: 5\n", ":2: unknown key usd_per_day"},
		{"autonomy:\n  aprove: never\n", ":2: unknown key autonomy.aprove"},
		{"autonomy.approve: never\n", ":1: unknown key autonomy.approve"},
		{"\nproject_usd_per_day: lots\n", ":2: project_usd_per_day: want a number of dollars more than 0, such as 20"},
		{"project_usd_per_day: 0\n", ":1: project_usd_per_day: want"},
		{"project_usd_per_day: -1\n", ":1: project_usd_per_day: want"},
		{"project_usd_per_day: .inf\n", ":1: project_usd_per_day: want"},
		{"project_usd_per_day: .nan\n", ":1: project_usd_per_day: want"},
		{"project_usd_per_day:\n", ":1: project_usd_per_day: want"},
		{"project_usd_per_day: 5\nproject_usd_per_day: 9\n", ":2: project_usd_per_day is already on line 1"},
		{"projects:\n  ~/a:\n    project_usd: 5\n", ":3: unknown key project_usd"},
		{"projects:\n  ~/a: {projects: {}}\n", ":2: unknown key projects"},
		{"projects:\n  repos/shop: {}\n", `:2: projects: "repos/shop": want a directory that starts with / or ~/`},
		{"projects:\n  ~/repos/shop: {}\n  ~/repos/../repos/shop/: {}\n", ":3: projects: ~/repos/../repos/shop/ is the directory of line 2 again"},
		{"projects: [~/a]\n", ":1: projects: want keys and values"},
		{"- a\n", ":1: want keys and values"},
		{"autonomy: {}\n---\nproject_usd_per_day: 5\n", "only one YAML document"},
		{"autonomy: {\n", "yaml: line 1"},
	} {
		o := newOwner(t, c.text, "")
		p := o.load() // the project is usable, with everything off
		o.want(p, 0, true)
		if err := p.CheckSettings(); err == nil || !strings.Contains(err.Error(), c.want) || !strings.HasPrefix(err.Error(), o.file()) {
			t.Errorf("%q: %v, want %s", c.text, err, c.want)
		}
	}
	for _, c := range []struct{ text, want string }{
		{"agents: {}\nsettings:\n  project_usd_per_day: x\n", "mola.yaml:3: project_usd_per_day: want a number"},
		{"settings:\n  autonomy:\n\n    aprove: never\n", "mola.yaml:4: unknown key autonomy.aprove"},
		// 0 would switch the owner's cap off.
		{"settings:\n  <<: {project_usd_per_day: 0}\n", "mola.yaml: settings.project_usd_per_day: want a number"},
		{"settings:\n  <<: {project_usd_per_day: -3}\n", "mola.yaml: settings.project_usd_per_day: want a number"},
		{"<<: {settings: {project_usd_per_day: 0}}\n", "mola.yaml: settings.project_usd_per_day: want a number"},
		{"settings:\n  <<: {autonomy: {aprove: never}}\n", "mola.yaml: "},
	} {
		o := newOwner(t, "", c.text)
		if _, err := Load(o.dir); err == nil || !strings.HasPrefix(err.Error(), c.want) {
			t.Errorf("%q: %v", c.text, err)
		}
	}
}

func TestTighteningWorksAtOnce(t *testing.T) {
	o := newOwner(t, "project_usd_per_day: 20", "")
	p := o.load()
	o.settings("project_usd_per_day: 5")
	o.want(p, 5, false)
	o.settings("project_usd_per_day: 50") // needs a restart
	o.want(p, 5, false)
	o.want(o.load(), 50, false)
	o.settings("project_usd_per_day: 20")
	p = o.load()
	o.want(p, 20, false)
	o.settings("project_usd_per_day: 8")
	o.want(p, 8, false)
	for _, broken := range []string{"project_usd_per_day: 8000\nx: 1", "project_usd_per_day: ["} {
		o.settings(broken)
		o.want(p, 8, true) // the cap stays what it was
	}
	if err := os.Remove(o.file()); err != nil {
		t.Fatal(err)
	}
	o.want(p, 8, false)

	// A cap that is new counts at once as well, and stays without the file.
	p = o.load()
	o.want(p, 0, false)
	o.settings("project_usd_per_day: 5")
	o.want(p, 5, false)
	if err := os.Remove(o.file()); err != nil {
		t.Fatal(err)
	}
	o.want(p, 5, false)
	o.want(o.load(), 0, false)
}

func TestMistakeKeepsTheProjectsOwnCap(t *testing.T) {
	o := newOwner(t, "x: 1", "settings: {project_usd_per_day: 9}\n")
	p := o.load()
	o.want(p, 9, true)
	o.settings("project_usd_per_day: 4")
	o.want(p, 4, false)
}

func TestChangedProjectTurnsAutonomyOff(t *testing.T) {
	o := newOwner(t, "project_usd_per_day: 20", "settings: {project_usd_per_day: 9}\n")
	p := o.load()
	o.want(p, 9, false)
	o.write(filepath.Join(o.dir, "mola.yaml"), "settings: {project_usd_per_day: 99}\n")
	o.want(p, 9, true)
	o.settings("project_usd_per_day: 4") // the owner's own file still counts
	o.want(p, 4, true)
	if err := os.Remove(filepath.Join(o.dir, "mola.yaml")); err != nil {
		t.Fatal(err)
	}
	o.want(p, 4, true)
}

// Whoever names a file believes that it counts, and that its cap does.
func TestMissingSettingsFileIsAnError(t *testing.T) {
	o := newOwner(t, "", "")
	p := o.load()
	want := func(text string) {
		t.Helper()
		if _, err := p.SettingWarnings(); err == nil || !strings.Contains(err.Error(), text) {
			t.Error(err, "want", text)
		}
	}
	o.write(filepath.Join(o.home, ".config", "mola", "x"), "")
	if err := os.Symlink(filepath.Join(o.home, "dotfiles", "settings.yaml"), o.file()); err != nil {
		t.Fatal(err)
	}
	want(o.file() + " is a link to a file that isn't there")
	// A service file doesn't expand ~.
	t.Chdir(o.home)
	t.Setenv("MOLA_SETTINGS", "~/.config/mola/settings.yaml")
	p = o.load()
	want("$MOLA_SETTINGS names " + p.SettingsFile() + ", which isn't there")
	if !strings.HasSuffix(p.SettingsFile(), "/~/.config/mola/settings.yaml") {
		t.Error(p.SettingsFile())
	}
}

func TestStricter(t *testing.T) {
	usd := func(v float64) OwnerSettings { return OwnerSettings{USDPerDay: &v} }
	for _, c := range []struct {
		a, b OwnerSettings
		want float64
	}{{usd(5), usd(20), 5}, {usd(20), usd(5), 5}, {usd(5), OwnerSettings{}, 5}, {OwnerSettings{}, usd(5), 5}} {
		if s := Stricter(c.a, c.b); s.USDPerDay == nil || *s.USDPerDay != c.want {
			t.Error(s)
		}
	}
	if s := Stricter(OwnerSettings{}, OwnerSettings{}); s.USDPerDay != nil {
		t.Error(*s.USDPerDay)
	}
}

func TestEnvWarnings(t *testing.T) {
	p := newOwner(t, "", "agents: {a: {harness: echo, env: {MOLA_RUN_ID: x, MOLA_MEMORY: 'off', HOME: /x, MOLA_SETTINGS: s, MOLA_PROJECT: /x}}, b: {harness: echo}}\n").load()
	want := []string{"agent a: env: MOLA_PROJECT has no effect, because Mola sets it itself", "agent a: env: MOLA_RUN_ID has no effect, because Mola sets it itself", "agent a: env: MOLA_SETTINGS has no effect, because Mola sets it itself"}
	if got := p.EnvWarnings(); !slices.Equal(got, want) {
		t.Errorf("%q", got)
	}
}

// A file that is gone isn't the same as one that never was: the cap it had holds.
func TestSettingsForAgents(t *testing.T) {
	o := newOwner(t, "", "")
	p := o.load()
	if got := p.SettingsForAgents(); got != os.DevNull {
		t.Error("never there:", got)
	}
	o.settings("project_usd_per_day: 5\n") // while p runs
	for _, p := range []*Project{p, o.load()} {
		if got := p.SettingsForAgents(); got != o.file() {
			t.Error("there:", got)
		}
	}
	p = o.load()
	if err := os.Remove(o.file()); err != nil {
		t.Fatal(err)
	}
	if got := p.SettingsForAgents(); got != o.file() {
		t.Error("gone:", got)
	}
	named := filepath.Join(o.home, "mine.yaml")
	t.Setenv("MOLA_SETTINGS", named)
	if got := o.load().SettingsForAgents(); got != named {
		t.Error("named, but not there:", got)
	}
}

func TestSettingWarnings(t *testing.T) {
	const agents = `
agents:
  open: {harness: claude-code}
  capped: {harness: claude-code, limits: {usd: 2}}
  free: {harness: echo}
  unused: {harness: claude-code}
  pool: {pool: [open, capped]}
`
	for _, c := range []struct {
		name, settings, project string
		want                    []string
	}{
		{"no cap", "autonomy: {}", agents, nil},
		{"cap", "project_usd_per_day: 20", agents, []string{"agents without limits.usd: open."}},
		{"cap, other CLIs", "project_usd_per_day: 20", "agents: {open: {harness: codex}, capped: {harness: h}, free: {harness: opencode}, unused: {harness: pi}, pool: {pool: [open, capped]}}\nvendors: [anthropic, openai]\nharnesses: {h: {command: [cat]}}", []string{"agents whose CLI can't take limits.usd: capped, free, open."}},
		{"cap, prices", "project_usd_per_day: 20", "agents: {open: {harness: codex, model: m}, capped: {harness: codex, model: m}, free: {harness: echo}, unused: {harness: pi}, pool: {pool: [open, capped]}}\nvendors: [anthropic, openai]\nprices: {m: {in: 1, out: 2}}", []string{"a call can end above it. A cost that Mola estimates from prices counts as at least $1"}},
		{"looser", "project_usd_per_day: 20", "settings: {project_usd_per_day: 30}", []string{"mola.yaml: settings.project_usd_per_day: $30.00 has no effect: your own settings are stricter ($20.00)"}},
		{"stricter", "project_usd_per_day: 20", "settings: {project_usd_per_day: 10}", nil},
		{"equal", "project_usd_per_day: 20", "settings: {project_usd_per_day: 20}", nil},
		{"parallel", "project_usd_per_day: 2.5", "agents: {a: {harness: claude-code, limits: {usd: 0.5}}, free: {harness: echo}}", []string{"flow g: step x reserves $3.00 for its calls, more than the daily cap of $2.50"}},
		{"step as high as the cap", "project_usd_per_day: 2", "agents: {a: {harness: claude-code, limits: {usd: 0.5}}, free: {harness: echo}}", []string{"flow f: one step can reserve all of the daily cap of $2.00, so mola serve", "flow g: step x reserves $3.00"}},
		{"entries", "projects:\n  ~/repos/shop: {}\n  ~/repos: {}\n  ~/listed: {}\n  ~/typo: {}\n  ~/empty: {}\n", "", []string{":5: projects: ~/typo has no mola.yaml", ":6: projects: ~/empty has no mola.yaml"}},
	} {
		t.Run(c.name, func(t *testing.T) {
			o := newOwner(t, c.settings, c.project+"\n")
			o.write(filepath.Join(o.dir, "flows", "f.yaml"), "steps: {s: {shell: 'true'}}\n")
			if strings.Contains(c.project, "unused") {
				o.write(filepath.Join(o.dir, "flows", "f.yaml"), "steps:\n  s: {agent: pool, prompt: hi, next: t}\n  t: {agent: free, prompt: hi}\n")
			}
			if strings.Contains(c.project, "usd: 0.5") {
				o.write(filepath.Join(o.dir, "flows", "f.yaml"), "trigger: {type: cron, schedule: '@daily'}\nsteps: {x: {parallel: {agent: a, count: 2, prompt: hi, select: judge, judge: free}}}\n")
				o.write(filepath.Join(o.dir, "flows", "g.yaml"), "steps: {x: {parallel: {agent: a, count: 3, prompt: hi}}}\n")
			}
			o.write(filepath.Join(o.home, "listed", "deep", "mola.yaml"), "")
			o.write(filepath.Join(o.home, "empty", "x"), "")
			o.write(filepath.Join(o.home, ".config", "mola", "projects.yaml"), "projects: [{name: d, dir: "+filepath.Join(o.home, "listed", "deep")+"}]\n")
			got, err := o.load().SettingWarnings()
			if err != nil || len(got) != len(c.want) {
				t.Fatal(got, err)
			}
			for i, w := range c.want {
				if !strings.Contains(got[i], w) {
					t.Errorf("%s, want %s", got[i], w)
				}
			}
		})
	}
}
