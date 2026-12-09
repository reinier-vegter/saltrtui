package app

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"saltrtui/internal/events"
	"saltrtui/internal/jobs"
)

// openArmedJobs creates a Jobs model whose first accepted snapshot has armed
// automatic list updates. The snapshot's detail command tree is not executed;
// list-refresh tests only need the retained snapshot and the armed flag.
func openArmedJobs(t *testing.T, items []jobs.Summary) (Model, *recordingJobs) {
	t.Helper()
	backend := newRecordingJobs(items)
	m := NewWithEvents(fakeGateway{}, backend, nil, fakeEvents{}, "master-a", true)
	m = update(m, tea.WindowSizeMsg{Width: 120, Height: 25})
	m = press(m, 'j')
	m = update(m, jobsLoaded{m.context, m.jobRequest, items, time.Now(), nil})
	if !m.jobOpened || !m.jobRefreshArmed {
		t.Fatalf("fixture not armed: opened=%t armed=%t", m.jobOpened, m.jobRefreshArmed)
	}
	backend.reset()
	return m, backend
}

func setJobsItems(backend *recordingJobs, items []jobs.Summary) {
	backend.mu.Lock()
	backend.items = append([]jobs.Summary(nil), items...)
	backend.mu.Unlock()
}

func feedEventCmd(t *testing.T, m Model, tag, data string) (Model, tea.Cmd) {
	t.Helper()
	next, cmd := m.Update(eventNext{m.context, m.eventGeneration, events.Update{
		Record: events.Record{Tag: tag, Data: json.RawMessage(data), Observed: time.Now()},
	}, true})
	return next.(Model), cmd
}

func jobsNewData(t *testing.T, jid string, minions ...string) string {
	t.Helper()
	data, err := json.Marshal(map[string]any{"jid": jid, "minions": minions, "fun": "test.ping"})
	if err != nil {
		t.Fatal(err)
	}
	return string(data)
}

func feedJobNewCmd(t *testing.T, m Model, jid string, minions ...string) (Model, tea.Cmd) {
	t.Helper()
	return feedEventCmd(t, m, "salt/job/"+jid+"/new", jobsNewData(t, jid, minions...))
}

// tickJobsRefresh injects the one-shot timer message and executes the list
// command it dispatches. No sleeps are involved.
func tickJobsRefresh(t *testing.T, m Model, generation int) (Model, []tea.Msg) {
	t.Helper()
	return step(m, jobRefreshTick{m.context, generation})
}

func jobsLoadedFrom(t *testing.T, msgs []tea.Msg) jobsLoaded {
	t.Helper()
	for _, msg := range msgs {
		if loaded, ok := msg.(jobsLoaded); ok {
			return loaded
		}
	}
	t.Fatalf("no jobsLoaded in %v", msgs)
	return jobsLoaded{}
}

func TestJobsEventRefreshDelayedListAndAcceptedRow(t *testing.T) {
	base := []jobs.Summary{{JID: fixtureJ1, Function: "test.ping", Target: "web-*"}}
	m, backend := openArmedJobs(t, base)
	newJID := "20260927000000000000"

	m, cmd := feedJobNewCmd(t, m, newJID, "web-01")
	if cmd == nil || !m.jobRefreshTimer {
		t.Fatal("valid new event did not schedule the one-shot timer")
	}
	if got := backend.listCount(); got != 0 {
		t.Fatalf("event launched %d immediate list calls", got)
	}
	// The command batches the timer with the continued listener wait; executing
	// the outer command must not perform list I/O.
	value := cmd()
	batch, ok := value.(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatalf("event command = %#v; want timer + waitEvent batch", value)
	}
	if got := backend.listCount(); got != 0 {
		t.Fatalf("event command performed %d list calls", got)
	}
	if m.jobRetained(newJID) {
		t.Fatal("notified row appeared before a cache snapshot")
	}

	setJobsItems(backend, append(append([]jobs.Summary(nil), base...), jobs.Summary{JID: newJID, Function: "test.ping", Target: "web-*"}))
	generation := m.jobRefreshGeneration
	m, msgs := tickJobsRefresh(t, m, generation)
	loaded := jobsLoadedFrom(t, msgs)
	if m.jobRetained(newJID) {
		t.Fatal("row appeared before the list result was accepted")
	}
	m = update(m, loaded)
	if !m.jobRetained(newJID) {
		t.Fatal("accepted snapshot did not add the new row")
	}
	if m.jobNotificationIndex(newJID) >= 0 {
		t.Fatal("notification survived the snapshot that contains it")
	}
	if m.jobRefreshTimer {
		t.Fatal("timer remained after a fully covered batch")
	}
	if got := backend.listCount(); got != 1 {
		t.Fatalf("list calls = %d; want 1", got)
	}
}

