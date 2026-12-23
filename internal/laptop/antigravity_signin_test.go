package laptop

import (
	"context"
	"strings"
	"testing"
	"time"
)

// fakeAgyLogin plays agy's sign-in screen in a tmux session.
type fakeAgyLogin struct {
	screen string
	typed  []string
	killed int
}

const (
	methodScreen = " Welcome to the Antigravity CLI. You are currently not signed in.\n Select login method:\n > 1. Continue with Google\n"
	codeScreen   = " Your browser should open automatically. If not:\nhttps://accounts.google.com/o/oauth2/auth?client_id=x&state=y\n If you aren't automatically redirected, paste the authorization code below:\n authorization code...\n"
)

func (f *fakeAgyLogin) run(_ context.Context, _ string, name string, args ...string) ([]byte, error) {
	if name != "tmux" {
		panic(name)
	}
	switch args[0] {
	case "kill-session":
		f.killed++
		f.screen = ""
	case "new-session":
		f.screen = methodScreen
	case "capture-pane":
		return []byte(f.screen), nil
	case "send-keys":
		keys := strings.Join(args[3:], " ")
		f.typed = append(f.typed, keys)
		switch {
		case keys == "Enter" && f.screen == methodScreen:
			f.screen = codeScreen
		case keys == "Enter" && f.screen == codeScreen:
			f.screen = " Signed in.\n"
		}
	}
	return nil, nil
}

func signIn(f *fakeAgyLogin) AntigravitySignIn {
	return AntigravitySignIn{Run: f.run, Agy: "/bin/agy", Session: "peyk-signin", Poll: time.Millisecond}
}

func TestAntigravitySignInPicksGoogleAndTypesTheCodeFromThePhone(t *testing.T) {
	f := &fakeAgyLogin{}
	ctx := context.Background()
	url, err := signIn(f).Start(ctx)
	if err != nil {
		t.Fatal(err)
	}
	if url != "https://accounts.google.com/o/oauth2/auth?client_id=x&state=y" {
		t.Fatalf("url = %q", url)
	}
	if err := signIn(f).Finish(ctx, " 4/0AbCdEf_gh-IJ.kl \n"); err != nil {
		t.Fatal(err)
	}
	if want := []string{"Enter", "-l 4/0AbCdEf_gh-IJ.kl", "Enter"}; strings.Join(f.typed, "|") != strings.Join(want, "|") {
		t.Fatalf("typed %q, want %q", f.typed, want)
	}
	if f.killed != 2 {
		t.Fatalf("killed %d times, want before starting and after finishing", f.killed)
	}
}

func TestAntigravitySignInRefusesKeysAndCodesWithNothingWaiting(t *testing.T) {
	f := &fakeAgyLogin{}
	ctx := context.Background()
	if err := signIn(f).Finish(ctx, "4/0AbCdEfGhIjKl"); err == nil {
		t.Fatal("typed a code with no sign-in waiting")
	}
	if _, err := signIn(f).Start(ctx); err != nil {
		t.Fatal(err)
	}
	if err := signIn(f).Finish(ctx, "4/0Ab C-c\x1b"); err == nil {
		t.Fatal("typed something that is not a code")
	}
	if len(f.typed) != 1 {
		t.Fatalf("typed %q", f.typed)
	}
}

func TestAntigravitySignInGivesUpWhenAgyIsAlreadySignedIn(t *testing.T) {
	f := &fakeAgyLogin{}
	s := signIn(f)
	s.Run = func(ctx context.Context, dir, name string, args ...string) ([]byte, error) {
		out, err := f.run(ctx, dir, name, args...)
		if args[0] == "new-session" {
			f.screen = " > Ask anything\n"
		}
		return out, err
	}
	ctx, cancel := context.WithTimeout(context.Background(), 20*time.Millisecond)
	defer cancel()
	if _, err := s.Start(ctx); err == nil || !strings.Contains(err.Error(), "already signed in") {
		t.Fatalf("err = %v", err)
	}
	if f.killed != 2 {
		t.Fatalf("killed %d times, want the stuck screen closed", f.killed)
	}
}
