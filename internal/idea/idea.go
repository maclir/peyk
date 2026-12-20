// Package idea turns a task into an ideation run and reads the ideas the run
// reports back.
//
// The run reports its ideas in a fenced block at the end of its final reply,
// so they reach the laptop through the transcript it already reads: no
// command, socket or file that a sandboxed session might not be allowed to use.
package idea

import (
	"encoding/json"
	"errors"
	"fmt"
	"regexp"
	"slices"
	"strings"
	"time"
)

// Lens is one kind of improvement a run looks for. The instruction is fixed on
// the laptop, so the signed lens ids alone decide what is asked.
type Lens struct {
	ID   string
	Name string
	Ask  string
}

// ProjectLens is the public summary of a project-defined lens published to
// Firestore on projects/{name}. The Ask instruction stays on the laptop.
type ProjectLens struct {
	ID   string `firestore:"id" json:"id"`
	Name string `firestore:"name" json:"name"`
}

const (
	// ProjectLensPrefix namespaces repository-defined lens ids so they never
	// collide with built-in lenses and stay identifiable on filed ideas.
	ProjectLensPrefix = "p:"
	// MaxProjectLenses bounds how many bespoke lenses one repository may define.
	MaxProjectLenses = 12

	maxLensName = 40
	maxLensSlug = 32
	maxLensAsk  = 1200
)

var customSlugRe = regexp.MustCompile(`\s+\{#([a-zA-Z0-9-]+)\}\s*$`)

// ParseLenses parses a repository's .peyk/lenses.md file. Each "## Name"
// heading (with optional trailing "{#slug}") defines one lens; lines beneath
// it until the next "## " heading form its Ask instruction.
func ParseLenses(raw string) []Lens {
	lines := strings.Split(strings.ReplaceAll(raw, "\r\n", "\n"), "\n")
	var out []Lens
	seen := map[string]bool{}
	var curName, curSlug string
	var body []string
	active := false

	flush := func() {
		if !active {
			return
		}
		active = false
		ask := clip(strings.TrimSpace(strings.Join(body, "\n")), maxLensAsk)
		name := clip(oneLine(curName), maxLensName)
		if curSlug == "" || name == "" || ask == "" {
			return
		}
		id := ProjectLensPrefix + curSlug
		if seen[id] || len(out) >= MaxProjectLenses {
			return
		}
		seen[id] = true
		out = append(out, Lens{ID: id, Name: name, Ask: ask})
	}

	for _, line := range lines {
		if heading, ok := strings.CutPrefix(line, "## "); ok {
			flush()
			rawHeading := strings.TrimSpace(heading)
			custom := ""
			if m := customSlugRe.FindStringSubmatchIndex(rawHeading); m != nil {
				custom = slugify(rawHeading[m[2]:m[3]])
				rawHeading = strings.TrimSpace(rawHeading[:m[0]])
			}
			curName = rawHeading
			if custom != "" {
				curSlug = custom
			} else {
				curSlug = slugify(rawHeading)
			}
			body = nil
			active = true
			continue
		}
		if active {
			body = append(body, line)
		}
	}
	flush()
	return out
}

// ProjectLensSummary turns parsed repository lenses into the public list and
// flat id slice published on projects/{name}.
func ProjectLensSummary(lenses []Lens) ([]ProjectLens, []string) {
	if len(lenses) == 0 {
		return nil, nil
	}
	summary := make([]ProjectLens, len(lenses))
	ids := make([]string, len(lenses))
	for i, l := range lenses {
		summary[i] = ProjectLens{ID: l.ID, Name: l.Name}
		ids[i] = l.ID
	}
	return summary, ids
}

func slugify(s string) string {
	var b strings.Builder
	dash := false
	for _, r := range strings.ToLower(s) {
		if (r >= 'a' && r <= 'z') || (r >= '0' && r <= '9') {
			if dash && b.Len() > 0 {
				b.WriteByte('-')
			}
			dash = false
			b.WriteRune(r)
			if b.Len() >= maxLensSlug {
				break
			}
		} else {
			dash = true
		}
	}
	return strings.Trim(b.String(), "-")
}

