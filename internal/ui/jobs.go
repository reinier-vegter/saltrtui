package ui

import (
	"bytes"
	"encoding/json"
	"fmt"
	"sort"
	"strings"

	"charm.land/lipgloss/v2"
	"github.com/charmbracelet/x/ansi"

	"saltrtui/internal/jobs"
)

// Job types mirror the cache-backed observations in the jobs package.
type (
	JobSummary = jobs.Summary
	JobReturn  = jobs.Return
	JobDetail  = jobs.Detail
)

// JobBadge labels a job row's derived outcome. PENDING means only that a
// local automatic or explicit detail read is queued or in flight; it is never
// Salt queued/running status. UNREAD means no evidence and no read attempt.
type JobBadge int

const (
	JobUnknown JobBadge = iota
	JobOK
	JobFail
	JobPending
	JobUnread
)

type JobsViewData struct {
	Width, Height, Focus, Offset, DetailOffset, HelpOffset int
	Help, Searching                                        bool
	Context, Query, Search, Selected                       string
	Notice                                                 string
	Items                                                  []JobSummary
	List, Detail                                           Source
	Job                                                    JobDetail
	// SelectedStartTime is the selected summary's raw, unmodified StartTime.
	SelectedStartTime string
	Badges            map[string]JobBadge
}

var (
	jobHeader = lipgloss.NewStyle().Foreground(lipgloss.Color("81")).Bold(true).Underline(true)
	jobOK     = lipgloss.NewStyle().Foreground(lipgloss.Color("41")).Bold(true)
)

// badgeText renders a compact badge padded to a common width so the
// function column stays aligned. All five remain distinguishable after ANSI
// stripping by their text alone.
func badgeText(b JobBadge) string {
	var text string
	switch b {
	case JobOK:
		text = jobOK.Render("✓ OK")
	case JobFail:
		text = failure.Render("✗ FAIL")
	case JobPending:
		text = noticeStyle.Render("PENDING")
	case JobUnread:
		text = muted.Render("NOT LOADED")
	default:
		text = muted.Render("UNKNOWN")
	}
	return text + strings.Repeat(" ", max(0, 10-ansi.StringWidth(text)))
}

func jobListLines(v JobsViewData, width, capacity int) ([]string, int, string) {
	if len(v.Items) == 0 {
		text := "No cached jobs found"
		switch {
		case v.List.Busy && v.List.At.IsZero():
			text = "Loading recent jobs…"
		case v.List.Err != nil && v.List.At.IsZero():
			text = "Jobs unavailable"
		case v.List.At.IsZero():
			text = "Jobs not loaded"
		case v.Query != "":
			text = "No matching jobs"
		}
		return []string{muted.Render(clip(text, width))}, 0, "Jobs 0/0"
	}
	index := 0
	for i, job := range v.Items {
		if job.JID == v.Selected {
			index = i
			break
		}
	}
	rows := jobs.ComposeRows(v.Items)
	offset, _ := jobs.WindowOffset(rows, v.Selected, v.Offset, capacity)
	lines := make([]string, 0, len(rows))
	for _, row := range rows {
		if row.Header {
			lines = append(lines, jobHeader.Render(fixed(row.Date, width)))
			continue
		}
		badge := badgeText(v.Badges[row.Job.JID])
		line := clean(row.Clock) + "  " + badge + "  " + clean(row.Job.Function) + "  " + clean(row.Job.Target)
		if row.Job.JID == v.Selected {
			lines = append(lines, selected.Width(width).Render(fixed("> "+line, width)))
		} else {
			lines = append(lines, item.Render(fixed("  "+line, width)))
		}
	}
	return lines, offset, fmt.Sprintf("Jobs %d/%d", index+1, len(v.Items))
}

func jobDetailLines(v JobsViewData, width int) []string {
	if v.Selected == "" {
		return styledLines([]string{"No job selected."}, width)
	}
	lines := []string{"JID: " + v.Selected}
	if v.Job.JID == v.Selected && !v.Detail.At.IsZero() {
		job := v.Job
		lines = append(lines, "Function: "+job.Function, "Target: "+job.Target,
			"Target type: "+job.TargetType, "Started: "+job.StartTime,
			fmt.Sprintf("Expected minions: %d", len(job.Minions)),
			fmt.Sprintf("Cached returns: %d", len(job.Returns)), "")
		ids := make([]string, 0, len(job.Minions)+len(job.Returns))
		seen := make(map[string]bool)
		for _, id := range job.Minions {
			if !seen[id] {
				ids = append(ids, id)
				seen[id] = true
			}
		}
		for id := range job.Returns {
			if !seen[id] {
				ids = append(ids, id)
			}
		}
		sort.Strings(ids)
		for _, id := range ids {
			ret, ok := job.Returns[id]
			if !ok {
				lines = append(lines, id+": no return recorded")
				continue
			}
			status := id + ": cached return"
			if ret.Retcode != nil {
				status += fmt.Sprintf(" · retcode %d", *ret.Retcode)
			}
			if ret.Success != nil {
				status += fmt.Sprintf(" · success %t", *ret.Success)
			}
			lines = append(lines, status)
			var pretty bytes.Buffer
			if err := json.Indent(&pretty, ret.Value, "", "  "); err != nil {
				pretty.Write(ret.Value)
			}
			for part := range strings.SplitSeq(pretty.String(), "\n") {
				lines = append(lines, "  "+part)
			}
		}
		if len(ids) == 0 {
			lines = append(lines, "No cached minion returns or expected minions recorded.")
		}
	} else {
		// Show the selected summary's original, unmodified start time while
		// the detail is loading, errored, or never read.
		lines = append(lines, "Started: "+v.SelectedStartTime)
		if v.Detail.At.IsZero() && !v.Detail.Busy && v.Detail.Err == nil {
			lines = append(lines, "Returns not loaded yet.")
		}
	}
	lines = append(lines, sourceLine("Job detail", v.Detail))
	return styledLines(lines, width)
}

