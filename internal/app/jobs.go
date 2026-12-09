package app

import (
	"context"
	"encoding/json"
	"fmt"
	"strings"
	"time"

	tea "charm.land/bubbletea/v2"
	"saltrtui/internal/events"
	"saltrtui/internal/fleet"
	"saltrtui/internal/jobs"
	"saltrtui/internal/ui"
)

const (
	// jobReadTimeout bounds one list or detail Salt call once it is active.
	jobReadTimeout = 18 * time.Second
	// maxActiveJobReads bounds concurrent local cache reads; it matches the
	// shared gateway's two short-call slots.
	maxActiveJobReads = 2
	// maxQueuedJobReads bounds pending work. The snapshot retains at most 50
	// meaningful jobs.
	maxRetainedJobs   = 50
	maxQueuedJobReads = maxRetainedJobs
	// maxLiveJobEvidence bounds buffered evidence for JIDs outside the
	// current snapshot. Evidence for current snapshot JIDs is retained
	// separately.
	maxLiveJobEvidence = 50
	// jobRefreshDelay lets the master write the triggering job-cache record
	// after it publishes the new event. It is a one-shot coalescing delay, not
	// a polling interval or a proven returner-visibility bound.
	jobRefreshDelay = 300 * time.Millisecond
	// maxJobNotifications bounds pending, covered, missing, and waiting-manual
	// event notifications together so a continuous stream cannot grow state.
	maxJobNotifications = 50
)

type jobsLoaded struct {
	context string
	request int
	items   []jobs.Summary
	at      time.Time
	err     error
}
type jobLoaded struct {
	context string
	request int
	jid     string
	value   jobs.Detail
	at      time.Time
	err     error
}
type jobDetail struct {
	observation fleet.Observation[jobs.Detail]
	request     int
	attempted   bool
}

// jobTask is one pending local cache read. Explicit tasks are selected by the
// operator and always precede automatic snapshot work.
type jobTask struct {
	jid      string
	explicit bool
}

type jobActive struct {
	request  int
	explicit bool
}

// jobRefreshTick is the single logical one-shot timer for event-triggered list
// reconciliation. The generation rejects a tick superseded by a manual refresh,
// a failure, or a later batch schedule.
type jobRefreshTick struct {
	context    string
	generation int
}

// jobListTrigger distinguishes first opening, an armed event batch, and the
// explicit list-focused r recovery path.
type jobListTrigger int

const (
	jobListOpen jobListTrigger = iota
	jobListEvent
	jobListManual
)

// jobNotifyState tracks one exact valid job-new event through reconciliation.
// Missing is terminal until a later accepted snapshot contains the JID; it
// never means "absent from Salt's raw cache".
type jobNotifyState int

const (
	jobNotifyPending jobNotifyState = iota
	jobNotifyCovered
	jobNotifyMissing
	jobNotifyWaiting
)

type jobNotifyEntry struct {
	jid   string
	state jobNotifyState
}

func (m *Model) visibleJobs() []jobs.Summary {
	return jobs.Filter(m.jobList.Value, m.jobSearch.Value())
}

func (m *Model) alignJobSelection() {
	items := m.visibleJobs()
	for _, job := range items {
		if job.JID == m.selectedJob {
			return
		}
	}
	m.selectedJob = ""
	if len(items) > 0 {
		m.selectedJob = items[0].JID
	}
	m.jobOffset = 0
	m.jobDetailOffset = 0
}

func (m *Model) moveJob(delta int) {
	items := m.visibleJobs()
	if len(items) == 0 {
		return
	}
	index := 0
	for i, job := range items {
		if job.JID == m.selectedJob {
			index = i
			break
		}
	}
	index = max(0, min(len(items)-1, index+delta))
	if m.selectedJob != items[index].JID {
		m.jobDetailOffset = 0
	}
	m.selectedJob = items[index].JID
	m.clampJobOffset()
}