var Lenses = []Lens{
	{"reuse", "Reuse", "the same logic, component or style written more than once that could live in one place"},
	{"experience", "One experience", "the same concept that looks, reads or behaves differently in different places, such as wording, layout, confirmations, empty states or gestures"},
	{"architecture", "Architecture", "boundaries, dependencies or data flow that make changes harder than they need to be"},
	{"security", "Security", "ways an attacker, a leaked credential or untrusted input could do harm"},
	{"features", "Features", "small features the existing code almost supports and a user would notice"},
	{"simplify", "Simplify", "dead code, needless indirection, or abstractions with one caller"},
	{"tests", "Tests", "behaviour no test covers, or tests that are slow or flaky"},
	{"performance", "Performance & cost", "work, reads, writes or startup time that could be avoided"},
	{"accessibility", "Accessibility", "controls, contrast, labels or focus that fail a screen reader, keyboard or small screen"},
	{"ui", "UI polish", "spacing, alignment, visual hierarchy or touch targets that look unfinished on a phone, and interactions or states that give no visual feedback: press states, loading indications, progress, success, empty, error and disabled"},
	{"show", "Show, don't tell", "labels, hints, notes, titles or messages that explain what a control, icon, layout or state could show; first propose removing the text and letting an icon, shape, colour, position or state carry the meaning, and only shorten text the UI cannot replace"},
	{"growth", "Growth & marketing", "ways to bring in and keep more users: what the landing page, link previews, titles and search snippets promise; invite, share and challenge loops; the path from a first visit to a first success; and whether arrivals are counted by source. Where the repository records ad campaigns, such as docs/ads, check what is live, not only what the files say: read each campaign's status, budget, spend, clicks, conversions and search terms read-only, and compare them with the site's own arrivals by source in production analytics, using the access the repository documents. Propose changes to wording, keywords, negatives, markets, budgets or landing pages that those numbers support. Change nothing in an ad account or in production; when live data cannot be read, name what was missing and base the idea on the records"},
}

func findLens(id string, extra []Lens) (Lens, bool) {
	for _, l := range extra {
		if l.ID == id {
			return l, true
		}
	}
	for _, l := range Lenses {
		if l.ID == id {
			return l, true
		}
	}
	return Lens{}, false
}

// Limits the phone offers for how many ideas one run reports.
var Limits = []int{3, 5, 10}

// Ask is what a task asks a run to look for.
type Ask struct {
	Lenses []string `firestore:"lenses" json:"lenses"`
	Max    int      `firestore:"max" json:"max"`
}

func (a Ask) check(extra []Lens) error {
	if len(a.Lenses) == 0 {
		return errors.New("ideation needs at least one lens")
	}
	for _, id := range a.Lenses {
		if _, ok := findLens(id, extra); !ok {
			return fmt.Errorf("no lens %q", id)
		}
	}
	if slices.Contains(Limits, a.Max) {
		return nil
	}
	return fmt.Errorf("ideation limit %d is not one of %v", a.Max, Limits)
}

func (a Ask) has(id string) bool { return slices.Contains(a.Lenses, id) }

// Idea statuses. An open idea waits on the phone; the phone dismisses it or
// adds it to the inbox. Neither is deleted, so a later run is told about them.
const (
	Open      = "open"
	Dismissed = "dismissed"
	Added     = "added"
)

// Idea is the Firestore document.
type Idea struct {
	Project string `firestore:"project"`
	// Task is the ideation task that found it.
	Task string `firestore:"task"`
	// Commit is HEAD when the ideation run finished, so a task created from
	// the idea later can name the commit it was based on.
	Commit string `firestore:"commit,omitempty"`
	// ConversationID is the transcript that produced this idea, so discussing
	// it right after ideation can reuse that conversation without clearing.
	ConversationID string `firestore:"conversation_id,omitempty"`
	Lens           string `firestore:"lens"`
	// LensName keeps the display label the idea was filed under so project
	// lenses stay readable if .peyk/lenses.md later renames or removes them.
	LensName string `firestore:"lens_name,omitempty"`
	Title    string `firestore:"title"`
	// Value is a concise plain-language blurb of the concrete benefit the idea
	// brings, shown first on the phone so the owner can decide at a glance.
	Value string   `firestore:"value,omitempty"`
	Why   string   `firestore:"why"`
	Refs  []string `firestore:"refs"`
	// Prompt is the task text the idea becomes in the inbox.
	Prompt    string    `firestore:"prompt"`
	Status    string    `firestore:"status"`
	CreatedAt time.Time `firestore:"created_at"`
	// Note is why the phone dismissed it, for later runs to respect.
	Note string `firestore:"note,omitempty"`
	// AddedTask is the inbox task the idea became.
	AddedTask string `firestore:"added_task,omitempty"`
	// Discussing is true while a worker conversation is actively reviewing or
	// refining this idea. Kept top-level so Firestore queries active
	// discussions with a single-field index.
	Discussing bool        `firestore:"discussing,omitempty"`
	Discussion *Discussion `firestore:"discussion,omitempty"`
}

