package config

import (
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"slices"

	"gopkg.in/yaml.v3"
)

// ProjectRef is one entry in the user's list of mola projects.
type ProjectRef struct {
	Name string `yaml:"name"`
	Dir  string `yaml:"dir"`
}

type projectList struct {
	Projects []ProjectRef `yaml:"projects"`
}

// ProjectsPath is the per-user project list: $MOLA_PROJECTS, or
// projects.yaml under $XDG_CONFIG_HOME/mola or ~/.config/mola.
func ProjectsPath() (string, error) {
	if p := os.Getenv("MOLA_PROJECTS"); p != "" {
		return filepath.Abs(p)
	}
	base := os.Getenv("XDG_CONFIG_HOME")
	if !filepath.IsAbs(base) {
		home, err := os.UserHomeDir()
		if err != nil {
			return "", err
		}
		base = filepath.Join(home, ".config")
	}
	return filepath.Join(base, "mola", "projects.yaml"), nil
}

// Projects reads the project list. A missing file is an empty list.
func Projects() ([]ProjectRef, error) {
	path, err := ProjectsPath()
	if err != nil {
		return nil, err
	}
	b, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		return nil, nil
	}
	if err != nil {
		return nil, err
	}
	var l projectList
	if err := strictUnmarshal(b, &l); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	seen := map[string]bool{}
	for _, r := range l.Projects {
		if r.Name == "" || !filepath.IsAbs(r.Dir) {
			return nil, fmt.Errorf("%s: each project needs a name and an absolute dir", path)
		}
		if seen[r.Name] {
			return nil, fmt.Errorf("%s: duplicate project %q", path, r.Name)
		}
		seen[r.Name] = true
	}
	return l.Projects, nil
}

// AddProject lists dir under name (default: the directory's own name).
func AddProject(name, dir string) (ProjectRef, error) {
	abs, err := filepath.Abs(dir)
	if err != nil {
		return ProjectRef{}, err
	}
	// Load accepts a bare directory, so check for a project explicitly.
	if _, err := os.Stat(filepath.Join(abs, "mola.yaml")); err != nil {
		return ProjectRef{}, fmt.Errorf("%s is not a mola project: %w", abs, err)
	}
	if _, err := Load(abs); err != nil {
		return ProjectRef{}, err
	}
	if name == "" {
		name = filepath.Base(abs)
	}
	refs, err := Projects()
	if err != nil {
		return ProjectRef{}, err
	}
	for _, r := range refs {
		if r.Dir == abs {
			return ProjectRef{}, fmt.Errorf("%s is already listed as %s", abs, r.Name)
		}
		if r.Name == name {
			return ProjectRef{}, fmt.Errorf("project %s already points to %s; choose another with -name", name, r.Dir)
		}
	}
	ref := ProjectRef{Name: name, Dir: abs}
	return ref, saveProjects(append(refs, ref))
}

// RemoveProject unlists a project. It never touches the project itself.
func RemoveProject(name string) error {
	refs, err := Projects()
	if err != nil {
		return err
	}
	i := slices.IndexFunc(refs, func(r ProjectRef) bool { return r.Name == name })
	if i < 0 {
		return fmt.Errorf("unknown project %q", name)
	}
	return saveProjects(slices.Delete(refs, i, i+1))
}

func saveProjects(refs []ProjectRef) error {
	path, err := ProjectsPath()
	if err != nil {
		return err
	}
	b, err := yaml.Marshal(projectList{refs})
	if err != nil {
		return err
	}
	if err := os.MkdirAll(filepath.Dir(path), 0o700); err != nil {
		return err
	}
	f, err := os.CreateTemp(filepath.Dir(path), ".projects-*")
	if err != nil {
		return err
	}
	defer os.Remove(f.Name())
	if _, err = f.Write(b); err == nil {
		err = f.Sync()
	}
	if cerr := f.Close(); err == nil {
		err = cerr
	}
	if err != nil {
		return err
	}
	return os.Rename(f.Name(), path)
}
