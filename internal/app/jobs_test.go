package app

import (
	"context"
	"errors"
	"reflect"
	"strings"
	"sync"
	"testing"
	"time"

	"charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"saltrtui/internal/jobs"
	"saltrtui/internal/ui"
)

type fakeJobs struct{}

func (fakeJobs) ListRecentJobs(context.Context) ([]jobs.Summary, error) {
	return []jobs.Summary{{JID: "20260925124000000000", Function: "grains.items", Target: "web-01"}}, nil
}
func (fakeJobs) ReadJob(context.Context, string) (jobs.Detail, error) {
	return jobs.Detail{}, errors.New("expired")
}

func TestJobsNavigationPreservesFleetAndIgnoresLateReturns(t *testing.T) {
	m := NewWithJobs(fakeGateway{}, fakeJobs{}, "master-a", true)
	m = update(m, tea.WindowSizeMsg{Width: 80, Height: 10})
	m = update(m, keysLoaded{"master-a", 0, []string{"web-01", "web-02"}, time.Now(), nil})
	m = press(m, '/')
	m = typeText(m, "02")
	m = press(m, tea.KeyEscape)
	m = press(m, 'j')
	if m.activeView != 1 || m.jobRequest != 1 || !m.jobList.Busy {
		t.Fatal("Jobs did not start bounded list load")
	}
	first := jobs.Summary{JID: "20260925124000000000", Function: "test.ping", Target: "web-01"}
	second := jobs.Summary{JID: "20260925123000000000", Function: "state.apply", Target: "db-01"}
	m = update(m, jobsLoaded{"master-a", 1, []jobs.Summary{first, second}, time.Now(), nil})
	if m.selectedJob != first.JID {
		t.Fatal("initial job selection missing")
	}
	m = press(m, '/')
	m = typeText(m, "state")
	if m.selectedJob != second.JID || m.search.Value() != "02" {
		t.Fatal("Jobs filter affected Fleet or selected wrong job")
	}
	m = press(m, tea.KeyEscape)
	m = press(m, tea.KeyEnter)
	if m.jobFocus != 1 || !m.jobDetails[second.JID].observation.Busy {
		t.Fatal("job inspection not started")
	}
	m = update(m, jobLoaded{"other-master", 1, second.JID, jobs.Detail{Summary: second}, time.Now(), nil})
	if !m.jobDetails[second.JID].observation.Busy {
		t.Fatal("other context result replaced pending job")
	}
	m = update(m, jobLoaded{"master-a", 1, second.JID, jobs.Detail{Summary: second, Minions: []string{"db-01"}, Returns: map[string]jobs.Return{}}, time.Now(), nil})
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
	m = update(m, jobLoaded{"master-a", 2, second.JID, jobs.Detail{}, time.Now(), errors.New("expired")})
	if !strings.Contains(m.View().Content, "stale/error") || m.jobDetails[second.JID].observation.Value.JID != second.JID {
		t.Fatal("failed refresh discarded cached detail")
	}
}

