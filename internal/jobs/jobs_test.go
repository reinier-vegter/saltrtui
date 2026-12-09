package jobs

import (
	"encoding/json"
	"testing"
)

func TestParseStartTime(t *testing.T) {
	tests := []struct {
		raw   string
		date  string
		clock string
		ok    bool
	}{
		{"2026, Sep 26 12:00:00", "2026-09-26", "12:00:00", true},
		{"2026, Sep 26 11:00:00.123456", "2026-09-26", "11:00:00", true},
		{"2026, Sep 26 11:00:00.123456789", "2026-09-26", "11:00:00", true},
		{"2026, Jan 02 00:15:09", "2026-01-02", "00:15:09", true},
		{"2026, Dec 31 23:59:59", "2026-12-31", "23:59:59", true},
		{"  2026, Sep 26 12:00:00  ", "2026-09-26", "12:00:00", true},
		{"", "", "", false},
		{"   ", "", "", false},
		{"bogus", "", "", false},
		{"2026-09-26 12:00:00", "", "", false},
		{"2026, Sep 26", "", "", false},
	}
	for _, test := range tests {
		date, clock, ok := ParseStartTime(test.raw)
		if date != test.date || clock != test.clock || ok != test.ok {
			t.Errorf("ParseStartTime(%q) = %q, %q, %v; want %q, %q, %v",
				test.raw, date, clock, ok, test.date, test.clock, test.ok)
		}
	}
}

func summary(jid, start string) Summary {
	return Summary{JID: jid, StartTime: start}
}

func TestComposeRowsGroupsDatesWithoutReordering(t *testing.T) {
	items := []Summary{
		summary("20260926120000000000", "2026, Sep 26 12:00:00"),
		summary("20260926110000000000", "2026, Sep 26 11:00:00.5"),
		summary("20260925100000000000", "2026, Sep 25 10:00:00"),
	}
	rows := ComposeRows(items)
	want := []struct {
		header bool
		date   string
		clock  string
		jid    string
	}{
		{true, "2026-09-26", "", ""},
		{false, "2026-09-26", "12:00:00", "20260926120000000000"},
		{false, "2026-09-26", "11:00:00", "20260926110000000000"},
		{true, "2026-09-25", "", ""},
		{false, "2026-09-25", "10:00:00", "20260925100000000000"},
	}
	if len(rows) != len(want) {
		t.Fatalf("ComposeRows produced %d rows; want %d: %+v", len(rows), len(want), rows)
	}
	for i, w := range want {
		if rows[i].Header != w.header || rows[i].Date != w.date || rows[i].Clock != w.clock || rows[i].Job.JID != w.jid {
			t.Errorf("row %d = %+v; want header=%v date=%q clock=%q jid=%q", i, rows[i], w.header, w.date, w.clock, w.jid)
		}
	}
}

func TestComposeRowsRepeatsNonContiguousDateHeaders(t *testing.T) {
	// Descending JID order, but a Sep 26 timestamp appears after Sep 25
	// rows: the Sep 26 header must repeat without reordering.
	items := []Summary{
		summary("20260926120000000000", "2026, Sep 26 12:00:00"),
		summary("20260925100000000000", "2026, Sep 25 10:00:00"),
		summary("20260924090000000000", "2026, Sep 26 09:30:00"),
	}
	rows := ComposeRows(items)
	dates := make([]string, 0, 3)
	for _, row := range rows {
		if row.Header {
			dates = append(dates, row.Date)
		}
	}
	if len(dates) != 3 || dates[0] != "2026-09-26" || dates[1] != "2026-09-25" || dates[2] != "2026-09-26" {
		t.Fatalf("headers = %v; want repeated 2026-09-26 around 2026-09-25", dates)
	}
	if rows[len(rows)-1].Job.JID != "20260924090000000000" {
		t.Fatalf("rows were reordered: %+v", rows)
	}
}

func TestComposeRowsUnknownTimesFallback(t *testing.T) {
	items := []Summary{
		summary("20260925120000000000", "2026, Sep 25 12:00:00"),
		summary("20260925110000000000", "bogus"),
		summary("20260925100000000000", ""),
		summary("20260925090000000000", "2026, Sep 25 09:00:00"),
	}
	rows := ComposeRows(items)
	var headers []string
	for _, row := range rows {
		if row.Header {
			headers = append(headers, row.Date)
			continue
		}
		if row.Job.JID == "20260925110000000000" || row.Job.JID == "20260925100000000000" {
			if row.Clock != UnknownClock || row.Date != UnknownDate {
				t.Fatalf("invalid time row %+v wants %q/%q", row, UnknownDate, UnknownClock)
			}
		}
	}
	// Invalid times form one contiguous group under Date unknown.
	want := []string{"2026-09-25", UnknownDate, "2026-09-25"}
	if len(headers) != len(want) {
		t.Fatalf("headers = %v; want %v", headers, want)
	}
	for i := range want {
		if headers[i] != want[i] {
			t.Fatalf("headers = %v; want %v", headers, want)
		}
	}
}

