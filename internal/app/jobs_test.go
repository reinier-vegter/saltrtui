package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"saltrtui/internal/events"
	"saltrtui/internal/jobs"
	"saltrtui/internal/ui"
)

func TestJobsNavigationPreservesFleetAndIgnoresLateReturns(t *testing.T) {
	first := jobs.Summary{JID: "20260925124000000000", Function: "test.ping", Target: "web-01"}
	second := jobs.Summary{JID: "20260925123000000000", Function: "state.apply", Target: "db-01"}
	backend := newRecordingJobs([]jobs.Summary{first, second})
	m := NewWithJobs(fakeGateway{}, backend, "master-a", true)
	m = update(m, tea.WindowSizeMsg{Width: 80, Height: 10})
	m = update(m, keysLoaded{"master-a", 0, []string{"web-01", "web-02"}, time.Now(), nil})
	m = press(m, '/')
	m = typeText(m, "02")
	m = press(m, tea.KeyEscape)
	m = press(m, 'j')
	if m.activeView != 1 || m.jobRequest != 1 || !m.jobList.Busy {
		t.Fatal("Jobs did not start bounded list load")
	}
	m = update(m, jobsLoaded{"master-a", 1, []jobs.Summary{first, second}, time.Now(), nil})
	if m.selectedJob != first.JID {
		t.Fatal("initial job selection missing")
	}
	// Opening the first snapshot starts the finite two-slot work.
	if len(m.jobActive) != 2 {
		t.Fatalf("cold snapshot active reads = %d; want 2", len(m.jobActive))
	}
	m = press(m, '/')
	m = typeText(m, "state")
	if m.selectedJob != second.JID || m.search.Value() != "02" {
		t.Fatal("Jobs filter affected Fleet or selected wrong job")
	}
	m = press(m, tea.KeyEscape)
	m = press(m, tea.KeyEnter)
	if m.jobFocus != 1 || !m.jobDetails[second.JID].observation.Busy {
		t.Fatal("job inspection did not join the automatic read")
	}
	m, _ = step(m, jobLoaded{"other-master", 1, second.JID, jobs.Detail{Summary: second}, time.Now(), nil})
	if !m.jobDetails[second.JID].observation.Busy {
		t.Fatal("other context result replaced pending job")
	}
	m, _ = step(m, jobLoaded{"master-a", 1, second.JID, jobs.Detail{Summary: second, Minions: []string{"db-01"}, Returns: map[string]jobs.Return{}}, time.Now(), nil})
	if !strings.Contains(m.View().Content, "Job detail") {
		t.Fatal("job detail view not rendered")
	}
	m = press(m, 'f')
	if m.activeView != 0 || m.selected != "web-02" || m.search.Value() != "02" {
		t.Fatal("Fleet state discarded on return")
	}
	m = press(m, 'j')
	if m.jobSearch.Value() != "state" || m.selectedJob != second.JID || m.jobRequest != 1 {
		t.Fatal("Jobs state or cached list discarded on return")
	}
	m = press(m, 'r')
	if !m.jobDetails[second.JID].observation.Busy {
		t.Fatal("detail retry did not start")
	}
	m, _ = step(m, jobLoaded{"master-a", 2, second.JID, jobs.Detail{}, time.Now(), errors.New("expired")})
	if !strings.Contains(m.View().Content, "stale/error") || m.jobDetails[second.JID].observation.Value.JID != second.JID {
		t.Fatal("failed refresh discarded cached detail")
	}
}

func TestJobsNewestFirstEvenWhenBackendResultsAreUnsorted(t *testing.T) {
	m := NewWithJobs(fakeGateway{}, newRecordingJobs(nil), "master-a", true)
	m = update(m, tea.WindowSizeMsg{Width: 100, Height: 12})
	m = press(m, 'j')
	older := jobs.Summary{JID: "20260925123000000000", Function: "state.apply"}
	newer := jobs.Summary{JID: "20260925125000000000", Function: "state.highstate"}
	middle := jobs.Summary{JID: "20260925124000000000", Function: "test.ping"}
	m = update(m, jobsLoaded{context: "master-a", request: 1, items: []jobs.Summary{older, newer, middle}, at: time.Now()})
	items := m.jobsViewData().Items
	if len(items) != 3 || items[0].JID != newer.JID || items[1].JID != middle.JID || items[2].JID != older.JID || m.selectedJob != newer.JID {
		t.Fatalf("recent jobs did not start newest-first: %+v selected %s", items, m.selectedJob)
	}
	m = press(m, '/')
	m = typeText(m, "state")
	items = m.jobsViewData().Items
	if len(items) != 2 || items[0].JID != newer.JID || items[1].JID != older.JID {
		t.Fatalf("filter changed newest-first order: %+v", items)
	}
	m = press(m, tea.KeyEscape)
	m = press(m, 'r')
	m = update(m, jobsLoaded{context: "master-a", request: 2, items: []jobs.Summary{middle, older, newer}, at: time.Now()})
	if m.selectedJob != newer.JID || m.jobsViewData().Items[0].JID != newer.JID {
		t.Fatal("refresh lost newest-first order or selected job")
	}
}

// Fixture JIDs, newest first. j4/j5 carry invalid start times, and j6's
// timestamp is non-monotonic (Sep 26 after Sep 25 rows).
const (
	fixtureJ1 = "20260926120000000000"
	fixtureJ2 = "20260926110000000000"
	fixtureJ3 = "20260926100000000000"
	fixtureJ4 = "20260925090000000000"
	fixtureJ5 = "20260925080000000000"
	fixtureJ6 = "20260924070000000000"
)

