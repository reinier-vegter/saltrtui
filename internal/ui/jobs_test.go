package ui

import (
	"encoding/json"
	"errors"
	"strings"
	"testing"
	"time"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"
)

func TestJobReturnsRenderCompleteJSONAndReachTail(t *testing.T) {
	jid := "20261001000000000000"
	blob := strings.Repeat("~", 6000)
	data := JobsViewData{Width: 120, Height: 25, Context: "/etc/salt", Selected: jid, Focus: 1,
		Items: []JobSummary{{JID: jid}},
		Job: JobDetail{Summary: JobSummary{JID: jid}, Minions: []string{"a", "b"}, Returns: map[string]JobReturn{
			"a": {Value: json.RawMessage(`{"blob":"` + blob + `","tail":"JOB-TAIL-A"}`)},
			"b": {Value: json.RawMessage(`{"tail":"JOB-TAIL-B","note":"東京"}`)},
		}},
		Detail: Source{At: time.Now()}}
	content := strings.Join(jobDetailLines(data, 60), "\n")
	if strings.Contains(content, "(truncated)") || strings.Count(content, "~") != len(blob) ||
		!strings.Contains(content, "JOB-TAIL-A") || !strings.Contains(content, "JOB-TAIL-B") || !strings.Contains(content, "東京") {
		t.Fatalf("job return content was shortened or lost: %d bytes", strings.Count(content, "~"))
	}
	for _, size := range [][2]int{{120, 25}, {100, 12}, {80, 10}, {36, 10}} {
		data.Width, data.Height = size[0], size[1]
		found := map[string]bool{}
		for offset := 0; offset <= JobsScrollLimit(data, 1); offset++ {
			data.DetailOffset = offset
			view := ansi.Strip(RenderJobs(data))
			for _, tail := range []string{"JOB-TAIL-A", "JOB-TAIL-B"} {
				if strings.Contains(view, tail) {
					found[tail] = true
				}
			}
		}
		if !found["JOB-TAIL-A"] || !found["JOB-TAIL-B"] {
			t.Fatalf("%dx%d: complete returns unreachable: %+v", size[0], size[1], found)
		}
		data.DetailOffset = JobsScrollLimit(data, 1)
		if view := ansi.Strip(RenderJobs(data)); !strings.Contains(view, "Job detail: checked") {
			t.Fatalf("%dx%d: final source line unreachable", size[0], size[1])
		}
	}
}

func TestJobsFullscreenAndReturns(t *testing.T) {
	jid := "20260925124000000000"
	data := JobsViewData{Width: 100, Height: 11, Context: "/etc/salt", Selected: jid, Items: []JobSummary{{JID: jid, Function: "test.ping", Target: "web-*"}}, Job: JobDetail{Summary: JobSummary{JID: jid, Function: "test.ping", Target: "web-*", StartTime: "now"}, Minions: []string{"a", "b"}, Returns: map[string]JobReturn{"a": {Value: json.RawMessage(`false`)}}}, Detail: Source{At: time.Now()}}
	text := strings.Join(jobDetailLines(data, 30), "\n")
	if !strings.Contains(text, "b: no return recorded") || !strings.Contains(text, "false") {
		t.Fatalf("returns not rendered clearly: %s", text)
	}
	for _, w := range []int{120, 80, 36, 5, 1} {
		for _, h := range []int{25, 8, 4, 1} {
			for _, focus := range []int{0, 1} {
				data.Width, data.Height, data.Focus = w, h, focus
				for _, help := range []bool{false, true} {
					data.Help = help
					lines := strings.Split(RenderJobs(data), "\n")
					if len(lines) != h {
						t.Fatalf("jobs frame height %dx%d: %d", w, h, len(lines))
					}
					for _, line := range lines {
						if lipgloss.Width(line) != w {
							t.Fatalf("jobs frame width %dx%d: %d %q", w, h, lipgloss.Width(line), ansi.Strip(line))
						}
					}
				}
			}
		}
	}
	data.Width, data.Height, data.Help, data.Focus = 36, 8, false, 1
	data.DetailOffset = JobsScrollLimit(data, 1)
	if view := ansi.Strip(RenderJobs(data)); !strings.Contains(view, "Job detail") || !strings.Contains(view, "F") {
		t.Fatalf("detail/footer lost: %s", view)
	}
}