// clampJobOffset keeps the selected job's composed line — including date
// headers — inside the rendered list window.
func (m *Model) clampJobOffset() {
	capacity, present := ui.JobsListCapacity(m.width, m.height, m.jobFocus, m.help)
	if !present {
		return
	}
	rows := jobs.ComposeRows(m.visibleJobs())
	offset, _ := jobs.WindowOffset(rows, m.selectedJob, m.jobOffset, capacity)
	m.jobOffset = offset
}

func (m *Model) loadJobs(trigger jobListTrigger) tea.Cmd {
	if m.jobBackend == nil || m.workCtx == nil || m.workCtx.Err() != nil {
		return nil
	}
	if trigger == jobListEvent && (!m.jobRefreshArmed || m.jobRefreshHeld || !m.jobHasPendingNotification()) {
		return nil
	}
	if trigger == jobListManual {
		m.jobRefreshTimer = false
		m.jobRefreshGeneration++
		m.jobListManual = true
		if m.jobMissingNotificationCount() > 0 {
			m.jobMissChecking = true
		}
		if m.jobRefreshHeld {
			for i := range m.jobNotify {
				if m.jobNotify[i].state == jobNotifyWaiting {
					m.jobNotify[i].state = jobNotifyPending
				}
			}
		}
	}
	if m.jobList.Busy {
		// A manual r joins the active request without expanding its fixed
		// coverage; an event batch never opens a second request.
		return nil
	}
	m.jobOpened = true
	m.jobRefreshTimer = false
	m.jobRefreshGeneration++
	if trigger != jobListManual {
		m.jobListManual = false
	}
	m.markPendingJobNotificationsCovered()
	m.jobRequest++
	m.jobList.Busy = true
	ctxID, req, backend, workCtx := m.context, m.jobRequest, m.jobBackend, m.workCtx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(workCtx, jobReadTimeout)
		defer cancel()
		items, err := backend.ListRecentJobs(ctx)
		return jobsLoaded{ctxID, req, items, time.Now(), err}
	}
}

func (m *Model) jobNotificationIndex(jid string) int {
	for i, entry := range m.jobNotify {
		if entry.jid == jid {
			return i
		}
	}
	return -1
}

func (m *Model) jobHasPendingNotification() bool {
	for _, entry := range m.jobNotify {
		if entry.state == jobNotifyPending {
			return true
		}
	}
	return false
}

func (m *Model) jobMissingNotificationCount() int {
	count := 0
	for _, entry := range m.jobNotify {
		if entry.state == jobNotifyMissing {
			count++
		}
	}
	return count
}

// trackJobNotification records one exact valid new event. It is inert before
// Jobs is opened and while the initial load is unarmed; that load still
// retains notifications so its accepted snapshot can clear them. Duplicates
// never rearm a missing or waiting entry, and overflow evicts oldest-first
// without creating backfill.
func (m *Model) trackJobNotification(jid string) tea.Cmd {
	if !m.jobOpened || !jobs.ValidJID(jid) {
		return nil
	}
	// A row already in the accepted snapshot is visible; its new event still
	// contributes badge evidence, but it must not request another list call.
	if m.jobRetained(jid) {
		return nil
	}
	if m.jobNotificationIndex(jid) >= 0 {
		return nil
	}
	if len(m.jobNotify) >= maxJobNotifications {
		m.jobNotify = m.jobNotify[1:]
		m.jobNotifyIncomplete = true
	}
	state := jobNotifyPending
	if m.jobRefreshHeld {
		state = jobNotifyWaiting
	}
	m.jobNotify = append(m.jobNotify, jobNotifyEntry{jid: jid, state: state})
	return m.scheduleJobRefresh()
}

// markPendingJobNotificationsCovered freezes the batch a dispatch owns. Later
// events stay uncovered and receive their own delay after completion.
func (m *Model) markPendingJobNotificationsCovered() {
	for i := range m.jobNotify {
		if m.jobNotify[i].state == jobNotifyPending {
			m.jobNotify[i].state = jobNotifyCovered
		}
	}
}

