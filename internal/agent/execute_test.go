package agent

import (
	"context"
	"crypto/ecdsa"
	"crypto/elliptic"
	"crypto/rand"
	"crypto/sha256"
	"crypto/x509"
	"encoding/base64"
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"github.com/maclir/peyk/internal/command"
	"github.com/maclir/peyk/internal/notify"
	"github.com/maclir/peyk/internal/session"
	"github.com/maclir/peyk/internal/store"
)

const (
	testOrigin = "https://peyk.test"
	testRP     = "peyk.test"
)

type fakeActions struct {
	calls       []string
	transcripts []session.Transcript
	sendConv    string
	sendErr     error
}

func (f *fakeActions) Send(_ context.Context, s string, t session.Transcript, text string) (string, error) {
	f.calls = append(f.calls, "send "+s+": "+text)
	f.transcripts = append(f.transcripts, t)
	return f.sendConv, f.sendErr
}
func (f *fakeActions) Create(_ context.Context, dir, title string) (string, error) {
	f.calls = append(f.calls, "create "+title+" in "+dir)
	return "new-" + title, nil
}
func (f *fakeActions) Clear(_ context.Context, s string, _ session.Transcript) (string, error) {
	f.calls = append(f.calls, "clear "+s)
	return "cleared-" + s, nil
}
func (f *fakeActions) Stop(_ context.Context, s string) error {
	f.calls = append(f.calls, "stop "+s)
	return nil
}
func (f *fakeActions) Start(_ context.Context, s string) error {
	f.calls = append(f.calls, "start "+s)
	return nil
}
func (f *fakeActions) Restart(_ context.Context, s string) error {
	f.calls = append(f.calls, "restart "+s)
	return nil
}
func (f *fakeActions) Resume(_ context.Context, s string, _ session.Transcript, conversation string, stopped bool) error {
	how := "restart"
	if stopped {
		how = "start"
	}
	f.calls = append(f.calls, "resume "+s+" in "+conversation+" by "+how)
	return nil
}
func (f *fakeActions) Swap(_ context.Context, s session.Snapshot, tool, model string) (string, error) {
	if tool == "" {
		tool = "claude"
	}
	f.calls = append(f.calls, "swap "+s.ID+" to "+tool+" on "+model)
	return "swapped-" + s.ID, nil
}
func (f *fakeActions) Push(_ context.Context, dir string) error {
	f.calls = append(f.calls, "push "+dir)
	return nil
}
func (f *fakeActions) Answer(_ context.Context, s string, tr session.Transcript, question, text string) error {
	f.calls = append(f.calls, "answer "+s+" in "+tr.ID+" to "+question+": "+text)
	return nil
}

type phone struct {
	priv *ecdsa.PrivateKey
	key  command.Key
}

func newPhone(t *testing.T) phone {
	t.Helper()
	priv, _ := ecdsa.GenerateKey(elliptic.P256(), rand.Reader)
	der, _ := x509.MarshalPKIXPublicKey(&priv.PublicKey)
	k, err := command.NewKey("pixel", "cred", base64.StdEncoding.EncodeToString(der), command.ES256, time.Now())
	if err != nil {
		t.Fatal(err)
	}
	return phone{priv: priv, key: k}
}

// command builds a command document the way the phone does: payload, then a
// WebAuthn assertion over it unless the type needs none.
func (ph phone) command(id string, p command.Payload, now time.Time) store.Incoming {
	p.ID = id
	if p.Expires == 0 {
		p.Expires = now.Add(time.Minute).UnixMilli()
	}
	payload, _ := json.Marshal(p)
	c := command.Command{Type: p.Type, Payload: string(payload), Status: command.Pending}
	if command.Signed(p.Type) {
		enc := base64.RawURLEncoding
		ch := sha256.Sum256(payload)
		client, _ := json.Marshal(map[string]string{"type": "webauthn.get", "challenge": enc.EncodeToString(ch[:]), "origin": testOrigin})
		rp := sha256.Sum256([]byte(testRP))
		auth := append(append([]byte{}, rp[:]...), 0x05, 0, 0, 0, 1)
		ch2 := sha256.Sum256(client)
		digest := sha256.Sum256(append(append([]byte{}, auth...), ch2[:]...))
		sig, _ := ecdsa.SignASN1(rand.Reader, ph.priv, digest[:])
		c.Assertion = &command.Assertion{
			CredentialID: ph.key.CredentialID, AuthenticatorData: enc.EncodeToString(auth),
			ClientDataJSON: enc.EncodeToString(client), Signature: enc.EncodeToString(sig),
		}
	}
	return store.Incoming{ID: id, Command: c}
}

func commandAgent(t *testing.T, ph phone) (*Agent, *store.Memory, *fakeActions) {
	t.Helper()
	c := &fakeCollector{}
	c.set(
		session.Snapshot{ID: "k", Title: "knip", Path: "/c/knip", State: session.Idle, Transcript: session.Transcript{ID: "now"}},
		session.Snapshot{ID: "h", Title: "hamta", Path: "/c/hamta", State: session.Working},
		session.Snapshot{ID: "z", Title: "zynk", Path: "/c/zynk", State: session.Unpushed, Git: &session.Git{Unpushed: 1}},
		session.Snapshot{ID: "d", Title: "dorna", Path: "/c/dorna", State: session.Dirty, Git: &session.Git{Dirty: 2}},
		session.Snapshot{ID: "f", Title: "fresh", Path: "/c/fresh", State: session.Idle, Cleared: true},
		session.Snapshot{ID: "s", Title: "sleepy", Path: "/c/sleepy", State: session.Stopped, AoeStatus: "stopped"},
		session.Snapshot{ID: "g", Title: "gemi", Path: "/c/gemi", State: session.Idle, Tool: session.Antigravity},
		session.Snapshot{ID: "q", Title: "quiz", Path: "/c/quiz", State: session.NeedsInput,
			Transcript: session.Transcript{ID: "conv"}, Question: &session.Question{ID: "toolu_1"}},
	)
	mem := store.NewMemory()
	acts := &fakeActions{}
	a := newAgent(c, mem)
	a.Commands = &Commands{Act: acts, Keys: func() ([]command.Key, error) { return []command.Key{ph.key}, nil }, Origin: testOrigin, RPID: testRP}
	a.models = map[string]bool{"gemini-4-neon-high": true, "gemini-4-carbon-high": true}
	if err := a.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	return a, mem, acts
}

