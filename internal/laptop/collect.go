package laptop

import (
	"context"
	"fmt"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"sync/atomic"
	"time"

	"github.com/maclir/peyk/internal/idea"
	"github.com/maclir/peyk/internal/session"
)

// Collector builds session snapshots from aoe, git and transcripts.
type Collector struct {
	Aoe Aoe
	Run Runner
	// ClaudeDirs are the Claude Code config directories, the agent's own
	// first. A project's environment can run Claude Code under another
	// profile than the agent, which keeps that project's transcripts there.
	ClaudeDirs []string
	// AoeHooks is where aoe's own Claude Code hook writes each session's
	// status, one directory per session id. aoe installs that hook in every
	// profile it starts, so it is the event for a session whose profile does
	// not run `peyk ping`.
	AoeHooks string
	// AntigravityDir is where Antigravity CLI keeps its conversations.
	AntigravityDir string
	// Root holds project repositories that can get a new session.
	Root string
	Now  func() time.Time
	// Prototypes, when set, finds the pages each session published.
	Prototypes *Prototypes
	// Logos, when set, finds each project's own mark.
	Logos *Logos
	// ProjectLenses, when set, reads each project's .peyk/lenses.md.
	ProjectLenses *ProjectLenses
}

// Logo returns a project directory's mark as a data URI, or "".
func (c Collector) Logo(dir string) string {
	if c.Logos == nil {
		return ""
	}
	return c.Logos.Find(dir)
}

// Lenses returns the bespoke ideation lenses defined in dir/.peyk/lenses.md.
func (c Collector) Lenses(dir string) []idea.Lens {
	if c.ProjectLenses == nil {
		return nil
	}
	return c.ProjectLenses.Find(dir)
}

// Snapshot describes one aoe session.
func (c Collector) Snapshot(ctx context.Context, s AoeSession) session.Snapshot {
	git := RepoState(ctx, c.Run, s.Path)
	t := FindTranscript(c.ClaudeDirs, s.Path, s.AgentSessionID)
	if s.runsAntigravity() {
		t = AntigravityTranscript(c.AntigravityDir, s.Path, s.AgentSessionID)
	}
	defaultModel := commandModel(s.Command)
	if defaultModel == "" && t.Tool == "" && t.Dir != "" {
		defaultModel = SettingsModel(profileOf(t.Dir))
	}
	v := &transcriptView{t: t}
	status := c.activity(ctx, s, v)
	backgrounded := false
	if statusChecksBackground(status) {
		backgrounded = v.backgrounded()
	}
	snap := session.Snapshot{
		ID:           s.ID,
		Title:        s.Title,
		Path:         s.Path,
		AoeStatus:    s.Status,
		Tool:         t.Tool,
		State:        session.Derive(status, backgrounded, git),
		Git:          git,
		Transcript:   t,
		DefaultModel: defaultModel,
		UpdatedAt:    c.Now(),
	}
	// aoe's own status hook is Claude Code's; Antigravity's hooks are global.
	if c.AoeHooks != "" && t.Dir != "" && t.Tool == "" && !PingsPeyk(profileOf(t.Dir)) {
		snap.AoeHooks = filepath.Join(c.AoeHooks, s.ID)
	}
	c.transcribe(&snap, v)
	return snap
}

// statusChecksBackground reports whether session.Derive consults backgrounded
// for status. Explicit statuses ignore it, so skipping Backgrounded avoids
// scanning the transcript tail for active, errored, or stopped sessions.
func statusChecksBackground(status string) bool {
	switch status {
	case "waiting", "running", "starting", "creating", "error", "stopped":
		return false
	default:
		return true
	}
}