func jobsFixtureItems() []jobs.Summary {
	return []jobs.Summary{
		{JID: fixtureJ1, Function: "state.highstate", Target: "web-*", StartTime: "2026, Sep 26 12:00:00"},
		{JID: fixtureJ2, Function: "test.ping", Target: "web-*", StartTime: "2026, Sep 26 11:00:00.123456"},
		{JID: fixtureJ3, Function: "state.apply", Target: "db-*", StartTime: "2026, Sep 26 10:00:00"},
		{JID: fixtureJ4, Function: "grains.items", Target: "web-01", StartTime: "bogus"},
		{JID: fixtureJ5, Function: "cmd.run", Target: "web-02", StartTime: ""},
		{JID: fixtureJ6, Function: "test.sleep", Target: "*", StartTime: "2026, Sep 26 09:30:00"},
	}
}

// okDetail is a cached positive outcome with a falsy payload: outcome
// evidence comes from the envelope, never the payload.
func okDetail(jid string) jobs.Detail {
	zero := 0
	return jobs.Detail{Summary: jobs.Summary{JID: jid}, Minions: []string{"web-01"},
		Returns: map[string]jobs.Return{"web-01": {Value: []byte("false"), Retcode: &zero}}}
}

func failDetail(jid string) jobs.Detail {
	return jobs.Detail{Summary: jobs.Summary{JID: jid}, Minions: []string{"web-01"},
		Returns: map[string]jobs.Return{"web-01": {Success: new(bool)}}}
}

func unknownDetail(jid string) jobs.Detail {
	return jobs.Detail{Summary: jobs.Summary{JID: jid}, Minions: []string{"web-01"},
		Returns: map[string]jobs.Return{}}
}

// recordingJobs records list and detail calls; unknown JIDs return an error
// like an expired cache entry would.
type recordingJobs struct {
	mu      sync.Mutex
	reads   []string
	lists   int
	items   []jobs.Summary
	listErr error
	detail  map[string]jobs.Detail
}

func (r *recordingJobs) ListRecentJobs(context.Context) ([]jobs.Summary, error) {
	r.mu.Lock()
	defer r.mu.Unlock()
	r.lists++
	return append([]jobs.Summary(nil), r.items...), r.listErr
}

func (r *recordingJobs) ReadJob(_ context.Context, jid string) (jobs.Detail, error) {
	r.mu.Lock()
	r.reads = append(r.reads, jid)
	r.mu.Unlock()
	if detail, ok := r.detail[jid]; ok {
		return detail, nil
	}
	return jobs.Detail{}, errors.New("expired")
}

func (r *recordingJobs) snapshot() []string {
	r.mu.Lock()
	defer r.mu.Unlock()
	return append([]string(nil), r.reads...)
}

func (r *recordingJobs) listCount() int {
	r.mu.Lock()
	defer r.mu.Unlock()
	return r.lists
}

func (r *recordingJobs) reset() {
	r.mu.Lock()
	r.reads, r.lists = nil, 0
	r.mu.Unlock()
}

func newRecordingJobs(items []jobs.Summary) *recordingJobs {
	r := &recordingJobs{items: items, detail: make(map[string]jobs.Detail)}
	for _, item := range items {
		r.detail[item.JID] = okDetail(item.JID)
	}
	return r
}

// fakeJobs is the minimal inert jobs gateway used by tests that only need
// another workbench (the console) to construct a model.
type fakeJobs struct{}

func (fakeJobs) ListRecentJobs(context.Context) ([]jobs.Summary, error) {
	return []jobs.Summary{{JID: "20260925124000000000", Function: "grains.items", Target: "web-01"}}, nil
}

func (fakeJobs) ReadJob(context.Context, string) (jobs.Detail, error) {
	return jobs.Detail{}, errors.New("expired")
}

// collectCmdMsgs executes a command tree and flattens it into messages.
func collectCmdMsgs(cmd tea.Cmd) []tea.Msg {
	if cmd == nil {
		return nil
	}
	switch msg := cmd().(type) {
	case tea.BatchMsg:
		var msgs []tea.Msg
		for _, sub := range msg {
			msgs = append(msgs, collectCmdMsgs(sub)...)
		}
		return msgs
	case nil:
		return nil
	default:
		return []tea.Msg{msg}
	}
}

// step updates the model and executes the returned command tree.
func step(m Model, msg tea.Msg) (Model, []tea.Msg) {
	next, cmd := m.Update(msg)
	return next.(Model), collectCmdMsgs(cmd)
}

func stepKey(m Model, code rune) (Model, []tea.Msg) {
	return step(m, tea.KeyPressMsg{Code: code})
}

// openJobsScheduled opens Jobs and deliberately executes the command tree
// produced by the first snapshot. The returned messages are the two active
// detail completions, not yet applied to the model.
func openJobsScheduled(t *testing.T, items []jobs.Summary) (Model, *recordingJobs, []tea.Msg) {
	t.Helper()
	backend := newRecordingJobs(items)
	return openJobsWithBackend(t, backend, items)
}

func openJobsWithBackend(t *testing.T, backend *recordingJobs, items []jobs.Summary) (Model, *recordingJobs, []tea.Msg) {
	t.Helper()
	m := NewWithEvents(fakeGateway{}, backend, nil, fakeEvents{}, "master-a", true)
	m = update(m, tea.WindowSizeMsg{Width: 120, Height: 12})
	m = press(m, 'j')
	m, msgs := step(m, jobsLoaded{"master-a", 1, items, time.Now(), nil})
	return m, backend, msgs
}

