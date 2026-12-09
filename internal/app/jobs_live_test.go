package app

import (
	"reflect"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"saltrtui/internal/events"
	"saltrtui/internal/jobs"
	"saltrtui/internal/ui"
)

func disconnectEventStream(t *testing.T, m Model) Model {
	t.Helper()
	next, _ := m.Update(eventNext{"master-a", m.eventGeneration, events.Update{}, false})
	return next.(Model)
}

func TestJobsMixedListingFeedbackLoopStaysBounded(t *testing.T) {
	items := []jobs.Summary{
		{JID: fixtureJ1, Function: "state.highstate"},
		{JID: fixtureJ2, Function: "runner.jobs.list_job"},
		{JID: fixtureJ3, Function: "runner.jobs.list_job_custom"},
	}
	m, backend, msgs := openJobsScheduled(t, items)
	if len(msgs) != 2 {
		t.Fatalf("useful cold reads = %d; want 2 (inspection record skipped)", len(msgs))
	}
	if got, want := backend.snapshot(), []string{fixtureJ1, fixtureJ3}; !reflect.DeepEqual(got, want) {
		t.Fatalf("cold reads = %v; want %v", got, want)
	}
	m = drainJobCompletions(m, msgs)
	backend.reset()
	// The detail calls themselves emit runner salt/run events and would add
	// inspection records to the next cache listing. Events must not enter Jobs
	// evidence, and later snapshots must not read the inspection row.
	m = feedRawEvent(t, m, "salt/run/"+fixtureJ2+"/new", `{"jid":"`+fixtureJ2+`","fun":"runner.jobs.list_job"}`)
	m = feedRawEvent(t, m, "salt/run/"+fixtureJ2+"/ret", `{"jid":"`+fixtureJ2+`","retcode":0,"success":true}`)
	if len(m.jobLive) != 0 {
		t.Fatalf("runner events entered Jobs evidence: %+v", m.jobLive)
	}
	for range 2 {
		var more []tea.Msg
		m, more = refreshJobsList(t, m, backend, items)
		if len(more) != 0 {
			t.Fatalf("refresh after runner loop read details: %v", more)
		}
	}
	if got := backend.snapshot(); len(got) != 0 {
		t.Fatalf("warm mixed refresh detail calls = %v", got)
	}
	if backend.listCount() != 2 {
		t.Fatalf("refresh list calls = %d; want 2", backend.listCount())
	}
	if _, ok := m.jobDetails[fixtureJ2]; ok {
		t.Fatal("inspection runner was read into the detail cache")
	}
	if len(m.jobDetails) != 2 || len(m.jobDetails) > maxRetainedJobs {
		t.Fatalf("detail state = %d; want 2 bounded meaningful rows", len(m.jobDetails))
	}
	if len(m.jobQueue) != 0 {
		t.Fatalf("warm mixed queue = %+v; want empty", m.jobQueue)
	}
	if len(m.jobList.Value) != len(items) || len(m.jobList.Value) > maxRetainedJobs {
		t.Fatalf("snapshot state = %d; want %d bounded rows", len(m.jobList.Value), len(items))
	}
}

func TestJobsDetailRefreshForcesFullRead(t *testing.T) {
	m, backend, msgs := openJobsScheduled(t, jobsFixtureItems())
	m = drainJobCompletions(m, msgs)
	backend.reset()
	m.jobFocus, m.selectedJob = 1, fixtureJ3
	m, more := stepKey(m, 'r')
	if got, want := backend.snapshot(), []string{fixtureJ3}; !reflect.DeepEqual(got, want) {
		t.Fatalf("detail r reads = %v; want %v", got, want)
	}
	if len(more) != 1 {
		t.Fatalf("detail r completion count = %d; want 1", len(more))
	}
	// A duplicate refresh while the read is still active is joined, not
	// duplicated. The completion message is applied only afterwards.
	if !m.jobDetails[fixtureJ3].observation.Busy {
		t.Fatal("detail refresh did not remain active")
	}
	next, second := m.Update(tea.KeyPressMsg{Code: 'r'})
	m = next.(Model)
	if second != nil {
		t.Fatal("duplicate detail refresh started another read")
	}
	m = drainJobCompletions(m, more)
	if m.jobBadge(fixtureJ3) != ui.JobOK {
		t.Fatalf("refreshed detail badge = %v; want OK", m.jobBadge(fixtureJ3))
	}
}

