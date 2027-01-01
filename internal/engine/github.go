package engine

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"net/url"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/mlloyd5/mola/internal/proc"
)

// place is where a Git address leads: to a directory on this computer, or to a
// repository on a server.
type place struct{ dir, host, repo string }

// same reports whether both are one repository, also by different ways.
func (p place) same(o place) bool {
	if p.dir == "" || o.dir == "" {
		return p.dir == o.dir && p.host == o.host && strings.EqualFold(p.repo, o.repo)
	}
	a, err := os.Stat(p.dir)
	b, err2 := os.Stat(o.dir)
	return err == nil && err2 == nil && os.SameFile(a, b)
}

// IsDirectory reports whether an address of origin is one on this computer.
func IsDirectory(ctx context.Context, project, address string) bool {
	at, err := placeOf(ctx, project, address)
	return err == nil && at.dir != ""
}

// placeOf reads an address as Git does. top is where Git starts from for a
// relative path. Errors don't repeat the address, which can have a password.
func placeOf(ctx context.Context, top, address string) (place, error) {
	colon, slash := strings.IndexByte(address, ':'), strings.IndexByte(address, '/')
	switch {
	case address == "":
		return place{}, errors.New("there is no remote origin")
	case strings.Contains(address, "://"):
		u, err := url.Parse(address)
		if err != nil {
			return place{}, errors.New("Mola can't read the address of origin")
		}
		repo := slug(u.Path)
		switch u.Scheme {
		case "file":
			if u.Host == "" || u.Host == "localhost" {
				return place{dir: u.Path}, nil
			}
		case "https":
			if u.Port() == "" || u.Port() == "443" {
				return place{host: strings.ToLower(u.Hostname()), repo: repo}, nil
			}
		case "ssh", "git+ssh", "ssh+git":
			host, err := sshHost(ctx, u.User.Username(), u.Hostname())
			return place{host: host, repo: repo}, err
		}
		return place{}, fmt.Errorf("Mola knows no such address of origin: %s", u.Scheme)
	case strings.Contains(address, "::"):
		return place{}, errors.New("origin is behind a program of its own, a Git remote helper")
	case colon < 0 || slash >= 0 && slash < colon:
		if !filepath.IsAbs(address) {
			address = filepath.Join(top, address)
		}
		return place{dir: address}, nil
	}
	host, repo, _ := strings.Cut(address, ":")
	user := ""
	if i := strings.LastIndexByte(host, '@'); i >= 0 {
		user, host = host[:i], host[i+1:]
	}
	host, err := sshHost(ctx, user, host)
	return place{host: host, repo: slug(repo)}, err
}

func slug(path string) string {
	return strings.TrimSuffix(strings.Trim(path, "/"), ".git")
}

