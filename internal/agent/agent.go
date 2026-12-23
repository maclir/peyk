// Package agent keeps the published session state in step with the laptop.
// It does work only when told something changed.
package agent

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"log"
	"path/filepath"
	"sort"
	"strings"
	"time"

	"github.com/maclir/peyk/internal/idea"
	"github.com/maclir/peyk/internal/laptop"
	"github.com/maclir/peyk/internal/notify"
	"github.com/maclir/peyk/internal/session"
	"github.com/maclir/peyk/internal/store"
)

type Collector interface {
	All(context.Context) ([]session.Snapshot, error)
	Repos() ([]string, error)
	// Exchange rereads a session's latest reply, prompt, and model.
	Exchange(session.Transcript) (reply, prompt *session.Message, model string)
	// Progress rereads a working session's current mid-turn activity.
	Progress(session.Transcript) *session.Progress
	// Transcribe fills in everything a snapshot reads from its transcript.
	Transcribe(*session.Snapshot)
}

// logoFinder is a Collector that can also find a project's mark.
type logoFinder interface {
	Logo(dir string) string
}

// lensFinder is a Collector that reads a project's bespoke ideation lenses.
type lensFinder interface {
	Lenses(dir string) []idea.Lens
}

// antigravityStatusChecker computes a live Antigravity session's current
// activity status ("idle", "running", "waiting", "error") using the same
// transcript, hook, and pane rules as Snapshot.
type antigravityStatusChecker interface {
	AntigravityStatus(ctx context.Context, id string, t session.Transcript) string
}

// Watcher follows the working directories of the published sessions.
type Notifier interface {
	Notify(context.Context, []notify.Note) error
}

// CIRuns looks up the workflow runs for a pushed commit; nil means none yet.
type CIRuns interface {
	Runs(ctx context.Context, repo, sha string) (*session.CI, error)
}

// PowerEvent is the laptop going to sleep, or waking fully.
type PowerEvent struct {
	Asleep bool
	// Done, on a sleep, lets the sleep proceed.
	Done func()
}

// powerRetry spaces attempts to go online after a wake, which can come before
// the network is back.
const powerRetry = 15 * time.Second

// HiddenProjects keeps the names of the projects hidden from the phone's
// picker across restarts.
type HiddenProjects interface {
	Load() ([]string, error)
	Save([]string) error
}

type Watcher interface {
	Set(ctx context.Context, workdirs []string) error
}

type Agent struct {
	Collect Collector
	Store   store.Store
	Now     func() time.Time
	// Watch, when set, is pointed at the sessions' directories after every refresh.
	Watch Watcher
	// Edits, when set, is pointed at the working trees of sessions that are
	// not working. A working agent edits constantly and its Stop hook reports
	// the result, so watching it would only refresh for nothing.
	Edits Watcher
	// Transcripts, when set, is pointed at the transcript directories of
	// working sessions, and pings Replies when one is written. No hook fires
	// when a working agent writes a reply in the middle of its turn, and a
	// full refresh per tool call would rerun every git command for it. It
	// also follows sessions with an open question, because no hook fires
	// when the question is answered at the terminal either.
	Transcripts Watcher
	Replies     <-chan struct{}
	// Statuses, when set, is pointed at aoe's hook directories of sessions
	// whose Claude Code profile does not run `peyk ping`, and pings a full
	// refresh when aoe records a new status. A profile's own hook is faster
	// and is preferred wherever it runs.
	Statuses Watcher
	// Debounce coalesces the burst of pings one agent turn produces.
	Debounce time.Duration
	// Presence only rewrites seen_at. A laptop that sleeps cannot say so, and
	// this is how the phone tells a sleeping laptop from a running one. It
	// never refreshes sessions: a change nothing reported is a bug to fix.
	Presence time.Duration
	// Power, when set, reports sleep and wake, so the phone shows a closed
	// lid at once rather than after a missed presence.
	Power <-chan PowerEvent
	// Asleep, when set, reports a dark wake at start. launchd restarts a
	// failed agent during one, and Power reports only the full wake after it.
	Asleep func() bool
	Log    *log.Logger

	// Commands, when set, lets the phone make the laptop act.
	Commands *Commands
	// Hidden, when set, lets the phone hide projects from its picker.
	Hidden HiddenProjects
	hidden map[string]bool
	// Notify, when set, is told about sessions that start needing you or
	// finish a turn.
	Notify Notifier
	// Seen sends the sessions a device showed. Each one notified since it was
	// last seen gets a dismissal, so every device closes its notification,
	// including devices that never showed the session.
	Seen           <-chan string
	notified       map[string]bool
	notifiedLoaded bool
	// Checkout, when set, is the checkout the agent runs from: it publishes
	// the checkout's version after every refresh and lets the phone fetch
	// and update it.
	Checkout Checkout
	version  string
	// restart is set once an update has landed; Run then returns, and
	// launchd starts the agent again, which rebuilds it.
	restart bool
	// sessionsChanged is set by a command that added, replaced, or changed
	// the lifecycle state of a session.
	sessionsChanged bool

	// Refreshed, when set, is told the sessions after every refresh that
	// published them.
	Refreshed func(at time.Time, snaps []session.Snapshot)
	// LaptopWritten, when set, is told every write of the laptop's status
	// and its error. The phone reads that status, so a failed write means
	// the phone shows the laptop as it was before, even though this process
	// is running.
	LaptopWritten func(l store.Laptop, err error)
	// CI, when set, follows the workflow runs of each session's pushed
	// commit. GitHub cannot tell the laptop a run moved on, so the agent
	// asks every CIPoll, and only while a run is unfinished or, for CIWait
	// after a push, not yet queued.
	CI     CIRuns
	CIPoll time.Duration
	CIWait time.Duration
	ciRuns map[string]*ciRun

	// History, when set, reads a session's whole conversation, and the agent
	// publishes it for each of HistoryRequests. Nothing is published
	// unless the phone asks, so an unread conversation costs nothing.
	History         func(session.Transcript) (entries []session.Entry, truncated bool)
	HistoryRequests <-chan store.HistoryRequest

	// PublishRequests receives self-hosted HTML prototypes from `peyk publish`
	// over the local socket. LatestPrototype finds the conversation's current
	// prototype id to update in place, and RecordPrototype persists each under
	// its conversation id so refreshes keep it on the worker.
	PublishRequests <-chan PublishCall
	LatestPrototype func(conversationID string) string
	RecordPrototype func(conversationID string, p session.Prototype) error

	// Usage, when set, reads the subscription's rate limits as Claude Code's
	// status line last saved them, and the agent rereads it on UsageChanged.
	// It is published apart from a refresh: it changes with every reply, and
	// a refresh reruns every session's git commands.
	Usage        func() (*session.Usage, error)
	UsageChanged <-chan struct{}
	usageKey     string
	// UsageRead, when set, is told each changed usage, whether or not
	// publishing it succeeds, since the menu bar shows it without Firestore.
	UsageRead func(*session.Usage)

	// Actions, when set, reads the month's GitHub Actions usage. Billing has
	// no event, so the agent asks at start and after a followed run
	// finishes, which is when usage grows.
	Actions    func(context.Context) (*session.Actions, error)
	actionsDue bool
	actionsKey string
	// ActionsRead, when set, is told each changed Actions usage, whether or
	// not publishing it succeeds.
	ActionsRead func(*session.Actions)

	// Models, when set, lists the models Antigravity can run. It is read at
	// start: the list changes only with the account's plan or the CLI.
	Models func(context.Context) ([]session.Model, error)
	models map[string]bool
	// SignIn, when set, signs Antigravity in from the phone; a sign-in
	// lists the models again.
	SignIn     SignIn
	agModels   []session.Model
	signInURL  string
	signInMenu *session.SignInMenu
	// Tools are the coding CLIs the phone can update, keyed by the name an
	// update command gives: "claude" or "antigravity".
	Tools    map[string]Tool
	versions map[string]string

	// clears follows sessions cleared from the phone until aoe reports
	// their new conversation, keyed by session id.
	clears map[string]clearedTo
	// modelSwitches keeps a model requested with /model until the worker's
	// conversation records a newer turn, keyed by session id.
	modelSwitches map[string]modelSwitch

	published map[string]map[string]string
	// The last published state, which commands act on.
	sessions map[string]session.Snapshot
	projects map[string]session.Project
}