// Discussion links an open idea to the worker conversation reviewing it.
type Discussion struct {
	SessionID      string `firestore:"session_id" json:"session_id"`
	ConversationID string `firestore:"conversation_id,omitempty" json:"conversation_id,omitempty"`
	// After and AppliedAt record the newest reply already applied (or present
	// when the discussion began), so an older reply never overwrites the idea.
	After     string    `firestore:"after,omitempty" json:"after,omitempty"`
	StartedAt time.Time `firestore:"started_at" json:"started_at"`
	AppliedAt time.Time `firestore:"applied_at,omitempty" json:"applied_at,omitempty"`
}

// Draft is one idea as a run reports it.
type Draft struct {
	Lens  string   `json:"lens"`
	Title string   `json:"title"`
	Value string   `json:"value"`
	Why   string   `json:"why"`
	Refs  []string `json:"refs"`
	Task  string   `json:"task"`
}

// Fence tags the block a run ends its reply with.
const Fence = "peyk-ideas"

// maxKnown bounds the earlier ideas a prompt lists, newest kept.
const maxKnown = 60

// Prompt turns a task's text into the instruction for an ideation run. known
// are the project's earlier ideas, which the run must not propose again.
// extra holds the project's own lenses from .peyk/lenses.md.
func Prompt(text string, ask Ask, known []Idea, extra ...Lens) (string, error) {
	if err := ask.check(extra); err != nil {
		return "", err
	}
	var b strings.Builder
	fmt.Fprintf(&b, "%s\n\nThis is an ideation task, not a code change. Read the repository and find at most %d improvements through these lenses:\n", text, ask.Max)
	for _, id := range ask.Lenses {
		l, _ := findLens(id, extra)
		fmt.Fprintf(&b, "- %s (%s): %s\n", l.Name, l.ID, l.Ask)
	}
	b.WriteString("\nGround every idea in code you read and cite its files and lines. Fewer strong ideas beat many weak ones; reporting fewer than the limit, or none, is fine. Do not edit, test or commit anything.\n")
	if len(known) > maxKnown {
		known = known[len(known)-maxKnown:]
	}
	if len(known) > 0 {
		b.WriteString("\nThese ideas were already reported. Do not report them again, and respect why any were dismissed:\n")
		for _, k := range known {
			switch {
			case k.Status == Dismissed && k.Note != "":
				fmt.Fprintf(&b, "- %s (dismissed: %s)\n", k.Title, k.Note)
			case k.Status == Dismissed:
				fmt.Fprintf(&b, "- %s (dismissed)\n", k.Title)
			default:
				fmt.Fprintf(&b, "- %s\n", k.Title)
			}
		}
	}
	fmt.Fprintf(&b, "\nEnd your final reply with one fenced code block tagged %s that holds a JSON array with one object per idea, and nothing after it:\n\n```%s\n", Fence, Fence)
	b.WriteString(draftShape(ask.Lenses[0]))
	b.WriteString("\n```\n\nlens is one of: " + strings.Join(ask.Lenses, ", ") + ".")
	return b.String(), nil
}

// draftShape is the one idea object a run reports. The task is a direction,
// not a plan: the run that writes it only read code, while the worker that
// gets it can run the code and choose a better approach. The idea's why and
// refs reach the worker alongside it as findings to verify.
func draftShape(lens string) string {
	return `[{"lens": "` + lens + `", "title": "Short line naming the improvement, scannable in seconds", "value": "1-2 plain sentences on the concrete benefit, no file paths or code", "why": "What is wrong, where, and why it matters", "refs": ["path/to/file.go:42"], "task": "The goal for a worker: the outcome wanted and how to tell it is done. Name real constraints, but no steps or design; the worker investigates and chooses the approach."}]`
}

// Split separates the ideas block from the rest of a reply. A reply without
// one, or with one that does not parse, is returned whole with no drafts, so
// the phone still shows what the run said.
func Split(reply string) (string, []Draft) {
	open := "```" + Fence
	i := strings.LastIndex(reply, open)
	if i < 0 {
		return reply, nil
	}
	block, after, ok := strings.Cut(reply[i+len(open):], "\n```")
	if !ok {
		return reply, nil
	}
	var drafts []Draft
	if err := json.Unmarshal([]byte(block), &drafts); err != nil {
		return reply, nil
	}
	parts := []string{}
	for _, p := range []string{reply[:i], after} {
		if p = strings.TrimSpace(p); p != "" {
			parts = append(parts, p)
		}
	}
	rest := strings.Join(parts, "\n\n")
	if drafts == nil {
		drafts = []Draft{}
	}
	return rest, drafts
}

// Field limits keep a document well inside Firestore's and the phone's means.
const (
	maxTitle = 200
	maxValue = 400
	maxWhy   = 4000
	maxTask  = 8000
	maxRefs  = 10
	maxRef   = 300
)

