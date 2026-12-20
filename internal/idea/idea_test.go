package idea

import (
	"reflect"
	"strings"
	"testing"
)

func TestPromptAsksForTheLensesAndListsKnownIdeas(t *testing.T) {
	got, err := Prompt("Look across the whole repository.", Ask{Lenses: []string{"reuse", "experience"}, Max: 5}, []Idea{
		{Title: "Two date formatters", Status: Open},
		{Title: "Three confirm patterns", Status: Dismissed, Note: "confirm() is fine for unpair"},
		{Title: "Pair link expiry", Status: Dismissed},
	})
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"Look across the whole repository.\n\nThis is an ideation task, not a code change.",
		"find at most 5 improvements",
		"- Reuse (reuse): ",
		"- One experience (experience): ",
		"Do not edit, test or commit anything.",
		"- Two date formatters\n",
		"- Three confirm patterns (dismissed: confirm() is fine for unpair)\n",
		"- Pair link expiry (dismissed)\n",
		"```peyk-ideas\n[{\"lens\": \"reuse\"",
		"\"value\": \"1-2 plain sentences",
		"no steps or design; the worker investigates and chooses the approach",
		"lens is one of: reuse, experience.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt lacks %q:\n%s", want, got)
		}
	}
	if strings.Contains(got, "Security") {
		t.Errorf("prompt names a lens it was not asked for:\n%s", got)
	}
}

func TestPromptRefusesWhatThePhoneCannotAsk(t *testing.T) {
	for name, ask := range map[string]Ask{
		"no lens":       {Max: 5},
		"unknown lens":  {Lenses: []string{"vibes"}, Max: 5},
		"unknown limit": {Lenses: []string{"reuse"}, Max: 7},
	} {
		if _, err := Prompt("x", ask, nil); err == nil {
			t.Errorf("%s: no error", name)
		}
	}
}

func TestPromptListsOnlyTheNewestKnownIdeas(t *testing.T) {
	var known []Idea
	for i := range maxKnown + 5 {
		known = append(known, Idea{Title: "idea " + strings.Repeat("x", i), Status: Open})
	}
	got, _ := Prompt("x", Ask{Lenses: []string{"reuse"}, Max: 3}, known)
	if strings.Contains(got, "- idea \n") || !strings.Contains(got, "- "+known[len(known)-1].Title+"\n") {
		t.Fatal("prompt did not keep the newest known ideas")
	}
}

func TestSplitTakesTheIdeasBlockOutOfTheReply(t *testing.T) {
	reply := "Found two.\n\n```peyk-ideas\n[{\"lens\":\"reuse\",\"title\":\"Two formatters\",\"value\":\"Dates stay consistent everywhere.\",\"why\":\"w\",\"refs\":[\"a.js:1\"],\"task\":\"Merge them\"}]\n```"
	rest, drafts := Split(reply)
	if rest != "Found two." {
		t.Errorf("rest = %q", rest)
	}
	want := []Draft{{Lens: "reuse", Title: "Two formatters", Value: "Dates stay consistent everywhere.", Why: "w", Refs: []string{"a.js:1"}, Task: "Merge them"}}
	if !reflect.DeepEqual(drafts, want) {
		t.Errorf("drafts = %+v", drafts)
	}
}

func TestSplitKeepsTextAfterTheBlock(t *testing.T) {
	rest, drafts := Split("Before\n```peyk-ideas\n[]\n```\nAfter")
	if rest != "Before\n\nAfter" || drafts == nil || len(drafts) != 0 {
		t.Fatalf("rest = %q, drafts = %v", rest, drafts)
	}
}

func TestSplitLeavesAReplyWithoutAReadableBlockWhole(t *testing.T) {
	for _, reply := range []string{
		"No ideas here.",
		"```peyk-ideas\n[{broken\n```",
		"```peyk-ideas\n[]",
	} {
		rest, drafts := Split(reply)
		if rest != reply || drafts != nil {
			t.Errorf("Split(%q) = %q, %v", reply, rest, drafts)
		}
	}
}