func TestComposeRowsEmpty(t *testing.T) {
	if rows := ComposeRows(nil); len(rows) != 0 {
		t.Fatalf("ComposeRows(nil) = %+v", rows)
	}
}

func TestWindowOffset(t *testing.T) {
	// Compose: header, j1, j2, j3, header, j4  (6 lines)
	items := []Summary{
		summary("j1", "2026, Sep 26 12:00:00"),
		summary("j2", "2026, Sep 26 11:00:00"),
		summary("j3", "2026, Sep 26 10:00:00"),
		summary("j4", "2026, Sep 25 09:00:00"),
	}
	rows := ComposeRows(items)
	if len(rows) != 6 {
		t.Fatalf("fixture composed %d rows: %+v", len(rows), rows)
	}
	tests := []struct {
		name       string
		selected   string
		offset     int
		capacity   int
		wantOffset int
		wantLine   int
	}{
		{"clamp negative", "j1", -3, 5, 0, 1},
		{"clamp beyond end", "j4", 99, 5, 1, 5},
		{"selected above window", "j1", 3, 3, 1, 1},
		{"selected below window", "j4", 0, 3, 3, 5},
		{"selected inside window", "j2", 1, 3, 1, 2},
		{"header line selected is skipped", "j2", 0, 2, 1, 2},
		{"missing jid", "nope", 2, 3, 2, -1},
		{"empty rows", "j1", 0, 3, 0, -1},
	}
	for _, test := range tests {
		source := rows
		if test.name == "empty rows" {
			source = nil
		}
		offset, line := WindowOffset(source, test.selected, test.offset, test.capacity)
		if offset != test.wantOffset || line != test.wantLine {
			t.Errorf("%s: WindowOffset = %d, %d; want %d, %d",
				test.name, offset, line, test.wantOffset, test.wantLine)
		}
	}
}

func TestWindowOffsetKeepsHeaderTogetherWithSelected(t *testing.T) {
	// Selected job on the last line with capacity 2: its header may scroll
	// off, but the selected line stays inside the window.
	items := []Summary{
		summary("j1", "2026, Sep 26 12:00:00"),
		summary("j2", "2026, Sep 25 09:00:00"),
	}
	rows := ComposeRows(items) // header, j1, header, j2
	offset, line := WindowOffset(rows, "j2", 0, 2)
	if line != 3 || offset != 2 {
		t.Fatalf("WindowOffset = %d, %d; want 2, 3", offset, line)
	}
}

func ret(success *bool, retcode *int, value string) Return {
	return Return{Value: json.RawMessage(value), Success: success, Retcode: retcode}
}

func b(v bool) *bool { return &v }
func i(v int) *int   { return &v }

func TestOutcome(t *testing.T) {
	tests := []struct {
		name    string
		minions []string
		returns map[string]Return
		want    Outcome
	}{
		{
			name:    "absent expected set",
			minions: nil,
			returns: map[string]Return{"a": ret(b(true), i(0), "true")},
			want:    OutcomeUnknown,
		},
		{
			name:    "empty expected set",
			minions: []string{},
			returns: map[string]Return{"a": ret(b(true), i(0), "true")},
			want:    OutcomeUnknown,
		},
		{
			name:    "missing return",
			minions: []string{"a"},
			returns: map[string]Return{},
			want:    OutcomeUnknown,
		},
		{
			name:    "all expected positive with success field",
			minions: []string{"a", "b"},
			returns: map[string]Return{"a": ret(b(true), nil, `"x"`), "b": ret(nil, i(0), `null`)},
			want:    OutcomeOK,
		},
		{
			name:    "all expected positive with retcode only",
			minions: []string{"a"},
			returns: map[string]Return{"a": ret(nil, i(0), "false")},
			want:    OutcomeOK,
		},
		{
			name:    "falsy payload is not failure",
			minions: []string{"a"},
			returns: map[string]Return{"a": ret(nil, i(0), "false")},
			want:    OutcomeOK,
		},
		{
			name:    "failure dominates contradictory success",
			minions: []string{"a"},
			returns: map[string]Return{"a": ret(b(true), i(5), `"x"`)},
			want:    OutcomeFail,
		},
		{
			name:    "explicit success false",
			minions: []string{"a"},
			returns: map[string]Return{"a": ret(b(false), i(0), `"x"`)},
			want:    OutcomeFail,
		},
		{
			name:    "one failed among many",
			minions: []string{"a", "b", "c"},
			returns: map[string]Return{"a": ret(b(true), i(0), "true"), "b": ret(nil, i(2), "true"), "c": ret(b(true), nil, "true")},
			want:    OutcomeFail,
		},
		{
			name:    "additional returned minion fails",
			minions: []string{"a"},
			returns: map[string]Return{"a": ret(b(true), i(0), "true"), "extra": ret(b(false), nil, "true")},
			want:    OutcomeFail,
		},
		{
			name:    "additional returned minion positive",
			minions: []string{"a"},
			returns: map[string]Return{"a": ret(b(true), i(0), "true"), "extra": ret(b(true), i(0), "true")},
			want:    OutcomeOK,
		},
		{
			name:    "failure dominates incomplete returns",
			minions: []string{"a", "b"},
			returns: map[string]Return{"a": ret(b(false), nil, "true")},
			want:    OutcomeFail,
		},
		{
			name:    "ambiguous envelope without explicit fields",
			minions: []string{"a"},
			returns: map[string]Return{"a": ret(nil, nil, "true")},
			want:    OutcomeUnknown,
		},
		{
			name:    "no returns at all",
			minions: []string{"a"},
			returns: nil,
			want:    OutcomeUnknown,
		},
	}
	for _, test := range tests {
		detail := Detail{Minions: test.minions, Returns: test.returns}
		if got := detail.Outcome(); got != test.want {
			t.Errorf("%s: Outcome = %v; want %v", test.name, got, test.want)
		}
	}
}