// Refresh collects every session and project and writes only the documents
// whose content changed.
func (a *Agent) Refresh(ctx context.Context) error {
	snaps, err := a.Collect.All(ctx)
	if err != nil {
		return err
	}
	a.followClears(snaps)
	a.followModels(snaps)
	repos, err := a.Collect.Repos()
	if err != nil {
		return err
	}
	if a.Watch != nil {
		dirs := make([]string, len(snaps))
		for i, s := range snaps {
			dirs[i] = s.Path
		}
		if err := a.Watch.Set(ctx, dirs); err != nil {
			return err
		}
	}
	if a.Edits != nil {
		var idle []string
		for _, s := range snaps {
			if s.State != session.Working && s.Git != nil {
				idle = append(idle, s.Path)
			}
		}
		if err := a.Edits.Set(ctx, idle); err != nil {
			return err
		}
	}
	if a.Transcripts != nil {
		var dirs []string
		seen := map[string]bool{}
		add := func(d string) {
			if d != "" && !seen[d] {
				seen[d] = true
				dirs = append(dirs, d)
			}
		}
		for _, s := range snaps {
			if s.Tool == session.Antigravity {
				if s.Transcript.AppDir != "" {
					add(filepath.Join(s.Transcript.AppDir, "cache"))
					if s.State == session.Working {
						add(filepath.Join(s.Transcript.AppDir, "conversations"))
					}
					if s.Transcript.ID != "" {
						add(filepath.Join(s.Transcript.AppDir, "brain", s.Transcript.ID))
					}
				} else {
					add(s.Transcript.Dir)
				}
				continue
			}
			if (s.State == session.Working || s.Question != nil) && s.Transcript.Dir != "" {
				add(s.Transcript.Dir)
			}
		}
		if err := a.Transcripts.Set(ctx, dirs); err != nil {
			return err
		}
	}
	if a.Statuses != nil {
		var dirs []string
		for _, s := range snaps {
			if s.AoeHooks != "" {
				dirs = append(dirs, s.AoeHooks)
			}
		}
		if err := a.Statuses.Set(ctx, dirs); err != nil {
			return err
		}
	}
	a.attachCI(ctx, snaps)
	prev := a.sessions
	a.sessions = map[string]session.Snapshot{}
	for _, s := range snaps {
		a.sessions[s.ID] = s
	}
	a.projects = map[string]session.Project{}
	logos, _ := a.Collect.(logoFinder)
	lenses, _ := a.Collect.(lensFinder)
	for _, p := range session.Projects(snaps, repos) {
		if logos != nil {
			p.Logo = logos.Logo(p.Path)
		}
		if lenses != nil {
			p.Lenses, p.LensIDs = idea.ProjectLensSummary(lenses.Lenses(p.Path))
		}
		a.projects[p.Name] = p
	}
	if err := a.publishSessions(ctx); err != nil {
		return err
	}
	if err := a.publishProjects(ctx); err != nil {
		return err
	}
	if err := a.finishTasks(ctx); err != nil {
		return err
	}
	if err := a.applyIdeaDiscussions(ctx); err != nil {
		return err
	}
	if conversationsChanged(prev, a.sessions) {
		if err := a.dropHeld(ctx); err != nil {
			return err
		}
	}
	if a.Refreshed != nil {
		a.Refreshed(a.Now(), snaps)
	}
	if err := a.publishVersion(ctx); err != nil {
		return err
	}
	if prev == nil {
		return nil
	}
	if err := a.notify(ctx, notify.Changes(prev, a.sessions)); err != nil {
		return err
	}
	return a.publishSessions(ctx)
}

