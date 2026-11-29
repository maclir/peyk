package laptop

import (
	"bytes"
	"context"
	"fmt"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"time"

	"github.com/maclir/peyk/internal/session"
)

// RepoState reads a working directory's branch, last commit, push state and
// uncommitted changes. It returns nil when dir is not inside a git repository.
func RepoState(ctx context.Context, run Runner, dir string) *session.Git {
	rawGit := func(args ...string) ([]byte, error) {
		return run(ctx, dir, "git", args...)
	}
	git := func(args ...string) (string, error) {
		out, err := rawGit(args...)
		return strings.TrimSpace(string(out)), err
	}
	statusOut, err := rawGit("status", "--porcelain=v2", "--branch")
	if err != nil {
		return nil
	}
	st := parseStatusV2(string(statusOut))
	g := &session.Git{
		Branch: st.branch,
		Dirty:  st.dirty,
	}
	hasHead := st.oid != "" && st.oid != "(initial)"

	var unpushed []string
	if st.upstream != "" {
		top := ""
		if hasDotGit(dir) {
			top = dir
		}
		switch {
		case st.hasAB && st.ahead == 0 && st.behind == 0 && hasHead:
			// Ahead 0 and behind 0 means HEAD and @{u} name the same commit.
			g.Upstream = st.upstream
			g.Pushed = st.oid
			g.Repo = workflowRepo(rawGit, git, top, g.Branch)
		case st.hasAB:
			g.Upstream = st.upstream
			g.Unpushed = st.ahead
			if t, pushed, err := revParseUpstream(git, top == ""); err == nil {
				if top == "" {
					top = t
				}
				g.Pushed = pushed
			}
			g.Repo = workflowRepo(rawGit, git, top, g.Branch)
			unpushed = []string{"@{u}..HEAD"}
		default:
			// # branch.upstream without # branch.ab occurs when HEAD is unborn
			// (orphan branch tracking an existing ref) or when the upstream ref
			// was deleted. rev-parse @{u} distinguishes the two.
			if t, pushed, err := revParseUpstream(git, top == ""); err == nil {
				if top == "" {
					top = t
				}
				g.Upstream = st.upstream
				g.Pushed = pushed
				g.Repo = workflowRepo(rawGit, git, top, g.Branch)
				if hasHead {
					unpushed = []string{"@{u}..HEAD"}
					if n, err := git("rev-list", "--count", "@{u}..HEAD"); err == nil {
						g.Unpushed, _ = strconv.Atoi(n)
					}
				}
			}
		}
	}

	if g.Upstream == "" {
		if !hasHead {
			return g
		}
		// A branch with commits and nowhere to push them is unpushed work, not a
		// clean state: count what a first push would send.
		unpushed = []string{"HEAD", "--not", "--remotes"}
		if n, err := git(append([]string{"rev-list", "--count"}, unpushed...)...); err == nil {
			g.Unpushed, _ = strconv.Atoi(n)
		}
	}

	if g.Unpushed > 0 {
		args := append([]string{"log", "-n", strconv.Itoa(session.MaxPending), "--format=" + commitFormat}, unpushed...)
		if out, err := git(args...); err == nil && out != "" {
			for _, line := range strings.Split(out, "\n") {
				if hash, c, ok := parseCommit(line); ok {
					g.Pending = append(g.Pending, c)
					if g.Last == nil && hash == st.oid {
						last := c
						g.Last = &last
					}
				}
			}
		}
	}
	if g.Last == nil && hasHead {
		if last, err := git("log", "-1", "--format="+commitFormat); err == nil {
			if _, c, ok := parseCommit(last); ok {
				g.Last = &c
			}
		}
	}
	return g
}

type statusV2 struct {
	oid      string
	branch   string
	upstream string
	ahead    int
	behind   int
	hasAB    bool
	dirty    int
}

func parseStatusV2(raw string) statusV2 {
	var st statusV2
	for _, line := range strings.Split(raw, "\n") {
		line = strings.TrimRight(line, "\r")
		if line == "" {
			continue
		}
		if rest, ok := strings.CutPrefix(line, "# "); ok {
			key, val, ok := strings.Cut(rest, " ")
			if !ok {
				continue
			}
			switch key {
			case "branch.oid":
				st.oid = val
			case "branch.head":
				if val != "(detached)" {
					st.branch = val
				}
			case "branch.upstream":
				st.upstream = val
			case "branch.ab":
				if a, b, ok := parseAheadBehind(val); ok {
					st.ahead, st.behind, st.hasAB = a, b, true
				}
			}
			continue
		}
		st.dirty++
	}
	return st
}

func parseAheadBehind(val string) (ahead, behind int, ok bool) {
	aStr, bStr, found := strings.Cut(val, " ")
	if !found || !strings.HasPrefix(aStr, "+") || !strings.HasPrefix(bStr, "-") {
		return 0, 0, false
	}
	a, err1 := strconv.Atoi(aStr[1:])
	b, err2 := strconv.Atoi(bStr[1:])
	if err1 != nil || err2 != nil {
		return 0, 0, false
	}
	return a, b, true
}

