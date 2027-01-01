package config

import (
	"bytes"
	"errors"
	"fmt"
	"io"
	"maps"
	"math"
	"os"
	"path/filepath"
	"reflect"
	"slices"
	"strings"
	"sync"

	"gopkg.in/yaml.v3"

	"github.com/mlloyd5/mola/internal/harness"
)

// OwnerSettings say what Mola may spend and do by itself. The owner writes them
// in settings.yaml, for every project or for one; mola.yaml can only make them
// stricter. A nil field isn't set there.
//
// A new key is a field here or in Autonomy and a line in ownerKeys. What counts
// at the moment of a decision is what SettingsNow returns.
type OwnerSettings struct {
	USDPerDay *float64 `yaml:"project_usd_per_day"`
	Autonomy  Autonomy `yaml:"autonomy"`
}

// Autonomy is what Mola may decide in the owner's place.
type Autonomy struct {
	Approve    *Approve `yaml:"approve"`
	Close      *string  `yaml:"close"`      // never | accepted
	Findings   *string  `yaml:"findings"`   // record | fix
	Violations *string  `yaml:"violations"` // stop | retry
	Deliver    *string  `yaml:"deliver"`    // never | pr | merge
}

// Fixes reports whether a review with findings may lead to its step's fix.
func (a Autonomy) Fixes() bool { return a.Findings != nil && *a.Findings == "fix" }

// Retries reports whether a step may run again after a forbidden change.
func (a Autonomy) Retries() bool { return a.Violations != nil && *a.Violations == "retry" }

// Values of autonomy.deliver, besides never.
const (
	DeliverPR    = "pr"
	DeliverMerge = "merge"
)

// Delivers returns what may happen with accepted work: Never, DeliverPR or
// DeliverMerge.
func (a Autonomy) Delivers() string {
	if a.Deliver == nil {
		return Never
	}
	return *a.Deliver
}

const deliverKey = "autonomy.deliver"

const capKey = "project_usd_per_day"

// ownerKeys are the keys of OwnerSettings. Every key of Autonomy needs a
// default, the value that allows nothing.
var ownerKeys = []ownerKey{
	newOwnerKey(capKey, "a number of dollars more than 0, such as 20",
		func(s *OwnerSettings) **float64 { return &s.USDPerDay }, nil,
		func(usd float64) bool { return usd > 0 && !math.IsInf(usd, 0) }, // NaN isn't more than 0
		func(a, b float64) float64 { return min(a, b) },
		func(usd *float64) string {
			if usd == nil {
				return "no cap"
			}
			return fmt.Sprintf("$%.2f", *usd)
		}),
	newOwnerKey(approveKey, "never, or which tickets, such as {type: [bug], labels: [auto-ok]}",
		func(s *OwnerSettings) **Approve { return &s.Autonomy.Approve }, &Approve{},
		func(Approve) bool { return true }, both, (*Approve).String),
	wordKey(closeKey, func(s *OwnerSettings) **string { return &s.Autonomy.Close }, Never, CloseAccepted),
	wordKey("autonomy.findings", func(s *OwnerSettings) **string { return &s.Autonomy.Findings }, "record", "fix"),
	wordKey("autonomy.violations", func(s *OwnerSettings) **string { return &s.Autonomy.Violations }, "stop", "retry"),
	wordKey(deliverKey, func(s *OwnerSettings) **string { return &s.Autonomy.Deliver }, Never, DeliverPR, DeliverMerge),
}

// wordKey is a key whose value is one of words, the strictest first. That one
// is the default.
func wordKey(name string, field func(*OwnerSettings) **string, words ...string) ownerKey {
	return newOwnerKey(name, strings.Join(words, " or "), field, &words[0],
		func(v string) bool { return slices.Contains(words, v) },
		func(a, b string) string { return words[min(slices.Index(words, a), slices.Index(words, b))] },
		func(v *string) string { return *v })
}

// ownerKey is one key, whatever the type of its value.
type ownerKey struct {
	name     string // as in the file, with the section: autonomy.x
	want     string // what a value has to be
	read     func(n *yaml.Node, to *OwnerSettings) bool
	fill     func(to *OwnerSettings, from OwnerSettings) bool // if to has no value and from has one
	stricter func(a, b OwnerSettings, to *OwnerSettings)
	ok       func(s OwnerSettings) bool // not set, or a value that may be
	value    func(s OwnerSettings) any  // a nil pointer if not set
	text     func(s OwnerSettings) string
	defaults func(to *OwnerSettings)
}

