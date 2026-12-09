package app

import (
	"fmt"
	"strings"
	"testing"
	"time"

	tea "charm.land/bubbletea/v2"
	"github.com/charmbracelet/x/ansi"
	"saltrtui/internal/jobs"
	"saltrtui/internal/keys"
)

func selectionTextPoint(t *testing.T, content, text string) (int, int) {
	t.Helper()
	for y, line := range strings.Split(ansi.Strip(content), "\n") {
		if index := strings.Index(line, text); index >= 0 {
			return ansi.StringWidth(line[:index]), y
		}
	}
	t.Fatalf("text %q not found in frame:\n%s", text, ansi.Strip(content))
	return 0, 0
}

func mouseUpdate(m Model, msg tea.MouseMsg) (Model, tea.Cmd) {
	next, cmd := m.Update(msg)
	return next.(Model), cmd
}

func TestJobsMouseSelectionRequestsExactClipboardText(t *testing.T) {
	m, _ := openJobsFixture(t, 120, 24)
	if got := m.View().MouseMode; got != tea.MouseModeCellMotion {
		t.Fatalf("mouse mode = %v; want cell motion", got)
	}
	content := m.View().Content
	x, y := selectionTextPoint(t, content, "state.highstate")
	selectedJob, focus := m.selectedJob, m.jobFocus
	m, _ = mouseUpdate(m, tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	m, _ = mouseUpdate(m, tea.MouseMotionMsg{X: x + len("state.highstate"), Y: y, Button: tea.MouseLeft})
	m, cmd := mouseUpdate(m, tea.MouseReleaseMsg{X: x + len("state.highstate"), Y: y, Button: tea.MouseLeft})
	if cmd == nil {
		t.Fatal("mouse release did not request clipboard output")
	}
	msgs := collectCmdMsgs(cmd)
	if len(msgs) != 1 || fmt.Sprintf("%T", msgs[0]) != "tea.setClipboardMsg" {
		t.Fatalf("clipboard command messages = %#v", msgs)
	}
	if got := fmt.Sprint(msgs[0]); got != "state.highstate" {
		t.Fatalf("clipboard payload = %q; want %q", got, "state.highstate")
	}
	if m.selectedJob != selectedJob || m.focus != focus {
		t.Fatalf("text selection changed Jobs state: job %q -> %q, focus %d -> %d", selectedJob, m.selectedJob, focus, m.jobFocus)
	}
	if view := ansi.Strip(m.View().Content); !strings.Contains(view, "copy requested") {
		t.Fatalf("copy request feedback missing:\n%s", view)
	}
	m = press(m, tea.KeyTab)
	if m.jobFocus != 1 || m.selectedJob != selectedJob {
		t.Fatal("existing keyboard focus workflow changed after copying")
	}
}

func TestJobsMouseDragCannotCopyAdjacentPanel(t *testing.T) {
	m, _ := openJobsFixture(t, 120, 24)
	content := m.View().Content
	x, y := selectionTextPoint(t, content, "state.highstate")
	rightX, rightY := selectionTextPoint(t, content, "JID:")
	m, _ = mouseUpdate(m, tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	m, _ = mouseUpdate(m, tea.MouseMotionMsg{X: rightX, Y: rightY, Button: tea.MouseLeft})
	m, cmd := mouseUpdate(m, tea.MouseReleaseMsg{X: rightX, Y: rightY, Button: tea.MouseLeft})
	if cmd == nil {
		t.Fatal("confined drag did not produce a clipboard request")
	}
	payload := fmt.Sprint(collectCmdMsgs(cmd)[0])
	if !strings.Contains(payload, "2026-09-26") || strings.Contains(payload, "JID:") || strings.Contains(payload, "Function:") {
		t.Fatalf("payload crossed into Job detail: %q", payload)
	}
}

func TestMouseSelectionIgnoresChromeAndInvalidatesResize(t *testing.T) {
	m, _ := openJobsFixture(t, 120, 24)
	m, cmd := mouseUpdate(m, tea.MouseClickMsg{X: 2, Y: m.height - 1, Button: tea.MouseLeft})
	m, _ = mouseUpdate(m, tea.MouseMotionMsg{X: 8, Y: m.height - 1, Button: tea.MouseLeft})
	m, cmd = mouseUpdate(m, tea.MouseReleaseMsg{X: 8, Y: m.height - 1, Button: tea.MouseLeft})
	if cmd != nil {
		t.Fatal("global action chrome produced clipboard output")
	}

	content := m.View().Content
	x, y := selectionTextPoint(t, content, "state.highstate")
	m, _ = mouseUpdate(m, tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	m, _ = mouseUpdate(m, tea.MouseMotionMsg{X: x + 5, Y: y, Button: tea.MouseLeft})
	m = update(m, tea.WindowSizeMsg{Width: 100, Height: 20})
	_, cmd = mouseUpdate(m, tea.MouseReleaseMsg{X: x + 5, Y: y, Button: tea.MouseLeft})
	if cmd != nil {
		t.Fatal("resized stale selection produced clipboard output")
	}
}

func TestMouseSelectionInvalidatesAsynchronousFrameChange(t *testing.T) {
	m, _ := openJobsFixture(t, 120, 24)
	// Start the selected job's detail read, then return focus to the list
	// while it is still in flight.
	m, _ = stepKey(m, tea.KeyEnter)
	m, _ = stepKey(m, tea.KeyTab)
	content := m.View().Content
	x, y := selectionTextPoint(t, content, "state.highstate")
	m, _ = mouseUpdate(m, tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	m, _ = mouseUpdate(m, tea.MouseMotionMsg{X: x + 5, Y: y, Button: tea.MouseLeft})
	m = update(m, jobLoaded{"master-a", 1, fixtureJ1, okDetail(fixtureJ1), time.Now(), nil})
	_, cmd := mouseUpdate(m, tea.MouseReleaseMsg{X: x + 5, Y: y, Button: tea.MouseLeft})
	if cmd != nil {
		t.Fatal("selection copied after an asynchronous result changed the frame")
	}
}

func TestMouseSelectionBlocksModalBackground(t *testing.T) {
	m, _ := openJobsFixture(t, 120, 24)
	m.activeView, m.graph.open, m.graph.id = 0, true, "web-01"
	// This is visible Fleet body content outside the centered graph. Modal
	// policy must reject it even though Fleet ordinarily declares this panel.
	_, cmd := mouseUpdate(m, tea.MouseClickMsg{X: 2, Y: 10, Button: tea.MouseLeft})
	m, _ = mouseUpdate(m, tea.MouseMotionMsg{X: 6, Y: 10, Button: tea.MouseLeft})
	_, cmd = mouseUpdate(m, tea.MouseReleaseMsg{X: 6, Y: 10, Button: tea.MouseLeft})
	if cmd != nil {
		t.Fatal("Fleet background selection escaped the graph modal policy")
	}

	m.graph.open = false
	m.activeView = 6
	m.key.confirm = keys.Accept
	content := m.View().Content
	x, y := selectionTextPoint(t, content, "Keys not loaded")
	m, _ = mouseUpdate(m, tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
	_, cmd = mouseUpdate(m, tea.MouseReleaseMsg{X: x + 4, Y: y, Button: tea.MouseLeft})
	if cmd != nil {
		t.Fatal("decision prompt allowed background selection")
	}
}

func TestMouseSelectionCannotReviveAcrossIntermediateFrame(t *testing.T) {
	for _, copied := range []bool{false, true} {
		t.Run(fmt.Sprintf("copied=%t", copied), func(t *testing.T) {
			m, _ := openJobsFixture(t, 120, 24)
			original := m.View().Content
			x, y := selectionTextPoint(t, original, "state.highstate")
			m, _ = mouseUpdate(m, tea.MouseClickMsg{X: x, Y: y, Button: tea.MouseLeft})
			m, _ = mouseUpdate(m, tea.MouseMotionMsg{X: x + 5, Y: y, Button: tea.MouseLeft})
			if copied {
				var cmd tea.Cmd
				m, cmd = mouseUpdate(m, tea.MouseReleaseMsg{X: x + 5, Y: y, Button: tea.MouseLeft})
				if cmd == nil || !strings.Contains(ansi.Strip(m.View().Content), "copy requested") {
					t.Fatal("fixture did not establish copy feedback")
				}
			}
			items := append([]jobs.Summary(nil), m.jobList.Value...)
			at := m.jobList.At
			changed := append([]jobs.Summary(nil), items...)
			changed[0].Function = "state.changed"
			m = update(m, jobsLoaded{"master-a", m.jobRequest, changed, at, nil})
			if m.View().Content == original {
				t.Fatal("intermediate fixture did not change the frame")
			}
			if m.selection.HasState() {
				t.Fatal("intermediate frame retained selection state")
			}
			m = update(m, jobsLoaded{"master-a", m.jobRequest, items, at, nil})
			if got := m.View().Content; got != original {
				t.Fatal("fixture did not return to its original frame")
			}
			if strings.Contains(ansi.Strip(m.View().Content), "copy requested") {
				t.Fatal("old copy feedback revived after A -> B -> A")
			}
			_, cmd := mouseUpdate(m, tea.MouseReleaseMsg{X: x + 5, Y: y, Button: tea.MouseLeft})
			if cmd != nil {
				t.Fatal("old drag revived after A -> B -> A")
			}
		})
	}
}