var hostName = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9._-]*$`)

// sshHost asks ssh which server a name stands for, since it can be an alias from
// its config.
func sshHost(ctx context.Context, user, host string) (string, error) {
	if !hostName.MatchString(host) || user != "" && !hostName.MatchString(user) {
		return "", errors.New("Mola can't read the address of origin")
	}
	to := host
	if user != "" {
		to = user + "@" + host
	}
	r, err := proc.Run(ctx, proc.Cmd{Name: "ssh", Args: []string{"-G", to}, Timeout: time.Minute})
	if err != nil {
		return "", fmt.Errorf("ssh -G %s: %w", host, err)
	}
	for line := range strings.Lines(r.Stdout) {
		if name, ok := strings.CutPrefix(line, "hostname "); ok && r.ExitCode == 0 {
			if name = strings.ToLower(strings.TrimSpace(name)); name == "ssh.github.com" {
				name = "github.com" // the same server, on port 443
			}
			return name, nil
		}
	}
	return "", fmt.Errorf("ssh -G %s doesn't say which server that is", host)
}

// github is one repository on a GitHub server, through gh.
type github struct {
	place
	dir     string
	timeout time.Duration
}

var githubRepo = regexp.MustCompile(`^[A-Za-z0-9][A-Za-z0-9-]*/[A-Za-z0-9._][A-Za-z0-9._-]*$`)

// newGitHub returns an error for a server that gh isn't signed in to, so also for
// each that isn't GitHub.
func newGitHub(ctx context.Context, p place, dir string, timeout time.Duration) (*github, error) {
	g := &github{p, dir, timeout}
	if !hostName.MatchString(p.host) || !githubRepo.MatchString(p.repo) {
		return nil, errors.New("origin is no repository on GitHub, and Mola pushes nowhere else but to a directory on this computer")
	}
	if _, err := g.gh(ctx, "auth", "status", "--hostname", p.host); err != nil {
		return nil, fmt.Errorf("Mola pushes only to a directory on this computer, or to a GitHub server that gh is signed in to, and that isn't so for %s (%w)", p.host, err)
	}
	return g, nil
}

func (g *github) gh(ctx context.Context, args ...string) (string, error) {
	r, err := proc.Run(ctx, proc.Cmd{Name: "gh", Args: args, Dir: g.dir, Timeout: g.timeout,
		Unset: []string{"GH_REPO", "GH_HOST", "GH_DEBUG", "DEBUG"}, Env: []string{"GH_PROMPT_DISABLED=1", "NO_COLOR=1", "GIT_TERMINAL_PROMPT=0"}})
	switch {
	case err != nil:
		return "", fmt.Errorf("gh %s: %w", args[0], err)
	case r.ExitCode != 0:
		return "", fmt.Errorf("gh %s: %s", args[0], truncateStr(strings.Join(strings.Fields(r.Stderr), " "), 500))
	}
	return strings.TrimSpace(r.Stdout), nil
}

func (g *github) api(ctx context.Context, path string, to any) error {
	out, err := g.gh(ctx, "api", "--hostname", g.host, "repos/"+g.repo+path)
	if err == nil && json.Unmarshal([]byte(out), to) != nil {
		err = errors.New("gh api: the answer isn't what Mola knows")
	}
	return err
}

// mayMerge returns why nobody should push a merge commit to branch, or nil if
// GitHub says clearly that no rule is against it. The owner may be allowed to pass
// over a rule, and then GitHub would take the push without a word.
//
// It never asks for /protection: that needs admin rights, and answers 404 both
// without them and without a protection.
func (g *github) mayMerge(ctx context.Context, branch string) error {
	name := url.PathEscape(branch)
	var b struct{ Protected *bool }
	if err := g.api(ctx, "/branches/"+name, &b); err != nil {
		return fmt.Errorf("Mola can't tell whether %s is protected: %w", branch, err)
	}
	if b.Protected == nil || *b.Protected {
		return fmt.Errorf("%s is protected on GitHub, or GitHub doesn't say", branch)
	}
	var rules []any
	err := g.api(ctx, "/rules/branches/"+name, &rules)
	// Where rules cost extra, a branch can't have any.
	free := err != nil && strings.Contains(err.Error(), "Upgrade to GitHub Pro") && strings.Contains(err.Error(), "403")
	switch {
	case free:
	case err != nil:
		return fmt.Errorf("Mola can't tell whether %s has rules: %w", branch, err)
	case rules == nil || len(rules) > 0:
		return fmt.Errorf("%s has rules on GitHub", branch)
	}
	var r struct {
		Merge *bool `json:"allow_merge_commit"`
	}
	if err := g.api(ctx, "", &r); err != nil {
		return fmt.Errorf("Mola can't tell whether the repository allows merge commits: %w", err)
	}
	if r.Merge == nil || !*r.Merge {
		return errors.New("the repository doesn't allow merge commits, or GitHub doesn't say")
	}
	return nil
}

// pull returns the address of the open pull request from branch to base, or "".
func (g *github) pull(ctx context.Context, branch, base string) (string, error) {
	out, err := g.gh(ctx, "pr", "list", "--repo", g.host+"/"+g.repo, "--state", "open", "--head", branch, "--base", base, "--json", "url,isCrossRepository")
	if err != nil {
		return "", err
	}
	var list []struct {
		URL   string
		Cross bool `json:"isCrossRepository"`
	}
	if err := json.Unmarshal([]byte(out), &list); err != nil {
		return "", errors.New("gh pr list: the answer isn't what Mola knows")
	}
	for _, p := range list {
		if !p.Cross { // a fork can have a branch of the same name
			return p.URL, nil
		}
	}
	return "", nil
}

// open opens a pull request, or returns the one that is already there.
func (g *github) open(ctx context.Context, branch, base, title, bodyFile string) (string, error) {
	if there, err := g.pull(ctx, branch, base); err != nil || there != "" {
		return there, err
	}
	out, err := g.gh(ctx, "pr", "create", "--repo", g.host+"/"+g.repo, "--base", base, "--head", branch, "--title="+title, "--body-file", bodyFile)
	if err != nil {
		if there, _ := g.pull(context.WithoutCancel(ctx), branch, base); there != "" {
			return there, nil
		}
		return "", err
	}
	lines := strings.Split(out, "\n")
	return lines[len(lines)-1], nil
}