func hasDotGit(dir string) bool {
	if dir == "" {
		return false
	}
	_, err := os.Stat(filepath.Join(dir, ".git"))
	return err == nil
}

func revParseUpstream(git func(...string) (string, error), needTop bool) (top, pushed string, err error) {
	if !needTop {
		pushed, err = git("rev-parse", "@{u}")
		return "", pushed, err
	}
	out, err := git("rev-parse", "--show-toplevel", "@{u}")
	if err != nil {
		return "", "", err
	}
	lines := strings.Split(out, "\n")
	if len(lines) < 2 {
		return "", "", fmt.Errorf("unexpected rev-parse output: %q", out)
	}
	return lines[0], lines[1], nil
}

const workflowConfigPattern = `^(branch\..+\.remote|remote\..+\.url|url\..+\.insteadof)$`

// workflowRepo is the owner/name of the GitHub repository branch pushes to,
// or "" when it is elsewhere or the checkout has no workflows to run there.
func workflowRepo(rawGit func(...string) ([]byte, error), git func(...string) (string, error), top, branch string) string {
	if branch == "" {
		return ""
	}
	if top == "" {
		var err error
		top, err = git("rev-parse", "--show-toplevel")
		if err != nil {
			return ""
		}
	}
	if _, err := os.Stat(filepath.Join(top, ".github", "workflows")); err != nil {
		return ""
	}
	raw, err := rawGit("config", "--null", "--get-regexp", workflowConfigPattern)
	if err != nil {
		return ""
	}
	remote, url, needResolve := parseWorkflowConfig(raw, branch)
	if remote == "" {
		return ""
	}
	if needResolve {
		url, err = git("remote", "get-url", remote)
		if err != nil {
			return ""
		}
	}
	return GitHubRepo(url)
}

// parseWorkflowConfig extracts branch's remote and URL from `git config --null
// --get-regexp` output. It sets needResolve when the URL is missing, ambiguous,
// or matched by a url.*.insteadOf rewrite rule so the caller falls back to
// `git remote get-url`.
func parseWorkflowConfig(raw []byte, branch string) (remote, url string, needResolve bool) {
	branchKey := "branch." + branch + ".remote"
	remoteURLs := map[string][]string{}
	var insteadOfs []string
	for _, entry := range bytes.Split(raw, []byte{0}) {
		if len(entry) == 0 {
			continue
		}
		k, v, ok := strings.Cut(string(entry), "\n")
		if !ok {
			continue
		}
		switch {
		case k == branchKey:
			remote = v
		case strings.HasPrefix(k, "remote.") && strings.HasSuffix(k, ".url"):
			name := k[len("remote.") : len(k)-len(".url")]
			remoteURLs[name] = append(remoteURLs[name], v)
		case strings.HasPrefix(k, "url.") && strings.HasSuffix(k, ".insteadof"):
			if v != "" {
				insteadOfs = append(insteadOfs, v)
			}
		}
	}
	if remote == "" {
		return "", "", false
	}
	urls := remoteURLs[remote]
	if len(urls) != 1 {
		return remote, "", true
	}
	url = urls[0]
	for _, prefix := range insteadOfs {
		if strings.HasPrefix(url, prefix) {
			return remote, "", true
		}
	}
	return remote, url, false
}

// GitHubRepo returns owner/name for a github.com remote URL, or "".
func GitHubRepo(url string) string {
	var path string
	for _, prefix := range []string{"git@github.com:", "https://github.com/", "ssh://git@github.com/"} {
		if rest, ok := strings.CutPrefix(url, prefix); ok {
			path = rest
			break
		}
	}
	path = strings.TrimSuffix(strings.TrimSuffix(path, "/"), ".git")
	if parts := strings.Split(path, "/"); len(parts) != 2 || parts[0] == "" || parts[1] == "" {
		return ""
	}
	return path
}

const commitFormat = "%H%x00%h%x00%s%x00%cI"

func parseCommit(line string) (string, session.Commit, bool) {
	parts := strings.SplitN(line, "\x00", 4)
	if len(parts) != 4 {
		return "", session.Commit{}, false
	}
	at, _ := time.Parse(time.RFC3339, parts[3])
	return parts[0], session.Commit{Hash: parts[1], Subject: parts[2], At: at}, true
}

// Push pushes the checked-out branch to its upstream, or to origin under the
// same name when it has none.
func Push(ctx context.Context, run Runner, dir string) error {
	if _, err := run(ctx, dir, "git", "rev-parse", "--abbrev-ref", "@{u}"); err == nil {
		_, err := run(ctx, dir, "git", "push")
		return err
	}
	_, err := run(ctx, dir, "git", "push", "--set-upstream", "origin", "HEAD")
	return err
}
