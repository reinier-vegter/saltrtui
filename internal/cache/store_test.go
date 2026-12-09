package cache

import (
	"errors"
	"reflect"
	"testing"
	"time"
)

func TestUpdateCheckRoundTripAndFreshness(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	checkedAt := time.Date(2026, 1, 2, 3, 4, 5, 0, time.UTC)
	check := UpdateCheck{CheckedAt: checkedAt, LatestVersion: "v0.0.2"}
	if err := store.SaveUpdateCheck(check); err != nil {
		t.Fatal(err)
	}
	if got, err := store.LoadUpdateCheck(); err != nil || !reflect.DeepEqual(got, check) {
		t.Fatalf("round trip = %#v, %v", got, err)
	}
	if !IsUpdateCheckFresh(check, checkedAt.Add(time.Hour)) {
		t.Fatal("check should still be fresh at exactly one hour")
	}
	if IsUpdateCheckFresh(check, checkedAt.Add(time.Hour+time.Nanosecond)) {
		t.Fatal("check should expire just after one hour")
	}
	if IsUpdateCheckFresh(check, checkedAt.Add(-time.Second)) {
		t.Fatal("a future checked-at time must never be treated as fresh")
	}
}

func TestLoadUpdateCheckMissing(t *testing.T) {
	t.Setenv("XDG_CACHE_HOME", t.TempDir())
	store, err := NewStore()
	if err != nil {
		t.Fatal(err)
	}
	if _, err := store.LoadUpdateCheck(); err == nil {
		t.Fatal("expected an error for a missing cache entry")
	}
}

func TestGenericTTLRecordRoundTripAndFixedBoundary(t *testing.T) {
	store := newTestStore(t)
	type sample struct {
		Label string `json:"label"`
	}
	updatedAt := time.Date(2026, 9, 10, 11, 12, 13, 0, time.UTC)
	value := sample{Label: "reusable"}
	if err := SaveEntry(store, "sample.json", value, updatedAt); err != nil {
		t.Fatal(err)
	}
	entry, err := LoadTTL[sample](store, "sample.json", updatedAt.Add(48*time.Hour), 48*time.Hour)
	if err != nil {
		t.Fatal(err)
	}
	if entry.Value != value || !entry.UpdatedAt.Equal(updatedAt) {
		t.Fatalf("entry = %+v; want %+v at %s", entry, value, updatedAt)
	}
	if _, err := LoadTTL[sample](store, "sample.json", updatedAt.Add(-time.Nanosecond), 48*time.Hour); !errors.Is(err, ErrExpired) {
		t.Fatalf("future-dated load = %v; want ErrExpired", err)
	}
	if _, err := LoadTTL[sample](store, "sample.json", updatedAt.Add(48*time.Hour+time.Nanosecond), 48*time.Hour); !errors.Is(err, ErrExpired) {
		t.Fatalf("expired load = %v; want ErrExpired", err)
	}
	// Loading at a different valid time does not rewrite or extend the entry.
	if _, err := LoadTTL[sample](store, "sample.json", updatedAt.Add(24*time.Hour), 48*time.Hour); err != nil {
		t.Fatal(err)
	}
	if _, err := LoadTTL[sample](store, "sample.json", updatedAt.Add(48*time.Hour+time.Nanosecond), 48*time.Hour); !errors.Is(err, ErrExpired) {
		t.Fatalf("read extended the lifetime: %v", err)
	}
}

func TestGenericTTLRecordSupportsAnotherTypeAlongsideUpdateCheck(t *testing.T) {
	store := newTestStore(t)
	updatedAt := time.Date(2026, 10, 11, 12, 13, 14, 0, time.UTC)
	if err := SaveEntry(store, "small.json", []int{1, 2, 3}, updatedAt); err != nil {
		t.Fatal(err)
	}
	if err := store.SaveUpdateCheck(UpdateCheck{CheckedAt: updatedAt, LatestVersion: "v1.2.3"}); err != nil {
		t.Fatal(err)
	}
	list, err := LoadTTL[[]int](store, "small.json", updatedAt, time.Hour)
	if err != nil || !reflect.DeepEqual(list.Value, []int{1, 2, 3}) {
		t.Fatalf("list record = %+v, %v", list, err)
	}
	check, err := store.LoadUpdateCheck()
	if err != nil || check.LatestVersion != "v1.2.3" || !IsUpdateCheckFresh(check, updatedAt.Add(time.Hour)) {
		t.Fatalf("update check = %+v, %v", check, err)
	}
}

func TestValidAtFutureZeroAndNonPositiveLifetime(t *testing.T) {
	now := time.Date(2026, 11, 12, 13, 14, 15, 0, time.UTC)
	if !ValidAt(now, now, time.Hour) {
		t.Fatal("now must be valid")
	}
	if ValidAt(now.Add(time.Nanosecond), now, time.Hour) {
		t.Fatal("future time must be invalid")
	}
	if ValidAt(time.Time{}, now, time.Hour) {
		t.Fatal("zero time must be invalid")
	}
	if ValidAt(now, now, 0) {
		t.Fatal("non-positive lifetime must be invalid")
	}
}
