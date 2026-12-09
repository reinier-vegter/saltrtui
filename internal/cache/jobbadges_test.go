package cache

import (
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sync"
	"testing"
	"time"
)

func newTestStore(t *testing.T) *Store {
	t.Helper()
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	return store
}

func writeCacheFile(t *testing.T, store *Store, name string, contents string) {
	t.Helper()
	if err := os.MkdirAll(store.directory, 0o700); err != nil {
		t.Fatal(err)
	}
	if err := os.WriteFile(filepath.Join(store.directory, name), []byte(contents), 0o600); err != nil {
		t.Fatal(err)
	}
}

func TestJobBadgesMissingFileIsAnEmptyColdStart(t *testing.T) {
	store := newTestStore(t)
	snapshot, err := store.LoadJobBadges("master-a", time.Now())
	if err != nil || len(snapshot.Entries) != 0 || snapshot.Generation != 0 {
		t.Fatalf("missing file = %+v generation %d, %v; want empty", snapshot.Entries, snapshot.Generation, err)
	}
}

func TestJobBadgesRoundTripAndContextIsolation(t *testing.T) {
	store := newTestStore(t)
	accepted := time.Date(2026, 2, 3, 4, 5, 6, 0, time.UTC)
	first := map[string]JobBadge{
		"20260101000000000001": {JID: "20260101000000000001", Outcome: JobBadgeOK, UpdatedAt: accepted},
		"20260101000000000002": {JID: "20260101000000000002", Outcome: JobBadgeFail, UpdatedAt: accepted.Add(time.Minute)},
	}
	if err := store.SaveJobBadges("master-a", first, 1, accepted.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.LoadJobBadges("master-a", accepted.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Entries) != 2 || snapshot.Generation != 1 {
		t.Fatalf("round trip = %+v generation %d", snapshot.Entries, snapshot.Generation)
	}
	if got := snapshot.Entries["20260101000000000001"].Outcome; got != JobBadgeOK {
		t.Fatalf("OK outcome = %q", got)
	}
	if got := snapshot.Entries["20260101000000000002"].Outcome; got != JobBadgeFail {
		t.Fatalf("FAIL outcome = %q", got)
	}
	if other, err := store.LoadJobBadges("master-b", accepted.Add(time.Hour)); err != nil || len(other.Entries) != 0 {
		t.Fatalf("other context = %+v, %v; want empty", other, err)
	}

	second := map[string]JobBadge{
		"20260101000000000003": {JID: "20260101000000000003", Outcome: JobBadgeOK, UpdatedAt: accepted.Add(2 * time.Hour)},
	}
	if err := store.SaveJobBadges("master-b", second, 2, accepted.Add(2*time.Hour)); err != nil {
		t.Fatal(err)
	}
	snapshot, err = store.LoadJobBadges("master-a", accepted.Add(2*time.Hour))
	if err != nil || len(snapshot.Entries) != 2 {
		t.Fatalf("saving another context disturbed master-a: %+v, %v", snapshot, err)
	}
	other, err := store.LoadJobBadges("master-b", accepted.Add(2*time.Hour))
	if err != nil || len(other.Entries) != 1 || other.Entries["20260101000000000003"].Outcome != JobBadgeOK {
		t.Fatalf("master-b entries = %+v, %v", other, err)
	}
}

func TestJobBadgesFixedLifetimeBoundaryAndNonSlidingReads(t *testing.T) {
	store := newTestStore(t)
	accepted := time.Date(2026, 3, 4, 5, 6, 7, 0, time.UTC)
	entries := map[string]JobBadge{
		"20260101000000000001": {JID: "20260101000000000001", Outcome: JobBadgeOK, UpdatedAt: accepted},
	}
	if err := store.SaveJobBadges("master-a", entries, 1, accepted); err != nil {
		t.Fatal(err)
	}
	// Exactly 48 hours is still valid.
	if snapshot, err := store.LoadJobBadges("master-a", accepted.Add(JobBadgeTTL)); err != nil || len(snapshot.Entries) != 1 {
		t.Fatalf("at exact TTL = %+v, %v; want one entry", snapshot, err)
	}
	// Repeated reads must not extend the lifetime.
	for range 3 {
		if _, err := store.LoadJobBadges("master-a", accepted.Add(47*time.Hour)); err != nil {
			t.Fatal(err)
		}
	}
	if snapshot, err := store.LoadJobBadges("master-a", accepted.Add(JobBadgeTTL+time.Nanosecond)); err != nil || len(snapshot.Entries) != 0 {
		t.Fatalf("just past TTL = %+v, %v; want empty", snapshot, err)
	}
}

func TestJobBadgesRejectFutureZeroAndInvalidRecords(t *testing.T) {
	store := newTestStore(t)
	now := time.Date(2026, 4, 5, 6, 7, 8, 0, time.UTC)
	raw := `{"schemaVersion":1,"generation":4,"badges":[
		{"context":"master-a","jid":"20260101000000000001","outcome":"ok","updatedAt":"` + now.Add(time.Minute).Format(time.RFC3339Nano) + `"},
		{"context":"master-a","jid":"20260101000000000002","outcome":"fail","updatedAt":"0001-01-01T00:00:00Z"},
		{"context":"master-a","jid":"20260101000000000003","outcome":"unknown","updatedAt":"` + now.Format(time.RFC3339Nano) + `"},
		{"context":"master-a","jid":"","outcome":"ok","updatedAt":"` + now.Format(time.RFC3339Nano) + `"}
	]}`
	writeCacheFile(t, store, jobBadgesFile, raw)
	snapshot, err := store.LoadJobBadges("master-a", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Entries) != 0 || snapshot.Generation != 4 {
		t.Fatalf("invalid records = %+v generation %d; want empty generation 4", snapshot.Entries, snapshot.Generation)
	}
}

func TestJobBadgesPruneExpiredEntriesWhenRewriting(t *testing.T) {
	store := newTestStore(t)
	accepted := time.Date(2026, 5, 6, 7, 8, 9, 0, time.UTC)
	old := map[string]JobBadge{
		"20260101000000000001": {JID: "20260101000000000001", Outcome: JobBadgeOK, UpdatedAt: accepted},
	}
	if err := store.SaveJobBadges("master-a", old, 1, accepted); err != nil {
		t.Fatal(err)
	}
	later := accepted.Add(JobBadgeTTL + time.Hour)
	fresh := map[string]JobBadge{
		"20260101000000000002": {JID: "20260101000000000002", Outcome: JobBadgeFail, UpdatedAt: later},
	}
	if err := store.SaveJobBadges("master-b", fresh, 2, later); err != nil {
		t.Fatal(err)
	}
	if snapshot, err := store.LoadJobBadges("master-a", later); err != nil || len(snapshot.Entries) != 0 {
		t.Fatalf("expired context survived rewrite: %+v, %v", snapshot, err)
	}
	contents, err := os.ReadFile(filepath.Join(store.directory, jobBadgesFile))
	if err != nil {
		t.Fatal(err)
	}
	var envelope jobBadgesEnvelope
	if err := json.Unmarshal(contents, &envelope); err != nil {
		t.Fatal(err)
	}
	for _, badge := range envelope.Badges {
		if badge.JID == "20260101000000000001" {
			t.Fatal("expired entry was written back to disk")
		}
	}
	if snapshot, err := store.LoadJobBadges("master-b", later); err != nil || len(snapshot.Entries) != 1 {
		t.Fatalf("fresh context = %+v, %v", snapshot, err)
	}
}

func TestJobBadgesBoundPerContext(t *testing.T) {
	store := newTestStore(t)
	accepted := time.Date(2026, 6, 7, 8, 9, 10, 0, time.UTC)
	entries := make(map[string]JobBadge, maxJobBadgesPerContext+1)
	for i := range maxJobBadgesPerContext + 1 {
		jid := "20260101000000" + leftPad(i, 6)
		entries[jid] = JobBadge{JID: jid, Outcome: JobBadgeOK, UpdatedAt: accepted.Add(time.Duration(i) * time.Minute)}
	}
	if err := store.SaveJobBadges("master-a", entries, 1, accepted.Add(time.Hour)); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.LoadJobBadges("master-a", accepted.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Entries) != maxJobBadgesPerContext {
		t.Fatalf("bounded entries = %d; want %d", len(snapshot.Entries), maxJobBadgesPerContext)
	}
	if _, ok := snapshot.Entries["20260101000000000000"]; ok {
		t.Fatal("oldest entry survived the per-context bound")
	}
}

func TestJobBadgesLoadBoundsOversizedFile(t *testing.T) {
	store := newTestStore(t)
	now := time.Date(2026, 6, 8, 9, 10, 11, 0, time.UTC)
	envelope := jobBadgesEnvelope{SchemaVersion: schemaVersion, Generation: 7}
	for i := range maxJobBadgesPerContext + 10 {
		jid := fmt.Sprintf("20260101000000%06d", i)
		envelope.Badges = append(envelope.Badges, JobBadge{
			Context:   "master-a",
			JID:       jid,
			Outcome:   JobBadgeOK,
			UpdatedAt: now.Add(time.Duration(i) * time.Minute),
		})
	}
	contents, err := json.Marshal(envelope)
	if err != nil {
		t.Fatal(err)
	}
	writeCacheFile(t, store, jobBadgesFile, string(contents))
	snapshot, err := store.LoadJobBadges("master-a", now.Add(time.Hour))
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Entries) != maxJobBadgesPerContext {
		t.Fatalf("loaded entries = %d; want %d", len(snapshot.Entries), maxJobBadgesPerContext)
	}
	if snapshot.Generation != 7 {
		t.Fatalf("generation = %d; want 7", snapshot.Generation)
	}
	if _, ok := snapshot.Entries[fmt.Sprintf("20260101000000%06d", 0)]; ok {
		t.Fatal("oldest oversized entry survived the load bound")
	}
}