// openJobsFixture is the shared selection/frame fixture: Jobs is open with
// the first snapshot and the two automatic reads are active but not applied.
func openJobsFixture(t *testing.T, width, height int) (Model, *recordingJobs) {
	t.Helper()
	items := jobsFixtureItems()
	backend := newRecordingJobs(items)
	m := NewWithEvents(fakeGateway{}, backend, nil, fakeEvents{}, "master-a", true)
	m = update(m, tea.WindowSizeMsg{Width: width, Height: height})
	m = press(m, 'j')
	m, _ = step(m, jobsLoaded{"master-a", 1, items, time.Now(), nil})
	return m, backend
}

// drainJobCompletions applies every detail completion and executes each
// successor command until the finite queue is empty.
func drainJobCompletions(m Model, msgs []tea.Msg) Model {
	for len(msgs) > 0 {
		msg := msgs[0]
		msgs = msgs[1:]
		loaded, ok := msg.(jobLoaded)
		if !ok {
			continue
		}
		var more []tea.Msg
		m, more = step(m, loaded)
		msgs = append(msgs, more...)
	}
	return m
}

// refreshJobsList drives a list-focused r through the real command tree and
// applies the resulting snapshot. The backend's next list response is set to
// items so the test observes exactly one real list call per refresh.
func refreshJobsList(t *testing.T, m Model, backend *recordingJobs, items []jobs.Summary) (Model, []tea.Msg) {
	t.Helper()
	backend.mu.Lock()
	backend.items = items
	backend.mu.Unlock()
	m.jobFocus = 0
	m, msgs := stepPress(m, 'r')
	var detailMsgs []tea.Msg
	for _, msg := range msgs {
		loaded, ok := msg.(jobsLoaded)
		if !ok {
			continue
		}
		var more []tea.Msg
		m, more = step(m, loaded)
		detailMsgs = append(detailMsgs, more...)
	}
	return m, detailMsgs
}

func jobMessage(t *testing.T, msgs []tea.Msg, jid string) jobLoaded {
	t.Helper()
	for _, msg := range msgs {
		if loaded, ok := msg.(jobLoaded); ok && loaded.jid == jid {
			return loaded
		}
	}
	t.Fatalf("no completion for %s in %v", jid, msgs)
	return jobLoaded{}
}

func TestJobsColdSnapshotStartsExactlyTwoReads(t *testing.T) {
	m, backend, msgs := openJobsScheduled(t, jobsFixtureItems())
	if len(msgs) != 2 {
		t.Fatalf("cold snapshot commands = %d; want 2", len(msgs))
	}
	if got, want := backend.snapshot(), []string{fixtureJ1, fixtureJ2}; !reflect.DeepEqual(got, want) {
		t.Fatalf("cold reads = %v; want %v", got, want)
	}
	if len(m.jobActive) != 2 || len(m.jobQueue) != 4 {
		t.Fatalf("cold scheduler state active=%d queued=%d; want 2/4", len(m.jobActive), len(m.jobQueue))
	}
	for _, jid := range []string{fixtureJ1, fixtureJ2, fixtureJ3, fixtureJ4, fixtureJ5, fixtureJ6} {
		if badge := m.jobBadge(jid); badge != ui.JobPending {
			t.Fatalf("cold badge for %s = %v; want PENDING", jid, badge)
		}
	}
}

func TestJobsCompletionStartsOneSuccessorAndNoList(t *testing.T) {
	m, backend, msgs := openJobsScheduled(t, jobsFixtureItems())
	first := jobMessage(t, msgs, fixtureJ1)
	m, more := step(m, first)
	if len(more) != 1 {
		t.Fatalf("completion successors = %d; want 1", len(more))
	}
	if loaded, ok := more[0].(jobLoaded); !ok || loaded.jid != fixtureJ3 {
		t.Fatalf("successor = %v; want %s", more[0], fixtureJ3)
	}
	if got, want := backend.snapshot(), []string{fixtureJ1, fixtureJ2, fixtureJ3}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reads after successor = %v; want %v", got, want)
	}
	if backend.listCount() != 0 {
		t.Fatalf("detail completion launched %d list calls", backend.listCount())
	}
	if len(m.jobActive) != 2 || len(m.jobQueue) != 3 {
		t.Fatalf("scheduler state active=%d queued=%d; want 2/3", len(m.jobActive), len(m.jobQueue))
	}
	// A duplicate or foreign completion must not advance the queue again.
	m, none := step(m, first)
	if len(none) != 0 {
		t.Fatalf("duplicate completion launched %v", none)
	}
	m, none = step(m, jobLoaded{"master-a", 999, fixtureJ1, okDetail(fixtureJ1), time.Now(), nil})
	if len(none) != 0 {
		t.Fatalf("foreign completion launched %v", none)
	}
	if got := backend.snapshot(); len(got) != 3 {
		t.Fatalf("duplicate/foreign completions read more: %v", got)
	}
}

func TestJobsExplicitWorkPrecedesAutomaticQueue(t *testing.T) {
	m, backend, msgs := openJobsScheduled(t, jobsFixtureItems())
	for range 4 {
		m, _ = stepKey(m, tea.KeyDown)
	}
	if m.selectedJob != fixtureJ5 {
		t.Fatalf("selected = %s; want %s", m.selectedJob, fixtureJ5)
	}
	m, msgs2 := stepKey(m, tea.KeyEnter)
	if len(msgs2) != 0 {
		t.Fatalf("enter with full slots launched %v", msgs2)
	}
	if len(m.jobQueue) != 4 || m.jobQueue[0].jid != fixtureJ5 || !m.jobQueue[0].explicit {
		t.Fatalf("explicit task not promoted: %+v", m.jobQueue)
	}
	// Duplicate Enter must not duplicate the pending task.
	m, _ = stepKey(m, tea.KeyEnter)
	if len(m.jobQueue) != 4 {
		t.Fatalf("duplicate Enter duplicated queue: %+v", m.jobQueue)
	}
	m, more := step(m, jobMessage(t, msgs, fixtureJ1))
	if len(more) != 1 {
		t.Fatalf("successor count = %d; want 1", len(more))
	}
	if loaded, ok := more[0].(jobLoaded); !ok || loaded.jid != fixtureJ5 {
		t.Fatalf("successor = %v; want explicit %s", more[0], fixtureJ5)
	}
	if got := backend.snapshot(); got[len(got)-1] != fixtureJ5 {
		t.Fatalf("explicit read did not start before automatic work: %v", got)
	}
}