// scheduleJobRefresh starts the one logical 300 ms timer when pending work
// exists. Additional events do not extend an existing timer.
func (m *Model) scheduleJobRefresh() tea.Cmd {
	if m.jobBackend == nil || m.workCtx == nil || m.workCtx.Err() != nil {
		return nil
	}
	if !m.jobOpened || !m.jobRefreshArmed || m.jobRefreshHeld || m.jobRefreshTimer {
		return nil
	}
	if !m.jobHasPendingNotification() {
		return nil
	}
	m.jobRefreshTimer = true
	m.jobRefreshGeneration++
	generation, contextID := m.jobRefreshGeneration, m.context
	return tea.Tick(jobRefreshDelay, func(time.Time) tea.Msg {
		return jobRefreshTick{contextID, generation}
	})
}

// handleJobRefreshTick reconciles a valid one-shot timer. A busy list request
// leaves pending work in place for completion reconciliation.
func (m *Model) handleJobRefreshTick(msg jobRefreshTick) tea.Cmd {
	if m.workCtx == nil || m.workCtx.Err() != nil {
		return nil
	}
	if msg.context != m.context || msg.generation != m.jobRefreshGeneration || !m.jobRefreshTimer {
		return nil
	}
	m.jobRefreshTimer = false
	if !m.jobRefreshArmed || m.jobRefreshHeld || m.jobList.Busy {
		return nil
	}
	return m.loadJobs(jobListEvent)
}

// failJobRefresh preserves the last-good snapshot and suspends event-triggered
// list work until a manual list refresh succeeds. Missing entries keep their
// recorded state; only unresolved work moves to waiting-manual.
func (m *Model) failJobRefresh() {
	m.jobRefreshHeld = true
	m.jobRefreshTimer = false
	m.jobRefreshGeneration++
	m.jobMissChecking = false
	for i := range m.jobNotify {
		if m.jobNotify[i].state != jobNotifyMissing {
			m.jobNotify[i].state = jobNotifyWaiting
		}
	}
}

// reconcileJobNotifications clears notifications present in the accepted
// snapshot, records covered misses, and leaves uncovered pending work for the
// next batch. It also lets a later unrelated or manual snapshot clear an older
// missing entry.
func (m *Model) reconcileJobNotifications(items []jobs.Summary) {
	retained := make(map[string]bool, len(items))
	for _, job := range items {
		retained[job.JID] = true
	}
	kept := m.jobNotify[:0]
	for _, entry := range m.jobNotify {
		if retained[entry.jid] {
			continue
		}
		if entry.state == jobNotifyCovered {
			entry.state = jobNotifyMissing
		}
		kept = append(kept, entry)
	}
	m.jobNotify = kept
}

// jobsNotice reports automatic-update/reconciliation state separately from a
// list invocation error. It never claims absence from Salt's raw cache, and
// listener copy names the Events restart rather than the Jobs refresh key.
func (m Model) jobsNotice() string {
	switch {
	case m.jobListenerDown:
		return "Jobs auto-updates incomplete: event listener disconnected; Events r restarts it"
	case m.jobGap:
		return "Jobs auto-updates incomplete: event gap; Events r restarts the listener"
	case m.jobNotifyIncomplete:
		return "Jobs auto-updates incomplete; press r to refresh"
	case m.jobMissChecking && m.jobMissingNotificationCount() > 0:
		return "Checking notified jobs against the latest 50-job snapshot…"
	}
	missing := m.jobMissingNotificationCount()
	switch missing {
	case 0:
		return ""
	case 1:
		return "1 new job outside the latest 50-job snapshot; press r to refresh"
	default:
		return fmt.Sprintf("%d new jobs outside the latest 50-job snapshot; press r to refresh", missing)
	}
}

func (m *Model) jobRetained(jid string) bool {
	for _, job := range m.jobList.Value {
		if job.JID == jid {
			return true
		}
	}
	return false
}

func (m *Model) jobLiveUnseenContains(jid string) bool {
	for _, unseen := range m.jobLiveUnseen {
		if unseen == jid {
			return true
		}
	}
	return false
}

