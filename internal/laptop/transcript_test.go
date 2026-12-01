package laptop

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"github.com/maclir/peyk/internal/session"
)

func countTailReads(t *testing.T) func(path string) int {
	t.Helper()
	var mu sync.Mutex
	counts := map[string]int{}

	defaultTailCache.mu.Lock()
	prevRead := defaultTailCache.read
	defaultTailCache.read = func(path string) ([][]byte, int64, time.Time, int, bool) {
		mu.Lock()
		counts[path]++
		mu.Unlock()
		return readTailFile(path)
	}
	defaultTailCache.mu.Unlock()
	defaultTailCache.reset()

	t.Cleanup(func() {
		defaultTailCache.mu.Lock()
		defaultTailCache.read = prevRead
		defaultTailCache.mu.Unlock()
		defaultTailCache.reset()
	})
	return func(path string) int {
		mu.Lock()
		defer mu.Unlock()
		return counts[path]
	}
}

func TestStatusChecksBackgroundMatchesDerive(t *testing.T) {
	statuses := []string{"waiting", "running", "starting", "creating", "error", "stopped", "idle", "", "unknown"}
	gits := []*session.Git{
		nil,
		{Dirty: 2},
		{Unpushed: 1},
	}
	for _, st := range statuses {
		got := statusChecksBackground(st)
		for _, g := range gits {
			want := session.Derive(st, true, g) != session.Derive(st, false, g)
			if got != want {
				t.Errorf("statusChecksBackground(%q) = %v, but Derive(%q, true/false, %+v) differs = %v", st, got, st, g, want)
			}
		}
	}
}