func TestJobsEvictionDoesNotStallQueueAndLateResultsAreIgnored(t *testing.T) {
	m, backend, msgs := openJobsScheduled(t, jobsFixtureItems())
	// Drop J1 from the retained snapshot while its read is active.
	remaining := jobsFixtureItems()[1:]
	m, more := refreshJobsList(t, m, backend, remaining)
	if len(more) != 0 {
		t.Fatalf("refresh with full slots launched details: %v", more)
	}
	if entry, ok := m.jobDetails[fixtureJ1]; !ok || !entry.observation.Busy {
		t.Fatal("evicted active entry was not retained as transient state")
	}
	m, more = step(m, jobMessage(t, msgs, fixtureJ1))
	if len(more) != 1 {
		t.Fatalf("evicted completion successors = %d; want 1", len(more))
	}
	if _, ok := m.jobDetails[fixtureJ1]; ok {
		t.Fatal("evicted completion value was retained")
	}
	if len(m.jobQueue) != 3 {
		t.Fatalf("queue after eviction completion = %d; want 3", len(m.jobQueue))
	}
	reads := len(backend.snapshot())
	m, more = step(m, jobMessage(t, msgs, fixtureJ1))
	if len(more) != 0 || len(backend.snapshot()) != reads {
		t.Fatal("late duplicate completion restarted queue state")
	}
	m, more = step(m, jobLoaded{"master-a", 1, fixtureJ1, okDetail(fixtureJ1), time.Now(), nil})
	if len(more) != 0 || len(backend.snapshot()) != reads {
		t.Fatal("foreign completion restarted queue state")
	}
}

func TestJobsWarmHistoryAndLoadedUnknownAreNotReread(t *testing.T) {
	items := jobsFixtureItems()
	backend := newRecordingJobs(items)
	backend.detail[fixtureJ3] = unknownDetail(fixtureJ3)
	delete(backend.detail, fixtureJ4)
	m, _, msgs := openJobsWithBackend(t, backend, items)
	m = drainJobCompletions(m, msgs)
	if m.jobBadge(fixtureJ3) != ui.JobUnknown {
		t.Fatalf("successful UNKNOWN badge = %v", m.jobBadge(fixtureJ3))
	}
	if m.jobBadge(fixtureJ4) != ui.JobUnknown {
		t.Fatalf("failed automatic read badge = %v", m.jobBadge(fixtureJ4))
	}
	if len(m.jobDetails) != len(items) {
		t.Fatalf("retained details = %d; want %d", len(m.jobDetails), len(items))
	}
	backend.reset()
	for range 2 {
		var more []tea.Msg
		m, more = refreshJobsList(t, m, backend, items)
		if len(more) != 0 {
			t.Fatalf("warm refresh re-read details: %v", more)
		}
	}
	if got := backend.snapshot(); len(got) != 0 {
		t.Fatalf("warm/UNKNOWN/failed rows were reread: %v", got)
	}
	if backend.listCount() != 2 {
		t.Fatalf("list calls = %d; want 2", backend.listCount())
	}
	// Enter reuses both a successful OK detail and a successfully loaded
	// UNKNOWN detail; neither is reread.
	backend.reset()
	for _, jid := range []string{fixtureJ1, fixtureJ3} {
		m.jobFocus, m.selectedJob = 0, jid
		var more []tea.Msg
		m, more = stepKey(m, tea.KeyEnter)
		if len(more) != 0 || len(backend.snapshot()) != 0 {
			t.Fatalf("Enter reread cached detail %s: %v", jid, backend.snapshot())
		}
	}
}

func TestJobsExplicitRetryAfterAutomaticFailure(t *testing.T) {
	items := jobsFixtureItems()
	backend := newRecordingJobs(items)
	delete(backend.detail, fixtureJ4)
	m, _, msgs := openJobsWithBackend(t, backend, items)
	m = drainJobCompletions(m, msgs)
	if m.jobBadge(fixtureJ4) != ui.JobUnknown {
		t.Fatalf("failed automatic badge = %v", m.jobBadge(fixtureJ4))
	}
	for range 3 {
		m, _ = stepKey(m, tea.KeyDown)
	}
	if m.selectedJob != fixtureJ4 {
		t.Fatalf("selected = %s; want %s", m.selectedJob, fixtureJ4)
	}
	backend.detail[fixtureJ4] = okDetail(fixtureJ4)
	m, more := stepKey(m, tea.KeyEnter)
	if len(more) != 1 {
		t.Fatalf("explicit retry commands = %d; want 1", len(more))
	}
	m = drainJobCompletions(m, more)
	if m.jobBadge(fixtureJ4) != ui.JobOK {
		t.Fatalf("explicit retry badge = %v; want OK", m.jobBadge(fixtureJ4))
	}
}