// jobsFixture builds a representative scan surface: two valid date groups,
// a repeated day header, invalid timestamps, all badge states, and a
// selected row. JIDs stay valid and descending.
func jobsFixture() (JobsViewData, []string) {
	items := []JobSummary{
		{JID: "20260926120000000000", Function: "state.highstate", Target: "web-*", StartTime: "2026, Sep 26 12:00:00"},
		{JID: "20260926110000000000", Function: "test.ping", Target: "web-*", StartTime: "2026, Sep 26 11:00:00.123456"},
		{JID: "20260926100000000000", Function: "state.apply", Target: "db-*", StartTime: "2026, Sep 26 10:00:00"},
		{JID: "20260925090000000000", Function: "grains.items", Target: "web-01", StartTime: "bogus"},
		{JID: "20260925080000000000", Function: "cmd.run", Target: "web-02", StartTime: ""},
		{JID: "20260924070000000000", Function: "test.sleep", Target: "*", StartTime: "2026, Sep 26 09:30:00"},
	}
	badges := map[string]JobBadge{
		"20260926120000000000": JobOK,
		"20260926110000000000": JobFail,
		"20260926100000000000": JobPending,
		"20260925090000000000": JobUnknown,
		"20260925080000000000": JobUnread,
		"20260924070000000000": JobUnread,
	}
	return JobsViewData{
		Width: 120, Height: 25, Context: "/etc/salt", Focus: 0,
		Selected: "20260926120000000000", SelectedStartTime: "2026, Sep 26 12:00:00",
		Items: items, Badges: badges,
		List: Source{At: time.Now()},
	}, []string{"20260926120000000000", "20260926110000000000", "20260926100000000000",
		"20260925090000000000", "20260925080000000000", "20260924070000000000"}
}

func TestJobsFixtureWideFrame(t *testing.T) {
	data, jids := jobsFixture()
	view := ansi.Strip(RenderJobs(data))
	// Date headers, repeated day, and both fallbacks.
	for _, text := range []string{"2026-09-26", "Date unknown", "12:00:00", "11:00:00", "10:00:00", "09:30:00", "time unknown"} {
		if !strings.Contains(view, text) {
			t.Errorf("wide frame missing %q", text)
		}
	}
	if strings.Count(view, "2026-09-26") != 2 {
		t.Errorf("non-contiguous day header not repeated: %d occurrences", strings.Count(view, "2026-09-26"))
	}
	// All badge states, distinguishable after ANSI stripping.
	for _, text := range []string{"✓ OK", "✗ FAIL", "PENDING", "UNKNOWN", "NOT LOADED"} {
		if !strings.Contains(view, text) {
			t.Errorf("wide frame missing badge %q", text)
		}
	}
	// No JID in list rows; the selected JID appears exactly once, in the
	// detail, and no other JID appears anywhere.
	for _, jid := range jids {
		want := 1
		if jid != "20260926120000000000" {
			want = 0
		}
		if n := strings.Count(view, jid); n != want {
			t.Errorf("JID %s appears %d times; want %d", jid, n, want)
		}
	}
	if !strings.Contains(view, "JID: 20260926120000000000") {
		t.Errorf("selected JID not shown in detail")
	}
	// The selected row leads with its clock; raw start time preserved in detail.
	if !strings.Contains(view, "> 12:00:00") {
		t.Errorf("selected row not marked: %q", view)
	}
	if !strings.Contains(view, "Started: 2026, Sep 26 12:00:00") {
		t.Errorf("raw start time not preserved: %q", view)
	}
	// Descending validated-JID order preserved.
	order := []string{"state.highstate", "test.ping", "state.apply", "grains.items", "cmd.run", "test.sleep"}
	last := -1
	for _, fn := range order {
		at := strings.Index(view, fn)
		if at < 0 || at < last {
			t.Fatalf("row order broken at %s", fn)
		}
		last = at
	}
	// Headers precede their group's rows.
	if strings.Index(view, "2026-09-26") > strings.Index(view, "state.highstate") {
		t.Error("first date header does not precede its rows")
	}
	if strings.LastIndex(view, "2026-09-26") > strings.Index(view, "test.sleep") {
		t.Error("repeated header does not precede its rows")
	}
	// Exact geometry.
	lines := strings.Split(RenderJobs(data), "\n")
	if len(lines) != data.Height {
		t.Fatalf("frame height %d; want %d", len(lines), data.Height)
	}
	for i, line := range lines {
		if lipgloss.Width(line) != data.Width {
			t.Fatalf("line %d width %d; want %d", i, lipgloss.Width(line), data.Width)
		}
	}
}

func TestJobsFixtureNarrowFrame(t *testing.T) {
	data, _ := jobsFixture()
	data.Width, data.Height = 36, 12
	view := ansi.Strip(RenderJobs(data))
	// Capacity 5: header, the three Sep 26 jobs, and the Date unknown header.
	for _, text := range []string{"2026-09-26", "12:00:00", "11:00:00", "10:00:00", "Date unknown"} {
		if !strings.Contains(view, text) {
			t.Errorf("narrow frame missing %q", text)
		}
	}
	// The fourth job and later rows are outside the window.
	for _, text := range []string{"grains.items", "cmd.run", "test.sleep", "09:30:00"} {
		if strings.Contains(view, text) {
			t.Errorf("narrow frame leaked offscreen row %q", text)
		}
	}
	lines := strings.Split(RenderJobs(data), "\n")
	if len(lines) != data.Height {
		t.Fatalf("frame height %d; want %d", len(lines), data.Height)
	}
	for i, line := range lines {
		if lipgloss.Width(line) != data.Width {
			t.Fatalf("line %d width %d; want %d", i, lipgloss.Width(line), data.Width)
		}
	}
}