// ensureJobLive returns the JID's evidence, creating it and buffering an
// unseen JID within the bounded recent-event window when necessary.
func (m *Model) ensureJobLive(jid string) jobs.LiveEvidence {
	if evidence, ok := m.jobLive[jid]; ok {
		return evidence
	}
	if !m.jobRetained(jid) && !m.jobLiveUnseenContains(jid) {
		m.jobLiveUnseen = append(m.jobLiveUnseen, jid)
		for len(m.jobLiveUnseen) > maxLiveJobEvidence {
			oldest := m.jobLiveUnseen[0]
			m.jobLiveUnseen = m.jobLiveUnseen[1:]
			delete(m.jobLive, oldest)
		}
	}
	return jobs.LiveEvidence{}
}

func (m *Model) storeJobLive(jid string, evidence jobs.LiveEvidence) {
	m.jobLive[jid] = evidence
}

func (m *Model) taintJobLive(jid string) {
	if !jobs.ValidJID(jid) {
		return
	}
	evidence := m.ensureJobLive(jid)
	evidence.Taint()
	m.storeJobLive(jid, evidence)
}

// taintInconclusiveJobs makes live evidence that does not itself prove an
// outcome unable to produce a later false OK. It deliberately uses the live
// evidence's own conclusiveness, not the merged cached/live badge: a conclusive
// cached detail must not hide an incomplete live observation from a later gap.
// Conclusive live outcomes are not downgraded by a later unrelated disconnect.
func (m *Model) taintInconclusiveJobs() {
	for jid, evidence := range m.jobLive {
		if evidence.Conclusive() {
			continue
		}
		evidence.Taint()
		m.jobLive[jid] = evidence
	}
}

// jobMergedOutcome merges a current-run full detail, live badge evidence, and
// the persisted baseline. A successful current-run detail is authoritative and
// supersedes an older persisted verdict. Without one, an active live
// observation supersedes the persisted baseline: an inconclusive live state
// cannot leave an older persisted OK, while any explicit failure dominates.
// Live evidence never enters the full-detail cache; it only affects badges.
func (m *Model) jobMergedOutcome(jid string) jobs.Outcome {
	cached := jobs.OutcomeUnknown
	detailLoaded := false
	if entry, ok := m.jobDetails[jid]; ok && !entry.observation.At.IsZero() {
		cached = entry.observation.Value.Outcome()
		detailLoaded = true
	}
	live := jobs.OutcomeUnknown
	liveActive := false
	if evidence, ok := m.jobLive[jid]; ok {
		live = evidence.Outcome()
		liveActive = true
	}
	if detailLoaded {
		switch {
		case cached == jobs.OutcomeFail || live == jobs.OutcomeFail:
			return jobs.OutcomeFail
		case cached == jobs.OutcomeOK || live == jobs.OutcomeOK:
			return jobs.OutcomeOK
		default:
			return jobs.OutcomeUnknown
		}
	}
	persisted := jobs.OutcomeUnknown
	if badge, ok := m.jobPersisted[jid]; ok {
		persisted = badge.outcome
	}
	if liveActive {
		// A current-run live observation supersedes the restart baseline. An
		// inconclusive live state must not let an older persisted OK survive
		// an expanded expected set, while an explicit failure stays sticky.
		switch {
		case live == jobs.OutcomeFail || persisted == jobs.OutcomeFail:
			return jobs.OutcomeFail
		case live == jobs.OutcomeOK:
			return jobs.OutcomeOK
		default:
			return jobs.OutcomeUnknown
		}
	}
	return persisted
}

func (m *Model) jobPending(jid string) bool {
	if _, ok := m.jobActive[jid]; ok {
		return true
	}
	for _, task := range m.jobQueue {
		if task.jid == jid {
			return true
		}
	}
	return false
}