func TestJobsEventRefreshActivation(t *testing.T) {
	m := newEventModel(t)
	before := "20260927000000000001"
	m, _ = feedJobNewCmd(t, m, before, "web-01")
	if m.jobRefreshTimer || len(m.jobNotify) != 0 {
		t.Fatalf("pre-open event created list-trigger state: timer=%t notify=%v", m.jobRefreshTimer, m.jobNotify)
	}
	if _, ok := m.jobLive[before]; !ok {
		t.Fatal("pre-open event lost bounded badge evidence")
	}

	m = press(m, 'j')
	if m.jobRequest != 1 || !m.jobList.Busy || !m.jobOpened {
		t.Fatalf("initial load state request=%d busy=%t opened=%t", m.jobRequest, m.jobList.Busy, m.jobOpened)
	}
	during := "20260927000000000002"
	m, _ = feedJobNewCmd(t, m, during, "web-01")
	if m.jobRefreshTimer {
		t.Fatal("event during initial load started an independent request")
	}
	if m.jobNotificationIndex(during) < 0 {
		t.Fatal("notification during initial load was not retained")
	}
	if m.jobRequest != 1 {
		t.Fatalf("initial load request changed to %d", m.jobRequest)
	}
	m = update(m, jobsLoaded{m.context, 1, []jobs.Summary{{JID: during, Function: "test.ping"}}, time.Now(), nil})
	if !m.jobRefreshArmed || m.jobNotificationIndex(during) >= 0 || m.jobRefreshTimer {
		t.Fatalf("initial success arm/reconcile failed: armed=%t notify=%v timer=%t", m.jobRefreshArmed, m.jobNotify, m.jobRefreshTimer)
	}

	// An initial-load failure leaves automatic refresh unarmed; only r arms it.
	failed := NewWithEvents(fakeGateway{}, newRecordingJobs(nil), nil, fakeEvents{}, "master-a", true)
	failed = update(failed, tea.WindowSizeMsg{Width: 120, Height: 25})
	failed = press(failed, 'j')
	failed = update(failed, jobsLoaded{failed.context, failed.jobRequest, nil, time.Time{}, errors.New("denied")})
	if failed.jobRefreshArmed || !failed.jobRefreshHeld {
		t.Fatalf("failed initial load armed=%t held=%t", failed.jobRefreshArmed, failed.jobRefreshHeld)
	}
	after := "20260927000000000003"
	failed, _ = feedJobNewCmd(t, failed, after, "web-01")
	if failed.jobRefreshTimer {
		t.Fatal("unarmed failed model started an automatic request")
	}
	if failed.jobNotificationIndex(after) < 0 {
		t.Fatal("notification after failed initial load was not retained")
	}
	failed, msgs := stepPress(failed, 'r')
	if len(msgs) != 1 {
		t.Fatalf("manual r launched %d list requests; want 1", len(msgs))
	}
	failed = update(failed, jobsLoadedFrom(t, msgs))
	if !failed.jobRefreshArmed || failed.jobRefreshHeld {
		t.Fatalf("manual recovery armed=%t held=%t", failed.jobRefreshArmed, failed.jobRefreshHeld)
	}
}

func TestJobsEventRefreshCommandKeepsListenerWait(t *testing.T) {
	m, backend := openArmedJobs(t, nil)
	jid := "20260927000000000005"
	m, cmd := feedJobNewCmd(t, m, jid, "web-01")
	if cmd == nil || !m.jobRefreshTimer {
		t.Fatal("event did not return a combined command and timer")
	}
	value := cmd()
	batch, ok := value.(tea.BatchMsg)
	if !ok || len(batch) != 2 {
		t.Fatalf("event command batch = %#v; want refresh timer plus waitEvent", value)
	}
	if backend.listCount() != 0 {
		t.Fatalf("combined command performed %d list calls", backend.listCount())
	}
}

func TestJobsEventRefreshCoverageAndPostDispatch(t *testing.T) {
	base := []jobs.Summary{{JID: fixtureJ1, Function: "test.ping"}}
	m, backend := openArmedJobs(t, base)
	a := "20260927000000000011"
	b := "20260927000000000012"
	c := "20260927000000000013"

	m, cmd := feedJobNewCmd(t, m, a, "web-01")
	if cmd == nil {
		t.Fatal("first event did not schedule")
	}
	generation := m.jobRefreshGeneration
	m, _ = feedJobNewCmd(t, m, b, "web-01")
	if m.jobRefreshGeneration != generation || !m.jobRefreshTimer {
		t.Fatal("second event extended or duplicated the batch timer")
	}

	setJobsItems(backend, append(append([]jobs.Summary(nil), base...), jobs.Summary{JID: a, Function: "test.ping"}))
	m, msgs := tickJobsRefresh(t, m, generation)
	loaded := jobsLoadedFrom(t, msgs)
	if len(m.jobNotify) != 2 || m.jobNotify[0].state != jobNotifyCovered || m.jobNotify[1].state != jobNotifyCovered {
		t.Fatalf("dispatch coverage = %+v", m.jobNotify)
	}
	// Event C arrives after dispatch and must not join the fixed coverage.
	m, cmd = feedJobNewCmd(t, m, c, "web-01")
	if cmd == nil || !m.jobRefreshTimer {
		t.Fatal("post-dispatch event did not schedule its own batch")
	}
	nextGeneration := m.jobRefreshGeneration
	m = update(m, loaded)

	if m.jobNotificationIndex(a) >= 0 {
		t.Fatal("covered row found in the snapshot was not cleared")
	}
	if idx := m.jobNotificationIndex(b); idx < 0 || m.jobNotify[idx].state != jobNotifyMissing {
		t.Fatalf("covered miss state = %+v", m.jobNotify)
	}
	if idx := m.jobNotificationIndex(c); idx < 0 || m.jobNotify[idx].state != jobNotifyPending {
		t.Fatalf("post-dispatch state = %+v", m.jobNotify)
	}
	if got := backend.listCount(); got != 1 {
		t.Fatalf("covered miss started %d list calls; want 1", got)
	}

	setJobsItems(backend, append(append([]jobs.Summary(nil), base...), jobs.Summary{JID: a, Function: "test.ping"}, jobs.Summary{JID: c, Function: "test.ping"}))
	m, msgs = tickJobsRefresh(t, m, nextGeneration)
	m = update(m, jobsLoadedFrom(t, msgs))
	if m.jobNotificationIndex(c) >= 0 {
		t.Fatal("post-dispatch row was not cleared after its own snapshot")
	}
	if idx := m.jobNotificationIndex(b); idx < 0 || m.jobNotify[idx].state != jobNotifyMissing {
		t.Fatalf("miss was rearmed or cleared unexpectedly: %+v", m.jobNotify)
	}
	if m.jobRefreshTimer {
		t.Fatal("missing entry scheduled an automatic follow-up")
	}
	if got := backend.listCount(); got != 2 {
		t.Fatalf("list calls = %d; want 2 (one per batch)", got)
	}
}

