package laptop

import (
	"context"
	"errors"
	"slices"
	"strings"
	"testing"
	"time"

	"github.com/maclir/peyk/internal/session"
)

const permissionScreen = ` │ open(D+'index.html','w').write(s)
 │ ls $D | wc -l
╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌╌
 │ Dangerous rm operation on possibly-empty variable path: $D/*.mp3
 ⚠ Claude Code will automatically block this request in 0:40, to avoid holding
 up an unattended session


 Do you want to proceed?
 ❯ 1. Yes
   2. Yes, and don't ask again for rm commands in
      /Users/me/code/hamdel
   3. No
 ↑ 28 more lines
 tab to amend · ctrl+x r to report unwanted prompt · esc to cancel
`

func bashCall(ts, id, command string) string {
	return `{"type":"assistant","isSidechain":false,"timestamp":"` + ts + `","message":{"content":[{"type":"text","text":"Removing"},{"type":"tool_use","id":"` + id + `","name":"Bash","input":{"command":` + quote(command) + `}}]}}`
}

func TestParsePermissionReadsTheQuestionAndChoices(t *testing.T) {
	q, opts, ok := parsePermission([]byte(permissionScreen))
	if !ok || q != "Do you want to proceed?" {
		t.Fatalf("question = %q, %v", q, ok)
	}
	want := []string{"Yes", "Yes, and don't ask again for rm commands in /Users/me/code/hamdel", "No"}
	if !slices.Equal(opts, want) {
		t.Fatalf("options = %q, want %q", opts, want)
	}
}

func TestParsePermissionIgnoresARunningTool(t *testing.T) {
	screen := "⏺ Bash(ls)\n  ⎿  Running…\n\n 1. first\n✻ Working… (esc to interrupt)\n"
	if _, _, ok := parsePermission([]byte(screen)); ok {
		t.Fatal("running tool read as a permission prompt")
	}
}

// permissionPane fakes tmux around a session whose Bash call waits on a
// permission prompt.
type permissionPane struct {
	t      *testing.T
	tr     session.Transcript
	screen string
	keys   []string
	onKey  func(key string)
}

func newPermissionPane(t *testing.T) (*permissionPane, string, string) {
	claude := t.TempDir()
	work := "/Users/me/code/hamdel"
	writeTranscript(t, claude, work, "conv", time.Now(),
		human("2026-11-14T09:00:00Z", `"tidy up"`),
		bashCall("2026-11-14T09:00:05Z", "toolu_9", "rm $D/*.mp3"),
	)
	return &permissionPane{t: t, tr: session.Transcript{Dir: TranscriptDir(claude, work), ID: "conv"}, screen: permissionScreen}, claude, work
}

func (p *permissionPane) run(_ context.Context, _, name string, args ...string) ([]byte, error) {
	call := name + " " + strings.Join(args, " ")
	switch {
	case strings.HasPrefix(call, "tmux list-sessions"):
		return []byte("aoe_hamdel_41c31ebf\n"), nil
	case strings.HasPrefix(call, "tmux capture-pane"):
		return []byte(p.screen), nil
	case strings.HasPrefix(call, "tmux send-keys"):
		key := args[len(args)-1]
		p.keys = append(p.keys, key)
		if p.onKey != nil {
			p.onKey(key)
		}
	case name == "git":
		return nil, errors.New("not a repository")
	}
	return nil, nil
}

func TestSnapshotShowsAPermissionPromptAsAQuestion(t *testing.T) {
	p, claude, work := newPermissionPane(t)
	c := Collector{Aoe: Aoe{Run: p.run}, Run: p.run, ClaudeDirs: []string{claude}, Now: time.Now}
	for _, status := range []string{"idle", "running", "waiting"} {
		s := c.Snapshot(context.Background(), AoeSession{ID: "41c31ebf-x", Path: work, Tool: "claude", Status: status, AgentSessionID: "conv"})
		if s.State != session.NeedsInput {
			t.Fatalf("aoe %s: state = %v", status, s.State)
		}
		q := s.Question
		if q == nil || !q.Permission || q.ID != "toolu_9" || len(q.Items) != 1 {
			t.Fatalf("aoe %s: question = %+v", status, q)
		}
		item := q.Items[0]
		if item.Header != "Bash" || item.Detail != "rm $D/*.mp3" || item.Question != "Do you want to proceed?" || len(item.Options) != 3 {
			t.Fatalf("aoe %s: item = %+v", status, item)
		}
	}

	p.screen = "✻ Working… (esc to interrupt)\n"
	s := c.Snapshot(context.Background(), AoeSession{ID: "41c31ebf-x", Path: work, Tool: "claude", Status: "running", AgentSessionID: "conv"})
	if s.State != session.Working || s.Question != nil {
		t.Fatalf("running tool: state = %v, question = %+v", s.State, s.Question)
	}
}

func (p *permissionPane) answer(text string) error {
	ctx, cancel := context.WithTimeout(context.Background(), 50*time.Millisecond)
	defer cancel()
	return Aoe{Profile: "personal", Run: p.run}.Answer(ctx, "41c31ebf-x", p.tr, "toolu_9", text, time.Millisecond)
}

func TestAnswerPicksAPermissionChoiceByNumber(t *testing.T) {
	p, _, _ := newPermissionPane(t)
	p.onKey = func(string) { p.screen = "✻ Working… (esc to interrupt)\n" }
	if err := p.answer("Yes, and don't ask again for rm commands in /Users/me/code/hamdel"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.keys, []string{"2"}) {
		t.Fatalf("keys = %q", p.keys)
	}
}

func TestAnswerDeclinesAPermissionWithEsc(t *testing.T) {
	p, _, _ := newPermissionPane(t)
	p.onKey = func(string) { p.screen = "" }
	if err := p.answer("No"); err != nil {
		t.Fatal(err)
	}
	if !slices.Equal(p.keys, []string{"Escape"}) {
		t.Fatalf("keys = %q", p.keys)
	}
}

func TestAnswerFailsWhenThePermissionPromptIsGone(t *testing.T) {
	p, _, _ := newPermissionPane(t)
	p.screen = "✻ Working… (esc to interrupt)\n"
	if err := p.answer("Yes"); err == nil || len(p.keys) != 0 {
		t.Fatalf("err = %v, keys = %q", err, p.keys)
	}
}