func TestJobsNewestFirstEvenWhenBackendResultsAreUnsorted(t *testing.T) {
	m := NewWithJobs(fakeGateway{}, fakeJobs{}, "master-a", true)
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

// recordingJobs records ReadJob calls; unknown JIDs return an error like an
// expired cache entry would.
type recordingJobs struct {
	mu     sync.Mutex
	reads  []string
	detail map[string]jobs.Detail
}

func (r *recordingJobs) ListRecentJobs(context.Context) ([]jobs.Summary, error) {
	return nil, errors.New("list is fed directly in these tests")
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

func (r *recordingJobs) reset() {
	r.mu.Lock()
	r.reads = nil
	r.mu.Unlock()
}

func newRecordingJobs() *recordingJobs {
	return &recordingJobs{detail: map[string]jobs.Detail{
		fixtureJ1: okDetail(fixtureJ1),
		fixtureJ2: okDetail(fixtureJ2),
		fixtureJ3: okDetail(fixtureJ3),
		fixtureJ4: okDetail(fixtureJ4),
		fixtureJ5: okDetail(fixtureJ5),
		fixtureJ6: okDetail(fixtureJ6),
	}}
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

// openJobsFixture opens the Jobs workbench at the given size and feeds the
// fixture list, returning the model, the recording backend, and the
// auto-read completion messages (not yet applied to the model).
func openJobsFixture(t *testing.T, width, height int) (Model, *recordingJobs, []tea.Msg) {
	t.Helper()
	backend := newRecordingJobs()
	m := NewWithJobs(fakeGateway{}, backend, "master-a", true)
	m = update(m, tea.WindowSizeMsg{Width: width, Height: height})
	m = press(m, 'j')
	var msgs []tea.Msg
	m, msgs = step(m, jobsLoaded{"master-a", 1, jobsFixtureItems(), time.Now(), nil})
	return m, backend, msgs
}

func TestJobsAutoReadsExactlyVisibleRows(t *testing.T) {
	// 120x12 gives capacity 5; date headers reduce that to three jobs.
	m, backend, _ := openJobsFixture(t, 120, 12)
	if got, want := backend.snapshot(), []string{fixtureJ1, fixtureJ2, fixtureJ3}; !reflect.DeepEqual(got, want) {
		t.Fatalf("visible reads = %v; want %v", got, want)
	}
	view := ansi.Strip(m.View().Content)
	if strings.Count(view, "PENDING") != 3 {
		t.Fatalf("in-flight rows not all PENDING: %s", view)
	}
	if strings.Contains(view, "grains.items") {
		t.Fatal("offscreen row visible inside header-reduced window")
	}
	if m.selectedJob != fixtureJ1 {
		t.Fatalf("selected = %s", m.selectedJob)
	}
	// Page down moves the window onto the unknown-date group and the
	// repeated day header; only the newly visible jobs are read.
	m, _ = stepKey(m, tea.KeyPgDown)
	if m.selectedJob != fixtureJ6 {
		t.Fatalf("page down selected %s; want %s", m.selectedJob, fixtureJ6)
	}
	if got, want := backend.snapshot(), []string{fixtureJ1, fixtureJ2, fixtureJ3, fixtureJ4, fixtureJ5, fixtureJ6}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reads after page down = %v", got)
	}
	// Returning to the top joins the already in-flight reads.
	m, _ = stepKey(m, tea.KeyPgUp)
	if got := backend.snapshot(); len(got) != 6 {
		t.Fatalf("returning to the top repeated reads: %v", got)
	}
	if m.selectedJob != fixtureJ1 {
		t.Fatalf("page up selected %s", m.selectedJob)
	}
}

func TestJobsAutoReadsSuppressDuplicates(t *testing.T) {
	m, backend, _ := openJobsFixture(t, 120, 12)
	// A reconcile while the reads are in flight schedules nothing new.
	m, _ = step(m, tea.WindowSizeMsg{Width: 120, Height: 12})
	if got := backend.snapshot(); len(got) != 3 {
		t.Fatalf("duplicate reads while busy: %v", got)
	}
	// Completing the reads caches the details; another reconcile is silent.
	now := time.Now()
	m = update(m, jobLoaded{"master-a", 1, fixtureJ1, okDetail(fixtureJ1), now, nil})
	m = update(m, jobLoaded{"master-a", 1, fixtureJ2, failDetail(fixtureJ2), now, nil})
	m = update(m, jobLoaded{"master-a", 1, fixtureJ3, jobs.Detail{}, now, errors.New("expired")})
	m, _ = step(m, tea.WindowSizeMsg{Width: 120, Height: 12})
	if got := backend.snapshot(); len(got) != 3 {
		t.Fatalf("duplicate reads after caching: %v", got)
	}
	// Cached badges replace PENDING; a failed detail shows FAIL and an
	// errored row stays UNKNOWN.
	view := ansi.Strip(m.View().Content)
	for _, text := range []string{"✓ OK", "✗ FAIL", "UNKNOWN"} {
		if !strings.Contains(view, text) {
			t.Fatalf("badge %q missing: %s", text, view)
		}
	}
	if strings.Contains(view, "PENDING") {
		t.Fatalf("PENDING shown after results cached: %s", view)
	}
}

func TestJobsOffscreenReadFinishesQuietly(t *testing.T) {
	m, backend, msgs := openJobsFixture(t, 120, 12)
	m, _ = stepKey(m, tea.KeyPgDown) // reads j4..j6; window now at the bottom
	// A read that started onscreen finishes while its row is offscreen.
	var completion tea.Msg
	for _, msg := range msgs {
		if loaded, ok := msg.(jobLoaded); ok && loaded.jid == fixtureJ1 {
			completion = msg
		}
	}
	if completion == nil {
		t.Fatal("fixture produced no completion for the first row")
	}
	m = update(m, completion)
	if got := backend.snapshot(); len(got) != 6 {
		t.Fatalf("offscreen completion scheduled new reads: %v", got)
	}
	// The offscreen result stays cached; coming back joins it.
	m, _ = stepKey(m, tea.KeyPgUp)
	if got := backend.snapshot(); len(got) != 6 {
		t.Fatalf("returning repeated reads: %v", got)
	}
	if m.jobBadge(fixtureJ1) != ui.JobOK {
		t.Fatalf("offscreen result not cached: %v", m.jobBadge(fixtureJ1))
	}
}

func TestJobsRejectsForeignResultsAndKeepsValidOnes(t *testing.T) {
	m, backend, _ := openJobsFixture(t, 120, 12)
	now := time.Now()
	// Other-context and superseded-request results are ignored.
	m = update(m, jobLoaded{"other-master", 1, fixtureJ1, okDetail(fixtureJ1), now, nil})
	m = update(m, jobLoaded{"master-a", 0, fixtureJ1, okDetail(fixtureJ1), now, nil})
	if m.jobBadge(fixtureJ1) != ui.JobPending {
		t.Fatalf("foreign results replaced the pending read: %v", m.jobBadge(fixtureJ1))
	}
	// A valid result for one visible row is accepted while others stay busy.
	m = update(m, jobLoaded{"master-a", 1, fixtureJ2, okDetail(fixtureJ2), now, nil})
	if m.jobBadge(fixtureJ2) != ui.JobOK {
		t.Fatalf("valid visible-row result discarded: %v", m.jobBadge(fixtureJ2))
	}
	if m.jobBadge(fixtureJ1) != ui.JobPending || m.jobBadge(fixtureJ3) != ui.JobPending {
		t.Fatal("unrelated rows disturbed by an accepted result")
	}
	if got := backend.snapshot(); len(got) != 3 {
		t.Fatalf("unexpected extra reads: %v", got)
	}
}

func TestJobsFilterByHiddenJIDStillReadsSelection(t *testing.T) {
	m, backend, _ := openJobsFixture(t, 120, 12)
	now := time.Now()
	for jid, detail := range map[string]jobs.Detail{
		fixtureJ1: okDetail(fixtureJ1),
		fixtureJ2: okDetail(fixtureJ2),
		fixtureJ3: okDetail(fixtureJ3),
	} {
		m = update(m, jobLoaded{"master-a", 1, jid, detail, now, nil})
	}
	backend.reset()
	// Searching by a JID that is no longer printed still finds the job.
	m.jobSearch.SetValue("2026092508")
	m.alignJobSelection()
	m, _ = step(m, tea.WindowSizeMsg{Width: 120, Height: 12})
	if got, want := backend.snapshot(), []string{fixtureJ5}; !reflect.DeepEqual(got, want) {
		t.Fatalf("filtered reads = %v; want %v", got, want)
	}
	view := ansi.Strip(m.View().Content)
	if strings.Count(view, fixtureJ5) != 1 {
		t.Fatalf("filtered JID shown outside the detail: %s", view)
	}
	if !strings.Contains(view, "cmd.run") || !strings.Contains(view, "time unknown") {
		t.Fatalf("filtered row missing from view: %s", view)
	}
	if m.selectedJob != fixtureJ5 {
		t.Fatalf("JID search selected %s", m.selectedJob)
	}
}

func TestJobsNoReadsWithoutRenderedList(t *testing.T) {
	// Narrow width: switching to the detail-only focus must stop reads even
	// when more rows would fit after a resize.
	backend := newRecordingJobs()
	m := NewWithJobs(fakeGateway{}, backend, "master-a", true)
	m = update(m, tea.WindowSizeMsg{Width: 40, Height: 12})
	m = press(m, 'j')
	m, _ = step(m, jobsLoaded{"master-a", 1, jobsFixtureItems(), time.Now(), nil})
	if got, want := backend.snapshot(), []string{fixtureJ1, fixtureJ2, fixtureJ3}; !reflect.DeepEqual(got, want) {
		t.Fatalf("initial reads = %v; want %v", got, want)
	}
	m, _ = stepKey(m, tea.KeyTab) // narrow detail-only focus
	m, _ = step(m, tea.WindowSizeMsg{Width: 40, Height: 20})
	if got := backend.snapshot(); len(got) != 3 {
		t.Fatalf("reads scheduled while the list is absent: %v", got)
	}
	// Returning focus to the list resumes reads for the taller window.
	m, _ = stepKey(m, tea.KeyTab)
	if got, want := backend.snapshot(), []string{fixtureJ1, fixtureJ2, fixtureJ3, fixtureJ4, fixtureJ5, fixtureJ6}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reads after returning to the list = %v; want %v", got, want)
	}
}

func TestJobsNoReadsOutsideWorkbench(t *testing.T) {
	m, backend, _ := openJobsFixture(t, 120, 12)
	// Leaving the workbench blocks resize-triggered reads.
	m = press(m, 'f')
	m, _ = step(m, tea.WindowSizeMsg{Width: 120, Height: 20})
	if got := backend.snapshot(); len(got) != 3 {
		t.Fatalf("reads while Fleet is active: %v", got)
	}
	// Returning re-reads exactly the newly visible rows.
	m, _ = stepKey(m, 'j')
	if got, want := backend.snapshot(), []string{fixtureJ1, fixtureJ2, fixtureJ3, fixtureJ4, fixtureJ5, fixtureJ6}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reads after returning to Jobs = %v; want %v", got, want)
	}
}

