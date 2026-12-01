package laptop

import (
	"bufio"
	"bytes"
	"context"
	"encoding/json"
	"fmt"
	"io"
	"os"
	"path/filepath"
	"regexp"
	"strings"
	"time"

	"github.com/maclir/peyk/internal/session"
)

// AntigravityDir is where Antigravity CLI keeps its conversations: each in
// brain/<conversation id>, and the latest per working directory in
// cache/last_conversations.json.
func AntigravityDir() string {
	home, _ := os.UserHomeDir()
	return filepath.Join(home, ".gemini", "antigravity-cli")
}

// AntigravityTranscript locates a working directory's Antigravity
// conversation: id when aoe recorded one, else the latest the CLI started
// there.
func AntigravityTranscript(appDir, workdir, id string) session.Transcript {
	if id == "" {
		id = LatestAntigravityConversation(appDir, workdir)
	}
	return session.Transcript{Tool: session.Antigravity, AppDir: appDir, Workdir: workdir}.WithID(id)
}

// LatestAntigravityConversation is the conversation Antigravity CLI last
// started in workdir, or "" when it has started none.
func LatestAntigravityConversation(appDir, workdir string) string {
	if appDir == "" {
		return ""
	}
	b, err := os.ReadFile(filepath.Join(appDir, "cache", "last_conversations.json"))
	if err != nil {
		return ""
	}
	var latest map[string]string
	if json.Unmarshal(b, &latest) != nil {
		return ""
	}
	return latest[workdir]
}

// antigravityConversations returns the conversation directories present under
// appDir/brain.
func antigravityConversations(appDir string) map[string]bool {
	if appDir == "" {
		return nil
	}
	entries, err := os.ReadDir(filepath.Join(appDir, "brain"))
	if err != nil {
		return nil
	}
	seen := make(map[string]bool, len(entries))
	for _, e := range entries {
		if e.IsDir() && !strings.HasPrefix(e.Name(), ".") {
			seen[e.Name()] = true
		}
	}
	return seen
}

// newAntigravityConversation returns the newest conversation directory under
// appDir/brain that was not in before, preferring one with no transcript yet.
// Antigravity creates brain/<id> immediately on /clear and updates
// cache/last_conversations.json only once the conversation gets a prompt.
func newAntigravityConversation(appDir string, before map[string]bool, oldID string) string {
	if appDir == "" {
		return ""
	}
	brain := filepath.Join(appDir, "brain")
	entries, err := os.ReadDir(brain)
	if err != nil {
		return ""
	}
	var best string
	var bestEmpty bool
	var bestMod time.Time
	for _, e := range entries {
		name := e.Name()
		if !e.IsDir() || strings.HasPrefix(name, ".") || before[name] || name == oldID {
			continue
		}
		info, err := e.Info()
		if err != nil {
			continue
		}
		_, err = os.Stat(filepath.Join(brain, name, ".system_generated", "logs", "transcript.jsonl"))
		empty := os.IsNotExist(err)
		if best == "" || (empty && !bestEmpty) || (empty == bestEmpty && info.ModTime().After(bestMod)) {
			best, bestEmpty, bestMod = name, empty, info.ModTime()
		}
	}
	return best
}

// step is one line of an Antigravity transcript: a prompt, a reply, a tool
// call or its result. Each step's index is its id within the conversation.
type step struct {
	Index     json.Number `json:"step_index"`
	Source    string      `json:"source"`
	Type      string      `json:"type"`
	Status    string      `json:"status"`
	Model     string      `json:"model"`
	CreatedAt time.Time   `json:"created_at"`
	Content   string      `json:"content"`
	Thinking  string      `json:"thinking"`
	ToolCalls []struct {
		Name string                     `json:"name"`
		Args map[string]json.RawMessage `json:"args"`
	} `json:"tool_calls"`
	// Truncated names fields cut short in transcript.jsonl; the whole value
	// is in transcript_full.jsonl under the same step index.
	Truncated []string `json:"truncated_fields"`
}

func (s step) prompt() bool { return s.Source == "USER_EXPLICIT" && s.Type == "USER_INPUT" }
func (s step) reply() bool {
	return s.Source == "MODEL" && s.Type == "PLANNER_RESPONSE" && strings.TrimSpace(s.Content) != ""
}

