package app

import (
	"sort"
	"time"

	tea "charm.land/bubbletea/v2"
	"saltrtui/internal/cache"
	"saltrtui/internal/jobs"
)

// jobPersistedBadge is one conclusive outcome restored from or written to the
// bounded local badge cache. Only the verdict and its accepted time exist;
// return payloads never enter this type.
type jobPersistedBadge struct {
	outcome   jobs.Outcome
	updatedAt time.Time
}

// loadJobBadges restores valid conclusive outcomes for the exact Salt
// configuration context. Every load or persistence error is intentionally
// ignored: a colder Jobs start must never fail the application.
func (m *Model) loadJobBadges(store *cache.Store, now time.Time) {
	snapshot, err := store.LoadJobBadges(m.cacheContext, now)
	if err != nil {
		return
	}
	m.jobBadgesGeneration = snapshot.Generation
	for jid, badge := range snapshot.Entries {
		if !jobs.ValidJID(jid) {
			continue
		}
		outcome := jobs.OutcomeUnknown
		switch badge.Outcome {
		case cache.JobBadgeOK:
			outcome = jobs.OutcomeOK
		case cache.JobBadgeFail:
			outcome = jobs.OutcomeFail
		default:
			continue
		}
		m.jobPersisted[jid] = jobPersistedBadge{outcome: outcome, updatedAt: badge.UpdatedAt}
	}
}

// jobBadgeEntries converts the in-memory baseline to the persisted record
// shape. Only conclusive verdicts are ever present in m.jobPersisted.
func (m Model) jobBadgeEntries() map[string]cache.JobBadge {
	entries := make(map[string]cache.JobBadge, len(m.jobPersisted))
	for jid, badge := range m.jobPersisted {
		outcome := ""
		switch badge.outcome {
		case jobs.OutcomeOK:
			outcome = cache.JobBadgeOK
		case jobs.OutcomeFail:
			outcome = cache.JobBadgeFail
		default:
			continue
		}
		entries[jid] = cache.JobBadge{
			Context:   m.cacheContext,
			JID:       jid,
			Outcome:   outcome,
			UpdatedAt: badge.updatedAt,
		}
	}
	return entries
}

// saveJobBadgesCmd schedules one best-effort asynchronous write for the
// current generation. The generation guard in the store prevents an older
// in-flight snapshot from replacing newer evidence.
func (m *Model) saveJobBadgesCmd() tea.Cmd {
	if m.cacheStore == nil || !m.jobBadgesDirty || m.jobBadgesScheduled == m.jobBadgesGeneration {
		return nil
	}
	m.jobBadgesScheduled = m.jobBadgesGeneration
	store, contextID := m.cacheStore, m.cacheContext
	entries, generation := m.jobBadgeEntries(), m.jobBadgesGeneration
	now := time.Now()
	return func() tea.Msg {
		_ = store.SaveJobBadges(contextID, entries, generation, now)
		return nil
	}
}

// saveJobBadgesNow flushes the final state during Close, so quitting directly
// after an accepted outcome does not lose it.
func (m *Model) saveJobBadgesNow() {
	if m.cacheStore == nil || !m.jobBadgesDirty {
		return
	}
	if err := m.cacheStore.SaveJobBadges(m.cacheContext, m.jobBadgeEntries(), m.jobBadgesGeneration, time.Now()); err == nil {
		m.jobBadgesDirty = false
	}
}

// prunePersistedJobBadges drops entries that are no longer valid at an
// accepted snapshot boundary. There is no timer: expiry is evaluated when the
// cache is loaded, rewritten, or reconciled with a new snapshot.
func (m *Model) prunePersistedJobBadges(now time.Time) {
	if now.IsZero() {
		now = time.Now()
	}
	removed := false
	for jid, badge := range m.jobPersisted {
		if cache.ValidAt(badge.updatedAt, now, cache.JobBadgeTTL) {
			continue
		}
		delete(m.jobPersisted, jid)
		removed = true
	}
	if removed {
		m.jobBadgesDirty = true
		m.jobBadgesGeneration++
	}
}