// needsJobRead reports whether an automatic snapshot task is still useful.
// A successfully loaded detail counts as loaded even when its outcome is
// UNKNOWN, a failed attempt is not retried automatically, and a valid
// persisted verdict counts as warm until it expires or is invalidated.
func (m *Model) needsJobRead(jid string) bool {
	if _, active := m.jobActive[jid]; active {
		return false
	}
	if entry, ok := m.jobDetails[jid]; ok {
		if !entry.observation.At.IsZero() || entry.attempted {
			return false
		}
	}
	if evidence, ok := m.jobLive[jid]; ok && evidence.Conclusive() {
		return false
	}
	if _, ok := m.jobPersisted[jid]; ok {
		return false
	}
	return true
}

// reconcileJobReads rebuilds the finite pending queue for the accepted
// snapshot. Automatic failures and successfully loaded UNKNOWN details are
// not queued again. Explicit pending work survives and stays ahead of
// automatic snapshot order.
func (m *Model) reconcileJobReads(prioritizeSelected bool) {
	retained := make(map[string]bool, len(m.jobList.Value))
	for _, job := range m.jobList.Value {
		retained[job.JID] = true
	}
	m.pruneJobState(retained)

	queue := make([]jobTask, 0, len(m.jobList.Value))
	seen := make(map[string]bool, len(m.jobList.Value)+len(m.jobQueue))
	for _, task := range m.jobQueue {
		if !task.explicit || !retained[task.jid] || seen[task.jid] {
			continue
		}
		if _, active := m.jobActive[task.jid]; active {
			continue
		}
		// Explicit work is preserved even when a successful detail already
		// exists: a queued detail-focused r is a forced refresh, not an
		// ordinary Enter cache hit.
		queue = append(queue, task)
		seen[task.jid] = true
	}
	for _, job := range m.jobList.Value {
		if seen[job.JID] {
			continue
		}
		if jobs.IsInspectionFunction(job.Function) {
			continue
		}
		if !m.needsJobRead(job.JID) {
			continue
		}
		queue = append(queue, jobTask{jid: job.JID})
		seen[job.JID] = true
	}
	if prioritizeSelected && m.selectedJob != "" {
		for i, task := range queue {
			if task.jid != m.selectedJob || task.explicit {
				continue
			}
			copy(queue[1:i+1], queue[:i])
			queue[0] = task
			break
		}
	}
	if len(queue) > maxQueuedJobReads {
		queue = queue[:maxQueuedJobReads]
	}
	m.jobQueue = queue
}

// pruneJobState removes cached details and live evidence that no longer
// belong to the accepted snapshot. Active reads stay transient until their
// completion releases the slot, and buffered unseen JIDs stay bounded.
func (m *Model) pruneJobState(retained map[string]bool) {
	unseen := make(map[string]bool, len(m.jobLiveUnseen))
	kept := m.jobLiveUnseen[:0]
	for _, jid := range m.jobLiveUnseen {
		if retained[jid] || unseen[jid] {
			continue
		}
		unseen[jid] = true
		kept = append(kept, jid)
	}
	m.jobLiveUnseen = kept

	for jid := range m.jobDetails {
		if retained[jid] {
			continue
		}
		if _, active := m.jobActive[jid]; active {
			continue
		}
		delete(m.jobDetails, jid)
	}
	for jid := range m.jobLive {
		if retained[jid] || unseen[jid] {
			continue
		}
		delete(m.jobLive, jid)
	}
}

// queueJob schedules one explicit or automatic read without duplicating an
// active read or an existing pending task. Explicit work is promoted ahead of
// automatic work.
func (m *Model) queueJob(jid string, explicit bool) {
	if jid == "" {
		return
	}
	if active, ok := m.jobActive[jid]; ok {
		if explicit && !active.explicit {
			active.explicit = true
			m.jobActive[jid] = active
		}
		return
	}
	for i, task := range m.jobQueue {
		if task.jid != jid {
			continue
		}
		if explicit && !task.explicit {
			m.jobQueue = append(m.jobQueue[:i], m.jobQueue[i+1:]...)
			m.jobQueue = append([]jobTask{{jid: jid, explicit: true}}, m.jobQueue...)
		}
		return
	}
	task := jobTask{jid: jid, explicit: explicit}
	if explicit {
		m.jobQueue = append([]jobTask{task}, m.jobQueue...)
	} else {
		m.jobQueue = append(m.jobQueue, task)
	}
	if len(m.jobQueue) > maxQueuedJobReads {
		m.jobQueue = m.jobQueue[:maxQueuedJobReads]
	}
}

