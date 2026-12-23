package laptop

import (
	"context"
	"errors"
	"fmt"
	"regexp"
	"strings"
	"time"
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
}

const (
	signInMethodPrompt = "Select login method"
	signInCodePrompt   = "paste the authorization code"
	googleAuthURL      = "https://accounts.google.com/"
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

// Finish types code into the waiting sign-in screen and waits for agy to
// leave it, then closes agy. Whether the sign-in took is for agy models to say.
func (s AntigravitySignIn) Finish(ctx context.Context, code string) error {
	code = strings.TrimSpace(code)
	if !authCode.MatchString(code) {
		return errors.New("that does not look like an authorization code")
	}
	screen, err := s.screen(ctx)
	if err != nil || !strings.Contains(screen, signInCodePrompt) {
		return errors.New("no Antigravity sign-in is waiting on the laptop; start it again")
	}
	defer s.stop()
	if _, err := s.Run(ctx, "", "tmux", "send-keys", "-t", s.Session, "-l", code); err != nil {
		return err
	}
	if _, err := s.Run(ctx, "", "tmux", "send-keys", "-t", s.Session, "Enter"); err != nil {
		return err
	}
	if _, err := s.waitFor(ctx, func(screen string) bool { return !strings.Contains(screen, signInCodePrompt) }); err != nil {
		return fmt.Errorf("agy did not accept the code: %w", err)
	}
	return nil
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