func newOwnerKey[T any](name, want string, field func(*OwnerSettings) **T, def *T, ok func(T) bool, stricter func(a, b T) T, text func(*T) string) ownerKey {
	get := func(s OwnerSettings) *T { return *field(&s) }
	return ownerKey{name: name, want: want,
		read: func(n *yaml.Node, to *OwnerSettings) bool {
			var v *T
			if decodeStrict(n, &v) != nil || v == nil || !ok(*v) {
				return false
			}
			*field(to) = v
			return true
		},
		fill: func(to *OwnerSettings, from OwnerSettings) bool {
			if get(*to) != nil || get(from) == nil {
				return false
			}
			*field(to) = get(from)
			return true
		},
		stricter: func(a, b OwnerSettings, to *OwnerSettings) {
			switch x, y := get(a), get(b); {
			case x == nil:
				*field(to) = y
			case y == nil:
				*field(to) = x
			default:
				v := stricter(*x, *y)
				*field(to) = &v
			}
		},
		ok:       func(s OwnerSettings) bool { v := get(s); return v == nil || ok(*v) },
		value:    func(s OwnerSettings) any { return get(s) },
		text:     func(s OwnerSettings) string { return text(get(s)) },
		defaults: func(to *OwnerSettings) { *field(to) = def },
	}
}

// Stricter combines two settings key by key into what both allow. A key that
// one of them doesn't set is up to the other.
func Stricter(a, b OwnerSettings) OwnerSettings {
	var s OwnerSettings
	for _, k := range ownerKeys {
		k.stricter(a, b, &s)
	}
	return s
}

// allOff is what counts if nobody sets anything.
func allOff() OwnerSettings {
	var s OwnerSettings
	for _, k := range ownerKeys {
		k.defaults(&s)
	}
	return s
}

// SettingsPath is the owner's settings file: $MOLA_SETTINGS, or settings.yaml
// next to the default project list.
func SettingsPath() (string, error) {
	if p := os.Getenv("MOLA_SETTINGS"); p != "" {
		return filepath.Abs(p)
	}
	path, err := ProjectsPath()
	return filepath.Join(filepath.Dir(path), "settings.yaml"), err
}

// ownerFile is settings.yaml as written.
type ownerFile struct {
	OwnerSettings
	projects []ownerEntry
}

// ownerEntry holds for a directory and everything below it.
type ownerEntry struct {
	OwnerSettings
	name string // as written
	line int
	dir  string
	info os.FileInfo // nil if there is no such directory
}

// readOwnerFile reads settings.yaml. A missing file sets nothing, unless the
// owner named it: then the cap they believe in would be gone without a word.
func readOwnerFile(path string) (ownerFile, error) {
	var f ownerFile
	if path == "" {
		return f, nil
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return f, missing(path)
	}
	if err != nil {
		return f, err
	}
	dec := yaml.NewDecoder(bytes.NewReader(b))
	var doc, more yaml.Node
	if err := dec.Decode(&doc); err != nil {
		if errors.Is(err, io.EOF) {
			return f, nil
		}
		return f, fmt.Errorf("%s: %w", path, err)
	}
	if err := dec.Decode(&more); !errors.Is(err, io.EOF) {
		return f, fmt.Errorf("%s:%d: only one YAML document is allowed", path, max(more.Line, 1))
	}
	projects, err := f.read(path, doc.Content[0], "projects")
	if err != nil || projects == nil {
		return f, err
	}
	err = eachKey(path, "projects", projects, func(k, v *yaml.Node) error {
		e := ownerEntry{name: k.Value, line: k.Line}
		if e.dir, err = expandDir(e.name); err != nil {
			return fmt.Errorf("%s:%d: projects: %q: %w", path, e.line, e.name, err)
		}
		if info, err := os.Stat(e.dir); err == nil {
			e.info = info
		}
		for _, other := range f.projects {
			if other.dir == e.dir || e.info != nil && other.info != nil && os.SameFile(e.info, other.info) {
				return fmt.Errorf("%s:%d: projects: %s is the directory of line %d again; use one entry", path, e.line, e.name, other.line)
			}
		}
		if _, err := e.read(path, v, ""); err != nil {
			return err
		}
		f.projects = append(f.projects, e)
		return nil
	})
	return f, err
}