// userRequest is what a person typed: Antigravity wraps a prompt in
// <USER_REQUEST> beside metadata it adds, such as the local time.
var userRequest = regexp.MustCompile(`(?s)<USER_REQUEST>\s*(.*?)\s*</USER_REQUEST>`)

func promptText(content string) string {
	if m := userRequest.FindStringSubmatch(content); m != nil {
		return m[1]
	}
	return strings.TrimSpace(content)
}

// modelChange is how a prompt records the model a person picked, in the
// name the CLI shows, such as "Gemini 3.8 Flash (High)".
var modelChange = regexp.MustCompile("changed setting `Model Selection` from .*? to (.+?)\\. ")

func antigravityTranscript(t session.Transcript) string {
	return filepath.Join(t.Dir, "transcript.jsonl")
}

var (
	agPlannerNeedle      = []byte("PLANNER_RESPONSE")
	agUserInputNeedle    = []byte("USER_INPUT")
	agRunCommandNeedle   = []byte("run_command")
	agScheduleNeedle     = []byte("schedule")
	agManageTaskNeedle   = []byte("manage_task")
	agTaskStartedNeedle  = []byte("background task with task id: ")
	agTaskFinishedNeedle = []byte("Task id ")
)

// antigravityExchangeLines is LastExchange for an Antigravity conversation. The
// model comes from the newest planner response or prompt model-selection
// record, even before the model writes its first reply or after the opening
// prompt scrolls past the tail window. Antigravity does not write
// transcript.jsonl until the first prompt, so an empty conversation with a
// brain directory reports a /clear prompt at that directory's modification
// time, matching Claude Code.
func antigravityExchangeLines(t session.Transcript, lines [][]byte) (reply, prompt *session.Message, model string) {
	for i := len(lines) - 1; i >= 0 && (reply == nil || prompt == nil || model == ""); i-- {
		if !bytes.Contains(lines[i], agPlannerNeedle) && !bytes.Contains(lines[i], agUserInputNeedle) {
			continue
		}
		var s step
		if json.Unmarshal(lines[i], &s) != nil {
			continue
		}
		switch {
		case s.Source == "MODEL" && s.Type == "PLANNER_RESPONSE":
			if model == "" && s.Model != "" {
				model = s.Model
			}
			if reply == nil && strings.TrimSpace(s.Content) != "" {
				text := s.Content
				if contains(s.Truncated, "content") {
					text = fullContent(t, s.Index.String(), text)
				}
				reply = &session.Message{ID: s.Index.String(), Text: strings.TrimSpace(text), At: s.CreatedAt}
			}
		case s.prompt():
			if prompt == nil {
				prompt = &session.Message{ID: s.Index.String(), Text: promptText(s.Content), At: s.CreatedAt}
			}
			if m := modelChange.FindStringSubmatch(s.Content); m != nil && model == "" {
				model = m[1]
			}
		}
	}
	if reply != nil {
		reply.Model = model
	}
	if reply == nil && prompt == nil && t.AppDir != "" {
		if info, err := os.Stat(filepath.Join(t.AppDir, "brain", t.ID)); err == nil && info.IsDir() {
			prompt = &session.Message{Text: session.ClearCommand, At: info.ModTime().UTC()}
		}
	}
	return reply, prompt, model
}

var (
	agTaskStarted  = regexp.MustCompile(`(?m)^Tool is running as a background task with task id: (\S+)`)
	agTaskFinished = regexp.MustCompile(`Task id "([^"]+)" (?:was )?(?:finished|failed|cancell?ed|killed|exited)`)
)