// startJobReads starts pending work while fewer than two reads are active.
// Each started read owns the 18-second deadline derived from workCtx, so
// Model.Close cancels active Salt processes.
func (m *Model) startJobReads() tea.Cmd {
	if m.jobBackend == nil {
		m.jobQueue = nil
		return nil
	}
	if m.workCtx == nil || m.workCtx.Err() != nil {
		return nil
	}
	commands := make([]tea.Cmd, 0, maxActiveJobReads)
	for len(m.jobActive) < maxActiveJobReads && len(m.jobQueue) > 0 {
		task := m.jobQueue[0]
		m.jobQueue = m.jobQueue[1:]
		if _, active := m.jobActive[task.jid]; active {
			continue
		}
		if !task.explicit && !m.needsJobRead(task.jid) {
			continue
		}
		entry := m.jobDetails[task.jid]
		entry.request++
		entry.attempted = true
		entry.observation.Busy = true
		m.jobDetails[task.jid] = entry
		m.jobActive[task.jid] = jobActive{request: entry.request, explicit: task.explicit}
		commands = append(commands, m.jobReadCmd(task.jid, entry.request))
	}
	switch len(commands) {
	case 0:
		return nil
	case 1:
		return commands[0]
	default:
		return tea.Batch(commands...)
	}
}

func (m *Model) jobReadCmd(jid string, request int) tea.Cmd {
	backend, ctxID, workCtx := m.jobBackend, m.context, m.workCtx
	return func() tea.Msg {
		ctx, cancel := context.WithTimeout(workCtx, jobReadTimeout)
		defer cancel()
		value, err := backend.ReadJob(ctx, jid)
		return jobLoaded{ctxID, request, jid, value, time.Now(), err}
	}
}

// jobReadFinished releases the active slot for an accepted completion and
// starts at most enough successors to refill the two slots. It never emits a
// list read, including when the completed JID was evicted from the snapshot.
func (m *Model) jobReadFinished(msg jobLoaded) tea.Cmd {
	active, ok := m.jobActive[msg.jid]
	if !ok || msg.context != m.context || msg.request != active.request {
		return nil
	}
	delete(m.jobActive, msg.jid)
	if entry, tracked := m.jobDetails[msg.jid]; tracked && entry.request == msg.request {
		entry.observation.Busy, entry.observation.Err = false, msg.err
		if msg.err == nil {
			entry.observation.Value, entry.observation.At = msg.value, msg.at
			m.acceptJobDetailBadge(msg.jid, msg.value.Outcome(), msg.at)
		}
		if m.jobRetained(msg.jid) {
			m.jobDetails[msg.jid] = entry
		} else {
			delete(m.jobDetails, msg.jid)
			if !m.jobLiveUnseenContains(msg.jid) {
				delete(m.jobLive, msg.jid)
			}
		}
	}
	if m.selectedJob == msg.jid && m.jobRetained(msg.jid) {
		m.jobDetailOffset = min(m.jobDetailOffset, ui.JobsScrollLimit(m.jobsViewData(), 1))
	}
	return tea.Batch(m.startJobReads(), m.saveJobBadgesCmd())
}

// loadJob focuses the detail panel. Enter reuses a successfully loaded full
// detail and otherwise queues an explicit read; refresh always queues the
// selected JID ahead of automatic snapshot work. An already active read is
// joined, never duplicated.
func (m *Model) loadJob(refresh bool) tea.Cmd {
	m.jobFocus = 1
	jid := m.selectedJob
	if jid == "" {
		return nil
	}
	if !refresh {
		if entry, ok := m.jobDetails[jid]; ok && !entry.observation.At.IsZero() {
			return nil
		}
	}
	m.queueJob(jid, true)
	return m.startJobReads()
}

