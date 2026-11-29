package agent

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/maclir/peyk/internal/command"
	"github.com/maclir/peyk/internal/idea"
	"github.com/maclir/peyk/internal/session"
	"github.com/maclir/peyk/internal/store"
)

func TestDispatchAnIdeationTaskAsksForIdeasAndNamesKnownOnes(t *testing.T) {
	ctx := context.Background()
	ph := newPhone(t)
	a, mem, acts := commandAgent(t, ph)
	_ = mem.Put(ctx, store.Ideas, "old-1", idea.Idea{Project: "knip", Title: "Two date formatters", Status: idea.Open})
	_ = mem.Put(ctx, store.Ideas, "old-2", idea.Idea{Project: "knip", Title: "Three confirms", Status: idea.Open})
	_ = mem.Update(ctx, store.Ideas, "old-2", map[string]any{"status": idea.Dismissed, "note": "fine as is"})
	_ = mem.Put(ctx, store.Ideas, "other-1", idea.Idea{Project: "zynk", Title: "Not this project", Status: idea.Open})

	ask := &idea.Ask{Lenses: []string{"reuse"}, Max: 3}
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "The worker page", Ideate: ask}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Done {
		t.Fatalf("result = %v", res)
	}
	sent := strings.Join(acts.calls, "|")
	for _, want := range []string{"send k: The worker page\n\nThis is an ideation task", "- Two date formatters\n", "- Three confirms (dismissed: fine as is)\n"} {
		if !strings.Contains(sent, want) {
			t.Errorf("sent lacks %q:\n%s", want, sent)
		}
	}
	if strings.Contains(sent, "Not this project") {
		t.Errorf("sent names another project's idea:\n%s", sent)
	}
}

func TestDispatchRefusesABadIdeationAsk(t *testing.T) {
	ph := newPhone(t)
	for name, tt := range map[string]struct {
		p       command.Payload
		failure string
	}{
		"prototype and ideas": {command.Payload{Prototype: session.PrototypeHTML, Ideate: &idea.Ask{Lenses: []string{"reuse"}, Max: 3}}, "a prototype or for ideas, not both"},
		"unknown lens":        {command.Payload{Ideate: &idea.Ask{Lenses: []string{"vibes"}, Max: 3}}, `no lens "vibes"`},
	} {
		t.Run(name, func(t *testing.T) {
			a, mem, acts := commandAgent(t, ph)
			p := tt.p
			p.Type, p.Project, p.Task, p.Text = command.Dispatch, "knip", "t1", "x"
			if err := a.execute(context.Background(), ph.command("c1", p, a.Now())); err != nil {
				t.Fatal(err)
			}
			if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Failed || !strings.Contains(res["error"].(string), tt.failure) {
				t.Fatalf("result = %v, want %q", res, tt.failure)
			}
			if len(acts.calls) != 0 {
				t.Fatalf("calls = %v", acts.calls)
			}
		})
	}
}

func TestFinishedIdeationTaskFilesTheIdeasItsRunReported(t *testing.T) {
	ctx := context.Background()
	ph := newPhone(t)
	a, mem, _ := commandAgent(t, ph)
	ask := &idea.Ask{Lenses: []string{"reuse", "security"}, Max: 3}
	_ = mem.Put(ctx, store.Tasks, "t1", store.Task{Project: "knip", Text: "x", Status: store.TaskQueued, Ideate: ask})
	_ = mem.Put(ctx, store.Ideas, "old-1", idea.Idea{Project: "knip", Title: "Already known", Status: idea.Dismissed})
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "x", Ideate: ask}, a.Now())); err != nil {
		t.Fatal(err)
	}
	later := a.Now().Add(time.Hour)
	a.Collect.(*fakeCollector).set(session.Snapshot{ID: "k", Title: "knip", Path: "/c/knip", State: session.Idle,
		Git:     &session.Git{Last: &session.Commit{Hash: "c368a11", At: a.Now().Add(-time.Hour)}},
		Message: &session.Message{At: later},
		Ideas: []idea.Draft{
			{Lens: "reuse", Title: "Two formatters", Value: "Keeps dates matching across screens.", Why: "w", Refs: []string{"a.js:1"}, Task: "Merge them"},
			{Lens: "security", Title: "already known", Task: "x"},
			{Lens: "tests", Title: "Not asked for", Task: "x"},
		}})
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := mem.Updated(store.Tasks, "t1"); got["status"] != store.TaskDone || got["ideas"] != 1 {
		t.Fatalf("task = %v", got)
	}
	v, ok := mem.Get(store.Ideas, "t1-1")
	if !ok {
		t.Fatal("no idea filed")
	}
	got := v.(idea.Idea)
	if got.Project != "knip" || got.Task != "t1" || got.Commit != "c368a11" || got.LensName != "Reuse" || got.Title != "Two formatters" || got.Value != "Keeps dates matching across screens." || got.Prompt != "Merge them" || got.Status != idea.Open || got.CreatedAt.IsZero() {
		t.Fatalf("idea = %+v", got)
	}
	if _, ok := mem.Get(store.Ideas, "t1-2"); ok {
		t.Fatal("filed an idea the run was not asked for or already knew")
	}
}