func TestJobBadgesGenerationGuardRejectsStaleWrite(t *testing.T) {
	store := newTestStore(t)
	now := time.Date(2026, 7, 8, 9, 10, 11, 0, time.UTC)
	newer := map[string]JobBadge{
		"20260101000000000001": {JID: "20260101000000000001", Outcome: JobBadgeOK, UpdatedAt: now},
	}
	if err := store.SaveJobBadges("master-a", newer, 2, now); err != nil {
		t.Fatal(err)
	}
	stale := map[string]JobBadge{
		"20260101000000000002": {JID: "20260101000000000002", Outcome: JobBadgeFail, UpdatedAt: now.Add(-time.Hour)},
	}
	if err := store.SaveJobBadges("master-a", stale, 1, now); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.LoadJobBadges("master-a", now)
	if err != nil {
		t.Fatal(err)
	}
	if len(snapshot.Entries) != 1 || snapshot.Generation != 2 {
		t.Fatalf("stale save changed state: %+v generation %d", snapshot.Entries, snapshot.Generation)
	}
	if _, ok := snapshot.Entries["20260101000000000001"]; !ok {
		t.Fatal("newer entry was replaced by a stale write")
	}
}

func TestJobBadgesConcurrentSavesKeepNewestGeneration(t *testing.T) {
	store := newTestStore(t)
	now := time.Date(2026, 9, 10, 11, 12, 13, 0, time.UTC)
	var wait sync.WaitGroup
	for generation := uint64(1); generation <= 20; generation++ {
		wait.Add(1)
		go func(generation uint64) {
			defer wait.Done()
			jid := fmt.Sprintf("20260101000000%06d", generation)
			entries := map[string]JobBadge{
				jid: {JID: jid, Outcome: JobBadgeOK, UpdatedAt: now},
			}
			if err := store.SaveJobBadges("master-a", entries, generation, now); err != nil {
				t.Errorf("save generation %d: %v", generation, err)
			}
		}(generation)
	}
	wait.Wait()
	snapshot, err := store.LoadJobBadges("master-a", now)
	if err != nil {
		t.Fatal(err)
	}
	if snapshot.Generation != 20 {
		t.Fatalf("generation = %d; want 20", snapshot.Generation)
	}
	if len(snapshot.Entries) != 1 {
		t.Fatalf("entries = %+v; want the newest generation only", snapshot.Entries)
	}
	if _, ok := snapshot.Entries[fmt.Sprintf("20260101000000%06d", 20)]; !ok {
		t.Fatalf("entries = %+v; want generation 20", snapshot.Entries)
	}
}