func TestJobsNoReadsWhileHelpOpen(t *testing.T) {
	m, backend, _ := openJobsFixture(t, 120, 12)
	backend.reset()
	// Help covers the list; a resize that would reveal more rows is blocked.
	m = press(m, '?')
	m, _ = step(m, tea.WindowSizeMsg{Width: 120, Height: 20})
	if got := backend.snapshot(); len(got) != 0 {
		t.Fatalf("reads while help is open: %v", got)
	}
	// Closing help reconciles the now-current viewport.
	m, _ = stepKey(m, tea.KeyEscape)
	if got, want := backend.snapshot(), []string{fixtureJ4, fixtureJ5, fixtureJ6}; !reflect.DeepEqual(got, want) {
		t.Fatalf("reads after closing help = %v; want %v", got, want)
	}
}

func TestJobsDetailShowsRawSummaryWhileLoadingAndAfterError(t *testing.T) {
	// 120x25 shows every row; all reads start in flight.
	m, _, _ := openJobsFixture(t, 120, 25)
	m, _ = stepKey(m, tea.KeyDown)
	m, _ = stepKey(m, tea.KeyDown)
	m, _ = stepKey(m, tea.KeyDown)
	if m.selectedJob != fixtureJ4 {
		t.Fatalf("selected %s; want the bogus-time job", m.selectedJob)
	}
	view := ansi.Strip(m.View().Content)
	if !strings.Contains(view, "JID: "+fixtureJ4) || !strings.Contains(view, "Started: bogus") {
		t.Fatalf("loading state lost the raw summary metadata: %s", view)
	}
	if !strings.Contains(view, "Date unknown") || !strings.Contains(view, "time unknown") {
		t.Fatalf("invalid start time not labeled: %s", view)
	}
	// The read fails: the raw summary stays and the error is labeled.
	m = update(m, jobLoaded{"master-a", 1, fixtureJ4, jobs.Detail{}, time.Now(), errors.New("expired")})
	view = ansi.Strip(m.View().Content)
	if !strings.Contains(view, "Started: bogus") || !strings.Contains(view, "stale/error") {
		t.Fatalf("error state lost raw metadata or error label: %s", view)
	}
	if strings.Contains(view, "Returns not loaded yet.") {
		t.Fatal("error state claims the detail was never read")
	}
	// An explicit retry succeeds and the loaded detail keeps its raw start.
	m, _ = stepKey(m, tea.KeyEnter)
	m = update(m, jobLoaded{"master-a", 2, fixtureJ4,
		jobs.Detail{Summary: jobs.Summary{JID: fixtureJ4, StartTime: "bogus"}, Minions: []string{"web-01"},
			Returns: map[string]jobs.Return{"web-01": {Value: []byte("true")}}},
		time.Now(), nil})
	view = ansi.Strip(m.View().Content)
	if !strings.Contains(view, "Started: bogus") || !strings.Contains(view, "cached return") {
		t.Fatalf("loaded detail lost raw metadata: %s", view)
	}
}

