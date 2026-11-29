package laptop

import (
	"context"
	"os"
	"path/filepath"
	"strings"
	"sync/atomic"
	"testing"
)

func TestParseStatusV2(t *testing.T) {
	t.Run("ahead behind and mixed dirty entries", func(t *testing.T) {
		raw := strings.Join([]string{
			"# branch.oid 0123456789abcdef0123456789abcdef01234567",
			"# branch.head feat/fast",
			"# branch.upstream origin/feat/fast",
			"# branch.ab +3 -2",
			"# stash 1",
			"1 .M N... 100644 100644 100644 aaa bbb a.go",
			"2 R. N... 100644 100644 100644 aaa bbb R100 new.go\told.go",
			"u UU N... 100644 100644 100644 100644 aaa bbb ccc conflict.go",
			"? untracked.txt",
			"",
		}, "\n")
		st := parseStatusV2(raw)
		want := statusV2{
			oid:      "0123456789abcdef0123456789abcdef01234567",
			branch:   "feat/fast",
			upstream: "origin/feat/fast",
			ahead:    3,
			behind:   2,
			hasAB:    true,
			dirty:    4,
		}
		if st != want {
			t.Fatalf("parseStatusV2 = %+v, want %+v", st, want)
		}
	})

	t.Run("unborn branch with untracked file", func(t *testing.T) {
		raw := "# branch.oid (initial)\r\n# branch.head main\r\n? README.md\r\n"
		st := parseStatusV2(raw)
		want := statusV2{oid: "(initial)", branch: "main", dirty: 1}
		if st != want {
			t.Fatalf("parseStatusV2 = %+v, want %+v", st, want)
		}
	})

	t.Run("detached head", func(t *testing.T) {
		raw := "# branch.oid abcdef0123456789abcdef0123456789abcdef01\n# branch.head (detached)\n"
		st := parseStatusV2(raw)
		want := statusV2{oid: "abcdef0123456789abcdef0123456789abcdef01"}
		if st != want {
			t.Fatalf("parseStatusV2 = %+v, want %+v", st, want)
		}
	})

	t.Run("gone upstream omits branch.ab", func(t *testing.T) {
		raw := "# branch.oid abcdef0123456789abcdef0123456789abcdef01\n# branch.head main\n# branch.upstream origin/main\n"
		st := parseStatusV2(raw)
		want := statusV2{
			oid:      "abcdef0123456789abcdef0123456789abcdef01",
			branch:   "main",
			upstream: "origin/main",
		}
		if st != want {
			t.Fatalf("parseStatusV2 = %+v, want %+v", st, want)
		}
	})
}

func TestParseWorkflowConfig(t *testing.T) {
	entry := func(k, v string) string { return k + "\n" + v + "\x00" }

	t.Run("resolves direct remote url and ignores unrelated insteadOf", func(t *testing.T) {
		raw := entry("url.https://mirror.example/.insteadof", "https://other.example/") +
			entry("branch.feat/v1.0.MyBranch.remote", "old") +
			entry("branch.feat/v1.0.MyBranch.remote", "up.stream") +
			entry("remote.up.stream.url", "git@github.com:maclir/peyk.git")
		remote, url, needResolve := parseWorkflowConfig([]byte(raw), "feat/v1.0.MyBranch")
		if remote != "up.stream" || url != "git@github.com:maclir/peyk.git" || needResolve {
			t.Fatalf("got (%q, %q, %v)", remote, url, needResolve)
		}
	})

	t.Run("requests fallback when insteadOf matches url", func(t *testing.T) {
		raw := entry("url.git@github.com:.insteadof", "gh:") +
			entry("branch.main.remote", "origin") +
			entry("remote.origin.url", "gh:maclir/peyk.git")
		remote, url, needResolve := parseWorkflowConfig([]byte(raw), "main")
		if remote != "origin" || url != "" || !needResolve {
			t.Fatalf("got (%q, %q, %v), want needResolve=true", remote, url, needResolve)
		}
	})

	t.Run("requests fallback for missing or multiple remote urls", func(t *testing.T) {
		missingURL := entry("branch.main.remote", ".")
		if remote, _, needResolve := parseWorkflowConfig([]byte(missingURL), "main"); remote != "." || !needResolve {
			t.Fatalf("missing url: got (%q, %v)", remote, needResolve)
		}
		multiURL := entry("branch.main.remote", "origin") +
			entry("remote.origin.url", "https://example.com/a.git") +
			entry("remote.origin.url", "https://github.com/maclir/peyk.git")
		if remote, _, needResolve := parseWorkflowConfig([]byte(multiURL), "main"); remote != "origin" || !needResolve {
			t.Fatalf("multiple urls: got (%q, %v)", remote, needResolve)
		}
	})

	t.Run("missing branch remote returns empty", func(t *testing.T) {
		raw := entry("remote.origin.url", "git@github.com:maclir/peyk.git")
		if remote, url, needResolve := parseWorkflowConfig([]byte(raw), "main"); remote != "" || url != "" || needResolve {
			t.Fatalf("got (%q, %q, %v)", remote, url, needResolve)
		}
	})
}

