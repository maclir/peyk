package laptop

import (
	"context"
	"errors"
	"slices"
	"testing"
)

func TestCLIVersionIsTheFirstWordOfVersion(t *testing.T) {
	for out, want := range map[string]string{"2.1.357 (Claude Code)\n": "2.1.357", "1.6.3\n": "1.6.3"} {
		c := CLI{Path: "tool", Run: func(_ context.Context, _, name string, args ...string) ([]byte, error) {
			if name != "tool" || !slices.Equal(args, []string{"--version"}) {
				t.Fatalf("ran %s %v", name, args)
			}
			return []byte(out), nil
		}}
		if got, err := c.Version(context.Background()); err != nil || got != want {
			t.Fatalf("Version() = %q, %v; want %q", got, err, want)
		}
	}
}

func TestCLIVersionFailsOnEmptyOutput(t *testing.T) {
	c := CLI{Path: "tool", Run: func(context.Context, string, string, ...string) ([]byte, error) { return []byte("\n"), nil }}
	if _, err := c.Version(context.Background()); err == nil {
		t.Fatal("want an error")
	}
}

func TestCLIUpdateRunsUpdate(t *testing.T) {
	var ran []string
	c := CLI{Path: "agy", Run: func(_ context.Context, _, name string, args ...string) ([]byte, error) {
		ran = append([]string{name}, args...)
		return nil, errors.New("offline")
	}}
	if err := c.Update(context.Background()); err == nil || !slices.Equal(ran, []string{"agy", "update"}) {
		t.Fatalf("Update() = %v after running %v", err, ran)
	}
}
