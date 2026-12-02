package agent

import (
	"os"
	"path/filepath"
	"testing"
)

func TestAoeSessionsWatcherDetectsOnlyLifecycleAndMembershipChanges(t *testing.T) {
	path := filepath.Join(t.TempDir(), "sessions.json")
	write := func(body string) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}

	write(`[
		{"id":"p1","title":"peyk","project_path":"/c/peyk","tool":"antigravity","command":"agy","status":"idle","last_accessed_at":"2026-12-02T14:00:00Z"},
		{"id":"k1","title":"peyk~k1","project_path":"/c/peyk","tool":"claude","status":"idle"},
		{"id":"t1","title":"old","project_path":"/c/old","tool":"claude","status":"running","trashed_at":"2026-11-11T00:00:00Z"},
		{"id":"x1","title":"shell","project_path":"/c/peyk","tool":"shell","status":"idle"}
	]`)
	w := &AoeSessionsWatcher{path: path}
	fp, ok := aoeSessionsFingerprint(path)
	if !ok {
		t.Fatal("initial fingerprint failed")
	}
	w.last, w.init = fp, true

	// Flickering waiting/idle, updating last_accessed_at, or changing ignored
	// sessions must not trigger a refresh.
	write(`[
		{"id":"p1","title":"peyk","project_path":"/c/peyk","tool":"antigravity","command":"agy","status":"waiting","last_accessed_at":"2026-12-02T14:05:00Z"},
		{"id":"k1","title":"peyk~k1","project_path":"/c/peyk","tool":"claude","status":"stopped"},
		{"id":"t1","title":"old","project_path":"/c/old","tool":"claude","status":"stopped","trashed_at":"2026-11-11T00:00:00Z"},
		{"id":"x1","title":"shell","project_path":"/c/peyk","tool":"shell","status":"stopped"}
	]`)
	if w.changed() {
		t.Fatal("active-status flicker or ignored session change pinged")
	}

	// Partial/invalid JSON during a write is ignored without dropping state.
	write(`[{"id":"p1"`)
	if w.changed() {
		t.Fatal("invalid JSON pinged")
	}

	// Stopping a live session triggers a refresh.
	write(`[
		{"id":"p1","title":"peyk","project_path":"/c/peyk","tool":"antigravity","command":"agy","status":"stopped"}
	]`)
	if !w.changed() {
		t.Fatal("stopping a session did not trigger a refresh")
	}
	if w.changed() {
		t.Fatal("unchanged stopped session pinged again")
	}

	// Starting and becoming ready both trigger refreshes.
	write(`[
		{"id":"p1","title":"peyk","project_path":"/c/peyk","tool":"antigravity","command":"agy","status":"starting"}
	]`)
	if !w.changed() {
		t.Fatal("starting a session did not trigger a refresh")
	}
	write(`[
		{"id":"p1","title":"peyk","project_path":"/c/peyk","tool":"antigravity","command":"agy","status":"waiting"}
	]`)
	if !w.changed() {
		t.Fatal("ready transition after starting did not trigger a refresh")
	}

	// Renaming or adding a session triggers a refresh.
	write(`[
		{"id":"p1","title":"peyk","project_path":"/c/peyk","tool":"antigravity","command":"agy","status":"idle"},
		{"id":"p2","title":"hamta","project_path":"/c/hamta","tool":"claude","status":"stopped"}
	]`)
	if !w.changed() {
		t.Fatal("adding a session did not trigger a refresh")
	}
}