func TestJobsEventRefreshBurstCoalescingAndBusyTick(t *testing.T) {
	m, backend := openArmedJobs(t, nil)
	var first []jobs.Summary
	for i := range 10 {
		jid := fmt.Sprintf("202609270000%08d", i)
		first = append(first, jobs.Summary{JID: jid, Function: "test.ping"})
		m, _ = feedJobNewCmd(t, m, jid, "web-01")
		if i == 0 {
			if !m.jobRefreshTimer {
				t.Fatal("first burst event did not schedule")
			}
			continue
		}
		if !m.jobRefreshTimer {
			t.Fatalf("burst event %d lost the timer", i)
		}
	}
	if len(m.jobNotify) != 10 || !m.jobRefreshTimer {
		t.Fatalf("burst state notify=%d timer=%t", len(m.jobNotify), m.jobRefreshTimer)
	}
	generation := m.jobRefreshGeneration
	setJobsItems(backend, first)
	m, msgs := tickJobsRefresh(t, m, generation)
	loaded := jobsLoadedFrom(t, msgs)
	if m.jobRequest != 2 || backend.listCount() != 1 {
		t.Fatalf("burst dispatched request=%d calls=%d; want 2/1", m.jobRequest, backend.listCount())
	}

	var second []jobs.Summary
	for i := 10; i < 15; i++ {
		jid := fmt.Sprintf("202609270000%08d", i)
		second = append(second, jobs.Summary{JID: jid, Function: "test.ping"})
		m, _ = feedJobNewCmd(t, m, jid, "web-01")
		if !m.jobRefreshTimer {
			t.Fatalf("post-dispatch event %d did not schedule the next batch", i)
		}
	}
	nextGeneration := m.jobRefreshGeneration
	// A valid tick while the list request is busy drops nothing and starts no
	// second request.
	m, msgs = tickJobsRefresh(t, m, nextGeneration)
	if len(msgs) != 0 || m.jobRequest != 2 || backend.listCount() != 1 {
		t.Fatalf("busy tick request=%d calls=%d msgs=%v", m.jobRequest, backend.listCount(), msgs)
	}
	if m.jobRefreshTimer || !m.jobHasPendingNotification() {
		t.Fatal("busy tick dropped pending work or left a dead timer")
	}

	m = update(m, loaded)
	if m.jobMissingNotificationCount() != 0 || !m.jobRefreshTimer {
		t.Fatalf("accepted burst reconcile missing=%d timer=%t", m.jobMissingNotificationCount(), m.jobRefreshTimer)
	}
	if len(m.jobNotify) != 5 {
		t.Fatalf("uncovered post-dispatch work = %d; want 5", len(m.jobNotify))
	}
	// Busy completion reconciles the uncovered events with one new timer.
	generation = m.jobRefreshGeneration
	setJobsItems(backend, append(append([]jobs.Summary(nil), first...), second...))
	m, msgs = tickJobsRefresh(t, m, generation)
	m = update(m, jobsLoadedFrom(t, msgs))
	if len(m.jobNotify) != 0 || m.jobRefreshTimer {
		t.Fatalf("final batch state notify=%v timer=%t", m.jobNotify, m.jobRefreshTimer)
	}
	if backend.listCount() != 2 {
		t.Fatalf("list calls = %d; want 2", backend.listCount())
	}
}

