package laptop

import (
	"context"
	"strings"
	"testing"
	"time"

	"github.com/maclir/peyk/internal/session"
)

// fakeAgyLogin plays agy's sign-in screen in a tmux session.
type fakeAgyLogin struct {
	screen string
	typed  []string
	killed int
	// plans is whether agy asks for a plan after the code.
	plans bool
}

const (
	methodScreen = " Welcome to the Antigravity CLI. You are currently not signed in.\n Select login method:\n > 1. Continue with Google\n"
	planScreen   = "     ▄▀▀▄\n Choose a plan for this account:\n > 1. Free\n   2. Google AI Pro\n   ↑/↓ Navigate · enter Select\n"
	planLow      = "     ▄▀▀▄\n Choose a plan for this account:\n   1. Free\n > 2. Google AI Pro\n   ↑/↓ Navigate · enter Select\n"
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
		case keys == "Enter" && f.screen == codeScreen && f.plans:
			f.screen = planScreen
		case keys == "Enter" && f.screen == codeScreen, keys == "Enter" && f.screen == planLow:
			f.screen = " > Ask anything\n"
		case keys == "Down" && f.screen == planScreen:
			f.screen = planLow
		}
	}
	return nil, nil
}

func signIn(f *fakeAgyLogin) AntigravitySignIn {
	return AntigravitySignIn{Run: f.run, Agy: "/bin/agy", Session: "peyk-signin", Poll: time.Millisecond, Settle: 20 * time.Millisecond}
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
	if menu, err := signIn(f).Finish(ctx, " 4/0AbCdEf_gh-IJ.kl \n"); err != nil || menu != nil {
		t.Fatalf("menu %+v, err %v", menu, err)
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
	if _, err := signIn(f).Finish(ctx, "4/0AbCdEfGhIjKl"); err == nil {
		t.Fatal("typed a code with no sign-in waiting")
	}
	if _, err := signIn(f).Start(ctx); err != nil {
		t.Fatal(err)
	}
	if _, err := signIn(f).Finish(ctx, "4/0Ab C-c\x1b"); err == nil {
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

func TestAntigravitySignInHandsAPlanMenuToThePhoneAndPicksTheChoice(t *testing.T) {
	f := &fakeAgyLogin{plans: true}
	ctx := context.Background()
	if _, err := signIn(f).Start(ctx); err != nil {
		t.Fatal(err)
	}
	menu, err := signIn(f).Finish(ctx, "4/0AbCdEfGhIjKl")
	if err != nil {
		t.Fatal(err)
	}
	want := session.SignInMenu{Prompt: "Choose a plan for this account:", Choices: []string{"Free", "Google AI Pro"}}
	if menu == nil || menu.Prompt != want.Prompt || strings.Join(menu.Choices, "|") != "Free|Google AI Pro" || menu.Selected != 0 {
		t.Fatalf("menu = %+v, want %+v", menu, want)
	}
	if f.killed != 1 {
		t.Fatal("closed agy while it waits on the menu")
	}
	if _, err := signIn(f).Choose(ctx, 3); err == nil {
		t.Fatal("chose past the menu")
	}
	if menu, err := signIn(f).Choose(ctx, 2); err != nil || menu != nil {
		t.Fatalf("menu %+v, err %v", menu, err)
	}
	if got := strings.Join(f.typed, "|"); got != "Enter|-l 4/0AbCdEfGhIjKl|Enter|Down|Enter" {
		t.Fatalf("typed %q", got)
	}
	if f.killed != 2 {
		t.Fatalf("killed %d times, want agy closed once the menu is answered", f.killed)
	}
}