func (a *Agent) notify(ctx context.Context, notes []notify.Note) error {
	if a.Notify == nil || len(notes) == 0 {
		return nil
	}
	if err := a.Notify.Notify(ctx, notes); err != nil {
		return err
	}
	if a.notified == nil {
		a.notified = map[string]bool{}
	}
	for _, n := range notes {
		a.notified[n.Session] = true
	}
	return nil
}

// seen dismisses a session's notifications everywhere and clears its badge.
// A failure only logs: a notification left open is no reason to stop the
// agent.
func (a *Agent) seen(ctx context.Context, id string) {
	if !a.notified[id] {
		return
	}
	delete(a.notified, id)
	if a.Notify != nil {
		if err := a.Notify.Notify(ctx, []notify.Note{notify.Dismissal(id)}); err != nil {
			a.Log.Printf("dismiss %s: %v", id, err)
		}
	}
	if err := a.publishSessions(ctx); err != nil {
		a.Log.Printf("clear notified %s: %v", id, err)
	}
}

// publishSessions writes the sessions that changed, each marked with whether
// a notification about it is waiting to be seen.
func (a *Agent) publishSessions(ctx context.Context) error {
	if err := a.loadNotified(ctx); err != nil {
		return err
	}
	docs := make(map[string]any, len(a.sessions))
	for id, s := range a.sessions {
		s.Notified = a.notified[id]
		docs[id] = s
	}
	return a.sync(ctx, store.Sessions, docs)
}

// loadNotified recovers, once, the sessions an earlier run notified about,
// whose notifications may still be open on a device. Without it a restart
// would drop their badges and never dismiss their notifications.
func (a *Agent) loadNotified(ctx context.Context) error {
	if a.notifiedLoaded {
		return nil
	}
	if r, ok := a.Store.(store.NotifiedReader); ok {
		ids, err := r.NotifiedSessions(ctx)
		if err != nil {
			return err
		}
		if a.notified == nil {
			a.notified = map[string]bool{}
		}
		for _, id := range ids {
			a.notified[id] = true
		}
	}
	a.notifiedLoaded = true
	return nil
}

// clearedTo is a cleared session's new conversation and the one aoe still
// reports in its place.
type clearedTo struct {
	stale, id string
}

// followClears points cleared sessions at their new conversation while aoe
// still reports the old one, which it keeps doing for up to minutes after a
// /clear. Without this the phone shows the old conversation, as if the clear
// had not happened.
func (a *Agent) followClears(snaps []session.Snapshot) {
	live := map[string]bool{}
	for i := range snaps {
		s := &snaps[i]
		live[s.ID] = true
		c, ok := a.clears[s.ID]
		if !ok {
			continue
		}
		if s.Transcript.ID != c.stale {
			delete(a.clears, s.ID)
			continue
		}
		s.Transcript = s.Transcript.WithID(c.id)
		a.Collect.Transcribe(s)
	}
	for id := range a.clears {
		if !live[id] {
			delete(a.clears, id)
		}
	}
}

// cleared records a session's new conversation and publishes it at once.
func (a *Agent) cleared(ctx context.Context, id, transcript string) error {
	s := a.sessions[id]
	stale := s.Transcript.ID
	if c, ok := a.clears[id]; ok {
		stale = c.stale
	}
	if a.clears == nil {
		a.clears = map[string]clearedTo{}
	}
	a.clears[id] = clearedTo{stale: stale, id: transcript}
	s.Transcript = s.Transcript.WithID(transcript)
	a.Collect.Transcribe(&s)
	a.applyModel(&s)
	a.sessions[id] = s
	if err := a.publishSessions(ctx); err != nil {
		return err
	}
	return a.dropHeld(ctx)
}

// modelSwitch is a model requested for a session and the conversation state
// that existed when it was sent, so the agent knows when a newer turn's
// transcript supersedes it.
type modelSwitch struct {
	model       string
	staleConv   string
	staleReply  string
	stalePrompt string
}

func messageID(m *session.Message) string {
	if m == nil {
		return ""
	}
	return m.ID
}

func (a *Agent) recordModelSwitch(id, model string, s session.Snapshot) {
	if a.modelSwitches == nil {
		a.modelSwitches = map[string]modelSwitch{}
	}
	a.modelSwitches[id] = modelSwitch{
		model:       model,
		staleConv:   s.Transcript.ID,
		staleReply:  messageID(s.Message),
		stalePrompt: messageID(s.Prompt),
	}
}

// applyModel sets s.Model from a pending /model switch, the conversation's
// transcript, the worker's previous known model (preserved across /clear), or
// its launch/profile default, in that order.
func (a *Agent) applyModel(s *session.Snapshot) {
	if sw, ok := a.modelSwitches[s.ID]; ok {
		advanced := false
		if s.Model != "" {
			if s.Tool == session.Antigravity {
				advanced = s.Transcript.ID != sw.staleConv || (s.Prompt != nil && s.Prompt.ID != sw.stalePrompt)
			} else {
				advanced = s.Transcript.ID != sw.staleConv || (s.Message != nil && s.Message.ID != sw.staleReply)
			}
		}
		if advanced {
			delete(a.modelSwitches, s.ID)
			return
		}
		s.Model = sw.model
		return
	}
	if s.Model != "" {
		return
	}
	if prev, ok := a.sessions[s.ID]; ok && prev.Tool == s.Tool && prev.Model != "" {
		s.Model = prev.Model
		return
	}
	if s.DefaultModel != "" {
		s.Model = s.DefaultModel
	}
}