func expandDir(dir string) (string, error) {
	if dir == "~" || strings.HasPrefix(dir, "~/") {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		dir = filepath.Join(home, dir[1:])
	}
	if !filepath.IsAbs(dir) {
		return "", errors.New("want a directory that starts with / or ~/")
	}
	return filepath.Clean(dir), nil
}

// read takes the settings from a mapping of path. It returns the value of the
// key that only this place has, if it is there.
func (s *OwnerSettings) read(path string, n *yaml.Node, extra string) (*yaml.Node, error) {
	var found *yaml.Node
	return found, eachKey(path, "", n, func(k, v *yaml.Node) error {
		switch {
		case extra != "" && k.Value == extra:
			found = v
			return nil
		case k.Value == "autonomy":
			return eachKey(path, "autonomy", v, func(k, v *yaml.Node) error {
				return s.readKey(path, "autonomy."+k.Value, k, v)
			})
		}
		return s.readKey(path, k.Value, k, v)
	})
}

func (s *OwnerSettings) readKey(path, name string, key, value *yaml.Node) error {
	i := slices.IndexFunc(ownerKeys, func(k ownerKey) bool { return k.name == name })
	if i < 0 || strings.Contains(key.Value, ".") {
		return fmt.Errorf("%s:%d: unknown key %s", path, key.Line, name)
	}
	if value.Kind == yaml.AliasNode {
		value = value.Alias
	}
	if !ownerKeys[i].read(value, s) {
		return fmt.Errorf("%s:%d: %s: want %s", path, key.Line, name, ownerKeys[i].want)
	}
	return nil
}

// eachKey calls do for the keys of a mapping, which may be empty.
func eachKey(path, name string, n *yaml.Node, do func(key, value *yaml.Node) error) error {
	if n.Kind == yaml.AliasNode {
		n = n.Alias
	}
	if n.Kind == yaml.ScalarNode && n.Tag == "!!null" {
		return nil
	}
	if n.Kind != yaml.MappingNode {
		if name != "" {
			name += ": "
		}
		return fmt.Errorf("%s:%d: %swant keys and values", path, n.Line, name)
	}
	lines := map[string]int{}
	for i := 0; i+1 < len(n.Content); i += 2 {
		k := n.Content[i]
		if line, dup := lines[k.Value]; dup {
			return fmt.Errorf("%s:%d: %s is already on line %d", path, k.Line, k.Value, line)
		}
		lines[k.Value] = k.Line
		if err := do(k, n.Content[i+1]); err != nil {
			return err
		}
	}
	return nil
}

// checkOwnerKeys reports a mistake in the settings that mola.yaml shares with
// settings.yaml, in the same words.
func checkOwnerKeys(b []byte) error {
	var doc yaml.Node
	if yaml.Unmarshal(b, &doc) != nil || len(doc.Content) == 0 {
		return nil // strictUnmarshal says what is wrong
	}
	settings := mapped(doc.Content[0], "settings")
	if settings == nil {
		return nil
	}
	shared := yaml.Node{Kind: yaml.MappingNode}
	for i := 0; i+1 < len(settings.Content); i += 2 {
		if k := settings.Content[i]; k.Value == "autonomy" || slices.ContainsFunc(ownerKeys, func(o ownerKey) bool { return o.name == k.Value }) {
			shared.Content = append(shared.Content, k, settings.Content[i+1])
		}
	}
	_, err := new(OwnerSettings).read("mola.yaml", &shared, "")
	return err
}

// checkMerged reports a bad value that checkOwnerKeys can't see, because
// mola.yaml has it by way of a merge key (<<). A cap of 0 would mean none.
func (s OwnerSettings) checkMerged() error {
	for _, k := range ownerKeys {
		if !k.ok(s) {
			return fmt.Errorf("settings.%s: want %s", k.name, k.want)
		}
	}
	return nil
}

// mapped returns the mapping under a key of the mapping n, or nil.
func mapped(n *yaml.Node, key string) *yaml.Node {
	for i := 0; n.Kind == yaml.MappingNode && i+1 < len(n.Content); i += 2 {
		if v := n.Content[i+1]; n.Content[i].Value == key {
			if v.Kind == yaml.AliasNode {
				v = v.Alias
			}
			if v.Kind == yaml.MappingNode {
				return v
			}
		}
	}
	return nil
}

