package app

import (
	tea "charm.land/bubbletea/v2"
	"saltrtui/internal/ui"
)

// baseFrame is the immutable unhighlighted frame and its explicit read-only
// regions. Mouse coordinates and copied text always refer to this snapshot.
func (m Model) baseFrame() ui.SelectionFrame {
	var frame ui.SelectionFrame
	if m.activeView == 9 {
		data := m.assignmentsViewData()
		frame.Content = ui.RenderAssignments(data)
		frame.Regions = ui.AssignmentsSelectionRegions(data)
	} else if m.activeView == 8 {
		data := m.updateViewData()
		frame.Content = ui.RenderSelfUpdate(data)
		frame.Regions = ui.UpdateSelectionRegions(data)
	} else if m.activeView == 7 {
		data := m.highstateViewData()
		frame.Content = ui.RenderHighstate(data)
		frame.Regions = ui.HighstateSelectionRegions(data)
	} else if m.activeView == 6 {
		data := m.keysViewData()
		frame.Content = ui.RenderKeys(data)
		frame.Regions = ui.KeysSelectionRegions(data)
	} else if m.activeView == 4 {
		data := m.eventsViewData()
		frame.Content = ui.RenderEvents(data)
		frame.Regions = ui.EventsSelectionRegions(data)
	} else if m.activeView == 3 {
		data := m.targetViewData()
		frame.Content = ui.RenderTarget(data)
		frame.Regions = ui.TargetSelectionRegions(data)
	} else if m.activeView == 1 {
		data := m.jobsViewData()
		frame.Content = ui.RenderJobs(data)
		frame.Regions = ui.JobsSelectionRegions(data)
	} else if m.activeView == 2 {
		data := m.consoleViewData(m.consoleID)
		frame.Content = ui.RenderConsole(data)
		frame.Regions = ui.ConsoleSelectionRegions(data)
	} else {
		data := m.viewData()
		frame.Content = ui.Render(data)
		frame.Regions = ui.FleetSelectionRegions(data)
	}
	if m.graph.open {
		data := m.graphViewData()
		frame.Content = ui.RenderGraphOverlay(frame.Content, data)
		frame.Regions = ui.GraphOverlaySelectionRegions(data)
	}
	return frame
}

func (m Model) updateMouse(msg tea.MouseMsg) (tea.Model, tea.Cmd) {
	frame := m.baseFrame()
	mouse := msg.Mouse()
	switch event := msg.(type) {
	case tea.MouseClickMsg:
		if event.Button == tea.MouseLeft {
			m.selection.Begin(frame, mouse.X, mouse.Y)
		}
	case tea.MouseMotionMsg:
		m.selection.Extend(frame, mouse.X, mouse.Y)
	case tea.MouseReleaseMsg:
		if event.Button == tea.MouseLeft {
			if text, ok := m.selection.End(frame, mouse.X, mouse.Y); ok {
				return m, tea.SetClipboard(text)
			}
		}
	}
	return m, nil
}