func (a *Agent) followModels(snaps []session.Snapshot) {
	live := map[string]bool{}
	for i := range snaps {
		live[snaps[i].ID] = true
		a.applyModel(&snaps[i])
	}
	for id := range a.modelSwitches {
		if !live[id] {
			delete(a.modelSwitches, id)
		}
	}
}

// conversationsChanged says whether any session ended, or moved to another
// conversation. On the first refresh it is true, since held replies may have
// outlived their conversation while the agent was stopped.
func conversationsChanged(prev, next map[string]session.Snapshot) bool {
	if prev == nil {
		return true
	}
	for id, p := range prev {
		if n, ok := next[id]; !ok || n.Transcript.ID != p.Transcript.ID {
			return true
		}
	}
	return false
}

// ciRun is what the agent knows about one pushed commit's workflow runs.
type ciRun struct {
	result       *session.CI
	pushed       time.Time
	investigated bool
}

func ciKey(g *session.Git) string {
	if g == nil || g.Repo == "" || g.Pushed == "" {
		return ""
	}
	return g.Repo + "@" + g.Pushed
}

// attachCI gives each snapshot its pushed commit's runs, asking GitHub only
// about commits it has not seen; RefreshCI follows the unfinished ones.
func (a *Agent) attachCI(ctx context.Context, snaps []session.Snapshot) {
	if a.CI == nil {
		return
	}
	live := map[string]bool{}
	for _, s := range snaps {
		key := ciKey(s.Git)
		if key == "" {
			continue
		}
		live[key] = true
		run, ok := a.ciRuns[key]
		if !ok {
			if a.ciRuns == nil {
				a.ciRuns = map[string]*ciRun{}
			}
			run = &ciRun{pushed: a.Now()}
			a.ciRuns[key] = run
			a.lookupCI(ctx, s.Git, run)
		}
		s.Git.CI = run.result
	}
	for key := range a.ciRuns {
		if !live[key] {
			delete(a.ciRuns, key)
		}
	}
}

// lookupCI keeps the last known result when GitHub cannot be reached: the
// board is still right about everything else, and the next poll retries.
func (a *Agent) lookupCI(ctx context.Context, g *session.Git, run *ciRun) {
	res, err := a.CI.Runs(ctx, g.Repo, g.Pushed)
	if err != nil {
		a.Log.Printf("ci: %v", err)
		return
	}
	if res != nil && res.State.Done() && (run.result == nil || !run.result.State.Done()) {
		a.actionsDue = true
	}
	run.result = res
}

func (a *Agent) ciPending() bool {
	for _, run := range a.ciRuns {
		if run.result == nil && a.Now().Sub(run.pushed) < a.CIWait || run.result != nil && !run.result.State.Done() {
			return true
		}
	}
	return false
}

// RefreshCI asks GitHub again about unfinished runs and publishes the
// sessions whose result changed.
func (a *Agent) RefreshCI(ctx context.Context) error {
	if a.sessions == nil {
		return nil
	}
	asked := map[string]bool{}
	prev := a.sessions
	next := make(map[string]session.Snapshot, len(prev))
	for id, s := range prev {
		if key := ciKey(s.Git); key != "" {
			if run := a.ciRuns[key]; run != nil {
				if !asked[key] && (run.result == nil || !run.result.State.Done()) {
					asked[key] = true
					a.lookupCI(ctx, s.Git, run)
				}
				// prev shares this Git, and notify compares the two.
				g := *s.Git
				g.CI = run.result
				s.Git = &g
			}
		}
		next[id] = s
	}
	a.sessions = next
	if err := a.publishSessions(ctx); err != nil {
		return err
	}
	if err := a.notify(ctx, notify.Changes(prev, next)); err != nil {
		return err
	}
	if err := a.publishSessions(ctx); err != nil {
		return err
	}
	a.investigateCIFailures(ctx, prev, next)
	return nil
}

// investigateCIFailures prompts idle or stopped workers whose followed CI run
// just finished with a failure, at most once per pushed commit. Delivery
// failures only log so they never stop the agent.
func (a *Agent) investigateCIFailures(ctx context.Context, prev, next map[string]session.Snapshot) {
	if a.Commands == nil || a.Commands.Act == nil {
		return
	}
	ids := make([]string, 0, len(next))
	for id := range next {
		ids = append(ids, id)
	}
	sort.Strings(ids)
	for _, id := range ids {
		s := next[id]
		if !canInvestigateCI(s) {
			continue
		}
		ci := s.Git.CI
		if ci == nil || ci.State != session.CIFailure {
			continue
		}
		if p, ok := prev[id]; ok && p.Git != nil && p.Git.CI != nil && p.Git.CI.State == session.CIFailure && p.Git.CI.SHA == ci.SHA {
			continue
		}
		run := a.ciRuns[ciKey(s.Git)]
		if run == nil || run.investigated {
			continue
		}
		run.investigated = true
		conv, err := a.Commands.Act.Send(ctx, s.ID, s.Transcript, ciFailurePrompt(s))
		if err != nil {
			a.Log.Printf("investigate ci for %s: %v", s.Title, err)
			continue
		}
		if err := a.followDeliveredConversation(ctx, s.ID, conv); err != nil {
			a.Log.Printf("follow ci investigation for %s: %v", s.Title, err)
		}
	}
	if a.sessionsChanged {
		a.sessionsChanged = false
		if err := a.Refresh(ctx); err != nil {
			a.Log.Printf("refresh after ci investigation: %v", err)
		}
	}
}