// Accept keeps the drafts a run may report for ask and turns them into
// ideas: a lens it was asked for, a title and a task, a title not already
// known, and no more than its limit. extra holds the project's own lenses so
// each filed idea records its display name.
func Accept(drafts []Draft, ask Ask, known []Idea, extra ...Lens) []Idea {
	seen := map[string]bool{}
	for _, k := range known {
		seen[key(k.Title)] = true
	}
	var out []Idea
	for _, d := range drafts {
		if len(out) == ask.Max {
			break
		}
		title, task := clip(oneLine(d.Title), maxTitle), clip(strings.TrimSpace(d.Task), maxTask)
		if !ask.has(d.Lens) || title == "" || task == "" || seen[key(title)] {
			continue
		}
		seen[key(title)] = true
		var refs []string
		for _, r := range d.Refs {
			if r = clip(oneLine(r), maxRef); r != "" && len(refs) < maxRefs {
				refs = append(refs, r)
			}
		}
		l, _ := findLens(d.Lens, extra)
		out = append(out, Idea{Lens: d.Lens, LensName: l.Name, Title: title, Value: clip(oneLine(d.Value), maxValue), Why: clip(strings.TrimSpace(d.Why), maxWhy), Refs: refs, Prompt: task, Status: Open})
	}
	return out
}

// DiscussPrompt builds the prompt that starts or steers a discussion about an
// open idea before it is added to the inbox.
func DiscussPrompt(i Idea, note string) string {
	var b strings.Builder
	b.WriteString("Let's discuss this improvement idea before deciding whether to add it to the inbox. This is a discussion only — do not edit, test, or commit anything.\n\n")
	fmt.Fprintf(&b, "Title: %s\n", i.Title)
	if name := i.LensName; name != "" {
		fmt.Fprintf(&b, "Lens: %s (%s)\n", name, i.Lens)
	} else if i.Lens != "" {
		fmt.Fprintf(&b, "Lens: %s\n", i.Lens)
	}
	if i.Value != "" {
		fmt.Fprintf(&b, "Value: %s\n", i.Value)
	}
	if i.Why != "" {
		fmt.Fprintf(&b, "Why: %s\n", i.Why)
	}
	if len(i.Refs) > 0 {
		fmt.Fprintf(&b, "Refs: %s\n", strings.Join(i.Refs, ", "))
	}
	if i.Commit != "" {
		fmt.Fprintf(&b, "Commit: %s\n", i.Commit)
	}
	if i.Prompt != "" {
		fmt.Fprintf(&b, "Task: %s\n", i.Prompt)
	}
	if q := strings.TrimSpace(note); q != "" {
		fmt.Fprintf(&b, "\n%s\n", q)
	} else {
		b.WriteString("\nBriefly explain this idea, its trade-offs, and any open questions so I can decide whether to refine it, add it to the inbox, or dismiss it.\n")
	}
	lens := i.Lens
	if lens == "" {
		lens = "features"
	}
	fmt.Fprintf(&b, "\nRead the current codebase as needed to answer accurately. Whenever feedback changes or refines the idea, end your reply with one fenced code block tagged %s holding a JSON array with the single updated idea object, and nothing after it:\n\n```%s\n", Fence, Fence)
	b.WriteString(draftShape(lens))
	b.WriteString("\n```\n\nIf you are only answering a question and the idea itself has not changed, omit the " + Fence + " block.")
	return b.String()
}

// ApplyDraft merges the first non-empty draft from a discussion reply into cur,
// keeping cur's lens and any fields the draft omitted.
func ApplyDraft(cur Idea, drafts []Draft) (Idea, bool) {
	if len(drafts) == 0 {
		return cur, false
	}
	d := drafts[0]
	title := clip(oneLine(d.Title), maxTitle)
	value := clip(oneLine(d.Value), maxValue)
	why := clip(strings.TrimSpace(d.Why), maxWhy)
	task := clip(strings.TrimSpace(d.Task), maxTask)
	if title == "" && value == "" && why == "" && task == "" && d.Refs == nil {
		return cur, false
	}
	out := cur
	if title != "" {
		out.Title = title
	}
	if value != "" {
		out.Value = value
	}
	if why != "" {
		out.Why = why
	}
	if task != "" {
		out.Prompt = task
	}
	if d.Refs != nil {
		refs := []string{}
		for _, r := range d.Refs {
			if r = clip(oneLine(r), maxRef); r != "" && len(refs) < maxRefs {
				refs = append(refs, r)
			}
		}
		out.Refs = refs
	}
	return out, true
}

func key(title string) string { return strings.ToLower(oneLine(title)) }

func oneLine(s string) string { return strings.Join(strings.Fields(s), " ") }

func clip(s string, max int) string {
	if r := []rune(s); len(r) > max {
		return string(r[:max])
	}
	return s
}