func TestJobsRowsKeepValidatedOrderAndRepeatHeaders(t *testing.T) {
	m, _, _ := openJobsFixture(t, 120, 25)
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
}

func TestJobsEnterStillInspectsSelectedJob(t *testing.T) {
	m, backend, _ := openJobsFixture(t, 120, 12)
	// The auto-read is in flight; enter focuses the detail without
	// duplicating the request.
	m, _ = stepKey(m, tea.KeyEnter)
	entry := m.jobDetails[fixtureJ1]
	if m.jobFocus != 1 || !entry.observation.Busy || entry.request != 1 {
		t.Fatal("explicit inspection duplicated the in-flight read")
	}
	// After the result is cached, enter starts a fresh explicit read.
	m = update(m, jobLoaded{"master-a", 1, fixtureJ1, okDetail(fixtureJ1), time.Now(), nil})
	m, _ = stepKey(m, tea.KeyEnter)
	entry = m.jobDetails[fixtureJ1]
	if !entry.observation.Busy || entry.request != 2 {
		t.Fatalf("cached job was not re-read explicitly: %+v", entry)
	}
	if got, want := backend.snapshot(), []string{fixtureJ1, fixtureJ2, fixtureJ3, fixtureJ1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("explicit re-read recorded %v; want %v", got, want)
	}
}
