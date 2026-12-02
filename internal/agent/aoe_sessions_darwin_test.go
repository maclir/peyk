package agent

import (
	"context"
	"os"
	"path/filepath"
	"testing"
	"time"
)

func TestAoeSessionsWatcherPingsOnLifecycleChange(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "sessions.json")
	write := func(status string) {
		t.Helper()
		body := `[{"id":"p1","title":"peyk","project_path":"/c/peyk","tool":"antigravity","command":"agy","status":"` + status + `"}]`
		if err := os.WriteFile(path, []byte(body), 0o600); err != nil {
			t.Fatal(err)
		}
	}
	write("idle")

	pings := make(chan struct{}, 1)
	w := NewAoeSessionsWatcher(path, pings)
	defer w.Close()
	if err := w.Start(context.Background()); err != nil {
		t.Fatal(err)
	}
	time.Sleep(300 * time.Millisecond)

	write("waiting")
	select {
	case <-pings:
		t.Fatal("waiting/idle flicker pinged")
	case <-time.After(1500 * time.Millisecond):
	}

	write("stopped")
	select {
	case <-pings:
	case <-time.After(5 * time.Second):
		t.Fatal("no ping when session stopped")
	}
}