func jobsHelpLines(width int) []string {
	return styledLines([]string{
		"Jobs navigation", "",
		"f Fleet  j Jobs  a Assignments  e Events  k Keys",
		"tab switch panels  / search JID/function/target  enter inspect job",
		"r refresh focused panel  pgup/pgdown page",
		"Rows show the start clock and outcome: ✓ OK, ✗ FAIL, PENDING, UNKNOWN.",
		"Up to 50 recent jobs load cached outcomes automatically, two at a time.",
		"PENDING means queued or reading cached returns locally, not Salt progress.",
		"NOT LOADED means no outcome read has started for that row.",
		"Enter inspects the selected job and prioritizes its complete cached returns.",
		"Job-new events refresh this list automatically as bounded one-shot batches.",
		"Missing notification rows mean outside the latest 50-job snapshot, not the raw cache.",
		"r refreshes the list or rereads the selected detail in full.",
		"Listener notices name Events r; Jobs r never restarts the event listener.",
		"✓ OK needs every expected minion's positive return; any explicit failure is ✗ FAIL.",
		"Live events can prove an outcome, but gaps make positive-only evidence UNKNOWN.",
		"Salt cache-inspection runner jobs are hidden from this list.",
		"Rows with unreadable times are grouped under Date unknown.",
		"Missing returns do not imply failure or completion.",
	}, width)
}

func JobsScrollLimit(v JobsViewData, which int) int {
	if v.Width < 6 || v.Height < 6 {
		return 0
	}
	width := v.Width
	if which == 1 && v.Width >= 68 {
		width = v.Width - (v.Width-2)/2 - 2
	}
	var lines []string
	if which == 2 {
		lines = jobsHelpLines(width - 4)
	} else if which == 1 {
		lines = jobDetailLines(v, width-4)
	} else {
		return 0
	}
	return max(0, len(lines)-PageRows(v.Height, 1, false))
}

// JobsListCapacity reports the Jobs list panel's rendered row capacity for
// the current size, focus, and help state, mirroring RenderJobs. present is
// false whenever no list panel is rendered: the help view, the narrow
// detail-only focus below the split width, or no body at all.
func JobsListCapacity(width, height, focus int, help bool) (capacity int, present bool) {
	w, h := max(0, width), max(0, height)
	if help || (w < 68 && focus == 1) || w <= 0 || h <= 1 {
		return 0, false
	}
	frame := 1
	if w >= NavigationMinimumWidth() && h >= 4 {
		frame = 2
	}
	bodyHeight := h - frame - 1
	if bodyHeight <= 0 {
		return 0, false
	}
	return max(1, bodyHeight-4), true
}

func RenderJobs(v JobsViewData) string {
	w, h := max(0, v.Width), max(0, v.Height)
	if w == 0 || h == 0 {
		return ""
	}
	hints := []hint{{"↑↓", "move/scroll"}, {"/", "search"}, {"enter", "inspect"}, {"tab", "panel"}, {"r", "refresh"}, {"?", "help"}, {"q", "quit"}}
	notice := ""
	alert := false
	if v.Searching {
		hints = []hint{{"enter/esc", "close search"}, {"ctrl+c", "quit"}}
		notice = "Filter jobs"
	} else if v.Help {
		hints = []hint{{"↑↓", "scroll help"}, {"esc/?", "return"}, {"ctrl+c", "quit"}}
	} else if v.List.Err != nil {
		hints, notice, alert = []hint{{"r", "retry"}, {"?", "help"}}, "Jobs: "+v.List.Err.Error(), true
	} else if v.Focus == 1 && v.Detail.Err != nil {
		hints, notice, alert = []hint{{"r", "retry"}, {"?", "help"}}, "Job detail stale/error", true
	} else if v.Notice != "" {
		// Automatic-update/reconciliation notices never replace the list
		// invocation error; they explain retained-window or listener state.
		hints, notice = []hint{{"r", "refresh"}, {"?", "help"}}, v.Notice
	}
	if h == 1 {
		return actionBar(w, notice, alert, hints...)
	}
	frame := modeFrame(w, h, "Jobs", v.Context, "")
	bodyHeight := h - len(frame) - 1
	if bodyHeight > 0 {
		var body string
		if v.Help {
			body = panel("Jobs keys", jobsHelpLines(w-4), v.HelpOffset, w, bodyHeight, true, nil)
		} else {
			left := w
			if w >= 68 {
				left = (w - 2) / 2
			}
			capacity, _ := JobsListCapacity(w, h, v.Focus, v.Help)
			list, offset, title := jobListLines(v, max(0, left-4), capacity)
			var pinned []string
			if bodyHeight >= 5 {
				search := muted
				if v.Searching {
					search = accent
				}
				pinned = []string{search.Render(clip(ansi.Strip(v.Search), left-4))}
			} else if v.Searching {
				title = ansi.Strip(v.Search)
			}
			body = panel(title, list, offset, left, bodyHeight, v.Focus == 0, pinned)
			if w >= 68 {
				right := w - left - 2
				body = lipgloss.JoinHorizontal(lipgloss.Top, body, "  ", panel("Job detail", jobDetailLines(v, right-4), v.DetailOffset, right, bodyHeight, v.Focus == 1, nil))
			} else if v.Focus == 1 {
				body = panel("Job detail", jobDetailLines(v, w-4), v.DetailOffset, w, bodyHeight, true, nil)
			}
		}
		frame = append(frame, strings.Split(body, "\n")...)
	}
	frame = append(frame, actionBar(w, notice, alert, hints...))
	return strings.Join(frame, "\n")
}