func TestProjectLensesPublishDispatchAndSaveLensNameOnFiledIdeas(t *testing.T) {
	ctx := context.Background()
	ph := newPhone(t)
	a, mem, acts := commandAgent(t, ph)
	fc := a.Collect.(*fakeCollector)
	fc.lenses = map[string][]idea.Lens{
		"/c/knip": {{ID: "p:invariants", Name: "Invariants", Ask: "Check project invariants."}},
	}
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	projDoc, ok := mem.Get(store.Projects, "knip")
	if !ok {
		t.Fatal("knip project not published")
	}
	proj := projDoc.(session.Project)
	if len(proj.Lenses) != 1 || proj.Lenses[0].ID != "p:invariants" || proj.Lenses[0].Name != "Invariants" || len(proj.LensIDs) != 1 || proj.LensIDs[0] != "p:invariants" {
		t.Fatalf("published project = %+v", proj)
	}

	ask := &idea.Ask{Lenses: []string{"p:invariants", "reuse"}, Max: 3}
	_ = mem.Put(ctx, store.Tasks, "t1", store.Task{Project: "knip", Text: "Look across the whole repository.", Status: store.TaskQueued, Ideate: ask})
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "Look across the whole repository.", Ideate: ask}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Done {
		t.Fatalf("dispatch result = %v", res)
	}
	sent := strings.Join(acts.calls, "|")
	if !strings.Contains(sent, "- Invariants (p:invariants): Check project invariants.\n") {
		t.Fatalf("prompt lacks project lens:\n%s", sent)
	}

	later := a.Now().Add(time.Hour)
	fc.set(session.Snapshot{ID: "k", Title: "knip", Path: "/c/knip", State: session.Idle, Message: &session.Message{At: later},
		Ideas: []idea.Draft{
			{Lens: "p:invariants", Title: "Ticker in watcher", Why: "Breaks event-only rule", Refs: []string{"agent.go:10"}, Task: "Remove ticker"},
		}})
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	v, ok := mem.Get(store.Ideas, "t1-1")
	if !ok {
		t.Fatal("no project-lens idea filed")
	}
	got := v.(idea.Idea)
	if got.Lens != "p:invariants" || got.LensName != "Invariants" || got.Title != "Ticker in watcher" || got.Commit != "" {
		t.Fatalf("idea = %+v", got)
	}
}

func TestFinishedOrdinaryTaskFilesNoIdeas(t *testing.T) {
	ctx := context.Background()
	ph := newPhone(t)
	a, mem, _ := commandAgent(t, ph)
	_ = mem.Put(ctx, store.Tasks, "t1", store.Task{Project: "knip", Text: "x", Status: store.TaskQueued})
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "x"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	a.Collect.(*fakeCollector).set(session.Snapshot{ID: "k", Title: "knip", Path: "/c/knip", State: session.Idle, Message: &session.Message{At: a.Now().Add(time.Hour)},
		Ideas: []idea.Draft{{Lens: "reuse", Title: "Stray", Task: "x"}}})
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := mem.Updated(store.Tasks, "t1"); got["status"] != store.TaskDone || got["ideas"] != nil {
		t.Fatalf("task = %v", got)
	}
	if ids, _ := mem.IDs(ctx, store.Ideas); len(ids) != 0 {
		t.Fatalf("ideas = %v", ids)
	}
}

