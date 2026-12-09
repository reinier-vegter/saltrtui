// Package jobs defines cache-backed, read-only Salt job observations.
package jobs

import (
	"context"
	"encoding/json"
	"errors"
	"regexp"
	"sort"
	"strings"
	"time"
	"unicode"
)

var jidPattern = regexp.MustCompile(`^[0-9]{14,24}$`)

// ValidJID reports whether id is one of the bounded Salt JID shapes accepted
// from the job cache and from live job events.
func ValidJID(id string) bool { return jidPattern.MatchString(id) }

type Summary struct {
	JID, Function, Target, TargetType, StartTime string
}

type Return struct {
	Value   json.RawMessage
	Retcode *int
	Success *bool
}

type Detail struct {
	Summary
	Minions []string
	Returns map[string]Return
}

type Gateway interface {
	ListRecentJobs(context.Context) ([]Summary, error)
	ReadJob(context.Context, string) (Detail, error)
}

func Filter(items []Summary, query string) []Summary {
	query = strings.ToLower(strings.TrimSpace(query))
	result := make([]Summary, 0, len(items))
	for _, item := range items {
		if strings.Contains(strings.ToLower(item.JID+" "+item.Function+" "+item.Target), query) {
			result = append(result, item)
		}
	}
	return result
}

func Sort(items []Summary) {
	sort.Slice(items, func(i, j int) bool { return items[i].JID > items[j].JID })
}

// UnknownDate and UnknownClock label rows whose StartTime is empty or does
// not match an observed Salt format. Dates are never inferred from JIDs.
const (
	UnknownDate  = "Date unknown"
	UnknownClock = "time unknown"
)

// startLayouts lists the zone-less StartTime formats observed from Salt's
// jobs runners. Go's parser accepts an optional fractional-second field in
// the value even for a layout that does not mention it, so the plain layout
// covers both whole-second and fractional values.
var startLayouts = []string{"2006, Jan 02 15:04:05", "2006, Jan 02 15:04:05.999999999"}

// ParseStartTime extracts the date ("YYYY-MM-DD") and 24-hour clock
// ("HH:MM:SS") from a Salt StartTime string without timezone conversion. ok
// reports whether raw matched an observed zone-less Salt format.
func ParseStartTime(raw string) (date, clock string, ok bool) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", "", false
	}
	for _, layout := range startLayouts {
		parsed, err := time.ParseInLocation(layout, raw, time.UTC)
		if err == nil {
			return parsed.Format("2006-01-02"), parsed.Format("15:04:05"), true
		}
	}
	return "", "", false
}

// Row is one rendered line of the Jobs list: a nonselectable date header or
// a job row with its parsed start clock.
type Row struct {
	Header bool
	// Date is the header label for header rows ("YYYY-MM-DD" or
	// "Date unknown") and the parsed date label carried by job rows.
	Date string
	// Clock is "HH:MM:SS" or "time unknown" for job rows; empty for headers.
	Clock string
	Job   Summary
}

// ComposeRows builds the scan-oriented Jobs list in the given order (expected
// descending JID). A date header is inserted whenever the parsed StartTime
// date changes between adjacent rows: before the first row, at each date
// transition, and again wherever non-monotonic timestamps make a date
// non-contiguous. Rows are never reordered.
func ComposeRows(items []Summary) []Row {
	rows := make([]Row, 0, len(items)+len(items)/4+1)
	previous := ""
	for _, job := range items {
		date, clock, ok := ParseStartTime(job.StartTime)
		if !ok {
			date, clock = UnknownDate, UnknownClock
		}
		if date != previous {
			rows = append(rows, Row{Header: true, Date: date})
			previous = date
		}
		rows = append(rows, Row{Date: date, Clock: clock, Job: job})
	}
	return rows
}

// WindowOffset clamps a composed-line offset for the given window capacity
// and keeps the selected job's line inside the window. It returns the clamped
// line offset and the selected job's line index, or -1 when the JID is not
// present in rows.
func WindowOffset(rows []Row, selectedJID string, offset, capacity int) (int, int) {
	line := -1
	for i, row := range rows {
		if !row.Header && row.Job.JID == selectedJID {
			line = i
			break
		}
	}
	offset = min(max(0, offset), max(0, len(rows)-capacity))
	if line >= 0 {
		if line < offset {
			offset = line
		} else if line >= offset+capacity {
			offset = line - capacity + 1
		}
	}
	return offset, line
}

// Outcome classifies a job from its cached per-minion return envelopes.
// The truthiness of the return payload is never evidence.
type Outcome int

const (
	OutcomeUnknown Outcome = iota
	OutcomeOK
	OutcomeFail
)

// failed reports whether one cached envelope carries an explicit failure:
// success=false or a nonzero retcode. An explicit failure dominates
// contradictory positive fields in the same envelope.
func (r Return) failed() bool {
	return (r.Success != nil && !*r.Success) || (r.Retcode != nil && *r.Retcode != 0)
}

// positive reports whether one cached envelope is positive evidence:
// success=true, or retcode=0 only when success does not explicitly fail.
func (r Return) positive() bool {
	if r.failed() {
		return false
	}
	return (r.Success != nil && *r.Success) || (r.Retcode != nil && *r.Retcode == 0)
}

