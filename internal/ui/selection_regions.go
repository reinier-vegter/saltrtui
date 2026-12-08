package ui

// addSelectionRegion mirrors panel's bordered and tiny-fallback geometry. The
// caller supplies the panel's final screen position; no glyphs are inspected.
func addSelectionRegion(regions []SelectionRegion, id string, x, y, width, height, z int) []SelectionRegion {
	if id == "" || width <= 0 || height <= 0 {
		return regions
	}
	if width >= 6 && height >= 3 {
		x, y, width, height = x+2, y+1, width-4, height-2
	}
	if width <= 0 || height <= 0 {
		return regions
	}
	return append(regions, SelectionRegion{ID: id, X: x, Y: y, Width: width, Height: height, Z: z})
}

func FleetSelectionRegions(v ViewData) []SelectionRegion {
	w, h := max(0, v.Width), max(0, v.Height)
	if w == 0 || h <= 1 {
		return nil
	}
	frameRows := len(modeFrame(w, h, "Fleet", v.Context, ""))
	showUpdate := v.AvailableUpdate != "" && !v.Searching && !v.DetailSearching && !v.Help
	if showUpdate && h >= 3 {
		frameRows++
	}
	bodyHeight := h - frameRows - 1
	if bodyHeight <= 0 {
		return nil
	}
	if v.Help {
		return addSelectionRegion(nil, "fleet.help", 0, frameRows, w, bodyHeight, 0)
	}
	left := TargetWidth(w)
	if w < 68 && v.Focus == 1 {
		return addSelectionRegion(nil, "fleet.overview", 0, frameRows, w, bodyHeight, 0)
	}
	if w < 68 && v.Focus == 2 {
		return addSelectionRegion(nil, "fleet.details", 0, frameRows, w, bodyHeight, 0)
	}
	regions := addSelectionRegion(nil, "fleet.targets", 0, frameRows, left, bodyHeight, 0)
	switch {
	case w >= 100:
		middle := (w - 4 - left) / 2
		right := w - 4 - left - middle
		regions = addSelectionRegion(regions, "fleet.overview", left+2, frameRows, middle, bodyHeight, 0)
		regions = addSelectionRegion(regions, "fleet.details", left+middle+4, frameRows, right, bodyHeight, 0)
	case w >= 68:
		right := w - 2 - left
		id := "fleet.overview"
		if v.Focus == 2 {
			id = "fleet.details"
		}
		regions = addSelectionRegion(regions, id, left+2, frameRows, right, bodyHeight, 0)
	}
	return regions
}

func JobsSelectionRegions(v JobsViewData) []SelectionRegion {
	return splitSelectionRegions(v.Width, v.Height, v.Focus, v.Help, "Jobs", v.Context, "", "jobs.list", "jobs.detail", "jobs.help")
}

func AssignmentsSelectionRegions(v AssignmentsViewData) []SelectionRegion {
	return splitSelectionRegions(v.Width, v.Height, v.Focus, v.Help, "Assignments", v.Context, "", "assignments.tree", "assignments.details", "assignments.help")
}

func EventsSelectionRegions(v EventsViewData) []SelectionRegion {
	return splitSelectionRegions(v.Width, v.Height, v.Focus, v.Help, "Events", v.Context, "", "events.list", "events.detail", "events.help")
}

func splitSelectionRegions(width, height, focus int, help bool, mode, context, subview, listID, detailID, helpID string) []SelectionRegion {
	w, h := max(0, width), max(0, height)
	if w == 0 || h <= 1 {
		return nil
	}
	frameRows := len(modeFrame(w, h, mode, context, subview))
	bodyHeight := h - frameRows - 1
	if bodyHeight <= 0 {
		return nil
	}
	if help {
		return addSelectionRegion(nil, helpID, 0, frameRows, w, bodyHeight, 0)
	}
	left := w
	if w >= 68 {
		left = (w - 2) / 2
	}
	if w < 68 && focus == 1 {
		return addSelectionRegion(nil, detailID, 0, frameRows, w, bodyHeight, 0)
	}
	regions := addSelectionRegion(nil, listID, 0, frameRows, left, bodyHeight, 0)
	if w >= 68 {
		regions = addSelectionRegion(regions, detailID, left+2, frameRows, w-left-2, bodyHeight, 0)
	}
	return regions
}

