package app

import (
	"os"
	"path/filepath"
	"reflect"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"saltrtui/internal/cache"
	"saltrtui/internal/jobs"
	"saltrtui/internal/ui"
)

// newBadgeCacheDir isolates XDG_CACHE_HOME for one test and returns nothing;
// callers create a fresh Store with newBadgeStore.
func newBadgeCacheDir(t *testing.T) {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
}

func newBadgeStore(t *testing.T) *cache.Store {
	t.Helper()
	store, err := cache.NewStore()
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func newPersistentJobsModel(t *testing.T, backend jobs.Gateway, store *cache.Store, contextID string) Model {
	t.Helper()
	m := NewWithUpdates(fakeGateway{}, backend, nil, fakeEvents{}, nil, nil, nil, contextID, true, "dev", store)
	return update(m, tea.WindowSizeMsg{Width: 120, Height: 12})
}

func openPersistentJobs(t *testing.T, backend jobs.Gateway, store *cache.Store, contextID string, items []jobs.Summary) (Model, []tea.Msg) {
	t.Helper()
	m := newPersistentJobsModel(t, backend, store, contextID)
	m = press(m, 'j')
	m, msgs := step(m, jobsLoaded{contextID, 1, items, time.Now(), nil})
	return m, msgs
}

func TestJobsPersistedBadgesRestoreAfterRestartWithoutAutomaticReads(t *testing.T) {
	newBadgeCacheDir(t)
	store := newBadgeStore(t)
	items := jobsFixtureItems()[:3]
	backend := newRecordingJobs(items)
	backend.detail[fixtureJ1] = okDetail(fixtureJ1)
	backend.detail[fixtureJ2] = failDetail(fixtureJ2)
	delete(backend.detail, fixtureJ3)

	m, msgs := openPersistentJobs(t, backend, store, "master-a", items)
	m = drainJobCompletions(m, msgs)
	if m.jobBadge(fixtureJ1) != ui.JobOK || m.jobBadge(fixtureJ2) != ui.JobFail || m.jobBadge(fixtureJ3) != ui.JobUnknown {
		t.Fatalf("first-run badges = %v/%v/%v; want OK/FAIL/UNKNOWN",
			m.jobBadge(fixtureJ1), m.jobBadge(fixtureJ2), m.jobBadge(fixtureJ3))
	}
	m.Close()

	restartedBackend := newRecordingJobs(items)
	delete(restartedBackend.detail, fixtureJ3)
	store = newBadgeStore(t)
	m, msgs = openPersistentJobs(t, restartedBackend, store, "master-a", items)
	if m.jobBadge(fixtureJ1) != ui.JobOK || m.jobBadge(fixtureJ2) != ui.JobFail {
		t.Fatalf("restored badges = %v/%v; want OK/FAIL", m.jobBadge(fixtureJ1), m.jobBadge(fixtureJ2))
	}
	if m.jobBadge(fixtureJ3) != ui.JobPending {
		t.Fatalf("uncached badge = %v; want PENDING", m.jobBadge(fixtureJ3))
	}
	if len(msgs) != 1 {
		t.Fatalf("restart automatic reads = %d; want only the uncached row", len(msgs))
	}
	if got, want := restartedBackend.snapshot(), []string{fixtureJ3}; !reflect.DeepEqual(got, want) {
		t.Fatalf("restart reads = %v; want %v", got, want)
	}
	m = drainJobCompletions(m, msgs)
	if m.jobBadge(fixtureJ3) != ui.JobUnknown {
		t.Fatalf("failed uncached read = %v; want UNKNOWN", m.jobBadge(fixtureJ3))
	}

	// A list refresh must keep restored rows warm.
	restartedBackend.reset()
	m, more := refreshJobsList(t, m, restartedBackend, items)
	if len(more) != 0 {
		t.Fatalf("warm list refresh launched details: %v", more)
	}
	if got := restartedBackend.snapshot(); len(got) != 0 {
		t.Fatalf("warm list refresh reads = %v", got)
	}
	if restartedBackend.listCount() != 1 {
		t.Fatalf("list calls = %d; want 1", restartedBackend.listCount())
	}

	// Enter still loads a detail that exists only on disk.
	restartedBackend.reset()
	m.jobFocus, m.selectedJob = 0, fixtureJ1
	m, enterMsgs := stepKey(m, tea.KeyEnter)
	if len(enterMsgs) != 1 {
		t.Fatalf("Enter commands = %d; want one explicit read", len(enterMsgs))
	}
	if got, want := restartedBackend.snapshot(), []string{fixtureJ1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("Enter reads = %v; want %v", got, want)
	}
	m = drainJobCompletions(m, enterMsgs)
	if m.jobBadge(fixtureJ1) != ui.JobOK {
		t.Fatalf("Enter badge = %v; want OK", m.jobBadge(fixtureJ1))
	}

	// Detail-focused r always refreshes, even with a restored badge.
	restartedBackend.reset()
	m.jobFocus, m.selectedJob = 1, fixtureJ1
	m, refreshMsgs := stepKey(m, 'r')
	if len(refreshMsgs) != 1 {
		t.Fatalf("detail r commands = %d; want one forced read", len(refreshMsgs))
	}
	if got, want := restartedBackend.snapshot(), []string{fixtureJ1}; !reflect.DeepEqual(got, want) {
		t.Fatalf("detail r reads = %v; want %v", got, want)
	}
}

func TestJobsPersistedBadgesAreIsolatedByConfigDir(t *testing.T) {
	newBadgeCacheDir(t)
	store := newBadgeStore(t)
	items := []jobs.Summary{{JID: fixtureJ1, Function: "test.ping"}}
	backend := newRecordingJobs(items)

	m, msgs := openPersistentJobs(t, backend, store, "master-a", items)
	m = drainJobCompletions(m, msgs)
	m.Close()

	store = newBadgeStore(t)
	backendB := newRecordingJobs(items)
	m, msgs = openPersistentJobs(t, backendB, store, "master-b", items)
	if m.jobBadge(fixtureJ1) != ui.JobPending {
		t.Fatalf("other context badge = %v; want PENDING", m.jobBadge(fixtureJ1))
	}
	if len(msgs) != 1 {
		t.Fatalf("other context automatic reads = %d; want 1", len(msgs))
	}
	m = drainJobCompletions(m, msgs)
	m.Close()

	restoredA, err := store.LoadJobBadges("master-a", time.Now())
	if err != nil || len(restoredA.Entries) != 1 || restoredA.Entries[fixtureJ1].Outcome != cache.JobBadgeOK {
		t.Fatalf("master-a after master-b save = %+v, %v", restoredA, err)
	}
	restoredB, err := store.LoadJobBadges("master-b", time.Now())
	if err != nil || len(restoredB.Entries) != 1 {
		t.Fatalf("master-b entries = %+v, %v", restoredB, err)
	}
}

func TestJobsExpiredPersistedBadgeReturnsToScheduler(t *testing.T) {
	newBadgeCacheDir(t)
	store := newBadgeStore(t)
	expiredAt := time.Now().Add(-(cache.JobBadgeTTL + time.Hour))
	entries := map[string]cache.JobBadge{
		fixtureJ1: {Context: "master-a", JID: fixtureJ1, Outcome: cache.JobBadgeOK, UpdatedAt: expiredAt},
	}
	if err := store.SaveJobBadges("master-a", entries, 1, expiredAt); err != nil {
		t.Fatal(err)
	}
	items := []jobs.Summary{{JID: fixtureJ1, Function: "test.ping"}}
	backend := newRecordingJobs(items)
	m, msgs := openPersistentJobs(t, backend, store, "master-a", items)
	if m.jobBadge(fixtureJ1) != ui.JobPending {
		t.Fatalf("expired badge = %v; want PENDING", m.jobBadge(fixtureJ1))
	}
	if len(msgs) != 1 {
		t.Fatalf("expired automatic reads = %d; want 1", len(msgs))
	}
	m = drainJobCompletions(m, msgs)
	if m.jobBadge(fixtureJ1) != ui.JobOK {
		t.Fatalf("fresh read badge = %v; want OK", m.jobBadge(fixtureJ1))
	}
}

func TestJobsDamagedBadgeCacheFallsBackToUncached(t *testing.T) {
	dir := t.TempDir()
	t.Setenv("XDG_CACHE_HOME", dir)
	cacheDir := filepath.Join(dir, "saltrtui")
	if err := os.MkdirAll(cacheDir, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(cacheDir, "job-badges.json"), []byte("{ not json"), 0o600); err != nil {
		t.Fatal(err)
	}
	store := newBadgeStore(t)
	items := []jobs.Summary{{JID: fixtureJ1, Function: "test.ping"}}
	backend := newRecordingJobs(items)
	m, msgs := openPersistentJobs(t, backend, store, "master-a", items)
	if m.jobBadge(fixtureJ1) != ui.JobPending || len(msgs) != 1 {
		t.Fatalf("damaged cache badge/reads = %v/%d; want PENDING/1", m.jobBadge(fixtureJ1), len(msgs))
	}
	m = drainJobCompletions(m, msgs)
	if m.jobBadge(fixtureJ1) != ui.JobOK {
		t.Fatalf("read after damaged cache = %v; want OK", m.jobBadge(fixtureJ1))
	}
}

func TestJobsInconclusiveDetailInvalidatesPersistedVerdict(t *testing.T) {
	newBadgeCacheDir(t)
	store := newBadgeStore(t)
	accepted := time.Now().Add(-time.Hour)
	entries := map[string]cache.JobBadge{
		fixtureJ1: {Context: "master-a", JID: fixtureJ1, Outcome: cache.JobBadgeOK, UpdatedAt: accepted},
	}
	if err := store.SaveJobBadges("master-a", entries, 1, accepted); err != nil {
		t.Fatal(err)
	}
	items := []jobs.Summary{{JID: fixtureJ1, Function: "test.ping"}}
	backend := newRecordingJobs(items)
	backend.detail[fixtureJ1] = unknownDetail(fixtureJ1)
	m, _ := openPersistentJobs(t, backend, store, "master-a", items)
	if m.jobBadge(fixtureJ1) != ui.JobOK {
		t.Fatalf("restored badge = %v; want OK", m.jobBadge(fixtureJ1))
	}
	m.jobFocus, m.selectedJob = 0, fixtureJ1
	m, msgs := stepKey(m, tea.KeyEnter)
	m = drainJobCompletions(m, msgs)
	if m.jobBadge(fixtureJ1) != ui.JobUnknown {
		t.Fatalf("UNKNOWN detail badge = %v; want UNKNOWN", m.jobBadge(fixtureJ1))
	}
	m.Close()

	store = newBadgeStore(t)
	restartedBackend := newRecordingJobs(items)
	m, msgs = openPersistentJobs(t, restartedBackend, store, "master-a", items)
	if m.jobBadge(fixtureJ1) != ui.JobPending || len(msgs) != 1 {
		t.Fatalf("after invalidation badge/reads = %v/%d; want PENDING/1", m.jobBadge(fixtureJ1), len(msgs))
	}
}

func TestJobsFailedDetailRefreshKeepsPersistedVerdictAndTime(t *testing.T) {
	newBadgeCacheDir(t)
	store := newBadgeStore(t)
	accepted := time.Now().Add(-time.Hour)
	entries := map[string]cache.JobBadge{
		fixtureJ1: {Context: "master-a", JID: fixtureJ1, Outcome: cache.JobBadgeOK, UpdatedAt: accepted},
	}
	if err := store.SaveJobBadges("master-a", entries, 1, accepted); err != nil {
		t.Fatal(err)
	}
	items := []jobs.Summary{{JID: fixtureJ1, Function: "test.ping"}}
	backend := newRecordingJobs(items)
	delete(backend.detail, fixtureJ1)
	m, _ := openPersistentJobs(t, backend, store, "master-a", items)
	if m.jobBadge(fixtureJ1) != ui.JobOK {
		t.Fatalf("restored badge = %v; want OK", m.jobBadge(fixtureJ1))
	}
	m.jobFocus, m.selectedJob = 0, fixtureJ1
	m, msgs := stepKey(m, tea.KeyEnter)
	m = drainJobCompletions(m, msgs)
	if m.jobBadge(fixtureJ1) != ui.JobOK {
		t.Fatalf("failed refresh badge = %v; want retained OK", m.jobBadge(fixtureJ1))
	}
	m.Close()
	snapshot, err := store.LoadJobBadges("master-a", time.Now())
	if err != nil || len(snapshot.Entries) != 1 {
		t.Fatalf("stored badges = %+v, %v", snapshot, err)
	}
	if got := snapshot.Entries[fixtureJ1].UpdatedAt; !got.Equal(accepted) {
		t.Fatalf("failed refresh extended lifetime: %s -> %s", accepted, got)
	}
}

func TestJobsLiveEvidenceRefreshesPersistedAndKeepsFailureDominance(t *testing.T) {
	newBadgeCacheDir(t)
	store := newBadgeStore(t)
	accepted := time.Now().Add(-time.Hour)
	entries := map[string]cache.JobBadge{
		fixtureJ1: {Context: "master-a", JID: fixtureJ1, Outcome: cache.JobBadgeOK, UpdatedAt: accepted},
		fixtureJ2: {Context: "master-a", JID: fixtureJ2, Outcome: cache.JobBadgeFail, UpdatedAt: accepted},
		fixtureJ3: {Context: "master-a", JID: fixtureJ3, Outcome: cache.JobBadgeOK, UpdatedAt: accepted},
	}
	if err := store.SaveJobBadges("master-a", entries, 1, accepted); err != nil {
		t.Fatal(err)
	}
	items := jobsFixtureItems()[:3]
	backend := newRecordingJobs(items)
	m, msgs := openPersistentJobs(t, backend, store, "master-a", items)
	if len(msgs) != 0 {
		t.Fatalf("restored rows launched reads: %v", msgs)
	}
	if m.jobBadge(fixtureJ1) != ui.JobOK || m.jobBadge(fixtureJ2) != ui.JobFail || m.jobBadge(fixtureJ3) != ui.JobOK {
		t.Fatalf("restored badges = %v/%v/%v", m.jobBadge(fixtureJ1), m.jobBadge(fixtureJ2), m.jobBadge(fixtureJ3))
	}

	// A live failure overrides a persisted OK.
	m = feedJobNew(t, m, fixtureJ1, "web-01")
	m = feedJobReturn(t, m, fixtureJ1, "web-01", boolPtr(false), intPtr(1))
	if m.jobBadge(fixtureJ1) != ui.JobFail {
		t.Fatalf("live failure badge = %v; want FAIL", m.jobBadge(fixtureJ1))
	}
	// Positive live evidence must not clear a persisted failure.
	m = feedJobNew(t, m, fixtureJ2, "web-01")
	m = feedJobReturn(t, m, fixtureJ2, "web-01", boolPtr(true), intPtr(0))
	if m.jobBadge(fixtureJ2) != ui.JobFail {
		t.Fatalf("failure dominance badge = %v; want FAIL", m.jobBadge(fixtureJ2))
	}
	// A conclusive live OK refreshes the entry, then a widened expected set
	// removes it so the stale success cannot survive.
	m = feedJobNew(t, m, fixtureJ3, "web-01")
	m = feedJobReturn(t, m, fixtureJ3, "web-01", boolPtr(true), intPtr(0))
	if m.jobBadge(fixtureJ3) != ui.JobOK {
		t.Fatalf("live OK badge = %v; want OK", m.jobBadge(fixtureJ3))
	}
	m = feedJobNew(t, m, fixtureJ3, "web-01", "web-02")
	if m.jobBadge(fixtureJ3) != ui.JobUnknown {
		t.Fatalf("widened expected set badge = %v; want UNKNOWN", m.jobBadge(fixtureJ3))
	}
	m.Close()

	snapshot, err := store.LoadJobBadges("master-a", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Entries[fixtureJ1].Outcome != cache.JobBadgeFail {
		t.Fatalf("persisted live failure = %q", snapshot.Entries[fixtureJ1].Outcome)
	}
	if snapshot.Entries[fixtureJ2].Outcome != cache.JobBadgeFail {
		t.Fatalf("persisted failure dominance = %q", snapshot.Entries[fixtureJ2].Outcome)
	}
	if _, ok := snapshot.Entries[fixtureJ3]; ok {
		t.Fatal("widened expected set left a persisted OK")
	}
	if !snapshot.Entries[fixtureJ1].UpdatedAt.After(accepted) {
		t.Fatal("conclusive live evidence did not refresh the accepted time")
	}
}

func TestJobsConclusiveDetailSupersedesPersistedVerdict(t *testing.T) {
	newBadgeCacheDir(t)
	store := newBadgeStore(t)
	accepted := time.Now().Add(-time.Hour)
	entries := map[string]cache.JobBadge{
		fixtureJ1: {Context: "master-a", JID: fixtureJ1, Outcome: cache.JobBadgeFail, UpdatedAt: accepted},
		fixtureJ2: {Context: "master-a", JID: fixtureJ2, Outcome: cache.JobBadgeOK, UpdatedAt: accepted},
	}
	if err := store.SaveJobBadges("master-a", entries, 1, accepted); err != nil {
		t.Fatal(err)
	}
	items := jobsFixtureItems()[:2]
	backend := newRecordingJobs(items)
	backend.detail[fixtureJ1] = okDetail(fixtureJ1)
	backend.detail[fixtureJ2] = failDetail(fixtureJ2)
	m, _ := openPersistentJobs(t, backend, store, "master-a", items)
	if m.jobBadge(fixtureJ1) != ui.JobFail || m.jobBadge(fixtureJ2) != ui.JobOK {
		t.Fatalf("restored badges = %v/%v; want FAIL/OK", m.jobBadge(fixtureJ1), m.jobBadge(fixtureJ2))
	}
	m.jobFocus, m.selectedJob = 0, fixtureJ1
	m, msgs := stepKey(m, tea.KeyEnter)
	m = drainJobCompletions(m, msgs)
	if m.jobBadge(fixtureJ1) != ui.JobOK {
		t.Fatalf("detail supersession badge = %v; want OK", m.jobBadge(fixtureJ1))
	}
	m.jobFocus, m.selectedJob = 0, fixtureJ2
	m, msgs = stepKey(m, tea.KeyEnter)
	m = drainJobCompletions(m, msgs)
	if m.jobBadge(fixtureJ2) != ui.JobFail {
		t.Fatalf("detail supersession badge = %v; want FAIL", m.jobBadge(fixtureJ2))
	}
	m.Close()
	snapshot, err := store.LoadJobBadges("master-a", time.Now())
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Entries[fixtureJ1].Outcome != cache.JobBadgeOK || snapshot.Entries[fixtureJ2].Outcome != cache.JobBadgeFail {
		t.Fatalf("persisted supersession = %q/%q; want ok/fail",
			snapshot.Entries[fixtureJ1].Outcome, snapshot.Entries[fixtureJ2].Outcome)
	}
}

func TestJobsConclusiveDetailRefreshesPersistedTime(t *testing.T) {
	newBadgeCacheDir(t)
	store := newBadgeStore(t)
	accepted := time.Now().Add(-time.Hour)
	entries := map[string]cache.JobBadge{
		fixtureJ1: {Context: "master-a", JID: fixtureJ1, Outcome: cache.JobBadgeOK, UpdatedAt: accepted},
	}
	if err := store.SaveJobBadges("master-a", entries, 1, accepted); err != nil {
		t.Fatal(err)
	}
	items := []jobs.Summary{{JID: fixtureJ1, Function: "test.ping"}}
	backend := newRecordingJobs(items)
	m, _ := openPersistentJobs(t, backend, store, "master-a", items)
	m.jobFocus, m.selectedJob = 0, fixtureJ1
	m, msgs := stepKey(m, tea.KeyEnter)
	m = drainJobCompletions(m, msgs)
	if m.jobBadge(fixtureJ1) != ui.JobOK {
		t.Fatalf("detail badge = %v; want OK", m.jobBadge(fixtureJ1))
	}
	m.Close()
	snapshot, err := store.LoadJobBadges("master-a", time.Now())
	if err != nil || len(snapshot.Entries) != 1 {
		t.Fatalf("stored badges = %+v, %v", snapshot, err)
	}
	if !snapshot.Entries[fixtureJ1].UpdatedAt.After(accepted) {
		t.Fatal("conclusive detail did not refresh the accepted time")
	}
}