func TestSingleRefreshReadsEachTranscriptTailAtMostOnce(t *testing.T) {
	claude := t.TempDir()
	app := t.TempDir()
	now := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	// Claude working session (prompt, reply, model, TodoWrite + Edit progress).
	workWorking := "/c/claude-working"
	writeTranscript(t, claude, workWorking, "cw", now,
		`{"uuid":"p1","type":"user","origin":{"kind":"human"},"timestamp":"2026-11-29T11:55:00Z","message":{"content":"Fix bug"}}`,
		`{"uuid":"a1","type":"assistant","timestamp":"2026-11-29T11:55:05Z","message":{"model":"claude-opus-4-7","content":[{"type":"text","text":"Working on it."}]}}`,
		`{"uuid":"a2","type":"assistant","timestamp":"2026-11-29T11:55:10Z","message":{"model":"claude-opus-4-7","content":[{"type":"tool_use","id":"t1","name":"TodoWrite","input":{"todos":[{"content":"Patch bug","status":"in_progress"}]}},{"type":"tool_use","id":"t2","name":"Edit","input":{"file_path":"/c/claude-working/main.go"}}]}}`,
	)
	workingPath := filepath.Join(TranscriptDir(claude, workWorking), "cw.jsonl")

	// Claude waiting session with an open AskUserQuestion dialog.
	workWaiting := "/c/claude-waiting"
	writeTranscript(t, claude, workWaiting, "cq", now,
		`{"uuid":"p1","type":"user","origin":{"kind":"human"},"timestamp":"2026-11-29T11:50:00Z","message":{"content":"Refactor?"}}`,
		`{"uuid":"a1","type":"assistant","timestamp":"2026-11-29T11:50:05Z","message":{"model":"claude-sonnet-4-6","content":[{"type":"text","text":"Which approach?"},{"type":"tool_use","id":"ask1","name":"AskUserQuestion","input":{"questions":[{"question":"Pick one","options":[{"label":"A"},{"label":"B"}]}]}}]}}`,
	)
	waitingPath := filepath.Join(TranscriptDir(claude, workWaiting), "cq.jsonl")

	// Claude idle session with an active background task (Backgrounded turns it Working).
	workBg := "/c/claude-bg"
	writeTranscript(t, claude, workBg, "cb", now,
		`{"uuid":"p1","type":"user","origin":{"kind":"human"},"timestamp":"2026-11-29T11:40:00Z","message":{"content":"Run suite"}}`,
		`{"uuid":"a1","type":"assistant","timestamp":"2026-11-29T11:40:05Z","message":{"model":"claude-sonnet-4-6","content":[{"type":"tool_use","id":"t1","name":"Bash","input":{"command":"make test"}}]}}`,
		`{"uuid":"u1","type":"user","timestamp":"2026-11-29T11:40:06Z","toolUseResult":{"backgroundTaskId":"bg-1"}}`,
		`{"uuid":"a2","type":"assistant","timestamp":"2026-11-29T11:40:07Z","message":{"model":"claude-sonnet-4-6","content":[{"type":"text","text":"Waiting on background test."}]}}`,
	)
	bgPath := filepath.Join(TranscriptDir(claude, workBg), "cb.jsonl")

	// Claude stopped session with an active background task that Derive ignores.
	workStopped := "/c/claude-stopped"
	writeTranscript(t, claude, workStopped, "cs", now,
		`{"uuid":"p1","type":"user","origin":{"kind":"human"},"timestamp":"2026-11-29T11:30:00Z","message":{"content":"Start"}}`,
		`{"uuid":"u1","type":"user","timestamp":"2026-11-29T11:30:02Z","toolUseResult":{"backgroundTaskId":"bg-dead"}}`,
		`{"uuid":"a1","type":"assistant","timestamp":"2026-11-29T11:30:03Z","message":{"model":"claude-haiku-4-5","content":[{"type":"text","text":"Started."}]}}`,
	)
	stoppedPath := filepath.Join(TranscriptDir(claude, workStopped), "cs.jsonl")

	// Claude fallback session (AgentSessionID == "") with two transcripts; working reads Exchange + Progress.
	workFallback := "/c/claude-fallback"
	tOld := time.Date(2026, 11, 29, 10, 0, 0, 0, time.UTC)
	tNew := time.Date(2026, 11, 29, 11, 58, 5, 0, time.UTC)
	writeTranscript(t, claude, workFallback, "old", tOld,
		`{"uuid":"p0","type":"user","origin":{"kind":"human"},"timestamp":"2026-11-29T10:00:00Z","message":{"content":"Old"}}`,
	)
	writeTranscript(t, claude, workFallback, "new", tNew,
		`{"uuid":"p1","type":"user","origin":{"kind":"human"},"timestamp":"2026-11-29T11:58:00Z","message":{"content":"New"}}`,
		`{"uuid":"a1","type":"assistant","timestamp":"2026-11-29T11:58:05Z","message":{"model":"claude-opus-4-7","content":[{"type":"tool_use","id":"t1","name":"Read","input":{"file_path":"/c/claude-fallback/app.go"}}]}}`,
	)
	fbOlder := filepath.Join(TranscriptDir(claude, workFallback), "old.jsonl")
	fbNewer := filepath.Join(TranscriptDir(claude, workFallback), "new.jsonl")

	// Antigravity working session with truncated update_steps + mid-turn tool call running in tmux pane.
	workAgWork := "/c/ag-working"
	agCutSteps := `{"step_index": 2, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": "2026-11-29T11:59:00Z", "thinking": "**Editing**", "truncated_fields": ["tool_calls"], "tool_calls": [{"name": "update_steps", "args": {"steps": "[{\"status\":\"in_progress\",\"title\":\"Edit"}}, {"name": "run_command", "args": {"CommandLine": "\"make test\"", "toolSummary": "\"Run tests\""}}]}`
	agFullSteps := `{"step_index": 2, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": "2026-11-29T11:59:00Z", "thinking": "**Editing**", "tool_calls": [{"name": "update_steps", "args": {"steps": "[{\"status\":\"in_progress\",\"title\":\"Edit code\"}]"}}, {"name": "run_command", "args": {"CommandLine": "\"make test\"", "toolSummary": "\"Run tests\""}}]}`
	agWorkTr := writeConversation(t, app, workAgWork, "ag-work", []string{agyPrompt, agCutSteps}, []string{agFullSteps})
	agWorkPath := antigravityTranscript(agWorkTr)
	agWorkFullPath := filepath.Join(agWorkTr.Dir, "transcript_full.jsonl")

	// Antigravity session with finished reply + running background task (activity resolves to "idle",
	// then Backgrounded turns it Working).
	workAgBg := "/c/ag-bg"
	agBgStart := `{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": "2026-11-29T11:56:00Z", "tool_calls": [{"name": "run_command", "args": {"CommandLine": "\"make test\"", "toolSummary": "\"Run tests\""}}]}`
	agBgRunning := `{"step_index": 2, "source": "MODEL", "type": "GENERIC", "status": "RUNNING", "created_at": "2026-11-29T11:56:01Z", "content": "Tool is running as a background task with task id: ag-bg/task-1\n"}`
	agBgReply := `{"step_index": 3, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": "2026-11-29T11:56:05Z", "content": "Tests running in background."}`
	agBgTr := writeConversation(t, app, workAgBg, "ag-bg", []string{agyPrompt, agBgStart, agBgRunning, agBgReply}, nil)
	agBgPath := antigravityTranscript(agBgTr)

	// Antigravity session waiting on ask_question (activity resolves to "waiting", Backgrounded skipped).
	workAgAsk := "/c/ag-ask"
	agAskStep := `{"step_index": 1, "source": "MODEL", "type": "PLANNER_RESPONSE", "status": "DONE", "created_at": "2026-11-29T11:57:00Z", "tool_calls": [{"name": "ask_question", "args": {"questions": "[{\"is_multi_select\":false,\"options\":[\"Dismiss\",\"Delete\"],\"question\":\"Clear how?\"}]"}}]}`
	agAskTr := writeConversation(t, app, workAgAsk, "ag-ask", []string{agyPrompt, agAskStep}, nil)
	agAskPath := antigravityTranscript(agAskTr)

	sessions := []AoeSession{
		{ID: "11111111aaaa", Title: "cw", Path: workWorking, Tool: "claude", State: "live", Status: "running", AgentSessionID: "cw"},
		{ID: "22222222aaaa", Title: "cq", Path: workWaiting, Tool: "claude", State: "live", Status: "waiting", AgentSessionID: "cq"},
		{ID: "33333333aaaa", Title: "cb", Path: workBg, Tool: "claude", State: "live", Status: "idle", AgentSessionID: "cb"},
		{ID: "44444444aaaa", Title: "cs", Path: workStopped, Tool: "claude", State: "live", Status: "stopped", AgentSessionID: "cs"},
		{ID: "55555555aaaa", Title: "cf", Path: workFallback, Tool: "claude", State: "live", Status: "running"},
		{ID: "66666666aaaa", Title: "aw", Path: workAgWork, Tool: session.Antigravity, State: "live", Status: "waiting", AgentSessionID: "ag-work"},
		{ID: "77777777aaaa", Title: "ab", Path: workAgBg, Tool: session.Antigravity, State: "live", Status: "waiting", AgentSessionID: "ag-bg"},
		{ID: "88888888aaaa", Title: "aa", Path: workAgAsk, Tool: session.Antigravity, State: "live", Status: "waiting", AgentSessionID: "ag-ask"},
	}

	aoeList, err := json.Marshal(sessions)
	if err != nil {
		t.Fatal(err)
	}
	byID := map[string][]byte{}
	for _, s := range sessions {
		b, err := json.Marshal(s)
		if err != nil {
			t.Fatal(err)
		}
		byID[s.ID] = b
	}
	runningPane := "⣿ Running command... 5s\n────────\nesc to cancel\n"
	run := func(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
		switch name {
		case "aoe":
			if len(args) >= 3 && args[2] == "list" {
				return aoeList, nil
			}
			if len(args) >= 4 && args[2] == "session" && args[3] == "show" {
				return byID[args[4]], nil
			}
		case "tmux":
			if len(args) > 0 && args[0] == "list-sessions" {
				return []byte("aoe_aw_66666666\n"), nil
			}
			if len(args) > 0 && args[0] == "capture-pane" {
				return []byte(runningPane), nil
			}
		}
		return nil, errors.New("not a repository")
	}

	c := Collector{
		Aoe:            Aoe{Profile: "p", Run: run},
		Run:            run,
		ClaudeDirs:     []string{claude},
		AntigravityDir: app,
		Now:            func() time.Time { return now },
	}

	reads := countTailReads(t)
	snaps, err := c.All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if len(snaps) != len(sessions) {
		t.Fatalf("got %d snapshots, want %d", len(snaps), len(sessions))
	}

	allPaths := []string{workingPath, waitingPath, bgPath, stoppedPath, fbOlder, fbNewer, agWorkPath, agWorkFullPath, agBgPath, agAskPath}
	for _, p := range allPaths {
		if n := reads(p); n != 1 {
			t.Errorf("first refresh read %s %d times, want 1", filepath.Base(p), n)
		}
	}

	// Verify snapshot results match expected states and standalone helper outputs.
	wantStates := map[string]session.State{
		"11111111aaaa": session.Working,
		"22222222aaaa": session.NeedsInput,
		"33333333aaaa": session.Working,
		"44444444aaaa": session.Stopped,
		"55555555aaaa": session.Working,
		"66666666aaaa": session.Working,
		"77777777aaaa": session.Working,
		"88888888aaaa": session.NeedsInput,
	}
	for _, snap := range snaps {
		if snap.State != wantStates[snap.ID] {
			t.Errorf("session %s (%s): state = %v, want %v", snap.ID, snap.Title, snap.State, wantStates[snap.ID])
		}
		var expected session.Snapshot
		expected.State = snap.State
		expected.Transcript = snap.Transcript
		expected.SetExchange(LastExchange(snap.Transcript))
		if snap.State == session.NeedsInput {
			expected.Question = PendingQuestion(snap.Transcript)
		}
		if snap.State == session.Working {
			expected.Progress = Progress(snap.Transcript)
		}
		if !reflect.DeepEqual(snap.Message, expected.Message) {
			t.Errorf("session %s: message = %+v, want %+v", snap.ID, snap.Message, expected.Message)
		}
		if !reflect.DeepEqual(snap.Prompt, expected.Prompt) {
			t.Errorf("session %s: prompt = %+v, want %+v", snap.ID, snap.Prompt, expected.Prompt)
		}
		if snap.Model != expected.Model {
			t.Errorf("session %s: model = %q, want %q", snap.ID, snap.Model, expected.Model)
		}
		if !reflect.DeepEqual(snap.Question, expected.Question) {
			t.Errorf("session %s: question = %+v, want %+v", snap.ID, snap.Question, expected.Question)
		}
		if snap.ID == "88888888aaaa" && (snap.Question == nil || len(snap.Question.Items) != 1 || snap.Question.Items[0].Question != "Clear how?") {
			t.Errorf("session %s: question = %+v, want parsed Antigravity ask_question", snap.ID, snap.Question)
		}
		if !reflect.DeepEqual(snap.Progress, expected.Progress) {
			t.Errorf("session %s: progress = %+v, want %+v", snap.ID, snap.Progress, expected.Progress)
		}
	}

	// A second refresh over unchanged transcripts performs zero additional disk reads
	// and produces identical snapshots.
	snaps2, err := c.All(context.Background())
	if err != nil {
		t.Fatal(err)
	}
	if !reflect.DeepEqual(snaps2, snaps) {
		t.Fatalf("second refresh snapshots differ:\ngot:  %+v\nwant: %+v", snaps2, snaps)
	}
	for _, p := range allPaths {
		if n := reads(p); n != 1 {
			t.Errorf("after second unchanged refresh, %s was read %d times, want 1", filepath.Base(p), n)
		}
	}

	// Standalone Transcribe on a cold cache reads each transcript tail at most once.
	defaultTailCache.reset()
	readsTranscribe := countTailReads(t)
	sWorking := session.Snapshot{State: session.Working, Transcript: FindTranscript([]string{claude}, workWorking, "cw")}
	c.Transcribe(&sWorking)
	if n := readsTranscribe(workingPath); n != 1 {
		t.Fatalf("Transcribe(claude working) read tail %d times, want 1", n)
	}
	if sWorking.Progress == nil || sWorking.Progress.Tool != "Edit" || sWorking.Message == nil {
		t.Fatalf("Transcribe(claude working) = %+v", sWorking)
	}

	// Antigravity RefreshReplies / antigravityMoved sequence on a cold cache
	// (AntigravityStatus -> Exchange -> Progress -> Snapshot) reads transcript.jsonl once.
	defaultTailCache.reset()
	readsReplies := countTailReads(t)
	if got := c.AntigravityStatus(context.Background(), sessions[5].ID, agWorkTr); got != "running" {
		t.Fatalf("AntigravityStatus(working) = %q, want running", got)
	}
	r, p, m := c.Exchange(agWorkTr)
	prog := c.Progress(agWorkTr)
	snapAfter := c.Snapshot(context.Background(), sessions[5])
	if n := readsReplies(agWorkPath); n != 1 {
		t.Fatalf("AntigravityStatus + Exchange + Progress + Snapshot read %s %d times, want 1", filepath.Base(agWorkPath), n)
	}
	if n := readsReplies(agWorkFullPath); n != 1 {
		t.Fatalf("AntigravityStatus + Exchange + Progress + Snapshot read %s %d times, want 1", filepath.Base(agWorkFullPath), n)
	}
	if !reflect.DeepEqual(snapAfter.Message, r) || !reflect.DeepEqual(snapAfter.Prompt, p) || snapAfter.Model != m || !reflect.DeepEqual(snapAfter.Progress, prog) {
		t.Fatalf("Snapshot diverged from Exchange/Progress: snap=%+v vs r=%+v p=%+v m=%q prog=%+v", snapAfter, r, p, m, prog)
	}
}