func canInvestigateCI(s session.Snapshot) bool {
	if s.State != session.Idle && s.State != session.Stopped {
		return false
	}
	if s.Question != nil || s.Git == nil {
		return false
	}
	return s.Git.Dirty == 0 && s.Git.Unpushed == 0
}

func ciFailurePrompt(s session.Snapshot) string {
	ci := s.Git.CI
	sha := ci.SHA
	if len(sha) > 7 {
		sha = sha[:7]
	}
	var b strings.Builder
	if ci.Workflow != "" {
		fmt.Fprintf(&b, "CI workflow %q failed for pushed commit %s", ci.Workflow, sha)
	} else {
		fmt.Fprintf(&b, "CI failed for pushed commit %s", sha)
	}
	if ci.URL != "" {
		fmt.Fprintf(&b, " (%s)", ci.URL)
	}
	b.WriteString(".\n\n")
	b.WriteString("Investigate the failure logs (for example with `gh run view")
	runID := ciRunID(ci.URL)
	if runID != "" {
		b.WriteString(" " + runID)
	}
	b.WriteString(" --log-failed`). ")
	b.WriteString("If it is a real code, test, or configuration failure, fix it, run the project's full test suite, and commit the fix without pushing. ")
	b.WriteString("If it is a transient infrastructure or external service error, rerun the failed job with `gh run rerun")
	if runID != "" {
		b.WriteString(" " + runID)
	}
	b.WriteString(" --failed` and report what happened.")
	return b.String()
}

func ciRunID(rawURL string) string {
	const marker = "/actions/runs/"
	i := strings.Index(rawURL, marker)
	if i < 0 {
		return ""
	}
	rest := rawURL[i+len(marker):]
	if j := strings.IndexAny(rest, "/?#"); j >= 0 {
		rest = rest[:j]
	}
	if rest == "" {
		return ""
	}
	for _, r := range rest {
		if r < '0' || r > '9' {
			return ""
		}
	}
	return rest
}

type exchangeResult struct {
	reply, prompt *session.Message
	model         string
}

// RefreshReplies rereads the transcripts of working sessions and publishes
// the ones whose reply or prompt changed. Their state is left to Refresh,
// unless a session has an open question or an Antigravity session moved on.
func (a *Agent) RefreshReplies(ctx context.Context) error {
	if a.sessions == nil {
		return nil
	}
	var checked map[string]exchangeResult
	for id, s := range a.sessions {
		// The question may have been answered, which changes its state.
		if s.Question != nil {
			return a.Refresh(ctx)
		}
		// A dialog opens mid-turn with no hook that pings peyk; the
		// transcript edit recording it is the only event.
		if s.Tool != session.Antigravity && s.State == session.Working && laptop.PendingQuestion(s.Transcript) != nil {
			return a.Refresh(ctx)
		}
		if s.Tool == session.Antigravity {
			moved, ex := a.antigravityMoved(ctx, s)
			if moved {
				return a.Refresh(ctx)
			}
			if s.State == session.Working {
				if checked == nil {
					checked = map[string]exchangeResult{}
				}
				checked[id] = ex
			}
		}
	}
	for id, s := range a.sessions {
		if s.State == session.Working {
			if ex, ok := checked[id]; ok {
				s.SetExchange(ex.reply, ex.prompt, ex.model)
			} else {
				s.SetExchange(a.Collect.Exchange(s.Transcript))
			}
			a.applyModel(&s)
			s.Progress = a.Collect.Progress(s.Transcript)
			a.sessions[id] = s
		}
	}
	return a.publishSessions(ctx)
}

// antigravityMoved reports whether an Antigravity session switched
// conversations, changed activity state, attached a pending question, or got a
// new prompt or reply since the last refresh.
func (a *Agent) antigravityMoved(ctx context.Context, s session.Snapshot) (bool, exchangeResult) {
	if latest := laptop.LatestAntigravityConversation(s.Transcript.AppDir, s.Transcript.Workdir); latest != "" && latest != s.Transcript.ID {
		if c, ok := a.clears[s.ID]; !ok || latest != c.stale {
			return true, exchangeResult{}
		}
	}
	if s.State != session.Stopped {
		if chk, ok := a.Collect.(antigravityStatusChecker); ok {
			if status := chk.AntigravityStatus(ctx, s.ID, s.Transcript); !sameActivity(s.State, status) {
				return true, exchangeResult{}
			}
		}
	}
	if s.State == session.NeedsInput && s.Question == nil && laptop.PendingQuestion(s.Transcript) != nil {
		return true, exchangeResult{}
	}
	reply, prompt, model := a.Collect.Exchange(s.Transcript)
	if !sameMessage(reply, s.Message) || !sameMessage(prompt, s.Prompt) {
		return true, exchangeResult{reply: reply, prompt: prompt, model: model}
	}
	return false, exchangeResult{reply: reply, prompt: prompt, model: model}
}

func sameActivity(state session.State, status string) bool {
	switch status {
	case "running":
		return state == session.Working
	case "waiting":
		return state == session.NeedsInput
	case "error":
		return state == session.Error
	case "idle":
		return state == session.Idle || state == session.Dirty || state == session.Unpushed
	default:
		return true
	}
}

func sameMessage(a, b *session.Message) bool {
	if a == nil || b == nil {
		return a == b
	}
	if a.ID != "" || b.ID != "" {
		return a.ID == b.ID
	}
	return a.Text == b.Text
}