// Outcome derives the job's outcome from the cached detail:
//
//   - FAIL when any returned envelope (expected or additional) explicitly
//     fails.
//   - OK when the expected-minion set is non-empty, every expected minion
//     has a cached return, and every returned envelope is positive.
//   - UNKNOWN for missing or incomplete returns, an absent/empty expected
//     set, and ambiguous or unreadable envelopes.
func (d Detail) Outcome() Outcome {
	if len(d.Minions) == 0 {
		return OutcomeUnknown
	}
	for _, ret := range d.Returns {
		if ret.failed() {
			return OutcomeFail
		}
	}
	for _, id := range d.Minions {
		ret, ok := d.Returns[id]
		if !ok || !ret.positive() {
			return OutcomeUnknown
		}
	}
	for _, ret := range d.Returns {
		if !ret.positive() {
			return OutcomeUnknown
		}
	}
	return OutcomeOK
}

// inspectionFunctions lists the exact runner functions SaltTUI itself uses to
// inspect the master job cache. Each invocation is otherwise a normal cached
// runner record and would enter recent history. Match functions exactly: a
// runner.jobs.* prefix filter would hide legitimate orchestration that merely
// shares the namespace.
//
// Salt has no reliable marker for "invoked by SaltTUI", so an identical
// function invoked by another client is hidden as well.
var inspectionFunctions = map[string]struct{}{
	"runner.jobs.list_job":         {},
	"runner.jobs.list_jobs_filter": {},
	"runner.jobs.list_jobs":        {},
	"runner.jobs.lookup_jid":       {},
	"runner.jobs.print_job":        {},
	"runner.jobs.exit_success":     {},
	"runner.jobs.last_run":         {},
}

// IsInspectionFunction reports whether function is one of the seven exact
// SaltTUI cache-inspection runner functions hidden from the Jobs list.
func IsInspectionFunction(function string) bool {
	_, ok := inspectionFunctions[function]
	return ok
}

// LiveEvidence retains only the bounded badge evidence observed from live
// master job events. Return payloads and job arguments are never retained: a
// per-minion envelope contributes only its success/retcode verdict.
//
// Taint records that a live gap or an unusable event makes positive-only
// evidence unsafe to treat as a complete job outcome. An explicit failure is
// still conclusive. Taint is sticky; later returns do not clear it.
type LiveEvidence struct {
	observedNew bool
	expected    map[string]struct{}
	returns     map[string]Return
	tainted     bool
}

func validMinion(id string) bool {
	return id != "" && !strings.ContainsFunc(id, unicode.IsControl)
}

// ObserveNew records that the job's new event was observed and adds its
// expected minions. Repeated new events expand the expected set. An invalid
// minion ID returns an error; the caller must taint the evidence.
func (e *LiveEvidence) ObserveNew(minions []string) error {
	e.observedNew = true
	if e.expected == nil {
		e.expected = make(map[string]struct{}, len(minions))
	}
	for _, id := range minions {
		if !validMinion(id) {
			return errors.New("invalid expected minion ID")
		}
		e.expected[id] = struct{}{}
	}
	return nil
}

// ObserveReturn records one minion's success/retcode verdict. Duplicate
// returns merge deterministically: an explicit failure dominates, a positive
// verdict upgrades an ambiguous one, and the first verdict of a class wins.
func (e *LiveEvidence) ObserveReturn(minion string, retcode *int, success *bool) error {
	if !validMinion(minion) {
		return errors.New("invalid returned minion ID")
	}
	if e.returns == nil {
		e.returns = make(map[string]Return)
	}
	incoming := Return{Retcode: retcode, Success: success}
	if existing, ok := e.returns[minion]; ok {
		e.returns[minion] = mergeEvidence(existing, incoming)
		return nil
	}
	e.returns[minion] = incoming
	return nil
}

func mergeEvidence(existing, incoming Return) Return {
	switch {
	case existing.failed():
		return existing
	case incoming.failed():
		return incoming
	case existing.positive():
		return existing
	case incoming.positive():
		return incoming
	default:
		return existing
	}
}

// Taint marks positive-only live evidence as unable to prove a complete
// outcome. It is intentionally sticky and never affects an explicit failure.
func (e *LiveEvidence) Taint() { e.tainted = true }

// Tainted reports whether a gap or malformed evidence affected this job.
func (e LiveEvidence) Tainted() bool { return e.tainted }

// Outcome derives the live outcome with the same envelope semantics as
// Detail.Outcome. It additionally requires an observed new event and a
// non-empty expected-minion set, because a single positive return alone does
// not prove that every expected minion answered.
//
//   - FAIL when any observed return explicitly fails.
//   - OK when new was observed, the expected set is non-empty, every expected
//     and additional returned minion is positive, and the evidence is not
//     tainted.
//   - UNKNOWN otherwise.
func (e LiveEvidence) Outcome() Outcome {
	for _, ret := range e.returns {
		if ret.failed() {
			return OutcomeFail
		}
	}
	if !e.observedNew || e.tainted || len(e.expected) == 0 {
		return OutcomeUnknown
	}
	for id := range e.expected {
		ret, ok := e.returns[id]
		if !ok || !ret.positive() {
			return OutcomeUnknown
		}
	}
	for _, ret := range e.returns {
		if !ret.positive() {
			return OutcomeUnknown
		}
	}
	return OutcomeOK
}

// Conclusive reports whether live evidence alone proves an outcome.
func (e LiveEvidence) Conclusive() bool { return e.Outcome() != OutcomeUnknown }