func TestExecuteCommands(t *testing.T) {
	ph := newPhone(t)
	tests := []struct {
		name    string
		payload command.Payload
		calls   string
		failure string
	}{
		{"dispatch to a free session", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "Add --json"}, "send k: Add --json", ""},
		{"clear, then dispatch", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "Add --json", Clear: true}, "clear k|send k: Add --json", ""},
		{"clear an unpushed session, then dispatch", command.Payload{Type: command.Dispatch, Project: "zynk", Task: "t1", Text: "x", Clear: true}, "clear z|send z: x", ""},
		{"dispatch to a session already cleared", command.Payload{Type: command.Dispatch, Project: "fresh", Task: "t1", Text: "x", Clear: true}, "send f: x", ""},
		{"a new session needs no clearing", command.Payload{Type: command.Dispatch, Project: "sakku", Task: "t1", Text: "Fix login", Clear: true}, "create sakku in /c/sakku|send new-sakku: Fix login", ""},
		{"dispatch to a repository without a session", command.Payload{Type: command.Dispatch, Project: "sakku", Task: "t1", Text: "Fix login"}, "create sakku in /c/sakku|send new-sakku: Fix login", ""},
		{"dispatch a prototype", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "Try layouts", Prototype: session.PrototypeDesign},
			"send k: Try layouts\n\nDeliver this as a prototype, not a code change: build it on a canvas made from the Design Artifact type and publish it with the Artifact tool. Read the repository as needed, but do not edit, test or commit it.", ""},
		{"dispatch a prototype to a non-Claude worker", command.Payload{Type: command.Dispatch, Project: "gemi", Task: "t1", Text: "Try layouts", Prototype: session.PrototypeHTML},
			"send g: Try layouts\n\nDeliver this as a prototype, not a code change: build it as a self-contained HTML page with inline CSS and JS (no external network requests), write it outside the repository (for example in /tmp), and publish it by running peyk publish <path> (re-running updates the same prototype; pass --new only if asked for a separate one). Read the repository as needed, but do not edit, test or commit it.", ""},
		{"dispatch an unknown kind of prototype", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "x", Prototype: "pdf"}, "", `no prototype kind "pdf"`},
		{"dispatch to a busy session", command.Payload{Type: command.Dispatch, Project: "hamta", Task: "t1", Text: "x"}, "", "hamta is not free: working"},
		{"dispatch to a session with only unpushed commits", command.Payload{Type: command.Dispatch, Project: "zynk", Task: "t1", Text: "x"}, "send z: x", ""},
		{"dispatch to a session with uncommitted changes", command.Payload{Type: command.Dispatch, Project: "dorna", Task: "t1", Text: "x"}, "", "dorna is not free: uncommitted changes"},
		{"dispatch to an unknown project", command.Payload{Type: command.Dispatch, Project: "nope", Task: "t1", Text: "x"}, "", "no project named nope"},
		{"reply to a working session", command.Payload{Type: command.Reply, Session: "h", Text: "Only the current filter"}, "send h: Only the current filter", ""},
		{"reply without text or images", command.Payload{Type: command.Reply, Session: "h"}, "", "reply needs text or an image"},
		{"clear an idle session", command.Payload{Type: command.Clear, Session: "k"}, "clear k", ""},
		{"clearing a cleared session does nothing", command.Payload{Type: command.Clear, Session: "f"}, "", ""},
		{"clear a working session", command.Payload{Type: command.Clear, Session: "h"}, "", "hamta is working"},
		{"stop", command.Payload{Type: command.Stop, Session: "h"}, "stop h", ""},
		{"clear, then stop", command.Payload{Type: command.Stop, Session: "k", Clear: true}, "clear k|stop k", ""},
		{"stop a session already cleared", command.Payload{Type: command.Stop, Session: "f", Clear: true}, "stop f", ""},
		{"clear and stop a working session", command.Payload{Type: command.Stop, Session: "h", Clear: true}, "", "hamta is working"},
		{"start a stopped session", command.Payload{Type: command.Start, Session: "s"}, "start s", ""},
		{"start a running session", command.Payload{Type: command.Start, Session: "h"}, "", "hamta is already running"},
		{"restart a running session", command.Payload{Type: command.Restart, Session: "h"}, "restart h", ""},
		{"restart a stopped session", command.Payload{Type: command.Restart, Session: "s"}, "", "sleepy is stopped; start it instead"},
		{"resume a free session", command.Payload{Type: command.Resume, Session: "k", Conversation: "older"}, "resume k in older by restart", ""},
		{"resume a stopped session", command.Payload{Type: command.Resume, Session: "s", Conversation: "older"}, "resume s in older by start", ""},
		{"resume the conversation already open", command.Payload{Type: command.Resume, Session: "k", Conversation: "now"}, "", ""},
		{"resume a working session", command.Payload{Type: command.Resume, Session: "h", Conversation: "older"}, "", "hamta is not free: working"},
		{"resume a session asking a question", command.Payload{Type: command.Resume, Session: "q", Conversation: "older"}, "", "quiz is not free: needs input"},
		{"resume a session with uncommitted changes", command.Payload{Type: command.Resume, Session: "d", Conversation: "older"}, "", "dorna is not free: uncommitted changes"},
		{"resume without a conversation", command.Payload{Type: command.Resume, Session: "k"}, "", "resume needs a conversation"},
		{"push without a signature", command.Payload{Type: command.Push, Session: "z"}, "push /c/zynk", ""},
		{"push to an unknown session", command.Payload{Type: command.Push, Session: "nope"}, "", "no session nope"},
		{"answer the open question", command.Payload{Type: command.Answer, Session: "q", Question: "toolu_1", Text: "Colour: Blue"}, "answer q in conv to toolu_1: Colour: Blue", ""},
		{"answer a question no longer asked", command.Payload{Type: command.Answer, Session: "q", Question: "toolu_0", Text: "x"}, "", "quiz is no longer asking that question"},
		{"answer a session asking nothing", command.Payload{Type: command.Answer, Session: "k", Question: "toolu_1", Text: "x"}, "", "knip is no longer asking"},
		{"answer without text", command.Payload{Type: command.Answer, Session: "q", Question: "toolu_1"}, "", "needs the question and its text"},
		{"switch an idle session's model", command.Payload{Type: command.Model, Session: "k", Text: "sonnet"}, "send k: /model sonnet", ""},
		{"clear and switch an idle session's model", command.Payload{Type: command.Model, Session: "k", Text: "sonnet", Clear: true}, "clear k|send k: /model sonnet", ""},
		{"clear and switch a session already cleared", command.Payload{Type: command.Model, Session: "f", Text: "sonnet", Clear: true}, "send f: /model sonnet", ""},
		{"switch a stopped session's model", command.Payload{Type: command.Model, Session: "s", Text: "fable"}, "send s: /model fable", ""},
		{"switch a working session's model", command.Payload{Type: command.Model, Session: "h", Text: "opus"}, "", "/model would land in its turn"},
		{"switch a session asking a question", command.Payload{Type: command.Model, Session: "q", Text: "opus"}, "", "/model would land in its turn"},
		{"switch an Antigravity session's model", command.Payload{Type: command.Model, Session: "g", Text: "gemini-4-carbon-high"}, "send g: /model gemini-4-carbon-high", ""},
		{"move a busy session to another tool", command.Payload{Type: command.Model, Session: "h", Text: "gemini-4-neon-high"}, "", "wait for it to finish before switching tools"},
		{"move a session asking a question to another tool", command.Payload{Type: command.Model, Session: "q", Text: "gemini-4-neon-high"}, "", "wait for it to finish before switching tools"},
		{"move an idle session fresh to another tool", command.Payload{Type: command.Model, Session: "k", Text: "gemini-4-neon-high", Clear: true}, "swap k to antigravity on gemini-4-neon-high|start swapped-k", ""},
		{"move an already-cleared session to another tool", command.Payload{Type: command.Model, Session: "f", Text: "gemini-4-neon-high"}, "swap f to antigravity on gemini-4-neon-high|start swapped-f", ""},
		{"move a session with uncommitted changes fresh to another tool", command.Payload{Type: command.Model, Session: "d", Text: "gemini-4-neon-high", Clear: true}, "swap d to antigravity on gemini-4-neon-high|start swapped-d", ""},
		{"switch to a model no tool runs", command.Payload{Type: command.Model, Session: "k", Text: "opus; rm -rf"}, "", "no model named"},
	}
	for _, tt := range tests {
		t.Run(tt.name, func(t *testing.T) {
			a, mem, acts := commandAgent(t, ph)
			if err := a.execute(context.Background(), ph.command("c1", tt.payload, a.Now())); err != nil {
				t.Fatal(err)
			}
			if got := strings.Join(acts.calls, "|"); got != tt.calls {
				t.Errorf("calls = %q, want %q", got, tt.calls)
			}
			res := mem.Updated(store.Commands, "c1")
			if tt.failure == "" {
				if res["status"] != command.Done {
					t.Fatalf("result = %v", res)
				}
			} else if res["status"] != command.Failed || !strings.Contains(res["error"].(string), tt.failure) {
				t.Fatalf("result = %v, want failure %q", res, tt.failure)
			}
			if tt.payload.Type == command.Dispatch && tt.failure == "" {
				if task := mem.Updated(store.Tasks, "t1"); task["status"] != store.TaskDispatched {
					t.Fatalf("task = %v", task)
				}
			}
		})
	}
}

