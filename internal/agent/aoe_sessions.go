package agent

import (
	"context"
	"encoding/json"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/maclir/peyk/internal/session"
)

// AoeSessionsWatcher pings when aoe's profile sessions.json changes in a way
// agent hooks do not report: a session stopping, starting, failing, or being
// added, renamed, or trashed. Active turn statuses (idle, waiting, running)
// fold into one "live" state so hooks and transcript watchers own them without
// waking on aoe's waiting/idle flicker on Antigravity panes.
type AoeSessionsWatcher struct {
	path   string
	pings  chan<- struct{}
	files  *EditWatcher
	events chan struct{}
	done   chan struct{}

	mu   sync.Mutex
	last string
	init bool
}

func NewAoeSessionsWatcher(path string, pings chan<- struct{}) *AoeSessionsWatcher {
	events := make(chan struct{}, 1)
	w := &AoeSessionsWatcher{
		path:   path,
		pings:  pings,
		files:  NewEditWatcher(events),
		events: events,
		done:   make(chan struct{}),
	}
	go w.forward()
	return w
}

// Start records the current sessions.json fingerprint and watches its profile
// directory for changes.
func (w *AoeSessionsWatcher) Start(ctx context.Context) error {
	dir := filepath.Dir(w.path)
	if _, err := os.Stat(dir); err != nil {
		return nil
	}
	if p, err := filepath.EvalSymlinks(dir); err == nil {
		dir = p
	}
	if fp, ok := aoeSessionsFingerprint(w.path); ok {
		w.mu.Lock()
		w.last, w.init = fp, true
		w.mu.Unlock()
	}
	return w.files.Set(ctx, []string{dir})
}

func (w *AoeSessionsWatcher) forward() {
	for {
		select {
		case <-w.done:
			return
		case <-w.events:
			if w.changed() {
				select {
				case w.pings <- struct{}{}:
				default:
				}
			}
		}
	}
}

func (w *AoeSessionsWatcher) changed() bool {
	fp, ok := aoeSessionsFingerprint(w.path)
	if !ok {
		return false
	}
	w.mu.Lock()
	defer w.mu.Unlock()
	if !w.init {
		w.last, w.init = fp, true
		return true
	}
	if fp == w.last {
		return false
	}
	w.last = fp
	return true
}

func (w *AoeSessionsWatcher) Close() {
	w.files.Close()
	close(w.done)
}

type aoeStoredSession struct {
	ID          string `json:"id"`
	Title       string `json:"title"`
	ProjectPath string `json:"project_path"`
	Tool        string `json:"tool"`
	Command     string `json:"command"`
	Status      string `json:"status"`
	TrashedAt   string `json:"trashed_at"`
}

func aoeSessionsFingerprint(path string) (string, bool) {
	b, err := os.ReadFile(path)
	if err != nil {
		return "", false
	}
	var sessions []aoeStoredSession
	if json.Unmarshal(b, &sessions) != nil {
		return "", false
	}
	rows := make([]string, 0, len(sessions))
	for _, s := range sessions {
		if s.TrashedAt != "" || strings.Contains(s.Title, "~") {
			continue
		}
		if s.Tool != "claude" && s.Tool != session.Antigravity {
			continue
		}
		lifecycle := "live"
		switch s.Status {
		case "stopped", "error", "starting", "creating":
			lifecycle = s.Status
		}
		rows = append(rows, strings.Join([]string{s.ID, s.Title, s.ProjectPath, s.Tool, s.Command, lifecycle}, "\x00"))
	}
	slices.Sort(rows)
	return strings.Join(rows, "\n"), true
}