// finishTasks marks dispatched tasks done once their session has finished
// them. Tasks whose session is gone stay dispatched; deleting them is yours.
func (a *Agent) finishTasks(ctx context.Context) error {
	tr, ok := a.Store.(store.TaskReader)
	if !ok {
		return nil
	}
	tasks, err := tr.DispatchedTasks(ctx)
	if err != nil {
		return err
	}
	for id, t := range tasks {
		s, ok := a.sessions[t.SessionID]
		if !ok {
			continue
		}
		done, commit := session.Finished(s, t.DispatchedAt)
		if !done {
			continue
		}
		fields := map[string]any{"status": store.TaskDone, "done_at": a.Now()}
		if commit != "" {
			fields["commit"] = commit
		}
		if url := publishedSince(s.Prototypes, t.DispatchedAt); url != "" {
			fields["prototype_url"] = url
		}
		if t.ConversationID == "" && s.Transcript.ID != "" {
			fields["conversation_id"] = s.Transcript.ID
		}
		if t.Ideate != nil {
			head := ""
			if s.Git != nil && s.Git.Last != nil {
				head = s.Git.Last.Hash
			}
			n, err := a.fileIdeas(ctx, id, t, s.Ideas, head, s.Transcript.ID)
			if err != nil {
				return err
			}
			fields["ideas"] = n
		}
		if err := a.Store.Update(ctx, store.Tasks, id, fields); err != nil {
			return err
		}
	}
	return nil
}

// ideas returns a project's earlier ideas, or none when the store cannot
// list them.
func (a *Agent) ideas(ctx context.Context, project string) ([]idea.Idea, error) {
	ir, ok := a.Store.(store.IdeaReader)
	if !ok {
		return nil, nil
	}
	return ir.Ideas(ctx, project)
}

// projectLenses returns the full bespoke lenses for p from disk when available.
func (a *Agent) projectLenses(p session.Project) []idea.Lens {
	if finder, ok := a.Collect.(lensFinder); ok && p.Path != "" {
		return finder.Lenses(p.Path)
	}
	if len(p.Lenses) == 0 {
		return nil
	}
	out := make([]idea.Lens, len(p.Lenses))
	for i, l := range p.Lenses {
		out[i] = idea.Lens{ID: l.ID, Name: l.Name}
	}
	return out
}

// fileIdeas publishes what an ideation task's run reported. Each idea's id
// is the task's and its place, so filing a task's ideas twice rewrites them
// rather than adding copies.
func (a *Agent) fileIdeas(ctx context.Context, taskID string, t store.Task, drafts []idea.Draft, commit, conversation string) (int, error) {
	known, err := a.ideas(ctx, t.Project)
	if err != nil {
		return 0, err
	}
	at := a.Now()
	ideas := idea.Accept(drafts, *t.Ideate, known, a.projectLenses(a.projects[t.Project])...)
	for n, i := range ideas {
		i.Project, i.Task, i.Commit, i.ConversationID, i.CreatedAt = t.Project, taskID, commit, conversation, at
		if err := a.Store.Put(ctx, store.Ideas, fmt.Sprintf("%s-%d", taskID, n+1), i); err != nil {
			return n, err
		}
	}
	return len(ideas), nil
}

// clearSessionDiscussions ends any other active idea discussion on sessionID
// before a new discussion claims that worker.
func (a *Agent) clearSessionDiscussions(ctx context.Context, sessionID, keepID string) error {
	ir, ok := a.Store.(store.IdeaReader)
	if !ok {
		return nil
	}
	discussed, err := ir.DiscussedIdeas(ctx)
	if err != nil {
		return err
	}
	for id, i := range discussed {
		if id == keepID || (i.Discussion != nil && i.Discussion.SessionID != sessionID) {
			continue
		}
		if err := a.Store.Update(ctx, store.Ideas, id, map[string]any{"discussing": false, "discussion": nil}); err != nil {
			return err
		}
	}
	return nil
}

// applyIdeaDiscussions follows active idea discussions: it updates an idea in
// place whenever its discussion worker finishes a reply carrying a peyk-ideas
// block, and clears the link once the idea leaves open status or the worker
// moves on to another conversation.
func (a *Agent) applyIdeaDiscussions(ctx context.Context) error {
	ir, ok := a.Store.(store.IdeaReader)
	if !ok {
		return nil
	}
	discussed, err := ir.DiscussedIdeas(ctx)
	if err != nil {
		return err
	}
	for id, i := range discussed {
		d := i.Discussion
		if i.Status != idea.Open || d == nil {
			if err := a.Store.Update(ctx, store.Ideas, id, map[string]any{"discussing": false, "discussion": nil}); err != nil {
				return err
			}
			continue
		}
		s, ok := a.sessions[d.SessionID]
		if !ok || s.Cleared || (d.ConversationID != "" && s.Transcript.ID != "" && s.Transcript.ID != d.ConversationID) {
			if err := a.Store.Update(ctx, store.Ideas, id, map[string]any{"discussing": false, "discussion": nil}); err != nil {
				return err
			}
			continue
		}
		next := *d
		convRecorded := false
		if next.ConversationID == "" && s.Transcript.ID != "" {
			next.ConversationID = s.Transcript.ID
			convRecorded = true
		}
		settled := s.State == session.Idle || s.State == session.Unpushed || s.State == session.Stopped
		isNew := s.Message != nil && s.Message.At.After(next.AppliedAt) && (next.After == "" || s.Message.ID == "" || s.Message.ID != next.After)
		if settled && isNew && len(s.Ideas) > 0 {
			if updated, ok := idea.ApplyDraft(i, s.Ideas); ok {
				next.After = s.Message.ID
				next.AppliedAt = s.Message.At
				fields := map[string]any{
					"title":      updated.Title,
					"value":      updated.Value,
					"why":        updated.Why,
					"refs":       updated.Refs,
					"prompt":     updated.Prompt,
					"discussion": &next,
				}
				if s.Git != nil && s.Git.Last != nil && s.Git.Last.Hash != "" {
					fields["commit"] = s.Git.Last.Hash
				}
				if err := a.Store.Update(ctx, store.Ideas, id, fields); err != nil {
					return err
				}
				continue
			}
		}
		if convRecorded {
			if err := a.Store.Update(ctx, store.Ideas, id, map[string]any{"discussion": &next}); err != nil {
				return err
			}
		}
	}
	return nil
}