func TestJobsCloseCancelsActiveRead(t *testing.T) {
	items := []jobs.Summary{{JID: fixtureJ1, Function: "test.ping"}}
	backend := newBlockingJobs(items)
	m := NewWithEvents(fakeGateway{}, backend, nil, fakeEvents{}, "master-a", true)
	m = update(m, tea.WindowSizeMsg{Width: 120, Height: 25})
	m = press(m, 'j')
	next, cmd := m.Update(jobsLoaded{"master-a", 1, items, time.Now(), nil})
	m = next.(Model)
	results := make(chan tea.Msg, 1)
	go func() { results <- cmd() }()
	select {
	case <-backend.started:
	case <-time.After(2 * time.Second):
		t.Fatal("read did not start")
	}
	m.Close()
	select {
	case msg := <-results:
		loaded, ok := msg.(jobLoaded)
		if !ok || loaded.err == nil {
			t.Fatalf("cancelled read result = %#v; want a context error", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Model.Close did not cancel the active read")
	}
}

func TestLiveNewAndReturnEvidence(t *testing.T) {
	m := newEventModel(t)
	m = feedJobNew(t, m, fixtureJ1, "web-01")
	if badge := m.jobBadge(fixtureJ1); badge != ui.JobUnknown {
		t.Fatalf("new without returns badge = %v; want UNKNOWN", badge)
	}
	m = feedJobReturn(t, m, fixtureJ1, "web-01", boolPtr(true), intPtr(0))
	if badge := m.jobBadge(fixtureJ1); badge != ui.JobOK {
		t.Fatalf("complete positive live evidence badge = %v; want OK", badge)
	}

	// Ret-before-new is retained and becomes conclusive once new arrives.
	m = feedJobReturn(t, m, fixtureJ2, "web-01", boolPtr(true), intPtr(0))
	if badge := m.jobBadge(fixtureJ2); badge != ui.JobUnknown {
		t.Fatalf("ret-before-new badge = %v; want UNKNOWN", badge)
	}
	m = feedJobNew(t, m, fixtureJ2, "web-01")
	if badge := m.jobBadge(fixtureJ2); badge != ui.JobOK {
		t.Fatalf("ret-before-new completion badge = %v; want OK", badge)
	}
}

func TestLiveGapTaintsInconclusivePositiveEvidence(t *testing.T) {
	m := newEventModel(t)
	m = feedJobNew(t, m, fixtureJ1, "web-01", "web-02")
	m = feedJobReturn(t, m, fixtureJ1, "web-01", boolPtr(true), intPtr(0))
	if badge := m.jobBadge(fixtureJ1); badge != ui.JobUnknown {
		t.Fatalf("incomplete live evidence badge = %v; want UNKNOWN", badge)
	}
	m = disconnectEventStream(t, m)
	m.restartEvents()
	m = feedJobReturn(t, m, fixtureJ1, "web-02", boolPtr(true), intPtr(0))
	if badge := m.jobBadge(fixtureJ1); badge != ui.JobUnknown {
		t.Fatalf("post-gap positive evidence badge = %v; want UNKNOWN", badge)
	}
}

func TestLiveGapTaintsIncompleteEvidenceBehindCachedOK(t *testing.T) {
	m, backend, msgs := openJobsScheduled(t, []jobs.Summary{{JID: fixtureJ1, Function: "test.ping"}})
	m = drainJobCompletions(m, msgs)
	if badge := m.jobBadge(fixtureJ1); badge != ui.JobOK {
		t.Fatalf("cached fixture badge = %v; want OK", badge)
	}
	m = feedJobNew(t, m, fixtureJ1, "web-01", "web-02")
	m = feedJobReturn(t, m, fixtureJ1, "web-01", boolPtr(true), intPtr(0))
	m = disconnectEventStream(t, m)
	m.restartEvents()
	// A later successful detail refresh replaces the cached OK with UNKNOWN.
	backend.detail[fixtureJ1] = unknownDetail(fixtureJ1)
	m.jobFocus, m.selectedJob = 1, fixtureJ1
	m, more := stepKey(m, 'r')
	if len(more) != 1 {
		t.Fatalf("cached refresh completions = %d; want 1", len(more))
	}
	m, _ = step(m, more[0])
	if badge := m.jobBadge(fixtureJ1); badge != ui.JobUnknown {
		t.Fatalf("incomplete post-gap live evidence badge = %v; want UNKNOWN", badge)
	}
	// The final pre-gap expected return arrives after the gap. The live
	// evidence was incomplete at gap time and must stay tainted.
	m = feedJobReturn(t, m, fixtureJ1, "web-02", boolPtr(true), intPtr(0))
	if badge := m.jobBadge(fixtureJ1); badge != ui.JobUnknown {
		t.Fatalf("post-gap completion produced %v; want UNKNOWN", badge)
	}
}

func TestLiveGapDoesNotDowngradeConclusiveOutcome(t *testing.T) {
	m := newEventModel(t)
	m = feedJobNew(t, m, fixtureJ1, "web-01")
	m = feedJobReturn(t, m, fixtureJ1, "web-01", boolPtr(true), intPtr(0))
	m = disconnectEventStream(t, m)
	if badge := m.jobBadge(fixtureJ1); badge != ui.JobOK {
		t.Fatalf("conclusive live outcome was downgraded by a later gap: %v", badge)
	}
}

func TestLiveExplicitFailureDominatesGaps(t *testing.T) {
	m := newEventModel(t)
	m = feedJobNew(t, m, fixtureJ1, "web-01")
	m = feedJobReturn(t, m, fixtureJ1, "web-01", boolPtr(false), intPtr(1))
	if badge := m.jobBadge(fixtureJ1); badge != ui.JobFail {
		t.Fatalf("explicit failure badge = %v; want FAIL", badge)
	}
	m = disconnectEventStream(t, m)
	if badge := m.jobBadge(fixtureJ1); badge != ui.JobFail {
		t.Fatalf("gap downgraded an explicit failure: %v", badge)
	}

	m = newEventModel(t)
	m = feedJobNew(t, m, fixtureJ2, "web-01", "web-02")
	m = feedJobReturn(t, m, fixtureJ2, "web-01", boolPtr(true), intPtr(0))
	m = disconnectEventStream(t, m)
	m.restartEvents()
	m = feedJobReturn(t, m, fixtureJ2, "web-02", boolPtr(false), intPtr(0))
	if badge := m.jobBadge(fixtureJ2); badge != ui.JobFail {
		t.Fatalf("post-gap failure badge = %v; want FAIL", badge)
	}
}

func TestLiveMalformedEvidenceCannotProduceOK(t *testing.T) {
	// A returned minion that disagrees with the event tag taints the JID.
	m := newEventModel(t)
	m = feedJobNew(t, m, fixtureJ1, "web-01")
	m = feedRawEvent(t, m, "salt/job/"+fixtureJ1+"/ret/web-01", `{"jid":"`+fixtureJ1+`","id":"other","success":true,"retcode":0}`)
	m = feedJobReturn(t, m, fixtureJ1, "web-01", boolPtr(true), intPtr(0))
	if badge := m.jobBadge(fixtureJ1); badge != ui.JobUnknown {
		t.Fatalf("mismatched minion evidence badge = %v; want UNKNOWN", badge)
	}

	// A mismatched data JID taints both the tag JID and the claimed JID.
	m = feedRawEvent(t, m, "salt/job/"+fixtureJ2+"/new", `{"jid":"`+fixtureJ3+`","minions":["web-01"]}`)
	m = feedJobNew(t, m, fixtureJ2, "web-01")
	m = feedJobReturn(t, m, fixtureJ2, "web-01", boolPtr(true), intPtr(0))
	if badge := m.jobBadge(fixtureJ2); badge != ui.JobUnknown {
		t.Fatalf("mismatched JID evidence badge = %v; want UNKNOWN", badge)
	}
	m = feedJobNew(t, m, fixtureJ3, "web-01")
	m = feedJobReturn(t, m, fixtureJ3, "web-01", boolPtr(true), intPtr(0))
	if badge := m.jobBadge(fixtureJ3); badge != ui.JobUnknown {
		t.Fatalf("claimed mismatched JID badge = %v; want UNKNOWN", badge)
	}

	// Malformed new payload and invalid minion IDs taint permanently.
	m = feedRawEvent(t, m, "salt/job/"+fixtureJ4+"/new", `{"jid":"`+fixtureJ4+`","minions":"not-a-list"}`)
	m = feedJobNew(t, m, fixtureJ4, "web-01")
	m = feedJobReturn(t, m, fixtureJ4, "web-01", boolPtr(true), intPtr(0))
	if badge := m.jobBadge(fixtureJ4); badge != ui.JobUnknown {
		t.Fatalf("malformed new evidence badge = %v; want UNKNOWN", badge)
	}
	m = feedJobNew(t, m, fixtureJ5, "")
	if badge := m.jobBadge(fixtureJ5); badge != ui.JobUnknown {
		t.Fatalf("invalid expected minion badge = %v; want UNKNOWN", badge)
	}
}

func TestLiveDuplicateReturnsAndExpectedExpansion(t *testing.T) {
	m := newEventModel(t)
	m = feedJobNew(t, m, fixtureJ1, "web-01")
	m = feedJobReturn(t, m, fixtureJ1, "web-01", boolPtr(true), intPtr(0))
	m = feedJobReturn(t, m, fixtureJ1, "web-01", boolPtr(false), intPtr(0))
	if badge := m.jobBadge(fixtureJ1); badge != ui.JobFail {
		t.Fatalf("duplicate positive-then-failure badge = %v; want FAIL", badge)
	}

	m = feedJobNew(t, m, fixtureJ2, "web-01")
	m = feedJobReturn(t, m, fixtureJ2, "web-01", boolPtr(false), intPtr(0))
	m = feedJobReturn(t, m, fixtureJ2, "web-01", boolPtr(true), intPtr(0))
	if badge := m.jobBadge(fixtureJ2); badge != ui.JobFail {
		t.Fatalf("duplicate failure-then-positive badge = %v; want FAIL", badge)
	}

	m = feedJobNew(t, m, fixtureJ3, "web-01")
	m = feedJobReturn(t, m, fixtureJ3, "web-01", boolPtr(true), intPtr(0))
	m = feedJobNew(t, m, fixtureJ3, "web-01", "web-02")
	if badge := m.jobBadge(fixtureJ3); badge != ui.JobUnknown {
		t.Fatalf("expanded expected set badge = %v; want UNKNOWN", badge)
	}
	m = feedJobReturn(t, m, fixtureJ3, "web-02", boolPtr(true), intPtr(0))
	if badge := m.jobBadge(fixtureJ3); badge != ui.JobOK {
		t.Fatalf("completed expanded expected set badge = %v; want OK", badge)
	}

	m = feedJobNew(t, m, fixtureJ4, "web-01")
	m = feedJobReturn(t, m, fixtureJ4, "web-01", boolPtr(true), intPtr(0))
	m = feedJobReturn(t, m, fixtureJ4, "extra", boolPtr(false), intPtr(0))
	if badge := m.jobBadge(fixtureJ4); badge != ui.JobFail {
		t.Fatalf("additional failed minion badge = %v; want FAIL", badge)
	}
}

func TestLiveEvidenceSurvivesSnapshotReconcile(t *testing.T) {
	m := newEventModel(t)
	m = feedJobNew(t, m, fixtureJ4, "web-01")
	m = feedJobReturn(t, m, fixtureJ4, "web-01", boolPtr(true), intPtr(0))
	snapshot := []jobs.Summary{
		{JID: fixtureJ1, Function: "state.highstate"},
		{JID: fixtureJ4, Function: "grains.items"},
	}
	m = update(m, jobsLoaded{"master-a", m.jobRequest, snapshot, time.Now(), nil})
	if badge := m.jobBadge(fixtureJ4); badge != ui.JobOK {
		t.Fatalf("snapshot arrival lost live evidence: %v", badge)
	}
	if _, ok := m.jobLive[fixtureJ4]; !ok {
		t.Fatal("snapshot arrival deleted live evidence")
	}
	for _, task := range m.jobQueue {
		if task.jid == fixtureJ4 {
			t.Fatal("conclusive live evidence was queued for a detail read")
		}
	}
	// Snapshot before ret: cached history arrives first, live evidence later.
	m = feedJobNew(t, m, fixtureJ1, "web-01")
	m = feedJobReturn(t, m, fixtureJ1, "web-01", boolPtr(true), intPtr(0))
	if badge := m.jobBadge(fixtureJ1); badge != ui.JobOK {
		t.Fatalf("snapshot-before-ret badge = %v; want OK", badge)
	}
	// A second accepted snapshot must not clear either evidence set.
	m = update(m, jobsLoaded{"master-a", m.jobRequest, snapshot, time.Now(), nil})
	if badge := m.jobBadge(fixtureJ4); badge != ui.JobOK {
		t.Fatalf("second snapshot lost live evidence: %v", badge)
	}
}

func TestLiveEvidenceMergesWithCachedDetail(t *testing.T) {
	// Detail-before-ret: an explicit failure survives later positive live data.
	m, _, msgs := openJobsScheduled(t, []jobs.Summary{{JID: fixtureJ1, Function: "test.ping"}})
	failed := jobMessage(t, msgs, fixtureJ1)
	failed.value = failDetail(fixtureJ1)
	m, _ = step(m, failed)
	if badge := m.jobBadge(fixtureJ1); badge != ui.JobFail {
		t.Fatalf("cached failure badge = %v; want FAIL", badge)
	}
	m = feedJobNew(t, m, fixtureJ1, "web-01")
	m = feedJobReturn(t, m, fixtureJ1, "web-01", boolPtr(true), intPtr(0))
	if badge := m.jobBadge(fixtureJ1); badge != ui.JobFail {
		t.Fatalf("live success erased cached failure: %v", badge)
	}

	// Ret-before-detail: an older detail completion must not erase live OK.
	m, _, msgs = openJobsScheduled(t, []jobs.Summary{{JID: fixtureJ2, Function: "test.ping"}})
	m = feedJobNew(t, m, fixtureJ2, "web-01")
	m = feedJobReturn(t, m, fixtureJ2, "web-01", boolPtr(true), intPtr(0))
	if badge := m.jobBadge(fixtureJ2); badge != ui.JobOK {
		t.Fatalf("live-before-detail badge = %v; want OK", badge)
	}
	older := jobMessage(t, msgs, fixtureJ2)
	older.value = unknownDetail(fixtureJ2)
	m, _ = step(m, older)
	if badge := m.jobBadge(fixtureJ2); badge != ui.JobOK {
		t.Fatalf("older UNKNOWN detail erased live OK: %v", badge)
	}
	if _, ok := m.jobLive[fixtureJ2]; !ok {
		t.Fatal("older detail completion deleted live evidence")
	}
	if m.jobDetails[fixtureJ2].observation.At.IsZero() {
		t.Fatal("older detail completion was not cached")
	}
}

func TestLiveConsumesOnlyExactJobTags(t *testing.T) {
	m := newEventModel(t)
	for _, event := range []struct{ tag, data string }{
		{"salt/job/" + fixtureJ1 + "/new/extra", `{"minions":["web-01"]}`},
		{"salt/job/" + fixtureJ1 + "/ret", `{"success":true}`},
		{"salt/job/" + fixtureJ1 + "/ret/web-01/extra", `{"id":"web-01","success":true}`},
		{"salt/run/" + fixtureJ1 + "/new", `{"minions":["web-01"]}`},
		{"salt/minion/" + fixtureJ1 + "/start", `{}`},
	} {
		m = feedRawEvent(t, m, event.tag, event.data)
	}
	if len(m.jobLive) != 0 {
		t.Fatalf("non-Jobs events created live evidence: %+v", m.jobLive)
	}
	m = feedJobNew(t, m, fixtureJ1, "web-01")
	if len(m.jobLive) != 1 {
		t.Fatalf("valid new event was ignored: %+v", m.jobLive)
	}
}