func (m Model) jobsViewData() ui.JobsViewData {
	entry := m.jobDetails[m.selectedJob]
	items := m.visibleJobs()
	start := ""
	badges := make(map[string]ui.JobBadge, len(items))
	for _, job := range items {
		badges[job.JID] = m.jobBadge(job.JID)
		if job.JID == m.selectedJob {
			start = job.StartTime
		}
	}
	return ui.JobsViewData{Context: m.context, Width: m.width, Height: m.height, Focus: m.jobFocus, Offset: m.jobOffset, DetailOffset: m.jobDetailOffset, HelpOffset: m.jobHelpOffset, Help: m.help, Searching: m.jobSearch.Focused(), Query: m.jobSearch.Value(), Search: m.jobSearch.View(), Selected: m.selectedJob, SelectedStartTime: start, Badges: badges, Notice: m.jobsNotice(), Items: items, List: ui.Source{At: m.jobList.At, Err: m.jobList.Err, Busy: m.jobList.Busy}, Detail: ui.Source{At: entry.observation.At, Err: entry.observation.Err, Busy: entry.observation.Busy}, Job: entry.observation.Value}
}

// jobBadge derives a row badge from merged cached detail and bounded live
// evidence. PENDING means queued or active local work and is shown only when
// no conclusive outcome exists. NOT LOADED means no evidence and no read has
// been requested.
func (m Model) jobBadge(jid string) ui.JobBadge {
	switch m.jobMergedOutcome(jid) {
	case jobs.OutcomeOK:
		return ui.JobOK
	case jobs.OutcomeFail:
		return ui.JobFail
	}
	if m.jobPending(jid) {
		return ui.JobPending
	}
	if entry, ok := m.jobDetails[jid]; ok {
		if !entry.observation.At.IsZero() || entry.attempted {
			return ui.JobUnknown
		}
	}
	if _, ok := m.jobLive[jid]; ok {
		return ui.JobUnknown
	}
	return ui.JobUnread
}

// observeJobEvent feeds only the two Jobs badge-relevant event families from
// the application's single event subscription. Runner events stay visible in
// Events but never enter Jobs evidence. A valid exact new event may return the
// one-shot list-refresh timer; every other event returns no command.
func (m *Model) observeJobEvent(record events.Record) tea.Cmd {
	fields := strings.Split(record.Tag, "/")
	if len(fields) < 4 || fields[0] != "salt" || fields[1] != "job" {
		return nil
	}
	jid := fields[2]
	if !jobs.ValidJID(jid) {
		return nil
	}
	switch fields[3] {
	case "new":
		if len(fields) != 4 {
			return nil
		}
		if !m.observeJobNew(jid, record.Data, record.Observed) {
			return nil
		}
		return m.trackJobNotification(jid)
	case "ret":
		if len(fields) != 5 || fields[4] == "" {
			return nil
		}
		m.observeJobReturn(jid, fields[4], record.Data, record.Observed)
	}
	return nil
}

// noteUnusableJobNew marks automatic updates incomplete when an exact new
// event cannot supply usable evidence. It performs no Salt I/O.
func (m *Model) noteUnusableJobNew() {
	if m.jobOpened {
		m.jobNotifyIncomplete = true
	}
}