func TestTailCacheInvalidatesOnStatChangeAndBoundsSize(t *testing.T) {
	dir := t.TempDir()
	path := filepath.Join(dir, "s.jsonl")
	t0 := time.Date(2026, 11, 29, 12, 0, 0, 0, time.UTC)

	write := func(body string, mod time.Time) {
		t.Helper()
		if err := os.WriteFile(path, []byte(body), 0o644); err != nil {
			t.Fatal(err)
		}
		if err := os.Chtimes(path, mod, mod); err != nil {
			t.Fatal(err)
		}
	}

	reads := countTailReads(t)
	write("line1\n", t0)
	if got := string(tail(path)[0]); got != "line1" || reads(path) != 1 {
		t.Fatalf("first read = %q, reads = %d", got, reads(path))
	}
	// Unchanged size and mtime hits cache.
	if got := string(tail(path)[0]); got != "line1" || reads(path) != 1 {
		t.Fatalf("cached read = %q, reads = %d", got, reads(path))
	}
	// Size change invalidates cache.
	write("line1\nline2\n", t0)
	if got := tail(path); len(got) < 2 || string(got[1]) != "line2" || reads(path) != 2 {
		t.Fatalf("after size change: lines = %q, reads = %d", got, reads(path))
	}
	// Same size with newer mtime invalidates cache.
	write("lineA\nlineB\n", t0.Add(time.Second))
	if got := tail(path); len(got) < 2 || string(got[1]) != "lineB" || reads(path) != 3 {
		t.Fatalf("after mtime change: lines = %q, reads = %d", got, reads(path))
	}
	// Deleting the file evicts the cache entry and returns nil.
	if err := os.Remove(path); err != nil {
		t.Fatal(err)
	}
	if got := tail(path); got != nil {
		t.Fatalf("after delete = %q, want nil", got)
	}

	// Filling beyond maxTailCacheEntries evicts oldest entries.
	var firstPath string
	for i := range maxTailCacheEntries + 4 {
		p := filepath.Join(dir, fmt.Sprintf("f-%02d.jsonl", i))
		if i == 0 {
			firstPath = p
		}
		if err := os.WriteFile(p, []byte(strings.Repeat("x", 16)+"\n"), 0o644); err != nil {
			t.Fatal(err)
		}
		if got := tail(p); len(got) == 0 {
			t.Fatalf("empty tail for %s", p)
		}
	}
	defaultTailCache.mu.Lock()
	nEntries := len(defaultTailCache.entries)
	_, hasFirst := defaultTailCache.entries[firstPath]
	defaultTailCache.mu.Unlock()
	if nEntries > maxTailCacheEntries {
		t.Fatalf("cache holds %d entries, want <= %d", nEntries, maxTailCacheEntries)
	}
	if hasFirst {
		t.Fatalf("oldest entry %s was not evicted", firstPath)
	}
}