// serveHistory answers a history request. A failure only logs: the phone may
// have closed the history and deleted the document, and the board is
// unaffected either way.
func (a *Agent) serveHistory(ctx context.Context, r store.HistoryRequest) {
	if a.History == nil {
		return
	}
	fields := map[string]any{"served_at": r.Requested, "entries": []session.Entry{}, "truncated": false, "conversation": ""}
	if s, ok := a.sessions[r.Session]; ok {
		entries, truncated := a.History(s.Transcript)
		if entries == nil {
			entries = []session.Entry{}
		}
		fields["entries"], fields["truncated"], fields["conversation"] = entries, truncated, s.Transcript.ID
	}
	if err := a.Store.Update(ctx, store.History, r.Session, fields); err != nil {
		a.Log.Printf("history for %s: %v", r.Session, err)
	}
}

// PublishUsage writes laptop/usage when the saved usage changed.
func (a *Agent) PublishUsage(ctx context.Context) error {
	if a.Usage == nil {
		return nil
	}
	u, err := a.Usage()
	if err != nil || u == nil {
		return err
	}
	key := contentKey(u)
	if key == a.usageKey {
		return nil
	}
	if a.UsageRead != nil {
		a.UsageRead(u)
	}
	if err := a.Store.Put(ctx, "laptop", "usage", u); err != nil {
		return err
	}
	a.usageKey = key
	return nil
}

// PublishModels writes laptop/models. A failed listing, as when Antigravity
// is signed out, leaves Antigravity's models off the phone rather than
// stopping the agent.
func (a *Agent) PublishModels(ctx context.Context) error {
	if a.Models == nil && len(a.Tools) == 0 {
		return nil
	}
	a.readVersions(ctx)
	if a.Models == nil {
		return a.putModels(ctx)
	}
	models, err := a.Models(ctx)
	if err != nil {
		a.Log.Printf("antigravity models: %v", err)
		models = nil
	}
	a.models = map[string]bool{}
	for _, m := range models {
		a.models[m.ID] = true
	}
	if models == nil {
		models = []session.Model{}
	}
	a.agModels = models
	return a.putModels(ctx)
}

func (a *Agent) putModels(ctx context.Context) error {
	return a.Store.Put(ctx, "laptop", "models", session.Models{Antigravity: a.agModels, SignIn: a.signInURL, SignInMenu: a.signInMenu, Versions: a.versions})
}

// PublishActions writes laptop/actions when the Actions usage changed. A
// failed lookup leaves the last published usage, which is still the best
// known, and waits for the next finished run.
func (a *Agent) PublishActions(ctx context.Context) error {
	a.actionsDue = false
	if a.Actions == nil {
		return nil
	}
	u, err := a.Actions(ctx)
	if err != nil {
		a.Log.Printf("actions usage: %v", err)
		return nil
	}
	key := contentKey(u)
	if key == a.actionsKey {
		return nil
	}
	if a.ActionsRead != nil {
		a.ActionsRead(u)
	}
	if err := a.Store.Put(ctx, "laptop", "actions", u); err != nil {
		return err
	}
	a.actionsKey = key
	return nil
}

// publishProjects writes the projects of the last refresh, each marked
// hidden or not.
func (a *Agent) publishProjects(ctx context.Context) error {
	if a.hidden == nil && a.Hidden != nil {
		names, err := a.Hidden.Load()
		if err != nil {
			return fmt.Errorf("read hidden projects: %w", err)
		}
		a.hidden = map[string]bool{}
		for _, n := range names {
			a.hidden[n] = true
		}
	}
	docs := make(map[string]any, len(a.projects))
	for name, p := range a.projects {
		p.Hidden = a.hidden[name]
		a.projects[name] = p
		docs[ProjectID(name)] = p
	}
	return a.sync(ctx, store.Projects, docs)
}

// setHidden hides or shows projects and publishes the change at once, so the
// phone need not wait for the next refresh.
func (a *Agent) setHidden(ctx context.Context, names []string, hide bool) error {
	if a.Hidden == nil {
		return errors.New("this agent cannot hide projects")
	}
	if len(names) == 0 {
		return errors.New("name at least one project")
	}
	for _, n := range names {
		if _, ok := a.projects[n]; !ok && hide {
			return fmt.Errorf("no project named %s", n)
		}
	}
	next := map[string]bool{}
	for n := range a.hidden {
		next[n] = true
	}
	for _, n := range names {
		if hide {
			next[n] = true
		} else {
			delete(next, n)
		}
	}
	list := make([]string, 0, len(next))
	for n := range next {
		list = append(list, n)
	}
	sort.Strings(list)
	if err := a.Hidden.Save(list); err != nil {
		return fmt.Errorf("save hidden projects: %w", err)
	}
	a.hidden = next
	return a.publishProjects(ctx)
}

// ProjectID is a project's document id: its name, which Firestore accepts
// once slashes are gone.
func ProjectID(name string) string { return strings.ReplaceAll(name, "/", "_") }