func TestJobsEventRefreshMissingIsTerminalAndLaterSnapshotClears(t *testing.T) {
	m, backend := openArmedJobs(t, nil)
	a := "20260927000000000021"
	b := "20260927000000000022"
	m, cmd := feedJobNewCmd(t, m, a, "web-01")
	if cmd == nil {
		t.Fatal("no timer")
	}
	m, msgs := tickJobsRefresh(t, m, m.jobRefreshGeneration)
	m = update(m, jobsLoadedFrom(t, msgs))
	if idx := m.jobNotificationIndex(a); idx < 0 || m.jobNotify[idx].state != jobNotifyMissing {
		t.Fatalf("covered miss = %+v", m.jobNotify)
	}
	if m.jobRefreshTimer || backend.listCount() != 1 {
		t.Fatal("missing entry started an automatic follow-up")
	}
	notice := m.jobsNotice()
	if !strings.Contains(notice, "latest 50-job snapshot") || strings.Contains(notice, "raw cache") || strings.Contains(notice, "not in the cache") {
		t.Fatalf("missing notice wording = %q", notice)
	}

	m, _ = feedJobNewCmd(t, m, a, "web-01")
	if m.jobRefreshTimer || backend.listCount() != 1 {
		t.Fatal("duplicate new rearmed a missing entry")
	}

	m, cmd = feedJobNewCmd(t, m, b, "web-01")
	if cmd == nil {
		t.Fatal("unrelated event did not schedule")
	}
	setJobsItems(backend, []jobs.Summary{{JID: a, Function: "test.ping"}})
	m, msgs = tickJobsRefresh(t, m, m.jobRefreshGeneration)
	m = update(m, jobsLoadedFrom(t, msgs))
	if m.jobNotificationIndex(a) >= 0 {
		t.Fatal("a later snapshot did not clear the old missing entry")
	}
	if idx := m.jobNotificationIndex(b); idx < 0 || m.jobNotify[idx].state != jobNotifyMissing {
		t.Fatalf("new miss state = %+v", m.jobNotify)
	}
}

func TestJobsEventRefreshFailureSuspendsUntilManualRecovery(t *testing.T) {
	base := []jobs.Summary{{JID: fixtureJ1, Function: "test.ping"}}
	m, backend := openArmedJobs(t, base)
	lastGood := append([]jobs.Summary(nil), m.jobList.Value...)
	a := "20260927000000000031"
	b := "20260927000000000032"
	m, cmd := feedJobNewCmd(t, m, a, "web-01")
	if cmd == nil {
		t.Fatal("no timer")
	}
	generation := m.jobRefreshGeneration
	m, msgs := tickJobsRefresh(t, m, generation)
	loaded := jobsLoadedFrom(t, msgs)
	loaded.err = errors.New("denied")
	m = update(m, loaded)
	if !m.jobRefreshHeld || m.jobRefreshArmed == false {
		t.Fatalf("failure held=%t armed=%t", m.jobRefreshHeld, m.jobRefreshArmed)
	}
	if len(m.jobList.Value) != len(lastGood) || m.jobList.Err == nil {
		t.Fatal("failure discarded the last-good snapshot or error state")
	}
	if idx := m.jobNotificationIndex(a); idx < 0 || m.jobNotify[idx].state != jobNotifyWaiting {
		t.Fatalf("unresolved notification = %+v", m.jobNotify)
	}
	if m.jobRefreshTimer {
		t.Fatal("failure left a timer armed")
	}
	m, _ = feedJobNewCmd(t, m, b, "web-01")
	if m.jobRefreshTimer {
		t.Fatal("event while suspended scheduled a call")
	}
	if idx := m.jobNotificationIndex(b); idx < 0 || m.jobNotify[idx].state != jobNotifyWaiting {
		t.Fatalf("event while suspended state = %+v", m.jobNotify)
	}
	// A stale or fresh tick cannot call Salt while suspended.
	_, msgs = tickJobsRefresh(t, m, generation)
	if len(msgs) != 0 || backend.listCount() != 1 {
		t.Fatalf("suspended tick calls = %d msgs=%v", backend.listCount(), msgs)
	}
	setJobsItems(backend, []jobs.Summary{{JID: a, Function: "test.ping"}, {JID: b, Function: "test.ping"}})
	m, msgs = stepPress(m, 'r')
	if len(msgs) != 1 {
		t.Fatalf("manual recovery launches = %d; want 1", len(msgs))
	}
	m = update(m, jobsLoadedFrom(t, msgs))
	if m.jobRefreshHeld || !m.jobRefreshArmed {
		t.Fatalf("manual recovery held=%t armed=%t", m.jobRefreshHeld, m.jobRefreshArmed)
	}
	if len(m.jobNotify) != 0 || backend.listCount() != 2 {
		t.Fatalf("recovery notify=%v calls=%d; want empty/2", m.jobNotify, backend.listCount())
	}
}

