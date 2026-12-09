package cache

import (
	"errors"
	"fmt"
	"sort"
	"time"
)

const (
	jobBadgesFile = "job-badges.json"
	// maxJobBadgesPerContext bounds one Salt configuration's persisted
	// conclusive outcomes.
	maxJobBadgesPerContext = 50
)

// Conclusive persisted Jobs outcomes.
const (
	JobBadgeOK   = "ok"
	JobBadgeFail = "fail"
)

// JobBadge is one conclusive job outcome persisted for a Salt configuration.
// It never carries a return payload, minion output, or job argument.
type JobBadge struct {
	Context   string    `json:"context"`
	JID       string    `json:"jid"`
	Outcome   string    `json:"outcome"`
	UpdatedAt time.Time `json:"updatedAt"`
}

// JobBadgeSnapshot is the usable badge set for one context and the file
// generation that produced it.
type JobBadgeSnapshot struct {
	Entries    map[string]JobBadge
	Generation uint64
}

type jobBadgesEnvelope struct {
	SchemaVersion int        `json:"schemaVersion"`
	Generation    uint64     `json:"generation"`
	Badges        []JobBadge `json:"badges"`
}

// LoadJobBadges reads the valid conclusive outcomes for one exact context.
// Missing, damaged, unsupported, or unreadable files yield no entries; a
// missing file is not an error.
func (s *Store) LoadJobBadges(context string, now time.Time) (JobBadgeSnapshot, error) {
	var envelope jobBadgesEnvelope
	if err := s.load(jobBadgesFile, &envelope); err != nil {
		if errors.Is(err, ErrNotFound) {
			return JobBadgeSnapshot{Entries: map[string]JobBadge{}}, nil
		}
		return JobBadgeSnapshot{Entries: map[string]JobBadge{}}, err
	}
	if envelope.SchemaVersion != schemaVersion {
		return JobBadgeSnapshot{Entries: map[string]JobBadge{}},
			fmt.Errorf("%s: %w: %d", jobBadgesFile, ErrUnsupportedSchema, envelope.SchemaVersion)
	}
	entries := make(map[string]JobBadge)
	for _, badge := range envelope.Badges {
		if badge.Context != context || !JobBadgeValid(badge, now) {
			continue
		}
		existing, ok := entries[badge.JID]
		if !ok || badge.UpdatedAt.After(existing.UpdatedAt) {
			entries[badge.JID] = badge
		}
	}
	if len(entries) > maxJobBadgesPerContext {
		list := make([]JobBadge, 0, len(entries))
		for _, badge := range entries {
			list = append(list, badge)
		}
		list = boundJobBadges(list)
		entries = make(map[string]JobBadge, len(list))
		for _, badge := range list {
			entries[badge.JID] = badge
		}
	}
	return JobBadgeSnapshot{Entries: entries, Generation: envelope.Generation}, nil
}

// SaveJobBadges atomically replaces one context's usable entries, preserves
// valid entries for other contexts, prunes every expired entry, and caps each
// context. A save whose generation is older than the file's generation is
// ignored so an in-flight write cannot clobber newer evidence.
func (s *Store) SaveJobBadges(context string, entries map[string]JobBadge, generation uint64, now time.Time) error {
	s.mu.Lock()
	defer s.mu.Unlock()
	var envelope jobBadgesEnvelope
	if err := s.load(jobBadgesFile, &envelope); err != nil {
		envelope = jobBadgesEnvelope{SchemaVersion: schemaVersion}
	}
	if envelope.SchemaVersion != schemaVersion {
		envelope = jobBadgesEnvelope{SchemaVersion: schemaVersion}
	} else if envelope.Generation > generation {
		return nil
	}

	kept := make([]JobBadge, 0, len(envelope.Badges)+len(entries))
	for _, badge := range envelope.Badges {
		if badge.Context == context || !JobBadgeValid(badge, now) {
			continue
		}
		kept = append(kept, badge)
	}
	for _, badge := range entries {
		badge.Context = context
		if !JobBadgeValid(badge, now) {
			continue
		}
		kept = append(kept, badge)
	}
	kept = boundJobBadges(kept)
	sort.Slice(kept, func(i, j int) bool {
		if kept[i].Context != kept[j].Context {
			return kept[i].Context < kept[j].Context
		}
		return kept[i].JID < kept[j].JID
	})
	return s.save(jobBadgesFile, jobBadgesEnvelope{
		SchemaVersion: schemaVersion,
		Generation:    generation,
		Badges:        kept,
	})
}

// JobBadgeValid reports whether one persisted badge is usable at now.
func JobBadgeValid(badge JobBadge, now time.Time) bool {
	if badge.JID == "" || (badge.Outcome != JobBadgeOK && badge.Outcome != JobBadgeFail) {
		return false
	}
	return ValidAt(badge.UpdatedAt, now, JobBadgeTTL)
}

// boundJobBadges keeps the newest entries per context. Equal times fall back
// to descending JID so bounds and files are deterministic.
func boundJobBadges(badges []JobBadge) []JobBadge {
	groups := make(map[string][]JobBadge)
	for _, badge := range badges {
		groups[badge.Context] = append(groups[badge.Context], badge)
	}
	kept := make([]JobBadge, 0, len(badges))
	for _, group := range groups {
		sort.Slice(group, func(i, j int) bool {
			if !group[i].UpdatedAt.Equal(group[j].UpdatedAt) {
				return group[i].UpdatedAt.After(group[j].UpdatedAt)
			}
			return group[i].JID > group[j].JID
		})
		if len(group) > maxJobBadgesPerContext {
			group = group[:maxJobBadgesPerContext]
		}
		kept = append(kept, group...)
	}
	return kept
}