func TestJobsLiveEvidenceUpdatesBadgeWithoutIO(t *testing.T) {
	m, backend, _ := openJobsScheduled(t, jobsFixtureItems())
	// Both slots are active and J3..J6 are queued; J5 is used to prove live
	// evidence removes only automatic pending work.
	m = feedJobNew(t, m, fixtureJ5, "web-01")
	m = feedJobReturn(t, m, fixtureJ5, "web-01", boolPtr(true), intPtr(0))
	if badge := m.jobBadge(fixtureJ5); badge != ui.JobOK {
		t.Fatalf("live badge = %v; want OK", badge)
	}
	if m.jobPending(fixtureJ5) {
		t.Fatal("conclusive live evidence left automatic pending work")
	}
	if got := backend.snapshot(); len(got) != 2 {
		t.Fatalf("live evidence launched Salt reads: %v", got)
	}
	if backend.listCount() != 0 {
		t.Fatalf("live evidence launched list calls: %d", backend.listCount())
	}
	// Full output still comes only from jobs.list_job.
	if _, ok := m.jobLive[fixtureJ5]; !ok {
		t.Fatal("live evidence was not retained")
	}
	if !m.jobDetails[fixtureJ5].observation.At.IsZero() {
		t.Fatal("live evidence was synthesized into full detail")
	}
}

func TestJobsLiveConclusiveEvidenceDoesNotCancelExplicitRead(t *testing.T) {
	m, backend, msgs := openJobsScheduled(t, jobsFixtureItems())
	m = feedJobNew(t, m, fixtureJ5, "web-01")
	m = feedJobReturn(t, m, fixtureJ5, "web-01", boolPtr(true), intPtr(0))
	for range 4 {
		m, _ = stepKey(m, tea.KeyDown)
	}
	m, _ = stepKey(m, tea.KeyEnter)
	if len(m.jobQueue) == 0 || m.jobQueue[0].jid != fixtureJ5 || !m.jobQueue[0].explicit {
		t.Fatalf("explicit task missing: %+v", m.jobQueue)
	}
	m, more := step(m, jobMessage(t, msgs, fixtureJ1))
	if len(more) != 1 {
		t.Fatalf("successor count = %d; want 1", len(more))
	}
	if loaded, ok := more[0].(jobLoaded); !ok || loaded.jid != fixtureJ5 {
		t.Fatalf("explicit read was suppressed by live evidence: %v", more[0])
	}
	if got := backend.snapshot(); got[len(got)-1] != fixtureJ5 {
		t.Fatalf("full detail was not read: %v", got)
	}
}

func TestJobsQueuedExplicitRefreshSurvivesListRefresh(t *testing.T) {
	items := jobsFixtureItems()
	m, backend, msgs := openJobsScheduled(t, items)
	m = drainJobCompletions(m, msgs)
	backend.reset()
	// Occupy both slots with forced refreshes of cached details.
	m.jobFocus, m.selectedJob = 1, fixtureJ1
	m.loadJob(true)
	m.jobFocus, m.selectedJob = 1, fixtureJ2
	m.loadJob(true)
	// Queue a third explicit refresh behind the active work.
	m.jobFocus, m.selectedJob = 1, fixtureJ3
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'r'})
	m = next.(Model)
	if cmd != nil {
		t.Fatal("detail refresh started without a free slot")
	}
	if len(m.jobQueue) != 1 || m.jobQueue[0].jid != fixtureJ3 || !m.jobQueue[0].explicit {
		t.Fatalf("explicit refresh not queued: %+v", m.jobQueue)
	}
	// A successful list refresh must preserve the forced refresh even though
	// the selected job already has a successful cached detail.
	m, more := refreshJobsList(t, m, backend, items)
	if len(more) != 0 {
		t.Fatalf("list refresh launched details with full slots: %v", more)
	}
	if len(m.jobQueue) != 1 || m.jobQueue[0].jid != fixtureJ3 || !m.jobQueue[0].explicit {
		t.Fatalf("list refresh dropped the queued explicit refresh: %+v", m.jobQueue)
	}
	// The next freed slot starts exactly the preserved explicit read.
	active := m.jobActive[fixtureJ1]
	m, more = step(m, jobLoaded{"master-a", active.request, fixtureJ1, okDetail(fixtureJ1), time.Now(), nil})
	if len(more) != 1 {
		t.Fatalf("successors = %d; want 1", len(more))
	}
	if loaded, ok := more[0].(jobLoaded); !ok || loaded.jid != fixtureJ3 {
		t.Fatalf("successor = %v; want explicit %s", more[0], fixtureJ3)
	}
	if got, want := backend.snapshot(), []string{fixtureJ3}; !reflect.DeepEqual(got, want) {
		t.Fatalf("explicit refresh reads = %v; want %v", got, want)
	}
	if len(m.jobQueue) != 0 {
		t.Fatalf("queue after explicit start = %+v", m.jobQueue)
	}
}

func TestJobsFeedbackLoopAddsNoReadsOrRows(t *testing.T) {
	items := jobsFixtureItems()
	m, backend, msgs := openJobsScheduled(t, items)
	m = drainJobCompletions(m, msgs)
	if got := backend.snapshot(); len(got) != len(items) {
		t.Fatalf("cold reads = %v; want one per meaningful job", got)
	}
	backend.reset()
	// Each detail runner invocation may publish salt/run events; they remain
	// visible in Events but never enter Jobs evidence or launch reads.
	for _, jid := range []string{fixtureJ1, fixtureJ2, fixtureJ3, fixtureJ4, fixtureJ5, fixtureJ6} {
		m = feedRawEvent(t, m, "salt/run/"+jid+"/new", fmt.Sprintf(`{"jid":%q,"fun":"runner.jobs.list_job"}`, jid))
		m = feedRawEvent(t, m, "salt/run/"+jid+"/ret", fmt.Sprintf(`{"jid":%q,"retcode":0,"success":true,"return":"runner"}`, jid))
	}
	if len(m.jobLive) != 0 {
		t.Fatalf("runner events entered Jobs live evidence: %+v", m.jobLive)
	}
	for range 2 {
		var more []tea.Msg
		m, more = refreshJobsList(t, m, backend, items)
		if len(more) != 0 {
			t.Fatalf("refresh after runner events read details: %v", more)
		}
	}
	if got := backend.snapshot(); len(got) != 0 {
		t.Fatalf("warm refresh detail calls = %v", got)
	}
	if backend.listCount() != 2 {
		t.Fatalf("refresh list calls = %d; want 2", backend.listCount())
	}
	if len(m.jobDetails) != len(items) || len(m.jobDetails) > 50 {
		t.Fatalf("detail state = %d; want %d bounded rows", len(m.jobDetails), len(items))
	}
}