// antigravityBackgroundedLines reports whether an Antigravity conversation has
// a non-daemon background task that has not finished or been killed.
func antigravityBackgroundedLines(lines [][]byte) bool {
	running := map[string]bool{}
	var allDaemons bool
	for _, line := range lines {
		hasInterest := bytes.Contains(line, agRunCommandNeedle) ||
			bytes.Contains(line, agScheduleNeedle) ||
			(len(running) > 0 && (bytes.Contains(line, agManageTaskNeedle) || bytes.Contains(line, agTaskFinishedNeedle))) ||
			(!allDaemons && bytes.Contains(line, agTaskStartedNeedle)) ||
			(allDaemons && bytes.Contains(line, agPlannerNeedle))
		if !hasInterest {
			continue
		}
		var s step
		if json.Unmarshal(line, &s) != nil {
			continue
		}
		switch {
		case s.Source == "MODEL" && s.Type == "PLANNER_RESPONSE":
			var bgCalls, daemonCalls int
			for _, c := range s.ToolCalls {
				if c.Name == "run_command" || c.Name == "schedule" {
					bgCalls++
					if argBool(c.Args["IsDaemon"]) {
						daemonCalls++
					}
				}
				if c.Name == "manage_task" && argString(c.Args["Action"]) == "kill" {
					if id := argString(c.Args["TaskId"]); id != "" {
						delete(running, id)
					}
				}
			}
			allDaemons = bgCalls > 0 && bgCalls == daemonCalls
		case s.Source == "MODEL" && s.Type == "GENERIC" && s.Status == "RUNNING":
			if !allDaemons {
				if m := agTaskStarted.FindStringSubmatch(s.Content); m != nil {
					running[m[1]] = true
				}
			}
		case s.Source == "SYSTEM" && s.Type == "SYSTEM_MESSAGE":
			for _, m := range agTaskFinished.FindAllStringSubmatch(s.Content, -1) {
				delete(running, m[1])
			}
		}
	}
	return len(running) > 0
}

func argString(raw json.RawMessage) string {
	var s string
	if json.Unmarshal(raw, &s) != nil {
		return ""
	}
	var inner string
	if json.Unmarshal([]byte(s), &inner) == nil {
		return inner
	}
	return s
}

func argBool(raw json.RawMessage) bool {
	var b bool
	if json.Unmarshal(raw, &b) == nil {
		return b
	}
	return argString(raw) == "true"
}

// AntigravityHookState is the last lifecycle event recorded by `peyk hook`
// for one Antigravity conversation.
type AntigravityHookState struct {
	Status        string    `json:"status"`
	Event         string    `json:"event"`
	Reason        string    `json:"reason,omitempty"`
	LastUserInput string    `json:"last_user_input,omitempty"`
	At            time.Time `json:"at"`
}

// ParseAntigravityHook decodes an Antigravity lifecycle hook payload from r.
// Unknown events or missing/unsafe conversation ids return nil state without
// error so the hook never disrupts the agent loop.
func ParseAntigravityHook(r io.Reader, now time.Time) (string, *AntigravityHookState, error) {
	b, err := io.ReadAll(r)
	if err != nil {
		return "", nil, err
	}
	if len(bytes.TrimSpace(b)) == 0 {
		return "", nil, nil
	}
	var payload struct {
		ConversationID    string `json:"conversationId"`
		HookEventName     string `json:"hookEventName"`
		TerminationReason string `json:"terminationReason"`
		Error             string `json:"error"`
		LastUserInput     string `json:"lastUserInput"`
		ToolCall          struct {
			Name string `json:"name"`
		} `json:"toolCall"`
	}
	if err := json.Unmarshal(b, &payload); err != nil {
		return "", nil, nil
	}
	convID := strings.TrimSpace(payload.ConversationID)
	if convID == "" || filepath.Base(convID) != convID || convID == "." || convID == ".." {
		return "", nil, nil
	}
	var status string
	switch payload.HookEventName {
	case "SessionStart":
		status = "idle"
	case "PreInvocation", "PostToolUse":
		status = "running"
	case "PreToolUse":
		if payload.ToolCall.Name == "ask_question" {
			status = "waiting"
		} else {
			status = "running"
		}
	case "Stop":
		if payload.TerminationReason == "ERROR" || strings.TrimSpace(payload.Error) != "" {
			status = "error"
		} else {
			status = "idle"
		}
	default:
		return "", nil, nil
	}
	return convID, &AntigravityHookState{
		Status:        status,
		Event:         payload.HookEventName,
		Reason:        payload.TerminationReason,
		LastUserInput: payload.LastUserInput,
		At:            now.UTC(),
	}, nil
}