// sync makes a collection hold exactly docs, writing only what changed since
// the last sync. The first sync learns what is already there, so documents
// left by an earlier run are removed.
func (a *Agent) sync(ctx context.Context, collection string, docs map[string]any) error {
	if a.published == nil {
		a.published = map[string]map[string]string{}
	}
	published, ok := a.published[collection]
	if !ok {
		ids, err := a.Store.IDs(ctx, collection)
		if err != nil {
			return err
		}
		published = make(map[string]string, len(ids))
		for _, id := range ids {
			published[id] = ""
		}
		a.published[collection] = published
	}
	for id, v := range docs {
		key := contentKey(v)
		if published[id] == key {
			continue
		}
		if err := a.Store.Put(ctx, collection, id, v); err != nil {
			return err
		}
		published[id] = key
	}
	for id := range published {
		if _, ok := docs[id]; ok {
			continue
		}
		if err := a.Store.Delete(ctx, collection, id); err != nil {
			return err
		}
		delete(published, id)
	}
	return nil
}

func contentKey(v any) string {
	if s, ok := v.(session.Snapshot); ok {
		s.UpdatedAt = time.Time{}
		v = s
	}
	b, _ := json.Marshal(v)
	return string(b)
}

func (a *Agent) setLaptop(ctx context.Context, online bool) error {
	l := store.Laptop{Online: online, SeenAt: a.Now()}
	err := a.Store.SetLaptop(ctx, l)
	if a.LaptopWritten != nil {
		a.LaptopWritten(l, err)
	}
	return err
}

// sleep marks the laptop offline. A failure only logs: the network may already
// be going, and the stale seen_at then tells the phone instead.
func (a *Agent) sleep(ctx context.Context) {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.setLaptop(ctx, false); err != nil {
		a.Log.Printf("mark offline for sleep: %v", err)
	}
}

// wake marks the laptop online and reports whether that was written.
func (a *Agent) wake(ctx context.Context) bool {
	ctx, cancel := context.WithTimeout(ctx, 10*time.Second)
	defer cancel()
	if err := a.setLaptop(ctx, true); err != nil {
		a.Log.Printf("mark online after wake: %v", err)
		return false
	}
	return true
}

// Run publishes until ctx ends or something fails. Either way it marks the
// laptop offline before returning, so the phone never shows stale state as live.
func (a *Agent) Run(ctx context.Context, pings <-chan struct{}, cmds <-chan store.Incoming) (err error) {
	defer func() {
		// ctx may be cancelled; the goodbye needs a context of its own.
		bye, cancel := context.WithTimeout(context.Background(), 5*time.Second)
		defer cancel()
		if offErr := a.setLaptop(bye, false); err == nil {
			err = offErr
		}
	}()
	if err := a.Refresh(ctx); err != nil {
		return err
	}
	asleep := a.Asleep != nil && a.Asleep()
	if err := a.setLaptop(ctx, !asleep); err != nil {
		return err
	}
	if err := a.PublishUsage(ctx); err != nil {
		return err
	}
	if err := a.PublishActions(ctx); err != nil {
		return err
	}
	if err := a.PublishModels(ctx); err != nil {
		return err
	}
	presence := time.NewTicker(a.Presence)
	defer presence.Stop()
	var debounce, replies, ci, wake <-chan time.Time
	for {
		if ci == nil && a.ciPending() {
			ci = time.After(a.CIPoll)
		}
		select {
		case <-ctx.Done():
			return nil
		case <-pings:
			if debounce == nil {
				debounce = time.After(a.Debounce)
			}
		case <-debounce:
			debounce = nil
			if err := a.Refresh(ctx); err != nil {
				return err
			}
			if err := a.publishActionsIfDue(ctx); err != nil {
				return err
			}
		case <-a.Replies:
			if replies == nil {
				replies = time.After(a.Debounce)
			}
		case <-replies:
			replies = nil
			if err := a.RefreshReplies(ctx); err != nil {
				return err
			}
		case <-a.UsageChanged:
			if err := a.PublishUsage(ctx); err != nil {
				return err
			}
		case <-ci:
			ci = nil
			if err := a.RefreshCI(ctx); err != nil {
				return err
			}
			if err := a.publishActionsIfDue(ctx); err != nil {
				return err
			}
		case r := <-a.HistoryRequests:
			a.serveHistory(ctx, r)
		case call := <-a.PublishRequests:
			call.Reply <- a.handlePublish(ctx, call.Req)
		case id := <-a.Seen:
			a.seen(ctx, id)
			if err := a.Store.Delete(ctx, store.Seen, id); err != nil {
				a.Log.Printf("seen %s: %v", id, err)
			}
		case in := <-cmds:
			if a.Commands == nil {
				continue
			}
			if err := a.execute(ctx, in); err != nil {
				return err
			}
			if a.restart {
				a.Log.Print("updated; exiting so launchd starts the new build")
				return nil
			}
		case p := <-a.Power:
			asleep, wake = p.Asleep, nil
			if p.Asleep {
				a.sleep(ctx)
				p.Done()
			} else if !a.wake(ctx) {
				wake = time.After(powerRetry)
			}
		case <-wake:
			wake = nil
			if !a.wake(ctx) {
				wake = time.After(powerRetry)
			}
		case <-presence.C:
			// A dark wake runs this loop, but the laptop is still asleep.
			if asleep {
				continue
			}
			if err := a.setLaptop(ctx, true); err != nil {
				return err
			}
		}
	}
}

func (a *Agent) publishActionsIfDue(ctx context.Context) error {
	if !a.actionsDue {
		return nil
	}
	return a.PublishActions(ctx)
}