// about returns the entries for dir, the most specific first.
func (f ownerFile) about(dir string) []ownerEntry {
	if real, err := filepath.EvalSymlinks(dir); err == nil {
		dir = real
	}
	var out []ownerEntry
	for {
		if info, err := os.Stat(dir); err == nil {
			for _, e := range f.projects {
				if e.info != nil && os.SameFile(info, e.info) {
					out = append(out, e)
				}
			}
		}
		up := filepath.Dir(dir)
		if up == dir {
			return out
		}
		dir = up
	}
}

// ownerState is what a loaded Project knows of the owner's settings. Copies of
// the Project share it.
type ownerState struct {
	path string // of settings.yaml; empty without a home directory
	had  bool   // Load found the file, or the owner named one

	mu     sync.Mutex
	strict OwnerSettings // the strictest that held at any time since Load
}

// Where a value comes from.
const (
	fromDefault  = "default"
	fromSettings = "settings.yaml"
	fromProject  = "mola.yaml"
)

// resolve reads settings.yaml and returns what holds for p, with the origin of
// each key, and what holds without mola.yaml.
func (p *Project) resolve() (s, owner OwnerSettings, from []string, err error) {
	f, err := readOwnerFile(p.SettingsFile())
	if err != nil {
		return Stricter(allOff(), p.Settings.Asks), allOff(), nil, err // mola.yaml's cap still holds
	}
	entries := f.about(p.Dir)
	for _, k := range ownerKeys {
		origin := fromDefault
		for _, e := range entries {
			if k.fill(&owner, e.OwnerSettings) {
				origin = fromSettings + ", " + e.name
			}
		}
		if k.fill(&owner, f.OwnerSettings) {
			origin = fromSettings
		}
		k.fill(&owner, allOff())
		from = append(from, origin)
	}
	s = Stricter(owner, p.Settings.Asks)
	for i, k := range ownerKeys {
		if !reflect.DeepEqual(k.value(s), k.value(owner)) {
			from[i] = fromProject
		}
	}
	// A cap in mola.yaml isn't enough: the project would decide what it may cost.
	if err := owner.needsCap(); err != nil && s.Autonomy.Approve.Any() {
		return Stricter(allOff(), p.Settings.Asks), allOff(), nil, fmt.Errorf("%s: %w", p.SettingsFile(), err)
	}
	return s, owner, from, nil
}

// loadOwner resolves the owner's settings. A mistake in settings.yaml doesn't
// make the project unusable: everything is off then, and CheckSettings reports
// it to the commands that need to know.
func (p *Project) loadOwner() {
	path, err := SettingsPath()
	if err != nil {
		path = "" // no home directory, so no file
	}
	_, missing := os.Lstat(path)
	p.owner = &ownerState{path: path, had: missing == nil || os.Getenv("MOLA_SETTINGS") != ""}
	p.owner.strict, _, _, _ = p.resolve()
}

// OwnerCap returns the daily cap that settings.yaml alone sets for a project
// directory whose mola.yaml can't be loaded, or nil.
func OwnerCap(dir string) *float64 {
	p := &Project{Dir: dir}
	p.loadOwner()
	return p.owner.strict.USDPerDay
}

// SettingsFile is the absolute path of settings.yaml, whether or not it exists.
// It is empty if there is no place to look.
func (p *Project) SettingsFile() string {
	if p.owner == nil {
		return "" // not from Load
	}
	return p.owner.path
}

// SettingsForAgents is what $MOLA_SETTINGS has to be for a mola that an agent
// starts: the same file, or an empty one if the owner has none. The agent mustn't
// find another, since the project could have one there that allows what the owner
// never did. A file that has gone since Load isn't replaced by an empty one: this
// Mola still holds its cap, and the other one refuses to start work.
func (p *Project) SettingsForAgents() string {
	file := p.SettingsFile()
	if _, err := os.Stat(file); errors.Is(err, os.ErrNotExist) && (file == "" || !p.owner.had) {
		return os.DevNull
	}
	return file
}

// CheckSettings reads settings.yaml and returns what is wrong with it, or with
// what it says about p.
func (p *Project) CheckSettings() error {
	_, _, _, err := p.resolve()
	return err
}

