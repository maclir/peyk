package laptop

import (
	"bytes"
	"context"
	"errors"
	"fmt"
	"strings"
	"time"

	"github.com/maclir/peyk/internal/session"
)

// ErrAnswered means the dialog was answered at the terminal first.
var ErrAnswered = errors.New("the question was already answered on the laptop")

// dialogHint is the key hint Claude Code prints under an open dialog. Newer
// versions print it in lower case, so dialogOnScreen ignores case; paneReady
// does not, because Antigravity's lower-case footer sits under a live input.
const dialogHint = "Esc to cancel"

// Answer gives a session's open question dialog the answer in text.
// Neither Claude Code's nor Antigravity's dialog can be filled in from outside,
// so Answer dismisses it with Esc, which ends the question waiting for the
// user, then sends text as a prompt. The terminal can answer up to the moment
// Esc is pressed.
func (a Aoe) Answer(ctx context.Context, id string, t session.Transcript, question, text string, poll time.Duration) error {
	q := PendingQuestion(t)
	if q == nil {
		if c := pendingCall(t); c != nil && c.ID == question {
			return a.answerPermission(ctx, id, t, question, text, poll)
		}
	}
	if q == nil || q.ID != question {
		return ErrAnswered
	}
	pane, err := a.pane(ctx, id)
	if err != nil {
		return err
	}
	screen, err := a.Run(ctx, "", "tmux", "capture-pane", "-p", "-t", pane)
	if err != nil {
		return err
	}
	// Esc anywhere but the dialog would interrupt the agent's turn instead.
	if !dialogOnScreen(t, screen, q) {
		return errors.New("the question dialog is not on the laptop's screen")
	}
	if _, err := a.Run(ctx, "", "tmux", "send-keys", "-t", pane, "Escape"); err != nil {
		return err
	}
	for {
		done, refused := Outcome(t, question)
		if done && !refused {
			return ErrAnswered
		}
		if done {
			_, err := a.Deliver(ctx, id, t, text, 0, poll)
			return err
		}
		select {
		case <-ctx.Done():
			return fmt.Errorf("the dialog did not close: %w", ctx.Err())
		case <-time.After(poll):
		}
	}
}

func dialogOnScreen(t session.Transcript, screen []byte, q *session.Question) bool {
	if t.Tool != session.Antigravity {
		return bytes.Contains(bytes.ToLower(screen), bytes.ToLower([]byte(dialogHint)))
	}
	return antigravityDialogOnScreen(screen, q)
}

func antigravityDialogOnScreen(screen []byte, q *session.Question) bool {
	if antigravityPaneRunning(screen) {
		return false
	}
	if idle, _ := antigravityPaneIdle(screen); idle {
		return false
	}
	lower := strings.ToLower(string(screen))
	for _, hint := range []string{"esc to cancel", "esc cancel", "esc to dismiss", "esc dismiss"} {
		if strings.Contains(lower, hint) {
			return true
		}
	}
	if q == nil {
		return false
	}
	collapsed := strings.Join(strings.Fields(string(screen)), " ")
	for _, item := range q.Items {
		needle := strings.Join(strings.Fields(item.Question), " ")
		if needle == "" {
			continue
		}
		if strings.Contains(collapsed, needle) {
			return true
		}
		if r := []rune(needle); len(r) > 32 && strings.Contains(collapsed, string(r[:32])) {
			return true
		}
	}
	return false
}

// pane finds the tmux session aoe runs a session in. aoe names it
// aoe_<title>_<first 8 characters of the id>.
func (a Aoe) pane(ctx context.Context, id string) (string, error) {
	out, err := a.Run(ctx, "", "tmux", "list-sessions", "-F", "#{session_name}")
	if err != nil {
		return "", err
	}
	short := id
	if len(short) > 8 {
		short = short[:8]
	}
	for _, name := range strings.Split(strings.TrimSpace(string(out)), "\n") {
		if strings.HasPrefix(name, "aoe_") && strings.HasSuffix(name, "_"+short) {
			return name, nil
		}
	}
	return "", fmt.Errorf("no tmux session for %s", id)
}