func (m *Model) observeJobNew(jid string, data json.RawMessage, at time.Time) bool {
	var value struct {
		JID     string   `json:"jid"`
		Minions []string `json:"minions"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		m.taintJobLive(jid)
		m.acceptJobLiveBadge(jid, at)
		m.noteUnusableJobNew()
		return false
	}
	if value.JID != "" && value.JID != jid {
		m.taintJobLive(jid)
		m.taintJobLive(value.JID)
		m.acceptJobLiveBadge(jid, at)
		m.noteUnusableJobNew()
		return false
	}
	evidence := m.ensureJobLive(jid)
	if err := evidence.ObserveNew(value.Minions); err != nil {
		evidence.Taint()
		m.storeJobLive(jid, evidence)
		m.acceptJobLiveBadge(jid, at)
		m.noteUnusableJobNew()
		return false
	}
	m.storeJobLive(jid, evidence)
	m.dropConclusiveJobPending(jid)
	m.acceptJobLiveBadge(jid, at)
	return true
}

func (m *Model) observeJobReturn(jid, minion string, data json.RawMessage, at time.Time) {
	var value struct {
		JID     string `json:"jid"`
		ID      string `json:"id"`
		Retcode *int   `json:"retcode"`
		Success *bool  `json:"success"`
	}
	if err := json.Unmarshal(data, &value); err != nil {
		m.taintJobLive(jid)
		m.acceptJobLiveBadge(jid, at)
		return
	}
	if value.JID != "" && value.JID != jid {
		m.taintJobLive(jid)
		m.taintJobLive(value.JID)
		m.acceptJobLiveBadge(jid, at)
		return
	}
	if value.ID != "" && value.ID != minion {
		m.taintJobLive(jid)
		m.acceptJobLiveBadge(jid, at)
		return
	}
	evidence := m.ensureJobLive(jid)
	if err := evidence.ObserveReturn(minion, value.Retcode, value.Success); err != nil {
		evidence.Taint()
	}
	m.storeJobLive(jid, evidence)
	m.dropConclusiveJobPending(jid)
	m.acceptJobLiveBadge(jid, at)
}

// dropConclusiveJobPending removes only automatic pending work; an explicit
// inspection always keeps its promise to load complete cached output.
func (m *Model) dropConclusiveJobPending(jid string) {
	evidence, ok := m.jobLive[jid]
	if !ok || !evidence.Conclusive() {
		return
	}
	for i, task := range m.jobQueue {
		if task.jid != jid || task.explicit {
			continue
		}
		m.jobQueue = append(m.jobQueue[:i], m.jobQueue[i+1:]...)
		return
	}
}

func (m Model) updateJobs(msg tea.Msg) (tea.Model, tea.Cmd) {
	switch msg := msg.(type) {
	case tea.PasteMsg:
		if m.jobSearch.Focused() {
			var cmd tea.Cmd
			m.jobSearch, cmd = m.jobSearch.Update(msg)
			m.alignJobSelection()
			return m, cmd
		}
	case tea.KeyPressMsg:
		key := msg.String()
		if key == "ctrl+c" {
			return m, tea.Quit
		}
		if m.help {
			if key == "esc" || key == "?" || key == "q" {
				m.help = false
				return m, nil
			}
			delta := scrollDelta(key, ui.PageRows(m.height, 1, false))
			m.jobHelpOffset = max(0, min(m.jobHelpOffset+delta, ui.JobsScrollLimit(m.jobsViewData(), 2)))
			return m, nil
		}
		if m.jobSearch.Focused() {
			if key == "enter" || key == "esc" {
				m.jobSearch.Blur()
				return m, nil
			}
			var cmd tea.Cmd
			m.jobSearch, cmd = m.jobSearch.Update(msg)
			m.alignJobSelection()
			return m, cmd
		}
		if cmd, handled := m.switchWorkspace(key); handled {
			return m, cmd
		}
		switch key {
		case "q":
			m.stopEvents()
			return m, tea.Quit
		case "?":
			m.help = true
			m.jobHelpOffset = 0
		case "/":
			if m.jobFocus == 0 {
				return m, m.jobSearch.Focus()
			}
		case "tab", "shift+tab":
			m.jobFocus = 1 - m.jobFocus
		case "esc":
			m.jobFocus = 0
		case "r":
			if m.jobFocus == 0 {
				return m, m.loadJobs(jobListManual)
			}
			return m, m.loadJob(true)
		case "enter":
			return m, m.loadJob(false)
		case "up", "down", "pgup", "pgdown":
			delta := scrollDelta(key, ui.PageRows(m.height, 1, false))
			if m.jobFocus == 0 {
				m.moveJob(delta)
			}
			m.jobDetailOffset = max(0, min(m.jobDetailOffset+delta, ui.JobsScrollLimit(m.jobsViewData(), 1)))
		}
	}
	return m, nil
}