func TestJobsFailedRefreshPreservesSnapshotAndQueue(t *testing.T) {
	m, backend, _ := openJobsScheduled(t, jobsFixtureItems())
	before := append([]jobs.Summary(nil), m.jobList.Value...)
	queue := append([]jobTask(nil), m.jobQueue...)
	backend.listErr = errors.New("denied")
	backend.reset()
	m.jobFocus = 0
	m, refreshes := stepPress(m, 'r')
	var loaded jobsLoaded
	for _, msg := range refreshes {
		if value, ok := msg.(jobsLoaded); ok {
			loaded = value
		}
	}
	if loaded.err == nil {
		t.Fatal("test refresh did not fail")
	}
	m, more := step(m, loaded)
	if len(more) != 0 {
		t.Fatalf("failed refresh launched work: %v", more)
	}
	if len(m.jobList.Value) != len(before) || !reflect.DeepEqual(m.jobList.Value, before) {
		t.Fatal("failed refresh discarded the previous snapshot")
	}
	if !reflect.DeepEqual(m.jobQueue, queue) {
		t.Fatalf("failed refresh changed queue: %+v -> %+v", queue, m.jobQueue)
	}
	if len(m.jobActive) != 2 {
		t.Fatalf("failed refresh changed active reads: %d", len(m.jobActive))
	}
}

func TestJobsRowsFiltersAndRawSummaryRendering(t *testing.T) {
	m, _, msgs := openJobsScheduled(t, jobsFixtureItems())
	m = drainJobCompletions(m, msgs)
	m = update(m, tea.WindowSizeMsg{Width: 120, Height: 25})
	view := ansi.Strip(m.View().Content)
	order := []string{"state.highstate", "test.ping", "state.apply", "grains.items", "cmd.run", "test.sleep"}
	last := -1
	for _, fn := range order {
		at := strings.Index(view, fn)
		if at < 0 || at < last {
			t.Fatalf("row order broken at %s: %s", fn, view)
		}
		last = at
	}
	first := strings.Index(view, "2026-09-26")
	unknown := strings.Index(view, "Date unknown")
	repeat := strings.LastIndex(view, "2026-09-26")
	if first < 0 || unknown < 0 || repeat < 0 || !(first < unknown && unknown < repeat) {
		t.Fatalf("date headers not grouped or repeated: %s", view)
	}
	if repeat > strings.Index(view, "test.sleep") {
		t.Fatalf("repeated header follows its rows: %s", view)
	}
	// Filtering by a hidden JID selects it without reading or reordering.
	m = press(m, '/')
	m = typeText(m, "2026092508")
	m = press(m, tea.KeyEscape)
	if m.selectedJob != fixtureJ5 {
		t.Fatalf("JID search selected %s", m.selectedJob)
	}
	if !strings.Contains(ansi.Strip(m.View().Content), "cmd.run") {
		t.Fatal("filtered row missing")
	}
}

func TestJobsDetailShowsRawSummaryWhileLoadingAndAfterError(t *testing.T) {
	items := []jobs.Summary{{JID: fixtureJ4, Function: "grains.items", Target: "web-01", StartTime: "bogus"}}
	backend := newRecordingJobs(items)
	delete(backend.detail, fixtureJ4)
	m, _, msgs := openJobsWithBackend(t, backend, items)
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "JID: "+fixtureJ4) || !strings.Contains(view, "Started: bogus") {
		t.Fatalf("loading state lost the raw summary metadata: %s", view)
	}
	if strings.Contains(view, "Returns not loaded yet.") {
		t.Fatalf("active read claims the detail was never requested: %s", view)
	}
	m, _ = step(m, jobMessage(t, msgs, fixtureJ4))
	view = ansi.Strip(m.View().Content)
	if !strings.Contains(view, "Started: bogus") || !strings.Contains(view, "stale/error") {
		t.Fatalf("error state lost raw metadata or error label: %s", view)
	}
	if strings.Contains(view, "Returns not loaded yet.") {
		t.Fatal("error state claims the detail was never read")
	}
	// An explicit retry succeeds and the loaded detail keeps its raw start.
	retry := okDetail(fixtureJ4)
	retry.Summary.StartTime = "bogus"
	backend.detail[fixtureJ4] = retry
	m, more := stepKey(m, tea.KeyEnter)
	m = drainJobCompletions(m, more)
	m = update(m, tea.WindowSizeMsg{Width: 120, Height: 25})
	view = ansi.Strip(m.View().Content)
	if !strings.Contains(view, "Started: bogus") || !strings.Contains(view, "cached return") {
		t.Fatalf("loaded detail lost raw metadata: %s", view)
	}
}