func TestFilterStillMatchesJID(t *testing.T) {
	items := []Summary{{JID: "20260925081234567890", Function: "test.ping", Target: "web-*"}}
	if got := Filter(items, "2026092508"); len(got) != 1 {
		t.Fatalf("JID search no longer matches: %+v", got)
	}
	if got := Filter(items, "test.ping"); len(got) != 1 {
		t.Fatalf("function search no longer matches: %+v", got)
	}
	if got := Filter(items, "nomatch"); len(got) != 0 {
		t.Fatalf("unexpected match: %+v", got)
	}
}

func TestIsInspectionFunctionExact(t *testing.T) {
	for _, function := range []string{
		"runner.jobs.list_job", "runner.jobs.list_jobs_filter", "runner.jobs.list_jobs",
		"runner.jobs.lookup_jid", "runner.jobs.print_job", "runner.jobs.exit_success",
		"runner.jobs.last_run",
	} {
		if !IsInspectionFunction(function) {
			t.Errorf("%q is not hidden", function)
		}
	}
	for _, function := range []string{
		"", "runner.jobs", "runner.jobs.", "runner.state.orchestrate", "state.orchestrate",
		"runner.jobs.list_job_custom", "runner.jobs.list_jobs_filter ", "runner.jobs.list_jobx",
		"jobs.list_job",
	} {
		if IsInspectionFunction(function) {
			t.Errorf("%q was hidden by a prefix/near-miss match", function)
		}
	}
}

func TestValidJID(t *testing.T) {
	for _, id := range []string{"12345678901234", "123456789012345678901234"} {
		if !ValidJID(id) {
			t.Errorf("%q rejected", id)
		}
	}
	for _, id := range []string{"", "1234567890123", "1234567890123456789012345", "2026092512400000000a", " 20260925124000000000", "-20260925124000000000"} {
		if ValidJID(id) {
			t.Errorf("%q accepted", id)
		}
	}
}

