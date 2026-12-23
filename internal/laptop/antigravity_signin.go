package laptop

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
	"unicode"

	"github.com/maclir/peyk/internal/session"
)

// AntigravitySignIn signs the Antigravity CLI in from the phone. agy has no
// non-interactive login: it shows a Google sign-in URL and waits for the
// authorization code Google shows after consent. Its screen is kept in a
// tmux session between the two steps, because the code is good only for the
// process that made the URL (PKCE), which also makes the code worthless to
// anyone who reads it on its way through Firestore.
type AntigravitySignIn struct {
	Run Runner
	Agy string
	// Session is the tmux session agy's sign-in screen runs in.
	Session string
	Poll    time.Duration
	// Settle is how long agy may take to ask something after an answer.
	Settle time.Duration
}

const (
	signInMethodPrompt = "Select login method"
	signInCodePrompt   = "paste the authorization code"
	googleAuthURL      = "https://accounts.google.com/"
	// menuHint is the key hint under agy's menus.
	menuHint = "enter Select"
)

// authCode is what Google's callback page shows: a few URL-safe characters
// with a slash, never spaces or control keys.
var authCode = regexp.MustCompile(`^[A-Za-z0-9/_.~-]{10,512}$`)

// Start launches agy's sign-in screen, picks Google, and returns the URL to
// open. A sign-in already waiting is replaced, since its URL may have expired.
func (s AntigravitySignIn) Start(ctx context.Context) (string, error) {
	_, _ = s.Run(ctx, "", "tmux", "kill-session", "-t", s.Session)
	// The pane is wide so the URL is not wrapped across lines.
	if _, err := s.Run(ctx, "", "tmux", "new-session", "-d", "-s", s.Session, "-x", "1000", "-y", "50", s.Agy); err != nil {
		return "", err
	}
	screen, err := s.waitFor(ctx, func(screen string) bool {
		return strings.Contains(screen, signInMethodPrompt) || strings.Contains(screen, googleAuthURL)
	})
	if err != nil {
		s.stop()
		return "", fmt.Errorf("agy did not offer to sign in; is it already signed in? %w", err)
	}
	if !strings.Contains(screen, googleAuthURL) {
		// The first method is Google.
		if _, err := s.Run(ctx, "", "tmux", "send-keys", "-t", s.Session, "Enter"); err != nil {
			s.stop()
			return "", err
		}
		if screen, err = s.waitFor(ctx, func(screen string) bool { return signInURL(screen) != "" }); err != nil {
			s.stop()
			return "", fmt.Errorf("agy did not show a sign-in URL: %w", err)
		}
	}
	return signInURL(screen), nil
}

// Finish types code into the waiting sign-in screen. agy may then ask for
// more, such as which plan to use: that menu is returned for the phone to
// answer with Choose, and agy keeps waiting on it. Otherwise agy is closed,
// and whether the sign-in took is for agy models to say.
func (s AntigravitySignIn) Finish(ctx context.Context, code string) (*session.SignInMenu, error) {
	code = strings.TrimSpace(code)
	if !authCode.MatchString(code) {
		return nil, errors.New("that does not look like an authorization code")
	}
	screen, err := s.screen(ctx)
	if err != nil || !strings.Contains(screen, signInCodePrompt) {
		return nil, errors.New("no Antigravity sign-in is waiting on the laptop; start it again")
	}
	if _, err := s.Run(ctx, "", "tmux", "send-keys", "-t", s.Session, "-l", code); err != nil {
		s.stop()
		return nil, err
	}
	return s.enter(ctx, func(screen string) bool { return !strings.Contains(screen, signInCodePrompt) })
}

// Choose picks choice, counted from 1, in the menu agy waits on.
func (s AntigravitySignIn) Choose(ctx context.Context, choice int) (*session.SignInMenu, error) {
	screen, err := s.screen(ctx)
	menu := signInMenu(screen)
	if err != nil || menu == nil {
		return nil, errors.New("no Antigravity sign-in question is waiting on the laptop; start it again")
	}
	if choice < 1 || choice > len(menu.Choices) {
		return nil, fmt.Errorf("choice %d is not in the menu", choice)
	}
	key, moves := "Down", choice-1-menu.Selected
	if moves < 0 {
		key, moves = "Up", -moves
	}
	for range moves {
		if _, err := s.Run(ctx, "", "tmux", "send-keys", "-t", s.Session, key); err != nil {
			s.stop()
			return nil, err
		}
	}
	return s.enter(ctx, func(screen string) bool { return !sameMenu(signInMenu(screen), menu) })
}

// enter presses Enter, waits for the screen to leave what it showed, and
// then for a menu agy asks next. A screen that shows none within Settle is
// the end of the sign-in, and agy is closed.
func (s AntigravitySignIn) enter(ctx context.Context, left func(string) bool) (*session.SignInMenu, error) {
	if _, err := s.Run(ctx, "", "tmux", "send-keys", "-t", s.Session, "Enter"); err != nil {
		s.stop()
		return nil, err
	}
	if _, err := s.waitFor(ctx, left); err != nil {
		s.stop()
		return nil, fmt.Errorf("agy did not take the answer: %w", err)
	}
	settle, cancel := context.WithTimeout(ctx, s.Settle)
	defer cancel()
	screen, err := s.waitFor(settle, func(screen string) bool { return signInMenu(screen) != nil })
	if err == nil {
		return signInMenu(screen), nil
	}
	s.stop()
	if ctx.Err() != nil {
		return nil, ctx.Err()
	}
	return nil, nil
}

func (s AntigravitySignIn) stop() {
	_, _ = s.Run(context.Background(), "", "tmux", "kill-session", "-t", s.Session)
}

func (s AntigravitySignIn) screen(ctx context.Context) (string, error) {
	out, err := s.Run(ctx, "", "tmux", "capture-pane", "-p", "-t", s.Session)
	return string(out), err
}

func (s AntigravitySignIn) waitFor(ctx context.Context, ok func(string) bool) (string, error) {
	for {
		screen, err := s.screen(ctx)
		if err != nil {
			return "", err
		}
		if ok(screen) {
			return screen, nil
		}
		select {
		case <-ctx.Done():
			return "", ctx.Err()
		case <-time.After(s.Poll):
		}
	}
}

func signInURL(screen string) string {
	for _, line := range strings.Split(screen, "\n") {
		if line = strings.TrimSpace(line); strings.HasPrefix(line, googleAuthURL) {
			return line
		}
	}
	return ""
}

var menuChoice = regexp.MustCompile(`^(>)?\s*\d+\.\s+(.+)$`)

// signInMenu reads the menu agy shows, if any: its numbered choices, the one
// selected, and the words above them.
func signInMenu(screen string) *session.SignInMenu {
	if !strings.Contains(screen, menuHint) {
		return nil
	}
	var prompt []string
	m := &session.SignInMenu{}
	for _, line := range strings.Split(screen, "\n") {
		line = strings.TrimSpace(line)
		if c := menuChoice.FindStringSubmatch(line); c != nil {
			if c[1] != "" {
				m.Selected = len(m.Choices)
			}
			m.Choices = append(m.Choices, strings.TrimSpace(c[2]))
		} else if len(m.Choices) == 0 && strings.IndexFunc(line, unicode.IsLetter) >= 0 {
			prompt = append(prompt, line)
		}
	}
	if len(m.Choices) == 0 {
		return nil
	}
	m.Prompt = strings.Join(prompt, " ")
	return m
}

func sameMenu(a, b *session.SignInMenu) bool {
	return a != nil && b != nil && a.Prompt == b.Prompt && slices.Equal(a.Choices, b.Choices)
}