// SaveAntigravityHook writes state for convID under dir unless the stored
// status, event, reason, and prompt are unchanged. Skipping unchanged writes
// avoids pinging a full refresh on repeated PreInvocation calls within one turn.
func SaveAntigravityHook(dir, convID string, state AntigravityHookState) (bool, error) {
	if dir == "" || convID == "" || filepath.Base(convID) != convID || convID == "." || convID == ".." {
		return false, nil
	}
	path := filepath.Join(dir, convID+".json")
	if old, ok := LoadAntigravityHook(dir, convID); ok &&
		old.Status == state.Status &&
		old.Event == state.Event &&
		old.Reason == state.Reason &&
		old.LastUserInput == state.LastUserInput {
		return false, nil
	}
	b, err := json.Marshal(state)
	if err != nil {
		return false, err
	}
	if err := os.MkdirAll(dir, 0o700); err != nil {
		return false, err
	}
	tmp, err := os.CreateTemp(dir, ".hook-*")
	if err != nil {
		return false, err
	}
	defer os.Remove(tmp.Name())
	if _, err := tmp.Write(b); err != nil {
		tmp.Close()
		return false, err
	}
	if err := tmp.Close(); err != nil {
		return false, err
	}
	if err := os.Rename(tmp.Name(), path); err != nil {
		return false, err
	}
	return true, nil
}

// LoadAntigravityHook returns the last hook state saved for convID, if any.
func LoadAntigravityHook(dir, convID string) (*AntigravityHookState, bool) {
	if dir == "" || convID == "" || filepath.Base(convID) != convID || convID == "." || convID == ".." {
		return nil, false
	}
	b, err := os.ReadFile(filepath.Join(dir, convID+".json"))
	if err != nil {
		return nil, false
	}
	var state AntigravityHookState
	if json.Unmarshal(b, &state) != nil || state.Status == "" {
		return nil, false
	}
	return &state, true
}

// antigravityStepStatusLines derives an Antigravity session's status from the
// last step of its transcript: "idle" once it has replied without calling a
// tool (or before any step is recorded), "waiting" while a tool call has no
// result yet, and "running" while the model is working after a prompt, tool
// result, or system message. toolCall is true when waiting on a non-question
// tool call that may still be running rather than awaiting approval, and
// lastAt is the last step's timestamp.
func antigravityStepStatusLines(lines [][]byte) (status string, toolCall bool, lastAt time.Time) {
	for i := len(lines) - 1; i >= 0; i-- {
		var s step
		if json.Unmarshal(lines[i], &s) != nil {
			continue
		}
		if s.reply() && len(s.ToolCalls) == 0 {
			return "idle", false, s.CreatedAt
		}
		if len(s.ToolCalls) > 0 {
			for _, c := range s.ToolCalls {
				if c.Name == "ask_question" {
					return "waiting", false, s.CreatedAt
				}
			}
			return "waiting", true, s.CreatedAt
		}
		return "running", false, s.CreatedAt
	}
	return "idle", false, time.Time{}
}

// antigravityPendingQuestionLines returns the open ask_question dialog when the
// transcript's last step is an unanswered ask_question call. When tool_calls was
// clipped in transcript.jsonl, it reads the unclipped step from transcript_full.jsonl.
func antigravityPendingQuestionLines(t session.Transcript, lines [][]byte) *session.Question {
	for i := len(lines) - 1; i >= 0; i-- {
		var s step
		if json.Unmarshal(lines[i], &s) != nil {
			continue
		}
		if s.Source != "MODEL" || s.Type != "PLANNER_RESPONSE" || len(s.ToolCalls) == 0 || s.Index.String() == "" {
			return nil
		}
		hasAsk := false
		for _, c := range s.ToolCalls {
			if c.Name == "ask_question" {
				hasAsk = true
				break
			}
		}
		if !hasAsk {
			return nil
		}
		calls := s.ToolCalls
		if contains(s.Truncated, "tool_calls") {
			if full, ok := fullStep(t, s.Index.String()); ok {
				calls = full.ToolCalls
			}
		}
		for _, c := range calls {
			if c.Name != "ask_question" {
				continue
			}
			items := parseAntigravityQuestions(c.Args["questions"])
			if len(items) == 0 {
				return nil
			}
			return &session.Question{ID: s.Index.String(), At: s.CreatedAt, Items: items}
		}
		return nil
	}
	return nil
}