// SettingsNow returns the settings to go by for a decision that Mola makes at
// this moment. Something stricter counts as soon as it is in settings.yaml,
// something looser only once Mola starts again, also if it takes back what came
// after the start: a change by an agent, or half an edit, must not allow
// anything.
//
// The settings are always usable. The error only says why all of autonomy is
// off: settings.yaml can't be used, or mola.yaml isn't what was loaded any more.
// The daily cap then stays.
func (p *Project) SettingsNow() (OwnerSettings, error) {
	o := p.owner
	if o == nil {
		return allOff(), nil
	}
	o.mu.Lock()
	defer o.mu.Unlock()
	now, _, _, err := p.resolve()
	if err == nil {
		o.strict = Stricter(o.strict, now)
		file := filepath.Join(p.Dir, "mola.yaml")
		if p.loaded[file] == fingerprint(file) {
			return o.strict, nil
		}
		err = errors.New("mola.yaml changed since mola started; restart it")
	}
	off := allOff()
	off.USDPerDay = o.strict.USDPerDay
	return off, err
}

// SettingValue is one effective setting, for showing.
type SettingValue struct {
	Key   string `json:"key"`
	Value any    `json:"value"` // null if nothing is set
	Text  string `json:"-"`
	From  string `json:"from"`
}

// SettingValues lists what holds for this project, and which file says so.
func (p *Project) SettingValues() ([]SettingValue, error) {
	s, _, from, err := p.resolve()
	if err != nil {
		return nil, err
	}
	var out []SettingValue
	for i, k := range ownerKeys {
		out = append(out, SettingValue{k.name, k.value(s), k.text(s), from[i]})
	}
	return out, nil
}

// NoSettingsFile says that the owner's settings can't be found.
const NoSettingsFile = "there is no home directory, so Mola reads no settings.yaml and knows no daily cap from it: set HOME or MOLA_SETTINGS"

// EnvWarnings lists what an agent's env can't change.
func (p *Project) EnvWarnings() (out []string) {
	for _, name := range slices.Sorted(maps.Keys(p.Agents)) {
		for _, key := range []string{"MOLA_PROJECT", "MOLA_RUN_ID", "MOLA_SETTINGS"} {
			if _, ok := p.Agents[name].Env[key]; ok {
				out = append(out, fmt.Sprintf("agent %s: env: %s has no effect, because Mola sets it itself", name, key))
			}
		}
	}
	return out
}

// SettingWarnings names settings that don't do what they seem to.
func (p *Project) SettingWarnings() ([]string, error) {
	s, owner, _, err := p.resolve()
	if err != nil {
		return nil, err
	}
	var out []string
	if p.SettingsFile() == "" {
		out = append(out, NoSettingsFile)
	}
	for _, k := range ownerKeys {
		if asks := k.value(p.Settings.Asks); reflect.ValueOf(asks).IsNil() || reflect.DeepEqual(asks, k.value(owner)) {
			continue
		}
		if reflect.DeepEqual(k.value(s), k.value(owner)) {
			out = append(out, fmt.Sprintf("mola.yaml: settings.%s: %s has no effect: your own settings are stricter (%s)", k.name, k.text(p.Settings.Asks), k.text(owner)))
		}
	}
	f, err := readOwnerFile(p.SettingsFile())
	if err != nil {
		return nil, err
	}
	unused, err := f.unused(p.Dir)
	if err != nil {
		out = append(out, fmt.Sprintf("can't tell whether each entry of settings.yaml is about a project: %v", err))
	}
	for _, e := range unused {
		out = append(out, fmt.Sprintf("%s:%d: projects: %s has no mola.yaml and no project of `mola projects` is below it; is the path right?", p.SettingsFile(), e.line, e.name))
	}
	out = append(out, p.approveWarnings(s.Autonomy.Approve)...)
	if s.Autonomy.Retries() {
		out = append(out, p.notRetried()...)
	}
	if s.USDPerDay != nil {
		out = append(append(out, p.hungryFlows(*s.USDPerDay)...), p.unlimitedAgents()...)
	}
	return out, nil
}

// missing is the error for a path without a file, if the owner named one. No
// file in the usual place is no mistake.
func missing(path string) error {
	if _, err := os.Lstat(path); err == nil {
		return fmt.Errorf("%s is a link to a file that isn't there; correct the link, or remove it to go on without settings", path)
	}
	if os.Getenv("MOLA_SETTINGS") != "" {
		return fmt.Errorf("$MOLA_SETTINGS names %s, which isn't there; create the file, which may be empty, or unset the variable", path)
	}
	return nil
}