func TestJobsSchedulerStateBounds(t *testing.T) {
	items := make([]jobs.Summary, 50)
	for i := range items {
		items[i] = jobs.Summary{JID: fmt.Sprintf("202609010000%08d", 49-i), Function: "test.ping", Target: "web-*"}
	}
	m, backend, msgs := openJobsScheduled(t, items)
	if len(m.jobActive) != 2 || len(m.jobQueue) != 48 || len(m.jobDetails) != 2 {
		t.Fatalf("bounds active=%d queued=%d details=%d; want 2/48/2", len(m.jobActive), len(m.jobQueue), len(m.jobDetails))
	}
	m = drainJobCompletions(m, msgs)
	if len(m.jobActive) != 0 || len(m.jobQueue) != 0 || len(m.jobDetails) != 50 {
		t.Fatalf("settled bounds active=%d queued=%d details=%d; want 0/0/50", len(m.jobActive), len(m.jobQueue), len(m.jobDetails))
	}
	if got := len(backend.snapshot()); got != 50 {
		t.Fatalf("detail reads = %d; want 50", got)
	}
	// Restart two reads, then evict everything: active entries stay transient.
	m.loadJob(true)
	m.jobFocus = 0
	m.jobQueue = nil
	m.jobList.Value = nil
	m.reconcileJobReads(false)
	if len(m.jobDetails) > 2 {
		t.Fatalf("transient details = %d; want at most 2", len(m.jobDetails))
	}
	m.jobList.Value = items

	// A 51-item snapshot is trimmed to the 50-row retained window.
	over := make([]jobs.Summary, 51)
	for i := range over {
		over[i] = jobs.Summary{JID: fmt.Sprintf("202609010000%08d", 50-i), Function: "test.ping"}
	}
	trimmed, _, trimmedMsgs := openJobsScheduled(t, over)
	if len(trimmed.jobList.Value) != maxRetainedJobs {
		t.Fatalf("retained snapshot = %d; want %d", len(trimmed.jobList.Value), maxRetainedJobs)
	}
	if len(trimmed.jobActive) != 2 || len(trimmed.jobQueue) != maxRetainedJobs-2 {
		t.Fatalf("trimmed work active=%d queued=%d; want 2/%d", len(trimmed.jobActive), len(trimmed.jobQueue), maxRetainedJobs-2)
	}
	drainJobCompletions(trimmed, trimmedMsgs)

	// The pending queue itself is bounded at 50 even if callers try to add
	// more than the snapshot can retain.
	queueModel := newEventModel(t)
	for i := range 52 {
		queueModel.queueJob(fmt.Sprintf("202609040000%08d", i), false)
	}
	if len(queueModel.jobQueue) != maxQueuedJobReads {
		t.Fatalf("pending queue = %d; want %d", len(queueModel.jobQueue), maxQueuedJobReads)
	}
}

func TestJobsLiveEvidenceBounds(t *testing.T) {
	m := newEventModel(t)
	for i := range 50 {
		jid := fmt.Sprintf("202609020000%08d", i)
		m = feedJobNew(t, m, jid, "web-01")
		m = feedJobReturn(t, m, jid, "web-01", boolPtr(true), intPtr(0))
	}
	if len(m.jobLiveUnseen) != 50 || len(m.jobLive) != 50 {
		t.Fatalf("unseen/live = %d/%d; want 50/50", len(m.jobLiveUnseen), len(m.jobLive))
	}
	// A 50-row snapshot keeps all 50 evidence entries and releases every
	// unseen slot. Current snapshot JIDs are budgeted separately.
	snapshot := make([]jobs.Summary, 50)
	for i := range snapshot {
		snapshot[i] = jobs.Summary{JID: fmt.Sprintf("202609020000%08d", i), Function: "test.ping"}
	}
	m = update(m, jobsLoaded{"master-a", m.jobRequest, snapshot, time.Now(), nil})
	if len(m.jobLiveUnseen) != 0 {
		t.Fatalf("unseen after snapshot = %d; want 0", len(m.jobLiveUnseen))
	}
	if len(m.jobLive) != 50 {
		t.Fatalf("live evidence after snapshot = %d; want 50", len(m.jobLive))
	}
	// Exactly 50 further unseen JIDs raise total live evidence to the
	// 50-current + 50-buffered bound.
	for i := range 50 {
		jid := fmt.Sprintf("202609020000%08d", 100+i)
		m = feedJobNew(t, m, jid, "web-01")
		m = feedJobReturn(t, m, jid, "web-01", boolPtr(true), intPtr(0))
	}
	if len(m.jobLiveUnseen) != 50 || len(m.jobLive) != 100 {
		t.Fatalf("at bound unseen/live = %d/%d; want 50/100", len(m.jobLiveUnseen), len(m.jobLive))
	}
	// The 51st buffered JID evicts the oldest unseen evidence, not a current
	// snapshot JID.
	m = feedJobNew(t, m, fmt.Sprintf("202609020000%08d", 150), "web-01")
	m = feedJobReturn(t, m, fmt.Sprintf("202609020000%08d", 150), "web-01", boolPtr(true), intPtr(0))
	if len(m.jobLiveUnseen) != 50 || len(m.jobLive) != 100 {
		t.Fatalf("after buffered eviction unseen/live = %d/%d; want 50/100", len(m.jobLiveUnseen), len(m.jobLive))
	}
	if _, ok := m.jobLive[fmt.Sprintf("202609020000%08d", 100)]; ok {
		t.Fatal("oldest buffered evidence was not evicted")
	}
	if _, ok := m.jobLive[fmt.Sprintf("202609020000%08d", 150)]; !ok {
		t.Fatal("newest buffered evidence was not retained")
	}
	if _, ok := m.jobLive[fmt.Sprintf("202609020000%08d", 0)]; !ok {
		t.Fatal("snapshot evidence was evicted with the buffered window")
	}
}