func KeysSelectionRegions(v KeysViewData) []SelectionRegion {
	w, h := max(0, v.Width), max(0, v.Height)
	if w == 0 || h <= 1 || v.Confirm != "" {
		return nil
	}
	frameRows := len(modeFrame(w, h, "Keys", v.Context, ""))
	bodyHeight := keysBottomLayout(v).BodyHeight
	if bodyHeight <= 0 {
		return nil
	}
	if v.Help {
		return addSelectionRegion(nil, "keys.help", 0, frameRows, w, bodyHeight, 0)
	}
	left := w
	if w >= 68 {
		left = (w - 2) / 2
	}
	if w < 68 && v.Focus == 1 {
		return addSelectionRegion(nil, "keys.detail", 0, frameRows, w, bodyHeight, 0)
	}
	regions := addSelectionRegion(nil, "keys.list", 0, frameRows, left, bodyHeight, 0)
	if w >= 68 {
		regions = addSelectionRegion(regions, "keys.detail", left+2, frameRows, w-left-2, bodyHeight, 0)
	}
	return regions
}

func ConsoleSelectionRegions(v ConsoleViewData) []SelectionRegion {
	w, h := max(0, v.Width), max(0, v.Height)
	if w == 0 || h <= 1 {
		return nil
	}
	frameRows := len(modeFrame(w, h, "Fleet", v.Context, "Console · "+v.ID))
	bodyHeight := h - frameRows - 1
	if bodyHeight <= 0 {
		return nil
	}
	panelHeight := bodyHeight
	if bodyHeight >= 4 {
		panelHeight--
	}
	return addSelectionRegion(nil, "console.transcript", 0, frameRows, w, panelHeight, 0)
}

func TargetSelectionRegions(v TargetViewData) []SelectionRegion {
	w, h := max(0, v.Width), max(0, v.Height)
	if w == 0 || h <= 1 {
		return nil
	}
	frameRows := len(modeFrame(w, h, "Fleet", v.Context, "Target builder"))
	bodyHeight := h - frameRows - 1
	// This composite preview remains read-only under the pointer. Its draft
	// retains the existing keyboard owner; any editing key cancels selection.
	return addSelectionRegion(nil, "target.preview", 0, frameRows, w, bodyHeight, 0)
}

func HighstateSelectionRegions(v HighstateViewData) []SelectionRegion {
	w, h := max(0, v.Width), max(0, v.Height)
	if w == 0 || h <= 1 || v.Confirm {
		return nil
	}
	frameRows := len(modeFrame(w, h, "Fleet", v.Context, "Highstate · "+v.ID))
	bodyHeight := highstateBottomLayout(v).BodyHeight
	if bodyHeight <= 0 {
		return nil
	}
	id := "highstate.review"
	if v.Help {
		id = "highstate.help"
	}
	return addSelectionRegion(nil, id, 0, frameRows, w, bodyHeight, 0)
}

func UpdateSelectionRegions(v UpdateViewData) []SelectionRegion {
	w, h := max(0, v.Width), max(0, v.Height)
	if w == 0 || h <= 1 || v.Phase == "confirm" {
		return nil
	}
	frameRows := len(modeFrame(w, h, "Fleet", v.Context, "Update"))
	bodyHeight := updateBottomLayout(v).BodyHeight
	return addSelectionRegion(nil, "update.review", 0, frameRows, w, bodyHeight, 0)
}

func GraphOverlaySelectionRegions(v GraphViewData) []SelectionRegion {
	w, h := GraphOverlaySize(v.Width, v.Height)
	x, y := (v.Width-w)/2, (v.Height-h)/2
	// Modal background Fleet regions are intentionally absent. RenderGraph has
	// a four-row threshold, unlike the ordinary three-row bordered panel path.
	if w > 0 && h > 0 && (w < 6 || h < 4) {
		return []SelectionRegion{{ID: "fleet.graph", X: x, Y: y, Width: w, Height: h, Z: 1}}
	}
	regions := addSelectionRegion(nil, "fleet.graph", x, y, w, h, 1)
	if len(regions) == 1 {
		regions[0].NoticeRowOffset = -1
	}
	return regions
}