func TestJobBadgesUnreadablePathFallsBack(t *testing.T) {
	store := newTestStore(t)
	if err := os.MkdirAll(filepath.Join(store.directory, jobBadgesFile), 0o700); err != nil {
		t.Fatal(err)
	}
	snapshot, err := store.LoadJobBadges("master-a", time.Now())
	if err == nil || len(snapshot.Entries) != 0 {
		t.Fatalf("unreadable path = %+v, %v; want empty with error", snapshot, err)
	}
}

func TestJobBadgesDamagedFileFallsBackAndIsReplaced(t *testing.T) {
	store := newTestStore(t)
	writeCacheFile(t, store, jobBadgesFile, `{ not json`)
	snapshot, err := store.LoadJobBadges("master-a", time.Now())
	if err == nil || len(snapshot.Entries) != 0 {
		t.Fatalf("damaged file = %+v, %v; want empty with error", snapshot, err)
	}
	now := time.Date(2026, 8, 9, 10, 11, 12, 0, time.UTC)
	entries := map[string]JobBadge{
		"20260101000000000001": {JID: "20260101000000000001", Outcome: JobBadgeFail, UpdatedAt: now},
	}
	if err := store.SaveJobBadges("master-a", entries, 1, now); err != nil {
		t.Fatal(err)
	}
	snapshot, err = store.LoadJobBadges("master-a", now)
	if err != nil || len(snapshot.Entries) != 1 {
		t.Fatalf("replaced file = %+v, %v", snapshot, err)
	}
}

func TestJobBadgesUnsupportedSchema(t *testing.T) {
	store := newTestStore(t)
	writeCacheFile(t, store, jobBadgesFile, `{"schemaVersion":99,"generation":1,"badges":[]}`)
	snapshot, err := store.LoadJobBadges("master-a", time.Now())
	if !errors.Is(err, ErrUnsupportedSchema) || len(snapshot.Entries) != 0 {
		t.Fatalf("unsupported schema = %+v, %v", snapshot, err)
	}
}

func leftPad(value, width int) string {
	text := ""
	for value > 0 {
		text = string(rune('0'+value%10)) + text
		value /= 10
	}
	for len(text) < width {
		text = "0" + text
	}
	return text
}