func parseAntigravityQuestions(raw json.RawMessage) []session.QuestionItem {
	if len(raw) == 0 {
		return nil
	}
	var inner string
	if json.Unmarshal(raw, &inner) == nil {
		raw = []byte(inner)
	}
	var rawQs []struct {
		Question      string   `json:"question"`
		Options       []string `json:"options"`
		IsMultiSelect bool     `json:"is_multi_select"`
	}
	if json.Unmarshal(raw, &rawQs) != nil {
		return nil
	}
	items := make([]session.QuestionItem, 0, len(rawQs))
	for _, rq := range rawQs {
		q := strings.TrimSpace(rq.Question)
		if q == "" {
			continue
		}
		opts := make([]session.Option, 0, len(rq.Options))
		for _, o := range rq.Options {
			if label := strings.TrimSpace(o); label != "" {
				opts = append(opts, session.Option{Label: label})
			}
		}
		items = append(items, session.QuestionItem{
			Question:    q,
			MultiSelect: rq.IsMultiSelect,
			Options:     opts,
		})
	}
	return items
}

// antigravityOutcome reports whether the ask_question step identified by id
// has a follow-up result step, and whether that result was a cancellation.
func antigravityOutcome(t session.Transcript, id string) (done, refused bool) {
	lines := tail(antigravityTranscript(t))
	found := false
	for _, line := range lines {
		var s step
		if json.Unmarshal(line, &s) != nil {
			continue
		}
		if !found {
			if s.Index.String() == id {
				found = true
			}
			continue
		}
		return true, isAntigravityCancel(s)
	}
	return false, false
}

func isAntigravityCancel(s step) bool {
	return s.Status == "CANCELLED" ||
		s.Status == "CANCELED" ||
		s.Status == "ERROR" ||
		strings.Contains(s.Content, "AskQuestion cancelled by user") ||
		strings.Contains(s.Content, "Step was canceled")
}

func (a Aoe) antigravityPane(ctx context.Context, id string) ([]byte, bool) {
	pane, err := a.pane(ctx, id)
	if err != nil {
		return nil, false
	}
	screen, err := a.Run(ctx, "", "tmux", "capture-pane", "-p", "-t", pane)
	if err != nil {
		return nil, false
	}
	return screen, true
}

func antigravityPaneRunning(screen []byte) bool {
	lines := strings.Split(string(screen), "\n")
	var bottom []string
	for i := len(lines) - 1; i >= 0 && len(bottom) < 8; i-- {
		if line := strings.TrimSpace(lines[i]); line != "" {
			bottom = append(bottom, line)
		}
	}
	var hasCancel, hasSpinner bool
	for _, line := range bottom {
		if strings.Contains(line, "esc to cancel") {
			hasCancel = true
		}
		for _, r := range line {
			if r >= 0x2801 && r <= 0x28ff {
				hasSpinner = true
			}
			break
		}
	}
	return hasCancel && hasSpinner
}

// antigravityPaneIdle reports whether screen positively shows Antigravity's
// idle prompt ("? for shortcuts" without "esc to cancel"), and whether an error
// banner (such as quota exhaustion, which Antigravity does not write to
// transcript.jsonl) sits directly above the input box.
func antigravityPaneIdle(screen []byte) (idle, errored bool) {
	raw := strings.Split(string(screen), "\n")
	nonEmpty := make([]string, 0, len(raw))
	for _, l := range raw {
		if trimmed := strings.TrimSpace(l); trimmed != "" {
			nonEmpty = append(nonEmpty, trimmed)
		}
	}
	if len(nonEmpty) == 0 {
		return false, false
	}
	hasIdleHint := false
	idleIdx := -1
	start := len(nonEmpty) - 8
	if start < 0 {
		start = 0
	}
	for i := len(nonEmpty) - 1; i >= start; i-- {
		line := nonEmpty[i]
		if strings.Contains(line, "esc to cancel") {
			return false, false
		}
		if strings.Contains(line, "? for shortcuts") {
			hasIdleHint = true
			idleIdx = i
		}
	}
	if !hasIdleHint {
		return false, false
	}
	// Find the top border of the input box (the second horizontal rule above the footer).
	aboveBox := idleIdx - 1
	rules := 0
	for i := idleIdx - 1; i >= 0 && idleIdx-i <= 8; i-- {
		if strings.Contains(nonEmpty[i], "────────") {
			rules++
			if rules == 2 {
				aboveBox = i - 1
				break
			}
		}
	}
	for i, checked := aboveBox, 0; i >= 0 && checked < 6; i, checked = i-1, checked+1 {
		line := nonEmpty[i]
		if strings.HasPrefix(line, "⚠ ") || strings.HasPrefix(line, "Error ID:") || strings.HasPrefix(line, "Error:") || strings.Contains(line, "Press enter to retry") {
			return true, true
		}
		if strings.HasPrefix(line, "● ") || strings.HasPrefix(line, "○ ") || strings.HasPrefix(line, "▸ ") || strings.HasPrefix(line, "> ") || strings.Contains(line, "────────") {
			break
		}
	}
	return true, false
}