func TestAcceptKeepsWhatWasAskedForWithinTheLimit(t *testing.T) {
	ask := Ask{Lenses: []string{"reuse", "security"}, Max: 3}
	drafts := []Draft{
		{Lens: "reuse", Title: "  Two\nformatters ", Value: "  Consistent\ndates  everywhere. ", Task: "Merge them", Refs: []string{"a.js:1", " "}},
		{Lens: "tests", Title: "Not asked for", Task: "x"},
		{Lens: "reuse", Title: "No task"},
		{Lens: "security", Title: "already KNOWN", Task: "x"},
		{Lens: "security", Title: "two formatters", Task: "a copy of the first"},
		{Lens: "security", Title: "Pair link", Task: "Expire it"},
		{Lens: "reuse", Title: "Third", Task: "x"},
		{Lens: "reuse", Title: "Over the limit", Task: "x"},
	}
	got := Accept(drafts, ask, []Idea{{Title: "Already known"}})
	var titles []string
	for _, i := range got {
		titles = append(titles, i.Title)
		if i.Status != Open {
			t.Errorf("%q is %q", i.Title, i.Status)
		}
	}
	if want := []string{"Two formatters", "Pair link", "Third"}; !reflect.DeepEqual(titles, want) {
		t.Fatalf("titles = %q, want %q", titles, want)
	}
	if !reflect.DeepEqual(got[0].Refs, []string{"a.js:1"}) || got[0].Prompt != "Merge them" || got[0].Value != "Consistent dates everywhere." {
		t.Fatalf("first = %+v", got[0])
	}
}

func TestAcceptClipsLongFields(t *testing.T) {
	long := strings.Repeat("é", maxTitle+10)
	longVal := strings.Repeat("v", maxValue+10)
	got := Accept([]Draft{{Lens: "reuse", Title: long, Value: longVal, Task: "x"}}, Ask{Lenses: []string{"reuse"}, Max: 3}, nil)
	if n := len([]rune(got[0].Title)); n != maxTitle {
		t.Fatalf("title has %d runes", n)
	}
	if n := len([]rune(got[0].Value)); n != maxValue {
		t.Fatalf("value has %d runes", n)
	}
	if got[0].LensName != "Reuse" {
		t.Fatalf("lens_name = %q, want Reuse", got[0].LensName)
	}
}

func TestParseLensesReadsHeadingsSlugsAndBounds(t *testing.T) {
	raw := strings.Join([]string{
		"# Ignored title",
		"Intro text ignored.",
		"",
		"## Invariants",
		"Violations of AGENTS.md invariants.",
		"Second line of ask.",
		"",
		"## Phone ergonomics {#mobile-ux}",
		"Tight touch targets.",
		"",
		"## Empty ask",
		"",
		"## Invariants",
		"Duplicate slug ignored.",
		"",
		"## !!!",
		"No slug characters.",
	}, "\r\n")
	got := ParseLenses(raw)
	want := []Lens{
		{ID: "p:invariants", Name: "Invariants", Ask: "Violations of AGENTS.md invariants.\nSecond line of ask."},
		{ID: "p:mobile-ux", Name: "Phone ergonomics", Ask: "Tight touch targets."},
	}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("ParseLenses = %+v, want %+v", got, want)
	}
	summary, ids := ProjectLensSummary(got)
	wantSummary := []ProjectLens{{ID: "p:invariants", Name: "Invariants"}, {ID: "p:mobile-ux", Name: "Phone ergonomics"}}
	if !reflect.DeepEqual(summary, wantSummary) || !reflect.DeepEqual(ids, []string{"p:invariants", "p:mobile-ux"}) {
		t.Fatalf("summary = %+v, ids = %v", summary, ids)
	}
	if s, i := ProjectLensSummary(nil); s != nil || i != nil {
		t.Fatalf("empty summary = %v, %v", s, i)
	}

	var many strings.Builder
	for i := range MaxProjectLenses + 4 {
		many.WriteString("## Lens ")
		many.WriteString(strings.Repeat("a", i+1))
		many.WriteString("\nBody.\n")
	}
	if capped := ParseLenses(many.String()); len(capped) != MaxProjectLenses {
		t.Fatalf("len = %d, want %d", len(capped), MaxProjectLenses)
	}
}