func TestJobsFixtureNarrowDetailOnly(t *testing.T) {
	data, _ := jobsFixture()
	data.Width, data.Height, data.Focus = 36, 12, 1
	view := ansi.Strip(RenderJobs(data))
	// Narrow detail focus shows the selected summary's JID and raw start
	// time during loading; the list surface is not rendered.
	for _, text := range []string{"JID: 20260926120000000000", "Started: 2026, Sep 26 12:00:00", "Returns not loaded yet."} {
		if !strings.Contains(view, text) {
			t.Errorf("narrow detail-only missing %q", text)
		}
	}
	for _, text := range []string{"✓ OK", "✗ FAIL", "PENDING", "11:00:00"} {
		if strings.Contains(view, text) {
			t.Errorf("narrow detail-only leaked list content %q", text)
		}
	}
	// JobsListCapacity agrees that no list is rendered.
	if _, present := JobsListCapacity(36, 12, 1, false); present {
		t.Error("JobsListCapacity reports a list at narrow detail focus")
	}
}

func TestJobsDetailShowsRawStartDuringError(t *testing.T) {
	data, _ := jobsFixture()
	data.Detail = Source{Err: errors.New("expired")}
	view := ansi.Strip(RenderJobs(data))
	if !strings.Contains(view, "JID: 20260926120000000000") ||
		!strings.Contains(view, "Started: 2026, Sep 26 12:00:00") ||
		strings.Contains(view, "Returns not loaded yet.") ||
		!strings.Contains(view, "stale/error") {
		t.Fatalf("error state lost the raw summary metadata: %s", view)
	}
}

func TestJobsHelpDescribesAutomaticAndLiveLimits(t *testing.T) {
	help := strings.Join(jobsHelpLines(100), "\n")
	for _, text := range []string{
		"Up to 50 recent jobs load cached outcomes automatically, two at a time.",
		"PENDING means queued or reading cached returns locally",
		"NOT LOADED means no outcome read has started",
		"Live events can prove an outcome, but gaps make positive-only evidence UNKNOWN.",
		"Salt cache-inspection runner jobs are hidden from this list.",
	} {
		if !strings.Contains(help, text) {
			t.Errorf("help missing %q:\n%s", text, help)
		}
	}
}

func TestJobsListCapacityMirrorsRenderJobs(t *testing.T) {
	tests := []struct {
		width, height, focus int
		help                 bool
		present              bool
		capacity             int
	}{
		{120, 25, 0, false, true, 18},
		{120, 12, 0, false, true, 5},
		{120, 12, 1, false, true, 5},
		{36, 12, 0, false, true, 5},
		{36, 12, 1, false, false, 0},
		{120, 25, 0, true, false, 0},
		{120, 1, 0, false, false, 0},
		{120, 3, 0, false, true, 1},
		{20, 12, 0, false, true, 6},
		{0, 12, 0, false, false, 0},
		{120, 0, 0, false, false, 0},
		{67, 12, 1, false, false, 0},
		{68, 12, 1, false, true, 5},
	}
	for _, test := range tests {
		capacity, present := JobsListCapacity(test.width, test.height, test.focus, test.help)
		if present != test.present || capacity != test.capacity {
			t.Errorf("JobsListCapacity(%d, %d, %d, %v) = %d, %v; want %d, %v",
				test.width, test.height, test.focus, test.help, capacity, present, test.capacity, test.present)
		}
	}
}

func TestJobsActionBarNoticePriority(t *testing.T) {
	const marker = "NOTICE-MARKER; press r"
	data := JobsViewData{Width: 120, Height: 10, Context: "master", Selected: "20260925124000000000",
		Items: []JobSummary{{JID: "20260925124000000000", Function: "test.ping"}}, Notice: marker}
	view := ansi.Strip(RenderJobs(data))
	if !strings.Contains(view, marker) {
		t.Fatalf("notice missing from action bar: %s", view)
	}
	data.List.Err = errors.New("denied")
	if view := ansi.Strip(RenderJobs(data)); !strings.Contains(view, "Jobs: denied") || strings.Contains(view, marker) {
		t.Fatalf("list error did not take priority over the notice: %s", view)
	}
	data.List.Err = nil
	data.Focus = 1
	data.Detail.Err = errors.New("expired")
	if view := ansi.Strip(RenderJobs(data)); !strings.Contains(view, "stale/error") || strings.Contains(view, marker) {
		t.Fatalf("detail error did not take priority over the notice: %s", view)
	}
	data.Detail.Err = nil
	data.Searching = true
	if view := ansi.Strip(RenderJobs(data)); !strings.Contains(view, "Filter jobs") || strings.Contains(view, marker) {
		t.Fatalf("search mode did not take priority over the notice: %s", view)
	}
	data.Searching = false
	data.Help = true
	if view := ansi.Strip(RenderJobs(data)); strings.Contains(view, marker) {
		t.Fatalf("help mode kept a body action-bar notice: %s", view)
	}
}