func TestJobsEventRefreshManualStartsAndJoinsWithoutExpandingCoverage(t *testing.T) {
	m, backend := openArmedJobs(t, nil)
	a := "20260927000000000041"
	b := "20260927000000000042"
	m, cmd := feedJobNewCmd(t, m, a, "web-01")
	if cmd == nil {
		t.Fatal("no timer")
	}
	staleGeneration := m.jobRefreshGeneration
	m, msgs := stepPress(m, 'r')
	if m.jobRefreshTimer {
		t.Fatal("manual r did not invalidate the pending timer")
	}
	if len(msgs) != 1 || backend.listCount() != 1 {
		t.Fatalf("manual r calls = %d msgs=%d; want 1/1", backend.listCount(), len(msgs))
	}
	// The invalidated timer cannot dispatch a second request.
	m = update(m, jobsLoadedFrom(t, msgs))
	_, msgs = tickJobsRefresh(t, m, staleGeneration)
	if len(msgs) != 0 || backend.listCount() != 1 {
		t.Fatal("stale event timer survived manual refresh")
	}

	// Start an automatic request, add a post-dispatch event, then join with r.
	m, backend = openArmedJobs(t, nil)
	m, cmd = feedJobNewCmd(t, m, a, "web-01")
	if cmd == nil {
		t.Fatal("no timer")
	}
	setJobsItems(backend, []jobs.Summary{{JID: a, Function: "test.ping"}})
	m, msgs = tickJobsRefresh(t, m, m.jobRefreshGeneration)
	inFlight := jobsLoadedFrom(t, msgs)
	m, cmd = feedJobNewCmd(t, m, b, "web-01")
	if cmd == nil {
		t.Fatal("post-dispatch event did not schedule")
	}
	next, joinCmd := m.Update(tea.KeyPressMsg{Code: 'r'})
	m = next.(Model)
	if joinCmd != nil {
		t.Fatal("joined list refresh returned an extra command")
	}
	if !m.jobListManual {
		t.Fatal("joined manual r was not recorded")
	}
	if m.jobNotificationIndex(b) < 0 || m.jobNotify[m.jobNotificationIndex(b)].state != jobNotifyPending {
		t.Fatalf("join expanded fixed coverage: %+v", m.jobNotify)
	}
	m = update(m, inFlight)
	if m.jobNotificationIndex(a) >= 0 {
		t.Fatal("covered event was not cleared by the joined snapshot")
	}
	if idx := m.jobNotificationIndex(b); idx < 0 || m.jobNotify[idx].state != jobNotifyPending {
		t.Fatalf("post-dispatch event after join = %+v", m.jobNotify)
	}
	if !m.jobRefreshTimer {
		t.Fatal("manual success did not keep eligible post-dispatch work")
	}

	// Detail-focused r remains a detail read and never starts list I/O.
	m, backend, initial := openJobsScheduled(t, []jobs.Summary{{JID: fixtureJ1, Function: "test.ping"}})
	m = drainJobCompletions(m, initial)
	backend.reset()
	m.jobFocus, m.selectedJob = 1, fixtureJ1
	m, msgs = stepPress(m, 'r')
	if backend.listCount() != 0 {
		t.Fatalf("detail r launched %d list calls", backend.listCount())
	}
	if len(msgs) != 1 {
		t.Fatalf("detail r completions = %d; want 1", len(msgs))
	}
}

func TestJobNotificationsDuplicateStatesAndOverflow(t *testing.T) {
	m, backend := openArmedJobs(t, nil)
	a := "20260927000000000051"
	b := "20260927000000000052"
	m, cmd := feedJobNewCmd(t, m, a, "web-01")
	if cmd == nil {
		t.Fatal("no timer")
	}
	generation := m.jobRefreshGeneration
	// Pending duplicate.
	m, _ = feedJobNewCmd(t, m, a, "web-01")
	if len(m.jobNotify) != 1 || m.jobRefreshGeneration != generation || !m.jobRefreshTimer {
		t.Fatal("pending duplicate changed timer or notifications")
	}
	// In-flight duplicate.
	m, msgs := tickJobsRefresh(t, m, generation)
	inFlight := jobsLoadedFrom(t, msgs)
	m, _ = feedJobNewCmd(t, m, a, "web-01")
	if len(m.jobNotify) != 1 || m.jobNotify[0].state != jobNotifyCovered {
		t.Fatalf("in-flight duplicate state = %+v", m.jobNotify)
	}
	m = update(m, inFlight)
	if m.jobNotify[0].state != jobNotifyMissing {
		t.Fatalf("missing state = %+v", m.jobNotify)
	}
	// Missing duplicate.
	m, _ = feedJobNewCmd(t, m, a, "web-01")
	if m.jobRefreshTimer || len(m.jobNotify) != 1 {
		t.Fatal("missing duplicate was rearmed")
	}
	// Waiting-manual duplicate.
	m, cmd = feedJobNewCmd(t, m, b, "web-01")
	if cmd == nil {
		t.Fatal("new JID did not schedule")
	}
	m, msgs = tickJobsRefresh(t, m, m.jobRefreshGeneration)
	failed := jobsLoadedFrom(t, msgs)
	failed.err = errors.New("denied")
	m = update(m, failed)
	if m.jobNotify[m.jobNotificationIndex(b)].state != jobNotifyWaiting {
		t.Fatalf("waiting state = %+v", m.jobNotify)
	}
	m, _ = feedJobNewCmd(t, m, b, "web-01")
	if m.jobRefreshTimer || m.jobNotify[m.jobNotificationIndex(b)].state != jobNotifyWaiting {
		t.Fatal("waiting duplicate was rearmed")
	}

	// Overflow keeps the newest 50, evicts the oldest, and notices without
	// creating backfill or another call.
	m, backend = openArmedJobs(t, nil)
	for i := range 51 {
		jid := fmt.Sprintf("202609280000%08d", i)
		m, _ = feedJobNewCmd(t, m, jid, "web-01")
	}
	if len(m.jobNotify) != maxJobNotifications {
		t.Fatalf("notified bound = %d; want %d", len(m.jobNotify), maxJobNotifications)
	}
	if m.jobNotificationIndex(fmt.Sprintf("202609280000%08d", 0)) >= 0 {
		t.Fatal("oldest notification was not evicted")
	}
	if m.jobNotificationIndex(fmt.Sprintf("202609280000%08d", 50)) < 0 {
		t.Fatal("newest notification was evicted")
	}
	if !m.jobNotifyIncomplete || !strings.Contains(m.jobsNotice(), "auto-updates incomplete") {
		t.Fatal("overflow did not set the incomplete notice")
	}
	if backend.listCount() != 0 {
		t.Fatalf("overflow performed %d list calls", backend.listCount())
	}
	setJobsItems(backend, nil)
	m, msgs = stepPress(m, 'r')
	m = update(m, jobsLoadedFrom(t, msgs))
	if m.jobNotifyIncomplete {
		t.Fatal("successful manual refresh did not clear the overflow notice")
	}
	if backend.listCount() != 1 {
		t.Fatalf("overflow recovery calls = %d; want 1", backend.listCount())
	}
}