func TestPromptAndAcceptSupportProjectLensesAndSaveLensName(t *testing.T) {
	extra := []Lens{{ID: "p:invariants", Name: "Invariants", Ask: "Check AGENTS.md invariants"}}
	ask := Ask{Lenses: []string{"p:invariants", "reuse"}, Max: 3}
	got, err := Prompt("Look across the whole repository.", ask, nil, extra...)
	if err != nil {
		t.Fatal(err)
	}
	for _, want := range []string{
		"- Invariants (p:invariants): Check AGENTS.md invariants\n",
		"- Reuse (reuse): ",
		"lens is one of: p:invariants, reuse.",
	} {
		if !strings.Contains(got, want) {
			t.Errorf("prompt lacks %q:\n%s", want, got)
		}
	}
	if _, err := Prompt("x", Ask{Lenses: []string{"p:missing"}, Max: 3}, nil, extra...); err == nil {
		t.Fatal("expected error for undefined project lens")
	}
	accepted := Accept([]Draft{
		{Lens: "p:invariants", Title: "Ticker fallback", Task: "Remove ticker"},
		{Lens: "reuse", Title: "Shared helper", Task: "Merge helpers"},
	}, ask, nil, extra...)
	if len(accepted) != 2 || accepted[0].LensName != "Invariants" || accepted[1].LensName != "Reuse" {
		t.Fatalf("accepted = %+v", accepted)
	}
}

func TestDiscussPromptIncludesIdeaAndNote(t *testing.T) {
	i := Idea{
		Lens:     "reuse",
		LensName: "Reuse",
		Title:    "Two date formatters",
		Value:    "Keeps timestamps consistent across screens.",
		Why:      "Two helpers drift in formatting.",
		Refs:     []string{"board.js:67", "app.js:430"},
		Commit:   "c368a11",
		Prompt:   "Merge the two date formatters.",
	}
	withNote := DiscussPrompt(i, "Does this affect offline mode?")
	for _, want := range []string{
		"do not edit, test, or commit anything",
		"Title: Two date formatters",
		"Lens: Reuse (reuse)",
		"Value: Keeps timestamps consistent across screens.",
		"Refs: board.js:67, app.js:430",
		"Commit: c368a11",
		"Task: Merge the two date formatters.",
		"Does this affect offline mode?",
		"```peyk-ideas",
	} {
		if !strings.Contains(withNote, want) {
			t.Errorf("DiscussPrompt(with note) lacks %q:\n%s", want, withNote)
		}
	}
	noNote := DiscussPrompt(i, "   ")
	if !strings.Contains(noNote, "Briefly explain this idea, its trade-offs") {
		t.Errorf("DiscussPrompt(empty note) lacks default prompt:\n%s", noNote)
	}
}

func TestApplyDraftMergesUpdatedFieldsAndKeepsLens(t *testing.T) {
	cur := Idea{
		Project:  "knip",
		Lens:     "reuse",
		LensName: "Reuse",
		Title:    "Two date formatters",
		Value:    "Old value.",
		Why:      "Old why.",
		Refs:     []string{"a.js:1"},
		Prompt:   "Old task.",
		Status:   Open,
	}
	if _, ok := ApplyDraft(cur, nil); ok {
		t.Fatal("empty drafts should not apply")
	}
	if _, ok := ApplyDraft(cur, []Draft{{}}); ok {
		t.Fatal("blank draft should not apply")
	}
	got, ok := ApplyDraft(cur, []Draft{{
		Lens:  "security",
		Title: "  One shared\nformatter  ",
		Value: "  Keeps dates identical.\n",
		Refs:  []string{"board.js:10", "  "},
		Task:  "Unify on board.js helper.",
	}})
	if !ok {
		t.Fatal("expected draft to apply")
	}
	if got.Lens != "reuse" || got.LensName != "Reuse" {
		t.Fatalf("lens changed: %+v", got)
	}
	if got.Title != "One shared formatter" || got.Value != "Keeps dates identical." || got.Why != "Old why." || got.Prompt != "Unify on board.js helper." || !reflect.DeepEqual(got.Refs, []string{"board.js:10"}) {
		t.Fatalf("updated = %+v", got)
	}
}