// newEventModel returns a model with a live event generation ready to accept
// eventNext messages without starting Jobs work.
func newEventModel(t *testing.T) Model {
	t.Helper()
	m := NewWithEvents(fakeGateway{}, newRecordingJobs(nil), nil, fakeEvents{}, "master-a", true)
	if m.event.cancel == nil || m.eventGeneration != 1 {
		t.Fatal("event listener state not initialized")
	}
	return m
}

type fakeEvents struct{}

func (fakeEvents) Subscribe(context.Context) (<-chan events.Update, error) {
	return make(chan events.Update), nil
}

func feedRawEvent(t *testing.T, m Model, tag, data string) Model {
	t.Helper()
	next, _ := m.Update(eventNext{"master-a", m.eventGeneration, events.Update{
		Record: events.Record{Tag: tag, Data: json.RawMessage(data), Observed: time.Now()},
	}, true})
	return next.(Model)
}

func feedJobNew(t *testing.T, m Model, jid string, minions ...string) Model {
	t.Helper()
	data, err := json.Marshal(map[string]any{"jid": jid, "minions": minions, "fun": "test.ping"})
	if err != nil {
		t.Fatal(err)
	}
	return feedRawEvent(t, m, "salt/job/"+jid+"/new", string(data))
}

func feedJobReturn(t *testing.T, m Model, jid, minion string, success *bool, retcode *int) Model {
	t.Helper()
	value := map[string]any{"jid": jid, "id": minion}
	if success != nil {
		value["success"] = *success
	}
	if retcode != nil {
		value["retcode"] = *retcode
	}
	data, err := json.Marshal(value)
	if err != nil {
		t.Fatal(err)
	}
	return feedRawEvent(t, m, "salt/job/"+jid+"/ret/"+minion, string(data))
}

func TestJobsActiveReadsNeverExceedTwo(t *testing.T) {
	items := make([]jobs.Summary, 10)
	for i := range items {
		items[i] = jobs.Summary{JID: fmt.Sprintf("202609030000%08d", 9-i), Function: "test.ping", Target: "web-*"}
	}
	backend := newBlockingJobs(items)
	m := NewWithEvents(fakeGateway{}, backend, nil, fakeEvents{}, "master-a", true)
	m = update(m, tea.WindowSizeMsg{Width: 120, Height: 25})
	m = press(m, 'j')
	next, cmd := m.Update(jobsLoaded{"master-a", 1, items, time.Now(), nil})
	m = next.(Model)
	batch, ok := cmd().(tea.BatchMsg)
	if !ok {
		t.Fatalf("initial command tree did not produce a batch")
	}
	if len(batch) != 2 {
		t.Fatalf("initial command tree = %d details; want 2", len(batch))
	}
	results := make(chan tea.Msg, 20)
	for _, sub := range batch {
		go func(c tea.Cmd) { results <- c() }(sub)
	}
	for range 2 {
		select {
		case <-backend.started:
		case <-time.After(2 * time.Second):
			t.Fatal("active detail read did not start")
		}
	}
	if got := backend.maxConcurrent(); got != 2 {
		t.Fatalf("concurrent reads = %d; want 2", got)
	}
	// Release one read; the successor must fill the freed slot, not exceed it.
	backend.release <- struct{}{}
	var first tea.Msg
	select {
	case first = <-results:
	case <-time.After(2 * time.Second):
		t.Fatal("released read did not complete")
	}
	next, successor := m.Update(first)
	m = next.(Model)
	if successor == nil {
		t.Fatal("completion did not start a successor")
	}
	go func() { results <- successor() }()
	select {
	case <-backend.started:
	case <-time.After(2 * time.Second):
		t.Fatal("successor read did not start")
	}
	if got := backend.maxConcurrent(); got != 2 {
		t.Fatalf("concurrent reads after successor = %d; want 2", got)
	}
	select {
	case <-backend.started:
		t.Fatal("a third read started before a slot was free")
	case <-time.After(50 * time.Millisecond):
	}
	close(backend.release)
	for range 2 {
		select {
		case <-results:
		case <-time.After(2 * time.Second):
			t.Fatal("blocked reads did not finish")
		}
	}
	if got := backend.maxConcurrent(); got != 2 {
		t.Fatalf("peak concurrent reads = %d; want 2", got)
	}
}

type blockingJobs struct {
	items   []jobs.Summary
	started chan string
	release chan struct{}
	mu      sync.Mutex
	reads   []string
	active  int
	max     int
}

func newBlockingJobs(items []jobs.Summary) *blockingJobs {
	return &blockingJobs{items: items, started: make(chan string, 20), release: make(chan struct{})}
}

func (b *blockingJobs) ListRecentJobs(context.Context) ([]jobs.Summary, error) {
	return b.items, nil
}

func (b *blockingJobs) ReadJob(ctx context.Context, jid string) (jobs.Detail, error) {
	b.mu.Lock()
	b.reads = append(b.reads, jid)
	b.active++
	if b.active > b.max {
		b.max = b.active
	}
	b.mu.Unlock()
	b.started <- jid
	var err error
	select {
	case <-b.release:
	case <-ctx.Done():
		err = ctx.Err()
	}
	b.mu.Lock()
	b.active--
	b.mu.Unlock()
	if err != nil {
		return jobs.Detail{}, err
	}
	return okDetail(jid), nil
}

func (b *blockingJobs) maxConcurrent() int {
	b.mu.Lock()
	defer b.mu.Unlock()
	return b.max
}

func boolPtr(value bool) *bool { return &value }
func intPtr(value int) *int    { return &value }