func TestJobsEventRefreshIgnoresNonNewAndUnusableEvents(t *testing.T) {
	base := []jobs.Summary{{JID: fixtureJ1, Function: "test.ping"}}
	m, backend := openArmedJobs(t, base)
	for _, event := range []struct{ tag, data string }{
		{"salt/job/" + fixtureJ1 + "/ret/web-01", `{"jid":"` + fixtureJ1 + `","id":"web-01","success":true}`},
		{"salt/run/" + fixtureJ1 + "/new", `{"jid":"` + fixtureJ1 + `"}`},
		{"salt/job/" + fixtureJ1 + "/new/extra", `{"jid":"` + fixtureJ1 + `"}`},
	} {
		m, _ = feedEventCmd(t, m, event.tag, event.data)
		if m.jobRefreshTimer || len(m.jobNotify) != 0 {
			t.Fatalf("%s created list-trigger state: %+v", event.tag, m.jobNotify)
		}
	}
	// A valid new for a row already in the snapshot only updates evidence.
	m, _ = feedJobNewCmd(t, m, fixtureJ1, "web-01")
	if m.jobRefreshTimer || len(m.jobNotify) != 0 {
		t.Fatal("retained duplicate requested a list refresh")
	}
	if _, ok := m.jobLive[fixtureJ1]; !ok {
		t.Fatal("retained duplicate lost badge evidence")
	}
	// Malformed and mismatched exact new payloads set the notice without I/O.
	m, _ = feedEventCmd(t, m, "salt/job/20260927000000000061/new", `{"jid":"20260927000000000061","minions":"bad"}`)
	if m.jobRefreshTimer || len(m.jobNotify) != 0 {
		t.Fatal("malformed new requested a list refresh")
	}
	if !m.jobNotifyIncomplete {
		t.Fatal("malformed new did not set the incomplete notice")
	}
	m.jobNotifyIncomplete = false
	m, _ = feedEventCmd(t, m, "salt/job/20260927000000000062/new", `{"jid":"20260927000000000063","minions":["web-01"]}`)
	if m.jobRefreshTimer || len(m.jobNotify) != 0 {
		t.Fatal("mismatched new requested a list refresh")
	}
	if !m.jobNotifyIncomplete {
		t.Fatal("mismatched new did not set the incomplete notice")
	}
	if backend.listCount() != 0 {
		t.Fatalf("non-triggering events performed %d list calls", backend.listCount())
	}
}

func TestJobsEventRefreshSharedWorkContextShutdown(t *testing.T) {
	m, backend := openArmedJobs(t, nil)
	a := "20260927000000000071"
	m, cmd := feedJobNewCmd(t, m, a, "web-01")
	if cmd == nil {
		t.Fatal("no timer")
	}
	generation := m.jobRefreshGeneration
	m.Close()
	at, items := m.jobList.At, append([]jobs.Summary(nil), m.jobList.Value...)
	next := update(m, jobRefreshTick{m.context, generation})
	if backend.listCount() != 0 {
		t.Fatal("late tick launched list I/O after Close")
	}
	next, cmd = feedJobNewCmd(t, next, "20260927000000000072", "web-01")
	if cmd != nil {
		t.Fatal("late event scheduled after Close")
	}
	next = update(next, jobsLoaded{next.context, next.jobRequest, []jobs.Summary{{JID: a, Function: "changed"}}, time.Now(), nil})
	if !next.jobList.At.Equal(at) || len(next.jobList.Value) != len(items) {
		t.Fatal("late list result committed after Close")
	}
	if next.jobRetained(a) {
		t.Fatal("late list result added a row after Close")
	}
}

