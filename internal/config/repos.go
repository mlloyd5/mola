package config

import (
	"fmt"
	"os"
	"path/filepath"
	"regexp"
	"slices"
	"strings"

	"gopkg.in/yaml.v3"
)

// Repo is a directory outside the project's main workdir, such as a shared
// library, that agents may read and, when Write is set, change.
type Repo struct {
	Path  string `yaml:"path"`
	Write bool   `yaml:"write"`
}

// UnmarshalYAML accepts a bare path as a read-only repo.
func (r *Repo) UnmarshalYAML(n *yaml.Node) error {
	if n.Kind == yaml.ScalarNode {
		*r = Repo{}
		return n.Decode(&r.Path)
	}
	type plain Repo
	var p plain
	if err := decodeStrict(n, &p); err != nil {
		return err
	}
	*r = Repo(p)
	return nil
}

// Repo names are template fields (.Repos.lib) and environment suffixes
// (MOLA_REPO_LIB), so they must be identifiers.
var repoName = regexp.MustCompile(`^[a-zA-Z][a-zA-Z0-9_]*$`)

// RepoEnv is the environment variable that holds a repo's path.
func RepoEnv(name string) string { return "MOLA_REPO_" + strings.ToUpper(name) }

func (p *Project) loadRepos(repos map[string]Repo) error {
	p.Repos = map[string]Repo{}
	envs := map[string]string{}
	for name, r := range repos {
		if !repoName.MatchString(name) {
			return fmt.Errorf("repo %q: names must start with a letter and use only letters, digits and _", name)
		}
		// Worktree branches end in ".<name>". Case matters too on macOS.
		if strings.EqualFold(name, "lock") {
			return fmt.Errorf("repo %q: Git reserves branch names that end in .lock; use another name", name)
		}
		if other, dup := envs[RepoEnv(name)]; dup {
			return fmt.Errorf("repos %s and %s both map to %s", other, name, RepoEnv(name))
		}
		envs[RepoEnv(name)] = name
		path := strings.TrimSpace(r.Path)
		if path == "" || strings.Contains(path, "{{") {
			return fmt.Errorf("repo %s: path must be a literal directory", name)
		}
		if path == "~" || strings.HasPrefix(path, "~/") {
			home, err := os.UserHomeDir()
			if err != nil {
				return fmt.Errorf("repo %s: %w", name, err)
			}
			path = filepath.Join(home, path[1:])
		}
		if !filepath.IsAbs(path) {
			path = filepath.Join(p.Dir, path)
		}
		r.Path = filepath.Clean(path)
		p.Repos[name] = r
	}
	return nil
}

// checkRepos reports a list that names an undeclared or repeated repo.
func (p *Project) checkRepos(where string, names []string) error {
	for i, name := range names {
		if _, ok := p.Repos[name]; !ok {
			return fmt.Errorf("%s: unknown repo %q", where, name)
		}
		if slices.Contains(names[:i], name) {
			return fmt.Errorf("%s: repo %q is listed twice", where, name)
		}
	}
	return nil
}

// writable returns the repos in names that agents may change.
func (p *Project) writable(names []string) []string {
	var out []string
	for _, n := range names {
		if p.Repos[n].Write {
			out = append(out, n)
		}
	}
	return out
}

// agentRepos lists the repos attached to an agent or, for a pool, to any of
// its members.
func (p *Project) agentRepos(name string) []string {
	a := p.Agents[name]
	if !a.IsPool() {
		return a.Repos
	}
	var out []string
	for _, m := range a.Pool {
		for _, r := range p.Agents[m].Repos {
			if !slices.Contains(out, r) {
				out = append(out, r)
			}
		}
	}
	return out
}

// validateParallelRepos keeps every writable repo a branch can reach inside
// that branch's worktrees, and keeps them out of single-repo checkpoints.
func (p *Project) validateParallelRepos(st *Step) error {
	pa := st.Parallel
	if err := p.checkRepos("step "+st.ID+": parallel", pa.Repos); err != nil {
		return err
	}
	agents := []string{pa.Agent}
	for _, b := range pa.Branches {
		agents = append(agents, b.Agent)
	}
	reach := slices.Clone(pa.Repos)
	for _, a := range agents {
		reach = append(reach, p.agentRepos(a)...)
	}
	write := p.writable(reach)
	if len(write) == 0 {
		return nil
	}
	if pa.Checkpoint != "" || pa.Experiment != "" {
		return fmt.Errorf("step %s: checkpoints and experiments cover only the main workdir; writable repo %s is not supported here yet", st.ID, write[0])
	}
	if !pa.Worktree {
		return nil
	}
	for _, r := range write {
		if !slices.Contains(pa.Repos, r) {
			return fmt.Errorf("step %s: an agent can write repo %s; list it in parallel.repos so each branch gets its own worktree", st.ID, r)
		}
		for _, other := range reach {
			if !p.Repos[other].Write && overlap(p.Repos[r].Path, p.Repos[other].Path) {
				return fmt.Errorf("step %s: read-only repo %s overlaps writable repo %s, so branches would share its original files", st.ID, other, r)
			}
		}
	}
	return nil
}

// overlap reports whether one directory is or contains the other.
func overlap(a, b string) bool {
	a, b = realPath(a), realPath(b)
	return within(a, b) || within(b, a)
}

func within(dir, path string) bool {
	rel, err := filepath.Rel(dir, path)
	return err == nil && filepath.IsLocal(rel)
}

// realPath resolves symlinks if the path exists.
func realPath(path string) string {
	if real, err := filepath.EvalSymlinks(path); err == nil {
		return real
	}
	return path
}