// CapSource says where the daily cap is written.
func (p *Project) CapSource() string {
	s, _, from, err := p.resolve()
	if err != nil || s.USDPerDay == nil {
		return p.SettingsFile()
	}
	origin := from[slices.IndexFunc(ownerKeys, func(k ownerKey) bool { return k.name == capKey })]
	if origin == fromProject {
		return origin
	}
	return p.SettingsFile() + strings.TrimPrefix(origin, fromSettings)
}

// unused returns the entries that seem to be about no project. It looks only at
// the directory itself, at dir and at the listed projects.
func (f ownerFile) unused(dir string) ([]ownerEntry, error) {
	var out []ownerEntry
	for _, e := range f.projects {
		if _, err := os.Stat(filepath.Join(e.dir, "mola.yaml")); err != nil {
			out = append(out, e)
		}
	}
	if len(out) == 0 {
		return nil, nil
	}
	refs, err := Projects()
	if err != nil {
		return nil, err
	}
	for _, r := range append(refs, ProjectRef{Dir: dir}) {
		if _, err := os.Stat(filepath.Join(r.Dir, "mola.yaml")); err != nil {
			continue
		}
		for _, used := range f.about(r.Dir) {
			out = slices.DeleteFunc(out, func(e ownerEntry) bool { return e.dir == used.dir })
		}
	}
	return out, nil
}

// hungryFlows warns about flows that need the whole cap for one run. Then
// nothing starts them on a day on which anything else was spent. It also warns
// about steps whose calls may not fit even then.
func (p *Project) hungryFlows(cap float64) (out []string) {
	reserve := func(name string) float64 {
		a := p.Agents[name]
		if p.Free(a) {
			return 0
		}
		usd := 1.0
		if a.Limits.USD != nil {
			usd = max(usd, *a.Limits.USD)
		}
		return min(usd, cap)
	}
	for _, name := range slices.Sorted(maps.Keys(p.Flows)) {
		fl := p.Flows[name]
		most := 0.0
		for _, st := range fl.Steps {
			usd := p.StepNeed(st, reserve)
			if usd > cap {
				out = append(out, fmt.Sprintf("flow %s: step %s reserves $%.2f for its calls, more than the daily cap of $%.2f. Mola refuses the calls that don't fit, which ends the run: use fewer branches or raise the cap", name, st.ID, usd, cap))
			}
			most = max(most, usd)
		}
		if fl.Trigger.Type == "manual" || most == 0 {
			continue
		}
		why := fmt.Sprintf("max_cost_usd %v is", fl.Limits.MaxCostUSD)
		if fl.Limits.MaxCostUSD < cap {
			why = "one step can reserve"
		}
		if max(most, fl.Limits.MaxCostUSD) >= cap {
			out = append(out, fmt.Sprintf("flow %s: %s all of the daily cap of $%.2f, so mola serve and mola poll start it only while nothing else was spent that day", name, why, cap))
		}
	}
	return out
}

// unlimitedAgents warns about agents whose calls can cost any amount. With a
// daily cap Mola then has to guess what a call will cost.
func (p *Project) unlimitedAgents() (out []string) {
	var could, cant []string
	for _, u := range p.Uses() {
		a := p.Agents[u.Agent]
		if a.Limits.USD != nil || p.Free(a) || slices.Contains(could, u.Agent) || slices.Contains(cant, u.Agent) {
			continue
		}
		if h, err := p.Harness(a.Harness); err == nil && harness.Supports(h, "limits.usd", "1") == nil {
			could = append(could, u.Agent)
		} else {
			cant = append(cant, u.Agent)
		}
	}
	const guess = "The daily cap reserves $1 for each of their calls, or what their dearest one of the last 30 days cost, and a call can end above it"
	if len(could) > 0 {
		slices.Sort(could)
		out = append(out, fmt.Sprintf("agents without limits.usd: %s. %s", strings.Join(could, ", "), guess))
	}
	if len(cant) > 0 {
		slices.Sort(cant)
		out = append(out, fmt.Sprintf("agents whose CLI can't take limits.usd: %s. %s", strings.Join(cant, ", "), guess))
		if slices.ContainsFunc(cant, func(name string) bool { return p.Price(p.Agents[name]) != nil }) {
			out[len(out)-1] += ". A cost that Mola estimates from prices counts as at least $1"
		}
	}
	return out
}

// Free reports whether the agent calls no model: it uses the built-in echo.
func (p *Project) Free(a Agent) bool {
	_, own := p.Harnesses[a.Harness]
	return a.Harness == "echo" && !own
}
