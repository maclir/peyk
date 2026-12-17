package laptop

import (
	"bytes"
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"strconv"
	"strings"
	"time"

	"github.com/maclir/peyk/internal/session"
)

// toolCall is a tool call the agent made that has no result yet.
type toolCall struct {
	ID    string
	Name  string
	Input json.RawMessage
	At    time.Time
}

// pendingCallInLines returns the latest tool call of the main conversation
// that has no result and no prompt after it. Claude Code records a call
// before it asks permission to run it, so this is the call a permission
// prompt is about.
func pendingCallInLines(lines [][]byte) *toolCall {
	for i := len(lines) - 1; i >= 0; i-- {
		if !bytes.Contains(lines[i], []byte(`"type":"tool_use"`)) {
			continue
		}
		var e entry
		if json.Unmarshal(lines[i], &e) != nil || e.IsSidechain || e.Type != "assistant" {
			continue
		}
		var parts []struct {
			Type  string          `json:"type"`
			ID    string          `json:"id"`
			Name  string          `json:"name"`
			Input json.RawMessage `json:"input"`
		}
		if json.Unmarshal(e.Message.Content, &parts) != nil {
			continue
		}
		rest := lines[i+1:]
		if promptedAfter(rest) {
			return nil
		}
		for _, p := range parts {
			if p.Type != "tool_use" || p.ID == "" || p.Name == askTool || hasResult(rest, p.ID) {
				continue
			}
			return &toolCall{ID: p.ID, Name: p.Name, Input: p.Input, At: e.Timestamp}
		}
		return nil
	}
	return nil
}

func pendingCall(t session.Transcript) *toolCall {
	if t.ID == "" || t.Tool == session.Antigravity {
		return nil
	}
	return pendingCallInLines((&transcriptView{t: t}).primaryLines())
}

// permissionChoice is one numbered choice of a Claude Code select, the
// highlighted one marked with ❯.
var permissionChoice = regexp.MustCompile(`^\s*(?:❯\s*)?(\d+)\.\s+(\S.*?)\s*$`)

// parsePermission reads the permission prompt on a Claude Code screen: the
// question line and its numbered choices. The "esc to cancel" footer tells
// the prompt from a running tool, whose footer says "esc to interrupt".
func parsePermission(screen []byte) (question string, options []string, ok bool) {
	if !bytes.Contains(bytes.ToLower(screen), bytes.ToLower([]byte(dialogHint))) {
		return "", nil, false
	}
	lines := strings.Split(strings.TrimRight(string(screen), "\n"), "\n")
	first := -1
	for i := len(lines) - 1; i >= 0; i-- {
		if m := permissionChoice.FindStringSubmatch(lines[i]); m != nil && m[1] == "1" {
			first = i
			break
		}
	}
	if first < 1 {
		return "", nil, false
	}
	for i := first - 1; i >= 0; i-- {
		l := strings.TrimSpace(lines[i])
		if l == "" {
			continue
		}
		if !strings.HasSuffix(l, "?") {
			return "", nil, false
		}
		question = l
		break
	}
	if question == "" {
		return "", nil, false
	}
	for _, l := range lines[first:] {
		if m := permissionChoice.FindStringSubmatch(l); m != nil && m[1] == strconv.Itoa(len(options)+1) {
			options = append(options, m[2])
			continue
		}
		t := strings.TrimSpace(l)
		// A long choice wraps onto indented lines; anything else ends the list.
		if t == "" || len(options) == 0 || !strings.HasPrefix(l, "    ") || strings.IndexAny(t, "↑↓╌─") == 0 {
			break
		}
		options[len(options)-1] += " " + t
	}
	return question, options, true
}

// maxDetail bounds what a permission prompt shows of the call's input.
const maxDetail = 2000

// callDetail is what the call would do: a command, a path, or its input.
func callDetail(c *toolCall) string {
	var in map[string]any
	_ = json.Unmarshal(c.Input, &in)
	detail := ""
	for _, k := range []string{"command", "file_path", "notebook_path", "url", "pattern", "query"} {
		if s, ok := in[k].(string); ok && s != "" {
			detail = s
			break
		}
	}
	if detail == "" && len(in) > 0 {
		b, _ := json.Marshal(in)
		detail = string(b)
	}
	if r := []rune(detail); len(r) > maxDetail {
		detail = string(r[:maxDetail]) + "…"
	}
	return detail
}

// permissionPrompt returns the permission prompt Claude Code has open for the
// session's pending tool call, read from its pane, or nil. The transcript does
// not record the prompt, so the pane is the only place its choices appear.
func (a Aoe) permissionPrompt(ctx context.Context, id string, v *transcriptView) *session.Question {
	if a.Run == nil || v.t.ID == "" || v.t.Tool == session.Antigravity {
		return nil
	}
	c := pendingCallInLines(v.primaryLines())
	if c == nil {
		return nil
	}
	pane, err := a.pane(ctx, id)
	if err != nil {
		return nil
	}
	screen, err := a.Run(ctx, "", "tmux", "capture-pane", "-p", "-t", pane)
	if err != nil {
		return nil
	}
	question, options, ok := parsePermission(screen)
	if !ok {
		return nil
	}
	item := session.QuestionItem{Header: c.Name, Question: question, Detail: callDetail(c)}
	for _, o := range options {
		item.Options = append(item.Options, session.Option{Label: o})
	}
	return &session.Question{ID: c.ID, At: c.At, Permission: true, Items: []session.QuestionItem{item}}
}

// refusal reports whether a permission choice declines the call. Picking one
// by number can open a box for feedback, so Esc, which declines plainly, is
// pressed instead.
func refusal(option string) bool { return strings.HasPrefix(option, "No") }

// answerPermission picks the choice named text on the call's permission
// prompt, or declines the call and sends text as a prompt when no choice has
// that label.
func (a Aoe) answerPermission(ctx context.Context, id string, t session.Transcript, call, text string, poll time.Duration) error {
	pane, err := a.pane(ctx, id)
	if err != nil {
		return err
	}
	screen, err := a.Run(ctx, "", "tmux", "capture-pane", "-p", "-t", pane)
	if err != nil {
		return err
	}
	_, options, ok := parsePermission(screen)
	if !ok {
		return errors.New("the permission prompt is not on the laptop's screen")
	}
	key, own := "Escape", true
	for i, o := range options {
		if o == text {
			own = false
			if !refusal(o) {
				key = strconv.Itoa(i + 1)
			}
		}
	}
	if _, err := a.Run(ctx, "", "tmux", "send-keys", "-t", pane, key); err != nil {
		return err
	}
	for {
		done, refused := Outcome(t, call)
		if done && own && !refused {
			return ErrAnswered
		}
		if done && own {
			_, err := a.Deliver(ctx, id, t, text, 0, poll)
			return err
		}
		if !own {
			if c := pendingCall(t); done || c == nil || c.ID != call {
				return nil
			}
			// An allowed call may run for long before its result is
			// written; the prompt leaving the screen is the answer landing.
			if screen, err := a.Run(ctx, "", "tmux", "capture-pane", "-p", "-t", pane); err == nil {
				if _, _, open := parsePermission(screen); !open {
					return nil
				}
			}
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the permission prompt did not close: %w", ctx.Err())
		case <-time.After(poll):
		}
	}
}