// acceptJobDetailBadge treats a successful current-run detail as
// authoritative: its conclusive verdict refreshes the persisted baseline, and
// an inconclusive verdict invalidates an older persisted assertion.
func (m *Model) acceptJobDetailBadge(jid string, detail jobs.Outcome, at time.Time) {
	if !jobs.ValidJID(jid) {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	live := jobs.OutcomeUnknown
	if evidence, ok := m.jobLive[jid]; ok {
		live = evidence.Outcome()
	}
	merged := detail
	switch {
	case live == jobs.OutcomeFail:
		merged = jobs.OutcomeFail
	case merged == jobs.OutcomeUnknown && live == jobs.OutcomeOK:
		merged = jobs.OutcomeOK
	}
	m.storePersistedJobBadge(jid, merged, at)
}

// acceptJobLiveBadge reconciles the persisted baseline with a current-run live
// observation. A conclusive observation refreshes the merged verdict. When
// the live state is inconclusive but no authoritative detail is loaded, an
// older persisted OK is removed so an expanded expected set cannot keep
// asserting success; a persisted FAIL stays under failure dominance.
func (m *Model) acceptJobLiveBadge(jid string, at time.Time) {
	if !jobs.ValidJID(jid) {
		return
	}
	evidence, ok := m.jobLive[jid]
	if !ok {
		return
	}
	if at.IsZero() {
		at = time.Now()
	}
	if entry, loaded := m.jobDetails[jid]; loaded && !entry.observation.At.IsZero() {
		if evidence.Conclusive() {
			m.acceptJobDetailBadge(jid, entry.observation.Value.Outcome(), at)
		}
		return
	}
	if evidence.Conclusive() {
		m.storePersistedJobBadge(jid, m.jobMergedOutcome(jid), at)
		return
	}
	if badge, persisted := m.jobPersisted[jid]; persisted && badge.outcome == jobs.OutcomeOK {
		m.storePersistedJobBadge(jid, jobs.OutcomeUnknown, at)
	}
}

func (m *Model) storePersistedJobBadge(jid string, outcome jobs.Outcome, at time.Time) {
	switch outcome {
	case jobs.OutcomeOK, jobs.OutcomeFail:
		m.jobPersisted[jid] = jobPersistedBadge{outcome: outcome, updatedAt: at}
		m.jobBadgesDirty = true
		m.jobBadgesGeneration++
		m.boundPersistedJobBadges()
	case jobs.OutcomeUnknown:
		if _, ok := m.jobPersisted[jid]; !ok {
			return
		}
		delete(m.jobPersisted, jid)
		m.jobBadgesDirty = true
		m.jobBadgesGeneration++
	}
}

// boundPersistedJobBadges keeps the in-memory baseline within the same
// 50-entry bound as the file, preferring JIDs in the current snapshot and then
// the newest accepted outcomes.
func (m *Model) boundPersistedJobBadges() {
	if len(m.jobPersisted) <= maxRetainedJobs {
		return
	}
	retained := make(map[string]bool, len(m.jobList.Value))
	for _, job := range m.jobList.Value {
		retained[job.JID] = true
	}
	type entry struct {
		jid   string
		badge jobPersistedBadge
	}
	entries := make([]entry, 0, len(m.jobPersisted))
	for jid, badge := range m.jobPersisted {
		entries = append(entries, entry{jid, badge})
	}
	sort.Slice(entries, func(i, j int) bool {
		if retained[entries[i].jid] != retained[entries[j].jid] {
			return retained[entries[i].jid]
		}
		if !entries[i].badge.updatedAt.Equal(entries[j].badge.updatedAt) {
			return entries[i].badge.updatedAt.After(entries[j].badge.updatedAt)
		}
		return entries[i].jid > entries[j].jid
	})
	for _, item := range entries[maxRetainedJobs:] {
		delete(m.jobPersisted, item.jid)
	}
}