// activity is aoe's status, corrected where aoe misreads the pane or lags
// behind the transcript. aoe reports an Antigravity session in auto mode as
// waiting both while parked at its prompt and while working, and briefly keeps
// reporting running after the final reply lands; its transcript and tmux pane
// distinguish idle, running, an error banner that aborted a turn without
// writing to transcript.jsonl, and an approval prompt.
func (c Collector) activity(ctx context.Context, s AoeSession, v *transcriptView) string {
	if v.t.Tool != session.Antigravity || (s.Status != "waiting" && s.Status != "running") {
		return s.Status
	}
	status, toolCall := v.activityStatus()
	if c.Aoe.Run == nil {
		return status
	}
	if !toolCall && status != "running" {
		return status
	}
	screen, ok := c.Aoe.antigravityPane(ctx, s.ID)
	if !ok {
		return status
	}
	if toolCall && antigravityPaneRunning(screen) {
		return "running"
	}
	if idle, errored := antigravityPaneIdle(screen); idle {
		if errored {
			return "error"
		}
		return "idle"
	}
	return status
}

// AntigravityIdle reports whether an Antigravity session's tmux pane is back at
// its idle input prompt.
func (c Collector) AntigravityIdle(ctx context.Context, id string) bool {
	if c.Aoe.Run == nil {
		return false
	}
	idle, _ := c.Aoe.antigravityIdle(ctx, id)
	return idle
}

// Transcribe fills in what a snapshot reads from its transcript.
func (c Collector) Transcribe(s *session.Snapshot) {
	c.transcribe(s, &transcriptView{t: s.Transcript})
}

func (c Collector) transcribe(s *session.Snapshot, v *transcriptView) {
	s.SetExchange(v.exchange())
	s.Question = nil
	if s.State == session.NeedsInput {
		s.Question = v.pendingQuestion()
	}
	s.Progress = nil
	if s.State == session.Working {
		s.Progress = v.progress()
	}
	s.Prototypes = nil
	if c.Prototypes != nil {
		s.Prototypes = c.Prototypes.Find(s.Transcript)
	}
}

// Exchange rereads a session's latest reply, prompt, and model from its transcript.
func (Collector) Exchange(t session.Transcript) (reply, prompt *session.Message, model string) {
	return LastExchange(t)
}

// Progress rereads a working session's current mid-turn activity from its transcript.
func (Collector) Progress(t session.Transcript) *session.Progress {
	return Progress(t)
}

// collectConcurrency bounds concurrent subprocess fan-out across sessions
// during collection so a large session count does not stampede aoe or git.
const collectConcurrency = 8

func runBounded(n, limit int, fn func(i int)) {
	if n <= 0 {
		return
	}
	if n == 1 || limit <= 1 {
		for i := range n {
			fn(i)
		}
		return
	}
	var (
		wg   sync.WaitGroup
		next atomic.Int64
	)
	workers := min(n, limit)
	wg.Add(workers)
	for range workers {
		go func() {
			defer wg.Done()
			for {
				i := int(next.Add(1) - 1)
				if i >= n {
					return
				}
				fn(i)
			}
		}()
	}
	wg.Wait()
}

// All describes every live Claude Code session in board order.
func (c Collector) All(ctx context.Context) ([]session.Snapshot, error) {
	sessions, err := c.Aoe.Sessions(ctx)
	if err != nil {
		return nil, err
	}
	out := make([]session.Snapshot, len(sessions))
	runBounded(len(sessions), collectConcurrency, func(i int) {
		out[i] = c.Snapshot(ctx, sessions[i])
	})
	slices.SortStableFunc(out, session.Compare)
	return out, nil
}

// Repos lists the git repositories directly under Root.
func (c Collector) Repos() ([]string, error) {
	if c.Root == "" {
		return nil, nil
	}
	entries, err := os.ReadDir(c.Root)
	if err != nil {
		return nil, fmt.Errorf("list projects root: %w", err)
	}
	var out []string
	for _, e := range entries {
		if !e.IsDir() || strings.HasPrefix(e.Name(), ".") {
			continue
		}
		dir := filepath.Join(c.Root, e.Name())
		if _, err := os.Stat(filepath.Join(dir, ".git")); err == nil {
			out = append(out, dir)
		}
	}
	return out, nil
}