func TestDiscussIdeaReusesIdeationConversationAndUpdatesInPlace(t *testing.T) {
	ctx := context.Background()
	ph := newPhone(t)
	a, mem, acts := commandAgent(t, ph)
	fc := a.Collect.(*fakeCollector)
	start := a.Now()

	// File an idea from an ideation run on conversation c-ideate.
	ask := &idea.Ask{Lenses: []string{"reuse"}, Max: 3}
	_ = mem.Put(ctx, store.Tasks, "t1", store.Task{Project: "knip", Text: "x", Status: store.TaskQueued, Ideate: ask})
	if err := a.execute(ctx, ph.command("c0", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "x", Ideate: ask}, start)); err != nil {
		t.Fatal(err)
	}
	ideateAt := start.Add(time.Minute)
	fc.set(session.Snapshot{
		ID: "k", Title: "knip", Path: "/c/knip", State: session.Idle,
		Transcript: session.Transcript{ID: "c-ideate"},
		Message:    &session.Message{ID: "m-ideate", At: ideateAt},
		Ideas:      []idea.Draft{{Lens: "reuse", Title: "Two formatters", Value: "Old value", Why: "Old why", Refs: []string{"a.js:1"}, Task: "Old task"}},
	})
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	acts.calls = nil

	// Discuss while still on c-ideate: must reuse conversation without clearing.
	discussAt := ideateAt.Add(time.Minute)
	a.Now = func() time.Time { return discussAt }
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Discuss, Project: "knip", Idea: "t1-1", Text: "Scope this to mobile only"}, discussAt)); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Done {
		t.Fatalf("discuss result = %v", res)
	}
	sent := strings.Join(acts.calls, "|")
	if strings.Contains(sent, "clear ") {
		t.Fatalf("expected to reuse ideation conversation, got calls: %s", sent)
	}
	if !strings.Contains(sent, "Title: Two formatters") || !strings.Contains(sent, "Scope this to mobile only") {
		t.Fatalf("unexpected discuss prompt: %s", sent)
	}

	// Refresh before any new reply arrives must not re-apply the old ideation draft.
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	got, _, _ := mem.Idea(ctx, "t1-1")
	if !got.Discussing || got.Discussion == nil || got.Discussion.ConversationID != "c-ideate" || got.Value != "Old value" {
		t.Fatalf("after start = %+v", got)
	}

	// Turn 1: worker answers a question without changing the idea.
	fc.set(session.Snapshot{
		ID: "k", Title: "knip", Path: "/c/knip", State: session.Idle,
		Transcript: session.Transcript{ID: "c-ideate"},
		Message:    &session.Message{ID: "m-1", At: discussAt.Add(time.Minute), Text: "Here are the trade-offs."},
	})
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	got, _, _ = mem.Idea(ctx, "t1-1")
	if !got.Discussing || got.Value != "Old value" {
		t.Fatalf("after Q&A turn = %+v", got)
	}

	// Turn 2: worker emits a revised peyk-ideas block -> idea updates in place.
	fc.set(session.Snapshot{
		ID: "k", Title: "knip", Path: "/c/knip", State: session.Idle,
		Transcript: session.Transcript{ID: "c-ideate"},
		Git:        &session.Git{Last: &session.Commit{Hash: "abc1234", At: discussAt}},
		Message:    &session.Message{ID: "m-2", At: discussAt.Add(2 * time.Minute)},
		Ideas:      []idea.Draft{{Lens: "reuse", Title: "Mobile date formatter", Value: "Fixes date drift on mobile.", Why: "Updated why", Refs: []string{"mobile.js:9"}, Task: "Merge mobile formatters"}},
	})
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	got, _, _ = mem.Idea(ctx, "t1-1")
	if !got.Discussing || got.Title != "Mobile date formatter" || got.Value != "Fixes date drift on mobile." || got.Prompt != "Merge mobile formatters" || got.Commit != "abc1234" || got.Status != idea.Open {
		t.Fatalf("after update turn = %+v", got)
	}

	// Moving the worker to another conversation ends the active discussion.
	fc.set(session.Snapshot{
		ID: "k", Title: "knip", Path: "/c/knip", State: session.Idle,
		Transcript: session.Transcript{ID: "c-other"},
	})
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	got, _, _ = mem.Idea(ctx, "t1-1")
	if got.Discussing || got.Discussion != nil {
		t.Fatalf("expected discussion cleared, got %+v", got)
	}
}

func TestDiscussIdeaClearsUnrelatedConversationAndRefusesClosedOrBusy(t *testing.T) {
	ctx := context.Background()
	ph := newPhone(t)
	a, mem, acts := commandAgent(t, ph)
	fc := a.Collect.(*fakeCollector)
	fc.set(session.Snapshot{ID: "k", Title: "knip", Path: "/c/knip", State: session.Idle, Transcript: session.Transcript{ID: "c-unrelated"}})
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	_ = mem.Put(ctx, store.Ideas, "i1", idea.Idea{Project: "knip", Lens: "reuse", Title: "Idea 1", Status: idea.Open, ConversationID: "c-old"})
	_ = mem.Put(ctx, store.Ideas, "i-done", idea.Idea{Project: "knip", Lens: "reuse", Title: "Added", Status: idea.Added})

	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Discuss, Project: "knip", Idea: "i1"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Done {
		t.Fatalf("result = %v", res)
	}
	if len(acts.calls) < 2 || !strings.HasPrefix(acts.calls[0], "clear k") || !strings.HasPrefix(acts.calls[1], "send k:") {
		t.Fatalf("expected clear then send, got %v", acts.calls)
	}

	if err := a.execute(ctx, ph.command("c2", command.Payload{Type: command.Discuss, Project: "knip", Idea: "i-done"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c2"); res["status"] != command.Failed || !strings.Contains(res["error"].(string), "already added") {
		t.Fatalf("closed idea result = %v", res)
	}
}