type blockingListJobs struct {
	started chan struct{}
}

func (b *blockingListJobs) ListRecentJobs(ctx context.Context) ([]jobs.Summary, error) {
	select {
	case b.started <- struct{}{}:
	default:
	}
	<-ctx.Done()
	return nil, ctx.Err()
}

func (b *blockingListJobs) ReadJob(context.Context, string) (jobs.Detail, error) {
	return jobs.Detail{}, errors.New("expired")
}

func TestJobsCloseCancelsActiveListRequest(t *testing.T) {
	backend := &blockingListJobs{started: make(chan struct{}, 1)}
	m := NewWithEvents(fakeGateway{}, backend, nil, fakeEvents{}, "master-a", true)
	m = update(m, tea.WindowSizeMsg{Width: 120, Height: 25})
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'j'})
	m = next.(Model)
	if cmd == nil {
		t.Fatal("initial list request did not start")
	}
	results := make(chan tea.Msg, 1)
	go func() { results <- cmd() }()
	select {
	case <-backend.started:
	case <-time.After(2 * time.Second):
		t.Fatal("list request did not start")
	}
	m.Close()
	select {
	case msg := <-results:
		loaded, ok := msg.(jobsLoaded)
		if !ok || loaded.err == nil {
			t.Fatalf("cancelled list result = %#v; want a context error", msg)
		}
	case <-time.After(2 * time.Second):
		t.Fatal("Model.Close did not cancel the active list request")
	}
}

func TestJobsEventRefreshNotices(t *testing.T) {
	m, backend := openArmedJobs(t, nil)
	m = disconnectEventStream(t, m)
	if !m.jobListenerDown || !m.jobGap {
		t.Fatalf("disconnect state down=%t gap=%t", m.jobListenerDown, m.jobGap)
	}
	notice := m.jobsNotice()
	if !strings.Contains(notice, "listener disconnected") || !strings.Contains(notice, "Events r") {
		t.Fatalf("disconnect notice = %q", notice)
	}
	m, msgs := stepPress(m, 'r')
	m = update(m, jobsLoadedFrom(t, msgs))
	if !m.jobListenerDown || m.jobGap {
		t.Fatalf("snapshot changed down/gap to %t/%t; want true/false", m.jobListenerDown, m.jobGap)
	}
	if !strings.Contains(m.jobsNotice(), "listener disconnected") {
		t.Fatal("snapshot cleared the disconnect notice")
	}
	m.restartEvents()
	if !m.jobGap {
		t.Fatal("restart did not record a listener gap")
	}
	m = update(m, eventsStarted{m.context, m.eventGeneration, make(chan events.Update), nil})
	if m.jobListenerDown || !m.jobGap {
		t.Fatalf("restored listener down/gap = %t/%t; want false/true", m.jobListenerDown, m.jobGap)
	}
	if !strings.Contains(m.jobsNotice(), "event gap") {
		t.Fatalf("gap notice = %q", m.jobsNotice())
	}
	m, msgs = stepPress(m, 'r')
	m = update(m, jobsLoadedFrom(t, msgs))
	if m.jobGap || m.jobsNotice() != "" {
		t.Fatalf("accepted snapshot did not clear the gap notice: %q", m.jobsNotice())
	}

	// Direct priority claims only what each state owns.
	m.jobListenerDown, m.jobGap, m.jobNotifyIncomplete = true, true, true
	m.jobNotify = []jobNotifyEntry{{jid: "20260927000000000081", state: jobNotifyMissing}}
	if notice := m.jobsNotice(); !strings.Contains(notice, "listener disconnected") {
		t.Fatalf("priority notice = %q", notice)
	}
	m.jobListenerDown = false
	if notice := m.jobsNotice(); !strings.Contains(notice, "event gap") {
		t.Fatalf("priority notice = %q", notice)
	}
	m.jobGap = false
	if notice := m.jobsNotice(); !strings.Contains(notice, "auto-updates incomplete") {
		t.Fatalf("priority notice = %q", notice)
	}
	m.jobNotifyIncomplete = false
	notice = m.jobsNotice()
	if !strings.Contains(notice, "1 new job outside the latest 50-job snapshot") ||
		strings.Contains(notice, "raw cache") {
		t.Fatalf("miss notice = %q", notice)
	}
	if backend.listCount() != 2 {
		t.Fatalf("notice reconciliation calls = %d; want 2", backend.listCount())
	}
}

func TestJobsMissNoticeChecksOnManualRetry(t *testing.T) {
	m, backend := openArmedJobs(t, nil)
	a := "20260927000000000085"
	m, _ = feedJobNewCmd(t, m, a, "web-01")
	m, msgs := tickJobsRefresh(t, m, m.jobRefreshGeneration)
	m = update(m, jobsLoadedFrom(t, msgs))
	if !strings.Contains(m.jobsNotice(), "outside the latest 50-job snapshot") {
		t.Fatalf("miss notice = %q", m.jobsNotice())
	}
	next, cmd := m.Update(tea.KeyPressMsg{Code: 'r'})
	m = next.(Model)
	if !strings.Contains(m.jobsNotice(), "Checking notified jobs") {
		t.Fatalf("retry notice = %q", m.jobsNotice())
	}
	m = update(m, jobsLoadedFrom(t, collectCmdMsgs(cmd)))
	if !strings.Contains(m.jobsNotice(), "outside the latest 50-job snapshot") {
		t.Fatalf("recomputed miss notice = %q", m.jobsNotice())
	}
	setJobsItems(backend, []jobs.Summary{{JID: a, Function: "test.ping"}})
	m, msgs = stepPress(m, 'r')
	m = update(m, jobsLoadedFrom(t, msgs))
	if m.jobsNotice() != "" || m.jobMissingNotificationCount() != 0 {
		t.Fatalf("recovered miss notice = %q missing=%d", m.jobsNotice(), m.jobMissingNotificationCount())
	}
}