// fullStep finds a step's unclipped record in transcript_full.jsonl, checking
// the tail first so current-turn lookups avoid scanning older history.
func fullStep(t session.Transcript, index string) (step, bool) {
	path := filepath.Join(t.Dir, "transcript_full.jsonl")
	needle := []byte(index)
	lines := tail(path)
	for i := len(lines) - 1; i >= 0; i-- {
		if bytes.Contains(lines[i], needle) {
			var s step
			if json.Unmarshal(lines[i], &s) == nil && s.Index.String() == index {
				return s, true
			}
		}
	}
	f, err := os.Open(path)
	if err != nil {
		return step{}, false
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		if bytes.Contains(line, needle) {
			var s step
			if json.Unmarshal(line, &s) == nil && s.Index.String() == index {
				return s, true
			}
		}
		if err != nil {
			return step{}, false
		}
	}
}

// fullContent finds a step's whole content in transcript_full.jsonl, or
// keeps the cut one when that file does not have it.
func fullContent(t session.Transcript, index, cut string) string {
	if s, ok := fullStep(t, index); ok {
		return s.Content
	}
	return cut
}

const maxThinkingRunes = 280

// antigravityProgressLines reads the current turn's live checklist, latest tool
// call, and latest thinking summary. Scanning stops at the newest prompt so a
// previous turn's activity never appears on a new one; thinking stops once a
// newer visible reply has already landed in the turn.
func antigravityProgressLines(t session.Transcript, lines [][]byte) *session.Progress {
	var prog session.Progress
	var sawReply bool
	for i := len(lines) - 1; i >= 0; i-- {
		if !bytes.Contains(lines[i], agPlannerNeedle) && !bytes.Contains(lines[i], agUserInputNeedle) {
			continue
		}
		var s step
		if json.Unmarshal(lines[i], &s) != nil {
			continue
		}
		if s.prompt() {
			break
		}
		if s.Source != "MODEL" || s.Type != "PLANNER_RESPONSE" {
			continue
		}
		if s.reply() {
			sawReply = true
		}
		calls := s.ToolCalls
		if len(calls) > 0 {
			if len(prog.Steps) == 0 && contains(s.Truncated, "tool_calls") {
				for _, c := range calls {
					if c.Name == "update_steps" {
						if full, ok := fullStep(t, s.Index.String()); ok {
							calls = full.ToolCalls
						}
						break
					}
				}
			}
			for j := len(calls) - 1; j >= 0; j-- {
				c := calls[j]
				if c.Name == "update_steps" {
					if len(prog.Steps) == 0 {
						if steps := parseSteps(c.Args["steps"]); len(steps) > 0 {
							prog.Steps = steps
							if prog.At.IsZero() {
								prog.At = s.CreatedAt
							}
						}
					}
					continue
				}
				if prog.Tool == "" && c.Name != "" {
					prog.Tool = c.Name
					prog.Detail = shortToolDetail(antigravityToolLine(c.Args), t.Workdir)
					if prog.At.IsZero() {
						prog.At = s.CreatedAt
					}
				}
			}
		}
		if prog.Thinking == "" && !sawReply {
			if th := thinkingSummary(s.Thinking); th != "" {
				prog.Thinking = th
				if prog.At.IsZero() {
					prog.At = s.CreatedAt
				}
			}
		}
		if prog.Tool != "" && len(prog.Steps) > 0 && (prog.Thinking != "" || sawReply) {
			break
		}
	}
	if prog.Tool == "" && prog.Thinking == "" && len(prog.Steps) == 0 {
		return nil
	}
	return &prog
}