func TestLiveEvidenceOutcome(t *testing.T) {
	tests := []struct {
		name  string
		build func() LiveEvidence
		want  Outcome
	}{
		{
			name: "positive return without new",
			build: func() LiveEvidence {
				var e LiveEvidence
				_ = e.ObserveReturn("a", i(0), b(true))
				return e
			},
			want: OutcomeUnknown,
		},
		{
			name: "new with empty expected set",
			build: func() LiveEvidence {
				var e LiveEvidence
				_ = e.ObserveNew(nil)
				_ = e.ObserveReturn("a", i(0), b(true))
				return e
			},
			want: OutcomeUnknown,
		},
		{
			name: "missing expected return",
			build: func() LiveEvidence {
				var e LiveEvidence
				_ = e.ObserveNew([]string{"a", "b"})
				_ = e.ObserveReturn("a", i(0), b(true))
				return e
			},
			want: OutcomeUnknown,
		},
		{
			name: "all expected positive",
			build: func() LiveEvidence {
				var e LiveEvidence
				_ = e.ObserveNew([]string{"a", "b"})
				_ = e.ObserveReturn("a", i(0), b(true))
				_ = e.ObserveReturn("b", nil, b(true))
				return e
			},
			want: OutcomeOK,
		},
		{
			name: "additional positive minion",
			build: func() LiveEvidence {
				var e LiveEvidence
				_ = e.ObserveNew([]string{"a"})
				_ = e.ObserveReturn("a", i(0), nil)
				_ = e.ObserveReturn("extra", i(0), nil)
				return e
			},
			want: OutcomeOK,
		},
		{
			name: "additional failed minion",
			build: func() LiveEvidence {
				var e LiveEvidence
				_ = e.ObserveNew([]string{"a"})
				_ = e.ObserveReturn("a", i(0), nil)
				_ = e.ObserveReturn("extra", i(1), nil)
				return e
			},
			want: OutcomeFail,
		},
		{
			name: "explicit expected failure",
			build: func() LiveEvidence {
				var e LiveEvidence
				_ = e.ObserveNew([]string{"a"})
				_ = e.ObserveReturn("a", nil, b(false))
				return e
			},
			want: OutcomeFail,
		},
		{
			name: "ambiguous return",
			build: func() LiveEvidence {
				var e LiveEvidence
				_ = e.ObserveNew([]string{"a"})
				_ = e.ObserveReturn("a", nil, nil)
				return e
			},
			want: OutcomeUnknown,
		},
		{
			name: "tainted positive evidence",
			build: func() LiveEvidence {
				var e LiveEvidence
				_ = e.ObserveNew([]string{"a"})
				_ = e.ObserveReturn("a", i(0), b(true))
				e.Taint()
				return e
			},
			want: OutcomeUnknown,
		},
		{
			name: "tainted explicit failure remains conclusive",
			build: func() LiveEvidence {
				var e LiveEvidence
				_ = e.ObserveNew([]string{"a"})
				_ = e.ObserveReturn("a", i(2), nil)
				e.Taint()
				return e
			},
			want: OutcomeFail,
		},
		{
			name: "duplicate failure dominates positive",
			build: func() LiveEvidence {
				var e LiveEvidence
				_ = e.ObserveNew([]string{"a"})
				_ = e.ObserveReturn("a", i(0), b(true))
				_ = e.ObserveReturn("a", nil, b(false))
				return e
			},
			want: OutcomeFail,
		},
		{
			name: "duplicate positive cannot clear failure",
			build: func() LiveEvidence {
				var e LiveEvidence
				_ = e.ObserveNew([]string{"a"})
				_ = e.ObserveReturn("a", nil, b(false))
				_ = e.ObserveReturn("a", i(0), b(true))
				return e
			},
			want: OutcomeFail,
		},
		{
			name: "expected set expansion reopens unknown",
			build: func() LiveEvidence {
				var e LiveEvidence
				_ = e.ObserveNew([]string{"a"})
				_ = e.ObserveReturn("a", i(0), b(true))
				_ = e.ObserveNew([]string{"a", "b"})
				return e
			},
			want: OutcomeUnknown,
		},
		{
			name: "expected set expansion completed",
			build: func() LiveEvidence {
				var e LiveEvidence
				_ = e.ObserveNew([]string{"a"})
				_ = e.ObserveReturn("a", i(0), b(true))
				_ = e.ObserveNew([]string{"a", "b"})
				_ = e.ObserveReturn("b", i(0), b(true))
				return e
			},
			want: OutcomeOK,
		},
	}
	for _, test := range tests {
		evidence := test.build()
		if got := evidence.Outcome(); got != test.want {
			t.Errorf("%s: Outcome = %v; want %v", test.name, got, test.want)
		}
		if got := evidence.Conclusive(); got != (test.want != OutcomeUnknown) {
			t.Errorf("%s: Conclusive = %v; want %v", test.name, got, test.want != OutcomeUnknown)
		}
	}
}

func TestLiveEvidenceInputValidationAndTaint(t *testing.T) {
	var invalid LiveEvidence
	if err := invalid.ObserveNew([]string{"ok", ""}); err == nil {
		t.Fatal("empty expected minion accepted")
	}
	if err := invalid.ObserveReturn("bad\x00id", nil, b(true)); err == nil {
		t.Fatal("control character in returned minion accepted")
	}

	var evidence LiveEvidence
	_ = evidence.ObserveNew([]string{"a"})
	_ = evidence.ObserveReturn("a", nil, b(true))
	if evidence.Outcome() != OutcomeOK {
		t.Fatal("valid evidence did not become OK")
	}
	evidence.Taint()
	if !evidence.Tainted() {
		t.Fatal("taint flag not retained")
	}
	_ = evidence.ObserveReturn("a", i(0), b(true))
	if evidence.Outcome() != OutcomeUnknown {
		t.Fatal("later returns cleared taint")
	}
}