func TestJobsEventRefreshPreservesContextAndInvalidatesSelection(t *testing.T) {
	items := []jobs.Summary{
		{JID: fixtureJ1, Function: "state.highstate", Target: "web-*", StartTime: "2026, Sep 26 12:00:00"},
		{JID: fixtureJ2, Function: "test.ping", Target: "web-*", StartTime: "2026, Sep 26 11:00:00"},
	}
	backend := newRecordingJobs(items)
	m := NewWithEvents(fakeGateway{}, backend, nil, fakeEvents{}, "master-a", true)
	m = update(m, tea.WindowSizeMsg{Width: 120, Height: 24})
	m = press(m, 'j')
	m = update(m, jobsLoaded{m.context, m.jobRequest, items, time.Now(), nil})
	m = press(m, '/')
	m = typeText(m, "state")
	m = press(m, tea.KeyEscape)
	m.jobFocus = 1
	m.jobDetailOffset = 3
	selected, detailOffset, query := m.selectedJob, m.jobDetailOffset, m.jobSearch.Value()

	// Establish a mouse selection before the background frame change.
	x, y := selectionTextPoint(t, m.View().Content, "state.highstate")
	m, _ = mouseUpdate(m, tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	m, _ = mouseUpdate(m, tea.MouseMotionMsg{X: x + 4, Y: y, Button: tea.MouseLeft})
	if !m.selection.HasState() {
		t.Fatal("fixture did not establish a mouse selection")
	}

	newJID := "20260927000000000091"
	m, cmd := feedJobNewCmd(t, m, newJID, "web-01")
	if cmd == nil {
		t.Fatal("no timer")
	}
	setJobsItems(backend, append(append([]jobs.Summary(nil), items...), jobs.Summary{JID: newJID, Function: "state.apply", Target: "web-01", StartTime: "2026, Sep 26 13:00:00"}))
	m, msgs := tickJobsRefresh(t, m, m.jobRefreshGeneration)
	m = update(m, jobsLoadedFrom(t, msgs))
	if m.activeView != 1 || m.jobFocus != 1 || m.jobSearch.Value() != query {
		t.Fatalf("background refresh context view/focus/query = %d/%d/%q", m.activeView, m.jobFocus, m.jobSearch.Value())
	}
	if m.selectedJob != selected || m.jobDetailOffset != detailOffset {
		t.Fatalf("background refresh selection/offset = %q/%d; want %q/%d", m.selectedJob, m.jobDetailOffset, selected, detailOffset)
	}
	if m.jobRetained(selected) == false {
		t.Fatal("retained selected JID disappeared")
	}
	if m.selection.HasState() {
		t.Fatal("background frame change did not invalidate mouse selection")
	}
}

func TestJobsEventRefreshBackgroundSnapshotUsesFiniteDetailScheduler(t *testing.T) {
	m, backend := openArmedJobs(t, nil)
	items := make([]jobs.Summary, 50)
	for i := range items {
		items[i] = jobs.Summary{JID: fmt.Sprintf("202609280000%08d", 100+i), Function: "test.ping", Target: "web-*"}
	}
	m, cmd := feedJobNewCmd(t, m, items[0].JID, "web-01")
	if cmd == nil {
		t.Fatal("no timer")
	}
	setJobsItems(backend, items)
	m, msgs := tickJobsRefresh(t, m, m.jobRefreshGeneration)
	next, acceptCmd := m.Update(jobsLoadedFrom(t, msgs))
	m = next.(Model)
	if len(m.jobActive) != 2 || len(m.jobQueue) != 48 {
		t.Fatalf("background scheduler active/queued = %d/%d; want 2/48", len(m.jobActive), len(m.jobQueue))
	}
	if backend.listCount() != 1 {
		t.Fatalf("background snapshot list calls = %d; want 1", backend.listCount())
	}
	completions := collectCmdMsgs(acceptCmd)
	m = drainJobCompletions(m, completions)
	if backend.listCount() != 1 {
		t.Fatalf("detail completion launched list I/O: %d calls", backend.listCount())
	}
	if len(m.jobActive) != 0 || len(m.jobQueue) != 0 {
		t.Fatalf("detail scheduler did not settle: active=%d queued=%d", len(m.jobActive), len(m.jobQueue))
	}
	if len(m.jobNotify) != 0 {
		t.Fatalf("background batch left notifications: %+v", m.jobNotify)
	}
}