func parseSteps(raw json.RawMessage) []session.Step {
	if len(raw) == 0 {
		return nil
	}
	var inner string
	if json.Unmarshal(raw, &inner) == nil {
		raw = []byte(inner)
	}
	var rawSteps []session.Step
	if json.Unmarshal(raw, &rawSteps) != nil {
		return nil
	}
	out := make([]session.Step, 0, len(rawSteps))
	for _, st := range rawSteps {
		st.Title = strings.Join(strings.Fields(st.Title), " ")
		if st.Title == "" {
			continue
		}
		if r := []rune(st.Title); len(r) > maxToolLine {
			st.Title = string(r[:maxToolLine-1]) + "…"
		}
		out = append(out, st)
	}
	return out
}

// thinkingSummary extracts the first paragraph of an Antigravity thinking
// summary, bounded so a long step never bloats the session snapshot.
func thinkingSummary(text string) string {
	for _, p := range strings.Split(text, "\n\n") {
		p = strings.Join(strings.Fields(p), " ")
		if p == "" {
			continue
		}
		if strings.HasPrefix(p, "**") && strings.HasSuffix(p, "**") && len(p) > 4 {
			p = strings.TrimSpace(p[2 : len(p)-2])
		}
		if r := []rune(p); len(r) > maxThinkingRunes {
			p = string(r[:maxThinkingRunes-1]) + "…"
		}
		return p
	}
	return ""
}

// antigravityHistory is History for an Antigravity conversation. A tool call
// is named by the summary the CLI writes for it.
func antigravityHistory(t session.Transcript) (entries []session.Entry, truncated bool) {
	if t.ID == "" {
		return nil, false
	}
	f, err := os.Open(antigravityTranscript(t))
	if err != nil {
		return nil, false
	}
	defer f.Close()
	r := bufio.NewReaderSize(f, 64<<10)
	for {
		line, err := r.ReadBytes('\n')
		var s step
		if json.Unmarshal(line, &s) == nil {
			switch {
			case s.prompt():
				entries = append(entries, session.Entry{Kind: session.EntryPrompt, Text: promptText(s.Content), At: s.CreatedAt})
			case s.reply():
				text := s.Content
				if contains(s.Truncated, "content") {
					text = fullContent(t, s.Index.String(), text)
				}
				entries = append(entries, session.Entry{Kind: session.EntryReply, Text: strings.TrimSpace(text), At: s.CreatedAt})
			}
			for _, c := range s.ToolCalls {
				entries = append(entries, session.Entry{Kind: session.EntryTool, Tool: c.Name, Text: antigravityToolLine(c.Args), At: s.CreatedAt})
			}
		}
		if err == io.EOF {
			break
		}
		if err != nil {
			return nil, false
		}
	}
	return bound(entries, MaxHistoryBytes)
}

// antigravityToolLine says what a tool call did. Antigravity encodes each
// argument as a JSON string inside the JSON object, so a value is decoded
// twice.
func antigravityToolLine(args map[string]json.RawMessage) string {
	decoded := map[string]json.RawMessage{}
	for k, v := range args {
		var inner string
		if json.Unmarshal(v, &inner) == nil && json.Valid([]byte(inner)) {
			decoded[k] = json.RawMessage(inner)
		} else {
			decoded[k] = v
		}
	}
	for _, k := range []string{"toolSummary", "CommandLine", "Path", "AbsolutePath", "TargetFile", "Query", "query", "Pattern", "Role", "Description", "Url"} {
		if line := toolLine(map[string]json.RawMessage{"description": decoded[k]}); line != "" {
			return line
		}
	}
	return ""
}

func contains(list []string, s string) bool {
	for _, x := range list {
		if x == s {
			return true
		}
	}
	return false
}

// AntigravityModels lists the models `agy models` says the account can
// run, one "id<TAB>name" line each.
func AntigravityModels(ctx context.Context, run Runner, agy string) ([]session.Model, error) {
	out, err := run(ctx, "", agy, "models")
	if err != nil {
		return nil, err
	}
	var models []session.Model
	for _, line := range strings.Split(string(out), "\n") {
		id, name, ok := strings.Cut(strings.TrimSpace(line), "\t")
		if ok && id != "" && name != "" {
			models = append(models, session.Model{ID: id, Name: strings.TrimSpace(name)})
		}
	}
	if len(models) == 0 {
		return nil, fmt.Errorf("agy models listed none: %s", strings.TrimSpace(string(out)))
	}
	return models, nil
}