func countingRunner(inner Runner) (Runner, *atomic.Int64) {
	var n atomic.Int64
	return func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		n.Add(1)
		return inner(ctx, dir, name, args...)
	}, &n
}

func TestRepoStateEdgeCasesAndSubprocessCount(t *testing.T) {
	ctx := context.Background()

	t.Run("unborn branch with untracked file", func(t *testing.T) {
		dir := gitRepo(t)
		if err := os.WriteFile(filepath.Join(dir, "draft.txt"), []byte("x"), 0o644); err != nil {
			t.Fatal(err)
		}
		run, calls := countingRunner(Exec)
		g := RepoState(ctx, run, dir)
		if g == nil || g.Branch != "main" || g.Dirty != 1 || g.Last != nil || g.Upstream != "" || g.Unpushed != 0 {
			t.Fatalf("unborn repo: %+v", g)
		}
		if got := calls.Load(); got != 1 {
			t.Fatalf("unborn repo ran %d git calls, want 1", got)
		}
	})

	t.Run("detached head counts commits missing from remotes", func(t *testing.T) {
		remote := t.TempDir()
		mustGit(t, remote, "init", "-q", "--bare", "-b", "main")
		dir := gitRepo(t)
		commit(t, dir, "a.txt", "First")
		mustGit(t, dir, "remote", "add", "origin", remote)
		mustGit(t, dir, "push", "-q", "-u", "origin", "main")
		mustGit(t, dir, "checkout", "-q", "--detach", "HEAD")

		g := RepoState(ctx, Exec, dir)
		if g == nil || g.Branch != "" || g.Upstream != "" || g.Unpushed != 0 || g.Last == nil || g.Last.Subject != "First" {
			t.Fatalf("detached at pushed commit: %+v", g)
		}

		commit(t, dir, "b.txt", "Detached commit")
		g = RepoState(ctx, Exec, dir)
		if g == nil || g.Branch != "" || g.Upstream != "" || g.Unpushed != 1 || len(g.Pending) != 1 || g.Pending[0].Subject != "Detached commit" {
			t.Fatalf("detached with unpushed commit: %+v", g)
		}
	})

	t.Run("gone upstream falls back to unpushed without remote", func(t *testing.T) {
		remote := t.TempDir()
		mustGit(t, remote, "init", "-q", "--bare", "-b", "main")
		dir := gitRepo(t)
		commit(t, dir, "a.txt", "First")
		mustGit(t, dir, "remote", "add", "origin", remote)
		mustGit(t, dir, "push", "-q", "-u", "origin", "main")
		mustGit(t, dir, "update-ref", "-d", "refs/remotes/origin/main")

		g := RepoState(ctx, Exec, dir)
		if g == nil || g.Branch != "main" || g.Upstream != "" || g.Pushed != "" || g.Repo != "" || g.Unpushed != 1 || len(g.Pending) != 1 {
			t.Fatalf("gone upstream: %+v", g)
		}
	})

	t.Run("behind upstream reports upstream sha as pushed and head as last", func(t *testing.T) {
		remote := t.TempDir()
		mustGit(t, remote, "init", "-q", "--bare", "-b", "main")
		dir := gitRepo(t)
		commit(t, dir, "a.txt", "First")
		commit(t, dir, "b.txt", "Second")
		mustGit(t, dir, "remote", "add", "origin", remote)
		mustGit(t, dir, "push", "-q", "-u", "origin", "main")
		pushed := mustGit(t, dir, "rev-parse", "HEAD")
		mustGit(t, dir, "reset", "--hard", "HEAD~1")

		g := RepoState(ctx, Exec, dir)
		if g == nil || g.Upstream != "origin/main" || g.Unpushed != 0 || g.Pending != nil || g.Pushed != pushed || g.Last == nil || g.Last.Subject != "First" {
			t.Fatalf("behind upstream: %+v (want pushed %s)", g, pushed)
		}
	})

	t.Run("resolves insteadOf remote urls and bounds subprocess counts", func(t *testing.T) {
		remote := t.TempDir()
		mustGit(t, remote, "init", "-q", "--bare", "-b", "main")
		dir := gitRepo(t)
		commit(t, dir, "a.txt", "First")
		mustGit(t, dir, "remote", "add", "origin", remote)
		mustGit(t, dir, "push", "-q", "-u", "origin", "main")
		head := mustGit(t, dir, "rev-parse", "HEAD")

		// Clean pushed repo without workflows: status + log -1.
		run, calls := countingRunner(Exec)
		g := RepoState(ctx, run, dir)
		if g == nil || g.Pushed != head || g.Repo != "" || g.Last == nil || g.Last.Subject != "First" {
			t.Fatalf("clean without workflows: %+v", g)
		}
		if got := calls.Load(); got != 2 {
			t.Fatalf("clean repo without workflows ran %d git calls, want 2", got)
		}

		// Clean pushed repo with workflows and direct GitHub URL: status + config + log -1.
		if err := os.MkdirAll(filepath.Join(dir, ".github", "workflows"), 0o755); err != nil {
			t.Fatal(err)
		}
		mustGit(t, dir, "remote", "set-url", "origin", "git@github.com:maclir/peyk.git")
		run, calls = countingRunner(Exec)
		g = RepoState(ctx, run, dir)
		if g == nil || g.Repo != "maclir/peyk" || g.Pushed != head {
			t.Fatalf("clean with workflows: %+v", g)
		}
		if got := calls.Load(); got != 3 {
			t.Fatalf("clean repo with workflows ran %d git calls, want 3", got)
		}

		// Ahead repo with workflows: status + rev-parse @{u} + config + log -n.
		commit(t, dir, "b.txt", "Second")
		run, calls = countingRunner(Exec)
		g = RepoState(ctx, run, dir)
		if g == nil || g.Repo != "maclir/peyk" || g.Pushed != head || g.Unpushed != 1 || g.Last == nil || g.Last.Subject != "Second" || len(g.Pending) != 1 {
			t.Fatalf("ahead with workflows: %+v", g)
		}
		if got := calls.Load(); got != 4 {
			t.Fatalf("ahead repo with workflows ran %d git calls, want 4", got)
		}

		// url.*.insteadOf rewrite falls back to `git remote get-url`.
		mustGit(t, dir, "remote", "set-url", "origin", "gh:maclir/peyk.git")
		mustGit(t, dir, "config", "url.git@github.com:.insteadOf", "gh:")
		g = RepoState(ctx, Exec, dir)
		if g == nil || g.Repo != "maclir/peyk" {
			t.Fatalf("insteadOf repo = %q, want maclir/peyk", g.Repo)
		}
	})
}