func TestActingOnANotifiedSessionDismissesItEverywhere(t *testing.T) {
	ph := newPhone(t)
	a, _, _ := commandAgent(t, ph)
	n := &recordingNotifier{}
	a.Notify = n
	if err := a.notify(context.Background(), []notify.Note{{Session: "h", Title: "hamta", Body: "Finished"}}); err != nil {
		t.Fatal(err)
	}
	if err := a.execute(context.Background(), ph.command("c1", command.Payload{Type: command.Stop, Session: "h"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(n.notes, "|"); got != "hamta: Finished|dismiss h" {
		t.Fatalf("notes = %v", got)
	}
}

func TestClearedSessionShowsItsNewConversationBeforeAoeReportsIt(t *testing.T) {
	ph := newPhone(t)
	c := &fakeCollector{replies: map[string]*session.Message{"old": {Text: "Done with the last task"}}}
	stale := session.Snapshot{ID: "k", Title: "knip", Path: "/c/knip", State: session.Idle, Transcript: session.Transcript{ID: "old"}}
	stale.SetExchange(c.Exchange(stale.Transcript))
	c.set(stale)
	mem := store.NewMemory()
	acts := &fakeActions{}
	a := newAgent(c, mem)
	a.Commands = &Commands{Act: acts, Keys: func() ([]command.Key, error) { return []command.Key{ph.key}, nil }, Origin: testOrigin, RPID: testRP}
	ctx := context.Background()
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	published := func() session.Snapshot {
		t.Helper()
		v, _ := mem.Get(store.Sessions, "k")
		return v.(session.Snapshot)
	}
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Clear, Session: "k"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if s := published(); s.Message != nil || !s.Cleared {
		t.Fatalf("after /clear the phone shows %+v", s)
	}
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if s := published(); s.Message != nil || !s.Cleared {
		t.Fatalf("a refresh while aoe reports the old conversation shows %+v", s)
	}
	if err := a.execute(ctx, ph.command("c2", command.Payload{Type: command.Clear, Session: "k"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if got := strings.Join(acts.calls, "|"); got != "clear k" {
		t.Fatalf("calls = %q, want a second clear to do nothing", got)
	}

	c.mu.Lock()
	c.replies["cleared-k"] = &session.Message{Text: "Started the new task"}
	c.mu.Unlock()
	caught := stale
	caught.Transcript.ID = "cleared-k"
	caught.SetExchange(c.Exchange(caught.Transcript))
	c.set(caught)
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if s := published(); s.Message == nil || s.Message.Text != "Started the new task" {
		t.Fatalf("once aoe reports the new conversation the phone shows %+v", s)
	}
	c.set(stale)
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if s := published(); s.Message == nil || s.Message.Text != "Done with the last task" {
		t.Fatalf("a clear followed after aoe caught up still overrides it: %+v", s)
	}
}

func TestDispatchWithClearPublishesTheNewConversation(t *testing.T) {
	ph := newPhone(t)
	a, mem, _ := commandAgent(t, ph)
	if err := a.execute(context.Background(), ph.command("c1", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "x", Clear: true}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if a.sessions["k"].Transcript.ID != "cleared-k" {
		t.Fatalf("transcript = %+v", a.sessions["k"].Transcript)
	}
	if v, _ := mem.Get(store.Sessions, "k"); !v.(session.Snapshot).Cleared {
		t.Fatalf("published %+v", v)
	}
}

func TestUnsignedCommandsDoNothing(t *testing.T) {
	ph := newPhone(t)
	a, mem, acts := commandAgent(t, ph)
	in := ph.command("c1", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "x"}, a.Now())
	in.Command.Assertion = nil
	if err := a.execute(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if len(acts.calls) != 0 || mem.Updated(store.Commands, "c1")["status"] != command.Failed {
		t.Fatalf("calls %v, result %v", acts.calls, mem.Updated(store.Commands, "c1"))
	}
	if mem.Updated(store.Tasks, "t1") != nil {
		t.Fatal("task marked dispatched by an unsigned command")
	}
}

func TestRunExecutesIncomingCommands(t *testing.T) {
	ph := newPhone(t)
	a, mem, acts := commandAgent(t, ph)
	cmds := make(chan store.Incoming, 1)
	cmds <- ph.command("c9", command.Payload{Type: command.Stop, Session: "k"}, a.Now())
	ctx, cancel := context.WithCancel(context.Background())
	done := make(chan error)
	go func() { done <- a.Run(ctx, nil, cmds) }()
	waitFor(t, func() bool { return mem.Updated(store.Commands, "c9")["status"] == command.Done })
	cancel()
	if err := <-done; err != nil {
		t.Fatal(err)
	}
	if strings.Join(acts.calls, "|") != "stop k" {
		t.Fatalf("calls = %v", acts.calls)
	}
}

func TestDispatchedTaskIsMarkedDoneWhenItsSessionFinishes(t *testing.T) {
	ctx := context.Background()
	ph := newPhone(t)
	a, mem, _ := commandAgent(t, ph)
	_ = mem.Put(ctx, store.Tasks, "t1", store.Task{Project: "knip", Text: "Add --json", Status: store.TaskQueued})
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "Add --json"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if got := mem.Updated(store.Tasks, "t1"); got["session_id"] != "k" || got["conversation_id"] != "now" {
		t.Fatalf("task after dispatch = %v", got)
	}
	c := a.Collect.(*fakeCollector)
	later := a.Now().Add(time.Hour)

	c.set(session.Snapshot{ID: "k", Title: "knip", Path: "/c/knip", State: session.Working, Message: &session.Message{At: later}})
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := mem.Updated(store.Tasks, "t1")["status"]; got != store.TaskDispatched {
		t.Fatalf("working session finished the task: %v", got)
	}

	c.set(session.Snapshot{ID: "k", Title: "knip", Path: "/c/knip", State: session.Unpushed,
		Message: &session.Message{At: later}, Git: &session.Git{Unpushed: 1, Last: &session.Commit{Hash: "3f2a1c4", At: later}}})
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	got := mem.Updated(store.Tasks, "t1")
	if got["status"] != store.TaskDone || got["commit"] != "3f2a1c4" {
		t.Fatalf("task = %v", got)
	}
}

func TestFinishedTaskLinksThePageItsSessionPublished(t *testing.T) {
	ctx := context.Background()
	ph := newPhone(t)
	a, mem, _ := commandAgent(t, ph)
	_ = mem.Put(ctx, store.Tasks, "t1", store.Task{Project: "knip", Text: "Try layouts", Status: store.TaskQueued, Prototype: session.PrototypeAny})
	sent := a.Now()
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "Try layouts", Prototype: session.PrototypeAny}, sent)); err != nil {
		t.Fatal(err)
	}
	later := sent.Add(time.Hour)
	a.Collect.(*fakeCollector).set(session.Snapshot{ID: "k", Title: "knip", Path: "/c/knip", State: session.Idle, Message: &session.Message{At: later},
		Prototypes: []session.Prototype{{URL: "https://claude.ai/artifact/new", Kind: session.PrototypeDesign, At: later}, {URL: "https://claude.ai/artifact/old", At: sent.Add(-time.Hour)}}})
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := mem.Updated(store.Tasks, "t1"); got["status"] != store.TaskDone || got["prototype_url"] != "https://claude.ai/artifact/new" {
		t.Fatalf("task = %v", got)
	}
}

func TestPublishedSinceIgnoresPagesFromBeforeTheTask(t *testing.T) {
	sent := time.Date(2026, 11, 24, 9, 0, 0, 0, time.UTC)
	old := []session.Prototype{{URL: "https://claude.ai/artifact/old", At: sent.Add(-time.Minute)}}
	if got := publishedSince(old, sent); got != "" {
		t.Fatalf("got %q", got)
	}
	if got := publishedSince(nil, sent); got != "" {
		t.Fatalf("got %q", got)
	}
}

func TestTaskRecordsTheConversationItWasSentInto(t *testing.T) {
	ctx := context.Background()
	ph := newPhone(t)
	a, mem, _ := commandAgent(t, ph)
	_ = mem.Put(ctx, store.Tasks, "t1", store.Task{Project: "knip", Text: "x", Status: store.TaskQueued})
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "x", Clear: true}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if got := mem.Updated(store.Tasks, "t1")["conversation_id"]; got != "cleared-k" {
		t.Fatalf("conversation after clear = %v", got)
	}

	_ = mem.Put(ctx, store.Tasks, "t2", store.Task{Project: "sakku", Text: "Fix login", Status: store.TaskQueued})
	if err := a.execute(ctx, ph.command("c2", command.Payload{Type: command.Dispatch, Project: "sakku", Task: "t2", Text: "Fix login"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if got, ok := mem.Updated(store.Tasks, "t2")["conversation_id"]; ok {
		t.Fatalf("a new session's task has conversation %v before Claude Code starts", got)
	}
	later := a.Now().Add(time.Hour)
	a.Collect.(*fakeCollector).set(session.Snapshot{ID: "new-sakku", Title: "sakku", Path: "/c/sakku", State: session.Idle,
		Transcript: session.Transcript{ID: "first"}, Message: &session.Message{At: later}})
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := mem.Updated(store.Tasks, "t2"); got["status"] != store.TaskDone || got["conversation_id"] != "first" {
		t.Fatalf("task = %v", got)
	}
}

func TestResumeShowsTheResumedConversationAtOnce(t *testing.T) {
	ctx := context.Background()
	ph := newPhone(t)
	a, mem, _ := commandAgent(t, ph)
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Resume, Session: "k", Conversation: "older"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	v, _ := mem.Get(store.Sessions, "k")
	if got := v.(session.Snapshot).Transcript.ID; got != "older" {
		t.Fatalf("published conversation = %q", got)
	}
}

type memHidden struct{ names []string }

func (m *memHidden) Load() ([]string, error)   { return m.names, nil }
func (m *memHidden) Save(names []string) error { m.names = names; return nil }

func TestHideAndShowProjects(t *testing.T) {
	ph := newPhone(t)
	ctx := context.Background()
	a, mem, acts := commandAgent(t, ph)
	saved := &memHidden{names: []string{"zynk"}}
	a.Hidden = saved
	a.hidden = nil
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	hidden := func(name string) bool {
		v, _ := mem.Get(store.Projects, name)
		return v.(session.Project).Hidden
	}
	if !hidden("zynk") || hidden("knip") {
		t.Fatal("the saved list is not published")
	}

	run := func(id string, p command.Payload) map[string]any {
		t.Helper()
		if err := a.execute(ctx, ph.command(id, p, a.Now())); err != nil {
			t.Fatal(err)
		}
		return mem.Updated(store.Commands, id)
	}
	if res := run("c1", command.Payload{Type: command.Hide, Projects: []string{"knip", "dorna"}}); res["status"] != command.Done {
		t.Fatalf("hide = %v", res)
	}
	if !hidden("knip") || !hidden("dorna") || strings.Join(saved.names, ",") != "dorna,knip,zynk" {
		t.Fatalf("after hide: saved %v", saved.names)
	}
	if res := run("c2", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "x"}); res["status"] != command.Failed || !strings.Contains(res["error"].(string), "knip is hidden") {
		t.Fatalf("dispatch to a hidden project = %v", res)
	}
	if len(acts.calls) != 0 {
		t.Fatalf("calls = %v", acts.calls)
	}
	if res := run("c3", command.Payload{Type: command.Show, Projects: []string{"knip"}}); res["status"] != command.Done {
		t.Fatalf("show = %v", res)
	}
	if hidden("knip") || strings.Join(saved.names, ",") != "dorna,zynk" {
		t.Fatalf("after show: saved %v", saved.names)
	}
	// A refresh keeps what was hidden.
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if !hidden("dorna") || hidden("knip") {
		t.Fatal("a refresh lost the hidden list")
	}
	if res := run("c4", command.Payload{Type: command.Hide, Projects: []string{"nope"}}); res["status"] != command.Failed || !strings.Contains(res["error"].(string), "no project named nope") {
		t.Fatalf("hide an unknown project = %v", res)
	}
	if res := run("c5", command.Payload{Type: command.Hide}); res["status"] != command.Failed {
		t.Fatalf("hide nothing = %v", res)
	}
}

func TestHideNeedsAStore(t *testing.T) {
	ph := newPhone(t)
	a, mem, _ := commandAgent(t, ph)
	if err := a.execute(context.Background(), ph.command("c1", command.Payload{Type: command.Hide, Projects: []string{"knip"}}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Failed {
		t.Fatalf("result = %v", res)
	}
}

// lateReplyAgent has one session, knip, in conversation conv at message m1,
// and a reply to it that waited a day for the laptop.
func lateReplyAgent(t *testing.T) (*Agent, *fakeCollector, *store.Memory, *fakeActions, func(id, conversation, after string) store.Incoming) {
	t.Helper()
	ph := newPhone(t)
	c := &fakeCollector{replies: map[string]*session.Message{"conv": {ID: "m1", Text: "Done."}}}
	c.set(knipIn(c, "conv"))
	mem := store.NewMemory()
	acts := &fakeActions{}
	a := newAgent(c, mem)
	a.Commands = &Commands{Act: acts, Keys: func() ([]command.Key, error) { return []command.Key{ph.key}, nil }, Origin: testOrigin, RPID: testRP}
	if err := a.Refresh(context.Background()); err != nil {
		t.Fatal(err)
	}
	reply := func(id, conversation, after string) store.Incoming {
		signed := a.Now().Add(-24 * time.Hour)
		return ph.command(id, command.Payload{Type: command.Reply, Session: "k", Text: "go on",
			Conversation: conversation, After: after, Expires: signed.Add(time.Minute).UnixMilli()}, signed)
	}
	return a, c, mem, acts, reply
}

func knipIn(c *fakeCollector, conversation string) session.Snapshot {
	s := session.Snapshot{ID: "k", Title: "knip", Path: "/c/knip", State: session.Idle, Transcript: session.Transcript{ID: conversation}}
	c.Transcribe(&s)
	return s
}

func TestLateReplyIsSentWhileItsConversationStands(t *testing.T) {
	a, _, mem, acts, reply := lateReplyAgent(t)
	in := reply("c1", "conv", "m1")
	mem.Send(in)
	if err := a.execute(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Done || strings.Join(acts.calls, "|") != "send k: go on" {
		t.Fatalf("status = %v, calls = %v", res, acts.calls)
	}
}

func TestLateReplyIsHeldOnceTheConversationMovedOn(t *testing.T) {
	a, _, mem, acts, reply := lateReplyAgent(t)
	in := reply("c1", "conv", "m0")
	mem.Send(in)
	if err := a.execute(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Held || len(acts.calls) != 0 {
		t.Fatalf("status = %v, calls = %v", res, acts.calls)
	}
}

func TestLateReplyToAClearedConversationFails(t *testing.T) {
	a, _, mem, acts, reply := lateReplyAgent(t)
	in := reply("c1", "old", "m1")
	mem.Send(in)
	if err := a.execute(context.Background(), in); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Failed || !strings.Contains(res["error"].(string), "cleared") || len(acts.calls) != 0 {
		t.Fatalf("status = %v, calls = %v", res, acts.calls)
	}
}

func TestHeldRepliesAreDroppedWhenTheirConversationIsCleared(t *testing.T) {
	ctx := context.Background()
	a, c, mem, _, reply := lateReplyAgent(t)
	in := reply("c1", "conv", "m0")
	mem.Send(in)
	if err := a.execute(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Held {
		t.Fatalf("an unchanged conversation dropped the held reply: %v", res)
	}
	c.set(knipIn(c, "new"))
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Failed || !strings.Contains(res["error"].(string), "cleared") {
		t.Fatalf("status = %v", res)
	}
}

func TestClearFromThePhoneDropsHeldReplies(t *testing.T) {
	ctx := context.Background()
	a, _, mem, _, reply := lateReplyAgent(t)
	in := reply("c1", "conv", "m0")
	mem.Send(in)
	if err := a.execute(ctx, in); err != nil {
		t.Fatal(err)
	}
	if err := a.cleared(ctx, "k", "cleared-k"); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Failed {
		t.Fatalf("status = %v", res)
	}
}

func TestMovingAWorkerToAnotherToolPointsTheNewOneAtTheOldConversation(t *testing.T) {
	ph := newPhone(t)
	a, mem, acts := commandAgent(t, ph)
	knip := a.sessions["k"]
	knip.Transcript.Dir = "/claude/projects/-c-knip"
	a.sessions["k"] = knip
	if err := a.execute(context.Background(), ph.command("c1", command.Payload{Type: command.Model, Session: "k", Text: "gemini-4-neon-high"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Done {
		t.Fatalf("result = %v", res)
	}
	if len(acts.calls) != 2 || acts.calls[0] != "swap k to antigravity on gemini-4-neon-high" {
		t.Fatalf("calls = %q", acts.calls)
	}
	if want := "send swapped-k: This project's worker just moved here from Claude Code."; !strings.HasPrefix(acts.calls[1], want) ||
		!strings.Contains(acts.calls[1], "/claude/projects/-c-knip/now.jsonl") {
		t.Fatalf("catch-up = %q", acts.calls[1])
	}
}

func TestMovingADirtyWorkerToAnotherToolCarriesItsConversation(t *testing.T) {
	ph := newPhone(t)
	a, mem, acts := commandAgent(t, ph)
	dorna := a.sessions["d"]
	dorna.Transcript = session.Transcript{Dir: "/claude/projects/-c-dorna", ID: "dirty-conv"}
	a.sessions["d"] = dorna
	if err := a.execute(context.Background(), ph.command("c1", command.Payload{Type: command.Model, Session: "d", Text: "gemini-4-neon-high"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Done {
		t.Fatalf("result = %v", res)
	}
	if len(acts.calls) != 2 || acts.calls[0] != "swap d to antigravity on gemini-4-neon-high" {
		t.Fatalf("calls = %q", acts.calls)
	}
	if !strings.Contains(acts.calls[1], "/claude/projects/-c-dorna/dirty-conv.jsonl") {
		t.Fatalf("catch-up = %q", acts.calls[1])
	}
}

func TestPublishModelsListsAntigravitysModelsOrNoneWhenSignedOut(t *testing.T) {
	mem := store.NewMemory()
	a := newAgent(&fakeCollector{}, mem)
	a.Models = func(context.Context) ([]session.Model, error) {
		return []session.Model{{ID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)"}}, nil
	}
	if err := a.PublishModels(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := mem.Get("laptop", "models"); got.(session.Models).Antigravity[0].ID != "gemini-4-neon-high" || !a.models["gemini-4-neon-high"] {
		t.Fatalf("published %+v", got)
	}
	a.Models = func(context.Context) ([]session.Model, error) { return nil, errors.New("signed out") }
	if err := a.PublishModels(context.Background()); err != nil {
		t.Fatal(err)
	}
	if got, _ := mem.Get("laptop", "models"); len(got.(session.Models).Antigravity) != 0 || len(a.models) != 0 {
		t.Fatalf("published %+v after a failed listing", got)
	}
}

func TestADispatchAfterAMoveGoesToTheNewSession(t *testing.T) {
	ph := newPhone(t)
	a, _, acts := commandAgent(t, ph)
	c := a.Collect.(*fakeCollector)
	ctx := context.Background()
	// What aoe lists once the move is done; no hook reports it.
	c.set(session.Snapshot{ID: "swapped-k", Title: "knip", Path: "/c/knip", State: session.Idle, Tool: session.Antigravity})
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Model, Session: "k", Text: "gemini-4-neon-high"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if err := a.execute(ctx, ph.command("c2", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "x"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if last := acts.calls[len(acts.calls)-1]; last != "send swapped-k: x" {
		t.Fatalf("calls = %q, want the dispatch sent to the new session", acts.calls)
	}
}

func TestClearingAnAntigravitySessionMovesItsTranscriptDir(t *testing.T) {
	ph := newPhone(t)
	c := &fakeCollector{replies: map[string]*session.Message{"conv-1": {Text: "Old reply"}}}
	stale := session.Snapshot{
		ID: "g", Title: "gemi", Path: "/c/gemi", Tool: session.Antigravity, State: session.Idle,
		Transcript: session.Transcript{Tool: session.Antigravity, AppDir: "/app", Workdir: "/c/gemi"}.WithID("conv-1"),
	}
	stale.SetExchange(c.Exchange(stale.Transcript))
	c.set(stale)
	mem := store.NewMemory()
	a := newAgent(c, mem)
	a.Commands = &Commands{Act: &fakeActions{}, Keys: func() ([]command.Key, error) { return []command.Key{ph.key}, nil }, Origin: testOrigin, RPID: testRP}
	ctx := context.Background()
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Clear, Session: "g"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	wantDir := "/app/brain/cleared-g/.system_generated/logs"
	if got := a.sessions["g"].Transcript.Dir; got != wantDir {
		t.Fatalf("after clear: Transcript.Dir = %q, want %q", got, wantDir)
	}
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := a.sessions["g"].Transcript.Dir; got != wantDir {
		t.Fatalf("after refresh while stale: Transcript.Dir = %q, want %q", got, wantDir)
	}
}

func TestWorkerKeepsItsModelAcrossClearSwitchAndMove(t *testing.T) {
	ph := newPhone(t)
	ctx := context.Background()
	c := &fakeCollector{
		replies: map[string]*session.Message{"old": {ID: "r1", Text: "Done.", Model: "claude-opus-5-5"}},
	}
	stale := session.Snapshot{
		ID: "k", Title: "knip", Path: "/c/knip", State: session.Idle, DefaultModel: "haiku",
		Transcript: session.Transcript{ID: "old"},
	}
	stale.SetExchange(c.Exchange(stale.Transcript))
	c.set(stale)
	mem := store.NewMemory()
	a := newAgent(c, mem)
	a.Commands = &Commands{Act: &fakeActions{}, Keys: func() ([]command.Key, error) { return []command.Key{ph.key}, nil }, Origin: testOrigin, RPID: testRP}
	a.models = map[string]bool{"gemini-4-neon-high": true}
	published := func(id string) session.Snapshot {
		t.Helper()
		v, _ := mem.Get(store.Sessions, id)
		return v.(session.Snapshot)
	}

	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := published("k").Model; got != "claude-opus-5-5" {
		t.Fatalf("initial model = %q, want claude-opus-5-5", got)
	}

	// Clearing from the phone keeps the worker's known model instead of dropping it
	// or falling back to its initial launch flag.
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Clear, Session: "k"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if s := published("k"); !s.Cleared || s.Model != "claude-opus-5-5" {
		t.Fatalf("after clear: cleared=%v model=%q", s.Cleared, s.Model)
	}
	// Once aoe reports the empty cleared conversation, refresh still preserves it.
	empty := session.Snapshot{ID: "k", Title: "knip", Path: "/c/knip", State: session.Idle, DefaultModel: "haiku", Transcript: session.Transcript{ID: "cleared-k"}}
	empty.SetExchange(c.Exchange(empty.Transcript))
	c.set(empty)
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := published("k").Model; got != "claude-opus-5-5" {
		t.Fatalf("after refresh on cleared conversation: model = %q, want claude-opus-5-5", got)
	}

	// Switching models with /model publishes the requested model immediately
	// and keeps it until the conversation writes a reply on a newer turn.
	if err := a.execute(ctx, ph.command("c2", command.Payload{Type: command.Model, Session: "k", Text: "sonnet"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if got := published("k").Model; got != "sonnet" {
		t.Fatalf("after /model: model = %q, want sonnet", got)
	}
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := published("k").Model; got != "sonnet" {
		t.Fatalf("after refresh before next reply: model = %q, want sonnet", got)
	}
	c.replies["cleared-k"] = &session.Message{ID: "r2", Text: "Hi.", Model: "claude-sonnet-5-5"}
	replied := empty
	replied.SetExchange(c.Exchange(replied.Transcript))
	c.set(replied)
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := published("k").Model; got != "claude-sonnet-5-5" {
		t.Fatalf("after reply on new model: model = %q, want claude-sonnet-5-5", got)
	}

	// Moving to another tool publishes the requested model before the new
	// conversation has any transcript.
	c.set(session.Snapshot{ID: "swapped-k", Title: "knip", Path: "/c/knip", State: session.Working, Tool: session.Antigravity})
	if err := a.execute(ctx, ph.command("c3", command.Payload{Type: command.Model, Session: "k", Text: "gemini-4-neon-high"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if got := published("swapped-k").Model; got != "gemini-4-neon-high" {
		t.Fatalf("after move: model = %q, want gemini-4-neon-high", got)
	}
}

func TestDispatchedTaskFollowsContextSwapAndFinishesOnNewSession(t *testing.T) {
	ctx := context.Background()
	ph := newPhone(t)
	a, mem, _ := commandAgent(t, ph)
	sent := a.Now()
	_ = mem.Put(ctx, store.Tasks, "t1", store.Task{Project: "dorna", Text: "Finish edit", Status: store.TaskDispatched, SessionID: "d", ConversationID: "old-conv", DispatchedAt: sent})
	_ = mem.Put(ctx, store.Tasks, "t2", store.Task{Project: "knip", Text: "Other", Status: store.TaskDispatched, SessionID: "k", ConversationID: "now", DispatchedAt: sent})

	knip := a.sessions["k"]
	c := a.Collect.(*fakeCollector)
	c.set(knip, session.Snapshot{ID: "swapped-d", Title: "dorna", Path: "/c/dorna", State: session.Dirty, Tool: session.Antigravity, Git: &session.Git{Dirty: 1}})
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Model, Session: "d", Text: "gemini-4-neon-high"}, sent)); err != nil {
		t.Fatal(err)
	}
	if got := mem.Updated(store.Tasks, "t1"); got["session_id"] != "swapped-d" || got["conversation_id"] != "" {
		t.Fatalf("t1 after context swap = %v", got)
	}
	if got := mem.Updated(store.Tasks, "t2"); got != nil {
		t.Fatalf("unrelated task t2 updated: %v", got)
	}

	later := sent.Add(time.Hour)
	c.set(knip, session.Snapshot{ID: "swapped-d", Title: "dorna", Path: "/c/dorna", State: session.Unpushed, Tool: session.Antigravity,
		Transcript: session.Transcript{ID: "ag-conv"}, Message: &session.Message{At: later},
		Git: &session.Git{Unpushed: 1, Last: &session.Commit{Hash: "abc1234", At: later}}})
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	if got := mem.Updated(store.Tasks, "t1"); got["status"] != store.TaskDone || got["commit"] != "abc1234" || got["conversation_id"] != "ag-conv" {
		t.Fatalf("t1 after finish = %v", got)
	}

	// A fresh swap leaves any prior dispatched task untouched.
	_ = mem.Put(ctx, store.Tasks, "t3", store.Task{Project: "knip", Text: "Old", Status: store.TaskDispatched, SessionID: "k", ConversationID: "now", DispatchedAt: sent})
	if err := a.execute(ctx, ph.command("c2", command.Payload{Type: command.Model, Session: "k", Text: "gemini-4-neon-high", Clear: true}, sent)); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c2"); res["status"] != command.Done {
		t.Fatalf("c2 = %v", res)
	}
	if got := mem.Updated(store.Tasks, "t3"); got != nil {
		t.Fatalf("fresh swap reattached t3: %v", got)
	}
}

func TestSendPassesTranscriptAndReportsDeliveryFailure(t *testing.T) {
	ph := newPhone(t)
	a, mem, acts := commandAgent(t, ph)
	if err := a.execute(context.Background(), ph.command("c1", command.Payload{Type: command.Dispatch, Project: "knip", Task: "t1", Text: "x", Clear: true}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if len(acts.transcripts) != 1 || acts.transcripts[0].ID != "cleared-k" {
		t.Fatalf("dispatch after clear sent with transcript %+v, want cleared-k", acts.transcripts)
	}

	acts.sendErr = errors.New("the session did not record the prompt")
	if err := a.execute(context.Background(), ph.command("c2", command.Payload{Type: command.Reply, Session: "k", Text: "lost"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	res := mem.Updated(store.Commands, "c2")
	if res["status"] != command.Failed || !strings.Contains(res["error"].(string), "did not record the prompt") {
		t.Fatalf("failed reply = %v", res)
	}
}

func TestDispatchAndReplyFollowNewConversationOpenedOnSend(t *testing.T) {
	ctx := context.Background()
	ph := newPhone(t)
	c := &fakeCollector{replies: map[string]*session.Message{"old-conv": {Text: "Done."}}}
	base := session.Snapshot{
		ID: "g", Title: "gemi", Path: "/c/gemi", Tool: session.Antigravity, State: session.Idle,
		Transcript: session.Transcript{Tool: session.Antigravity, AppDir: "/app", Workdir: "/c/gemi"}.WithID("old-conv"),
	}
	base.SetExchange(c.Exchange(base.Transcript))
	c.set(base)
	mem := store.NewMemory()
	acts := &fakeActions{}
	a := newAgent(c, mem)
	a.Commands = &Commands{Act: acts, Keys: func() ([]command.Key, error) { return []command.Key{ph.key}, nil }, Origin: testOrigin, RPID: testRP}
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}

	// Clear and stop leaves the session pointing at the empty pre-stop id.
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Stop, Session: "g", Clear: true}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if got := a.sessions["g"].Transcript.ID; got != "cleared-g" {
		t.Fatalf("after clear+stop: transcript = %q, want cleared-g", got)
	}

	// Dispatch starts the stopped session, which opens a brand-new conversation.
	_ = mem.Put(ctx, store.Tasks, "t1", store.Task{Project: "gemi", Text: "Fix bold text", Status: store.TaskQueued})
	acts.sendConv = "restarted-conv"
	if err := a.execute(ctx, ph.command("c2", command.Payload{Type: command.Dispatch, Project: "gemi", Task: "t1", Text: "Fix bold text"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if got := mem.Updated(store.Commands, "c2")["status"]; got != command.Done {
		t.Fatalf("dispatch status = %v", got)
	}
	if task := mem.Updated(store.Tasks, "t1"); task["status"] != store.TaskDispatched || task["conversation_id"] != "restarted-conv" {
		t.Fatalf("task = %v, want dispatched in restarted-conv", task)
	}
	// Even while aoe/cache still reports the stale old-conv, the agent tracks
	// restarted-conv instead of the dead cleared-g directory.
	if got := a.sessions["g"].Transcript.ID; got != "restarted-conv" {
		t.Fatalf("session transcript = %q, want restarted-conv", got)
	}
	if got := a.sessions["g"].Transcript.Dir; got != "/app/brain/restarted-conv/.system_generated/logs" {
		t.Fatalf("session transcript dir = %q", got)
	}

	// A reply that lands in another conversation moves the session there too.
	acts.sendConv = "replied-conv"
	if err := a.execute(ctx, ph.command("c3", command.Payload{Type: command.Reply, Session: "g", Text: "Follow up"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if got := a.sessions["g"].Transcript.ID; got != "replied-conv" {
		t.Fatalf("after reply: session transcript = %q, want replied-conv", got)
	}
}

type lifecycleActions struct {
	fakeActions
	onStop    func(id string)
	onStart   func(id string)
	onRestart func(id string)
	onResume  func(id, conv string)
}

func (l *lifecycleActions) Stop(ctx context.Context, s string) error {
	if err := l.fakeActions.Stop(ctx, s); err != nil {
		return err
	}
	if l.onStop != nil {
		l.onStop(s)
	}
	return nil
}

func (l *lifecycleActions) Start(ctx context.Context, s string) error {
	if err := l.fakeActions.Start(ctx, s); err != nil {
		return err
	}
	if l.onStart != nil {
		l.onStart(s)
	}
	return nil
}

func (l *lifecycleActions) Restart(ctx context.Context, s string) error {
	if err := l.fakeActions.Restart(ctx, s); err != nil {
		return err
	}
	if l.onRestart != nil {
		l.onRestart(s)
	}
	return nil
}

func (l *lifecycleActions) Resume(ctx context.Context, s string, t session.Transcript, conv string, stopped bool) error {
	if err := l.fakeActions.Resume(ctx, s, t, conv, stopped); err != nil {
		return err
	}
	if l.onResume != nil {
		l.onResume(s, conv)
	}
	return nil
}

func TestLifecycleCommandsRefreshPublishedState(t *testing.T) {
	ctx := context.Background()
	ph := newPhone(t)
	c := &fakeCollector{replies: map[string]*session.Message{"old": {Text: "Done."}}}
	snap := session.Snapshot{
		ID: "p", Title: "peyk", Path: "/c/peyk", Tool: session.Antigravity,
		State: session.Idle, AoeStatus: "idle",
		Transcript: session.Transcript{Tool: session.Antigravity, AppDir: "/app", Workdir: "/c/peyk"}.WithID("old"),
	}
	snap.SetExchange(c.Exchange(snap.Transcript))
	c.set(snap)

	setStatus := func(state session.State, aoeStatus string) {
		s := snap
		s.State, s.AoeStatus = state, aoeStatus
		c.set(s)
	}
	acts := &lifecycleActions{
		onStop:    func(string) { setStatus(session.Stopped, "stopped") },
		onStart:   func(string) { setStatus(session.Idle, "idle") },
		onRestart: func(string) { setStatus(session.Idle, "idle") },
		onResume:  func(_, _ string) { setStatus(session.Idle, "idle") },
	}
	mem := store.NewMemory()
	a := newAgent(c, mem)
	a.Commands = &Commands{Act: acts, Keys: func() ([]command.Key, error) { return []command.Key{ph.key}, nil }, Origin: testOrigin, RPID: testRP}
	if err := a.Refresh(ctx); err != nil {
		t.Fatal(err)
	}
	published := func() session.Snapshot {
		t.Helper()
		v, _ := mem.Get(store.Sessions, "p")
		return v.(session.Snapshot)
	}

	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Stop, Session: "p", Clear: true}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if s := published(); s.State != session.Stopped || s.AoeStatus != "stopped" || !s.Cleared {
		t.Fatalf("after clear+stop: state=%s aoe_status=%q cleared=%v", s.State, s.AoeStatus, s.Cleared)
	}

	if err := a.execute(ctx, ph.command("c2", command.Payload{Type: command.Start, Session: "p"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if s := published(); s.State != session.Idle || s.AoeStatus != "idle" {
		t.Fatalf("after start: state=%s aoe_status=%q", s.State, s.AoeStatus)
	}

	if err := a.execute(ctx, ph.command("c3", command.Payload{Type: command.Stop, Session: "p"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if s := published(); s.State != session.Stopped || s.AoeStatus != "stopped" {
		t.Fatalf("after stop: state=%s aoe_status=%q", s.State, s.AoeStatus)
	}

	if err := a.execute(ctx, ph.command("c4", command.Payload{Type: command.Resume, Session: "p", Conversation: "older"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if s := published(); s.State != session.Idle || s.AoeStatus != "idle" || s.Transcript.ID != "older" {
		t.Fatalf("after resume from stopped: state=%s aoe_status=%q conv=%q", s.State, s.AoeStatus, s.Transcript.ID)
	}
}

type fakeSignIn struct {
	codes   []string
	choices []int
	// menu is what agy asks after the code.
	menu *session.SignInMenu
	err  error
	// signedIn is what Finish does to the models agy lists.
	signedIn func()
}

func (f *fakeSignIn) Start(context.Context) (string, error) {
	return "https://accounts.google.com/o/oauth2/auth?state=s", f.err
}

func (f *fakeSignIn) Finish(_ context.Context, code string) (*session.SignInMenu, error) {
	f.codes = append(f.codes, code)
	if f.menu != nil {
		return f.menu, nil
	}
	if f.err == nil && f.signedIn != nil {
		f.signedIn()
	}
	return nil, f.err
}

func (f *fakeSignIn) Choose(_ context.Context, choice int) (*session.SignInMenu, error) {
	f.choices = append(f.choices, choice)
	f.menu = nil
	if f.signedIn != nil {
		f.signedIn()
	}
	return nil, nil
}

func TestSigningInFromThePhonePublishesTheURLThenListsTheModels(t *testing.T) {
	ph := newPhone(t)
	a, mem, _ := commandAgent(t, ph)
	var listed []session.Model
	a.Models = func(context.Context) ([]session.Model, error) {
		if listed == nil {
			return nil, errors.New("signed out")
		}
		return listed, nil
	}
	in := &fakeSignIn{signedIn: func() { listed = []session.Model{{ID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)"}} }}
	a.SignIn = in
	ctx := context.Background()
	if err := a.PublishModels(ctx); err != nil {
		t.Fatal(err)
	}
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.SignIn}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if got, _ := mem.Get("laptop", "models"); got.(session.Models).SignIn != "https://accounts.google.com/o/oauth2/auth?state=s" {
		t.Fatalf("published %+v", got)
	}
	if err := a.execute(ctx, ph.command("c2", command.Payload{Type: command.SignIn, Text: "4/0Abc"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c2"); res["status"] != command.Done {
		t.Fatalf("result = %v", res)
	}
	got, _ := mem.Get("laptop", "models")
	if m := got.(session.Models); m.SignIn != "" || len(m.Antigravity) != 1 || !a.models["gemini-4-neon-high"] {
		t.Fatalf("published %+v after signing in", got)
	}
	if len(in.codes) != 1 || in.codes[0] != "4/0Abc" {
		t.Fatalf("codes = %q", in.codes)
	}
}

func TestASignInThatDoesNotTakeFailsAndDropsItsURL(t *testing.T) {
	ph := newPhone(t)
	a, mem, _ := commandAgent(t, ph)
	a.Models = func(context.Context) ([]session.Model, error) { return nil, errors.New("signed out") }
	a.SignIn = &fakeSignIn{}
	ctx := context.Background()
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.SignIn}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if err := a.execute(ctx, ph.command("c2", command.Payload{Type: command.SignIn, Text: "4/0Abc"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c2"); res["status"] != command.Failed || !strings.Contains(res["error"].(string), "still signed out") {
		t.Fatalf("result = %v", res)
	}
	if got, _ := mem.Get("laptop", "models"); got.(session.Models).SignIn != "" {
		t.Fatalf("published %+v", got)
	}
}

func TestAMenuAgyAsksAfterTheCodeIsAnsweredFromThePhone(t *testing.T) {
	ph := newPhone(t)
	a, mem, _ := commandAgent(t, ph)
	var listed []session.Model
	a.Models = func(context.Context) ([]session.Model, error) {
		if listed == nil {
			return nil, errors.New("signed out")
		}
		return listed, nil
	}
	plans := &session.SignInMenu{Prompt: "Choose a plan:", Choices: []string{"Free", "Pro"}}
	in := &fakeSignIn{menu: plans, signedIn: func() { listed = []session.Model{{ID: "gemini-4-neon-high", Name: "Gemini 4 Neon (High)"}} }}
	a.SignIn = in
	ctx := context.Background()
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.SignIn}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if err := a.execute(ctx, ph.command("c2", command.Payload{Type: command.SignIn, Text: "4/0Abc"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c2"); res["status"] != command.Done {
		t.Fatalf("result = %v", res)
	}
	if got, _ := mem.Get("laptop", "models"); got.(session.Models).SignInMenu != plans || got.(session.Models).SignIn != "" {
		t.Fatalf("published %+v", got)
	}
	if err := a.execute(ctx, ph.command("c3", command.Payload{Type: command.SignIn, Choice: 2}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c3"); res["status"] != command.Done {
		t.Fatalf("result = %v", res)
	}
	got, _ := mem.Get("laptop", "models")
	if m := got.(session.Models); m.SignInMenu != nil || len(m.Antigravity) != 1 {
		t.Fatalf("published %+v after the choice", got)
	}
	if len(in.choices) != 1 || in.choices[0] != 2 {
		t.Fatalf("choices = %v", in.choices)
	}
}

type fakeTool struct {
	version string
	next    string
	err     error
	updates int
}

func (f *fakeTool) Version(context.Context) (string, error) { return f.version, nil }

func (f *fakeTool) Update(context.Context) error {
	f.updates++
	if f.err == nil {
		f.version = f.next
	}
	return f.err
}

func TestUpdatingAToolFromThePhonePublishesItsNewVersion(t *testing.T) {
	ph := newPhone(t)
	a, mem, _ := commandAgent(t, ph)
	claude := &fakeTool{version: "2.1.357", next: "2.1.360"}
	agy := &fakeTool{version: "1.6.3"}
	a.Tools = map[string]Tool{"claude": claude, "antigravity": agy}
	ctx := context.Background()
	if err := a.PublishModels(ctx); err != nil {
		t.Fatal(err)
	}
	if got, _ := mem.Get("laptop", "models"); got.(session.Models).Versions["claude"] != "2.1.357" {
		t.Fatalf("published %+v", got)
	}
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Update, Text: "claude"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Done {
		t.Fatalf("result = %v", res)
	}
	got, _ := mem.Get("laptop", "models")
	if v := got.(session.Models).Versions; v["claude"] != "2.1.360" || v["antigravity"] != "1.6.3" {
		t.Fatalf("versions = %v", v)
	}
	if claude.updates != 1 || agy.updates != 0 || a.restart {
		t.Fatalf("updates claude=%d agy=%d restart=%v", claude.updates, agy.updates, a.restart)
	}
}

func TestUpdatingAToolNeedsASignatureAndAKnownTool(t *testing.T) {
	ph := newPhone(t)
	a, mem, _ := commandAgent(t, ph)
	a.Tools = map[string]Tool{"antigravity": &fakeTool{version: "1.6.3", err: errors.New("offline")}}
	ctx := context.Background()
	if err := a.execute(ctx, ph.command("c1", command.Payload{Type: command.Update, Text: "antigravity"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c1"); res["status"] != command.Failed || !strings.Contains(res["error"].(string), "offline") {
		t.Fatalf("result = %v", res)
	}
	if err := a.execute(ctx, ph.command("c2", command.Payload{Type: command.Update, Text: "codex"}, a.Now())); err != nil {
		t.Fatal(err)
	}
	if res := mem.Updated(store.Commands, "c2"); res["status"] != command.Failed {
		t.Fatalf("result = %v", res)
	}
	if !command.Signed(command.Update) {
		t.Fatal("a tool update must be signed")
	}
}
