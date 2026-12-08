package ui

import (
	"fmt"
	"strings"
	"testing"

	"charm.land/lipgloss/v2"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
)

func selectionTestFrame(height int) SelectionFrame {
	left := panel("Left", []string{"alpha", "bravo", "A你好B", "abcdef…"}, 0, 28, height, false, nil)
	right := panel("Right", []string{"JID: secret", "wrapped detail"}, 0, 28, height, false, nil)
	content := lipgloss.JoinHorizontal(lipgloss.Top, left, "  ", right)
	regions := addSelectionRegion(nil, "left", 0, 0, 28, height, 0)
	regions = addSelectionRegion(regions, "right", 30, 0, 28, height, 0)
	return SelectionFrame{Content: content, Regions: regions}
}

func TestTextSelectionConfinesDragAndCopiesVisibleRows(t *testing.T) {
	frame := selectionTestFrame(9)
	var selection TextSelection
	if !selection.Begin(frame, 2, 2) {
		t.Fatal("left panel content was not selectable")
	}
	selection.Extend(frame, 32, 4) // inside the right panel
	text, ok := selection.End(frame, 32, 4)
	if !ok {
		t.Fatal("completed selection did not produce a payload")
	}
	want := "alpha\nbravo\nA你好B"
	if text != want {
		t.Fatalf("payload = %q; want %q", text, want)
	}
	if strings.Contains(text, "secret") || strings.Contains(text, "detail") || strings.Contains(text, "│") {
		t.Fatalf("selection crossed a panel or included a border: %q", text)
	}
	if rendered := ansi.Strip(selection.Render(frame)); !strings.Contains(rendered, "copy requested") {
		t.Fatalf("copy feedback does not distinguish a request from success:\n%s", rendered)
	}
}

func TestTextSelectionBackwardMultilineAndEllipsis(t *testing.T) {
	frame := selectionTestFrame(9)
	var backward TextSelection
	backward.Begin(frame, 5, 3)
	backward.Extend(frame, 4, 2)
	text, ok := backward.End(frame, 4, 2)
	if !ok || text != "pha\nbra" {
		t.Fatalf("backward payload = %q, %t; want %q", text, ok, "pha\nbra")
	}

	var ellipsis TextSelection
	ellipsis.Begin(frame, 2, 5)
	ellipsis.Extend(frame, 25, 5)
	text, ok = ellipsis.End(frame, 25, 5)
	if !ok || text != "abcdef…" {
		t.Fatalf("ellipsis payload = %q, %t; want the displayed ellipsis", text, ok)
	}
}

func TestTextSelectionCopiesRenderedSoftWraps(t *testing.T) {
	wrapped := styledLines([]string{"alpha beta gamma"}, 8)
	content := panel("Wrapped", wrapped, 0, 12, 7, false, nil)
	frame := SelectionFrame{Content: content, Regions: addSelectionRegion(nil, "wrapped", 0, 0, 12, 7, 0)}
	region := frame.Regions[0]
	var selection TextSelection
	selection.Begin(frame, region.X, region.Y+1)
	// Deliberately make release differ from the last motion coordinate.
	selection.Extend(frame, region.X, region.Y+1)
	text, ok := selection.End(frame, region.X+region.Width-1, region.Y+len(wrapped))
	var wantLines []string
	for _, line := range wrapped {
		wantLines = append(wantLines, strings.TrimRight(ansi.Strip(line), " "))
	}
	want := strings.Join(wantLines, "\n")
	if !ok || text != want {
		t.Fatalf("wrapped payload = %q, %t; want %q", text, ok, want)
	}
}

func TestTextSelectionUsesOnlyScrolledVisibleContent(t *testing.T) {
	content := panel("Scrolled", []string{"zero", "one", "two", "three"}, 1, 24, 5, false, nil)
	frame := SelectionFrame{Content: content, Regions: addSelectionRegion(nil, "scrolled", 0, 0, 24, 5, 0)}
	var selection TextSelection
	if !selection.Begin(frame, 2, 2) {
		t.Fatal("visible scrolled line was not selectable")
	}
	selection.Extend(frame, 8, 3)
	text, ok := selection.End(frame, 8, 3)
	if !ok || text != "one\ntwo" {
		t.Fatalf("scrolled payload = %q, %t; want %q", text, ok, "one\ntwo")
	}
	if strings.Contains(text, "zero") || strings.Contains(text, "three") {
		t.Fatalf("offscreen content leaked into selection: %q", text)
	}
}

func TestTextSelectionWideCellsAndStyledGeometry(t *testing.T) {
	frame := selectionTestFrame(9)
	var selection TextSelection
	selection.Begin(frame, 3, 4)
	selection.Extend(frame, 7, 4)
	rendered := selection.Render(frame)
	if ansi.Strip(rendered) != ansi.Strip(frame.Content) {
		t.Fatal("selection highlighting changed visible text before copy")
	}
	reversed := false
	for _, line := range selectionCellLines(rendered) {
		for _, cell := range line {
			if cell.Style.Attrs&uv.AttrReverse != 0 {
				reversed = true
			}
		}
	}
	if !reversed {
		t.Fatal("selection did not apply a reverse-video highlight")
	}
	cells := selectionCellLines(rendered)
	for _, check := range []struct {
		x    int
		want bool
	}{{2, false}, {3, true}, {5, true}, {7, false}} {
		got := cells[4][check.x].Style.Attrs&uv.AttrReverse != 0
		if got != check.want {
			t.Fatalf("reverse at (%d,4) = %t; want %t", check.x, got, check.want)
		}
	}
	before, after := strings.Split(frame.Content, "\n"), strings.Split(rendered, "\n")
	if len(before) != len(after) {
		t.Fatalf("selection changed row count: %d -> %d", len(before), len(after))
	}
	for i := range before {
		if ansi.StringWidth(before[i]) != ansi.StringWidth(after[i]) {
			t.Fatalf("selection changed width on row %d: %d -> %d", i, ansi.StringWidth(before[i]), ansi.StringWidth(after[i]))
		}
	}
	text, ok := selection.End(frame, 7, 4)
	if !ok || text != "你好" {
		t.Fatalf("wide-cell payload = %q, %t; want %q", text, ok, "你好")
	}
}

func TestTextSelectionNormalizesWholeGraphemes(t *testing.T) {
	for _, grapheme := range []string{"你", "é", "🇫🇷", "👨‍👩‍👧‍👦", "�"} {
		t.Run(grapheme, func(t *testing.T) {
			content := panel("Graphemes", []string{"A" + grapheme + "B"}, 0, 40, 5, false, nil)
			frame := SelectionFrame{Content: content, Regions: addSelectionRegion(nil, "graphemes", 0, 0, 40, 5, 0)}
			var selection TextSelection
			selection.Begin(frame, 3, 2)
			selection.Extend(frame, 3, 2)
			text, ok := selection.End(frame, 3+ansi.StringWidth(grapheme), 2)
			if !ok || text != grapheme {
				t.Fatalf("payload = %q, %t; want whole grapheme %q", text, ok, grapheme)
			}
			var reverse TextSelection
			reverse.Begin(frame, 3+ansi.StringWidth(grapheme), 2)
			reverse.Extend(frame, 3, 2)
			text, ok = reverse.End(frame, 3, 2)
			if !ok || text != grapheme {
				t.Fatalf("reverse payload = %q, %t; want whole grapheme %q", text, ok, grapheme)
			}
		})
	}
}

func TestTextSelectionExactWidthAndLargeBuffers(t *testing.T) {
	for _, row := range []string{"12345678", "1234 678", "abcdefg…"} {
		t.Run("exact width "+row, func(t *testing.T) {
			content := panel("Exact", []string{row, "next"}, 0, 12, 5, false, nil)
			frame := SelectionFrame{Content: content, Regions: addSelectionRegion(nil, "exact", 0, 0, 12, 5, 0)}
			var selection TextSelection
			selection.Begin(frame, 2, 2)
			selection.Extend(frame, 6, 3)
			text, ok := selection.End(frame, 6, 3)
			if !ok || text != row+"\nnext" {
				t.Fatalf("payload = %q, %t; want %q", text, ok, row+"\nnext")
			}
		})
	}
	t.Run("above 500 cells", func(t *testing.T) {
		content := panel("Wide", []string{strings.Repeat("a", 501)}, 0, 505, 5, false, nil)
		frame := SelectionFrame{Content: content, Regions: addSelectionRegion(nil, "wide", 0, 0, 505, 5, 0)}
		var selection TextSelection
		selection.Begin(frame, 502, 2)
		selection.Extend(frame, 502, 2)
		text, ok := selection.End(frame, 503, 2)
		if !ok || text != "a" {
			t.Fatalf("wide payload = %q, %t", text, ok)
		}
	})
	t.Run("above 99 rows", func(t *testing.T) {
		rows := make([]string, 102)
		for i := range rows {
			rows[i] = "row"
		}
		rows[100] = "marker"
		content := panel("Tall", rows, 0, 20, 105, false, nil)
		frame := SelectionFrame{Content: content, Regions: addSelectionRegion(nil, "tall", 0, 0, 20, 105, 0)}
		var selection TextSelection
		selection.Begin(frame, 2, 102)
		selection.Extend(frame, 2, 102)
		text, ok := selection.End(frame, 8, 102)
		if !ok || text != "marker" {
			t.Fatalf("tall payload = %q, %t", text, ok)
		}
	})
}

func TestTextSelectionRejectsChromeBordersAndStaleFrames(t *testing.T) {
	chrome := SelectionFrame{Content: actionBar(80, "", false, hint{"q", "quit"})}
	var selection TextSelection
	if selection.Begin(chrome, 4, 0) {
		t.Fatal("global action chrome became selectable")
	}
	frame := selectionTestFrame(9)
	if selection.Begin(frame, 0, 0) {
		t.Fatal("panel border became selectable")
	}
	selection.Begin(frame, 2, 2)
	selection.Extend(frame, 5, 2)
	changed := selectionTestFrame(10)
	if got := selection.Render(changed); got != changed.Content {
		t.Fatal("stale selection changed a resized frame")
	}
	if _, ok := selection.End(changed, 5, 2); ok {
		t.Fatal("stale selection produced a clipboard payload")
	}
}

func TestSelectionRegionsHaveExplicitModalPolicy(t *testing.T) {
	if regions := KeysSelectionRegions(KeysViewData{Width: 100, Height: 24, Confirm: "accept"}); len(regions) != 0 {
		t.Fatal("key confirmation exposed background or prompt selection")
	}
	if regions := HighstateSelectionRegions(HighstateViewData{Width: 100, Height: 24, Confirm: true}); len(regions) != 0 {
		t.Fatal("highstate confirmation exposed background or prompt selection")
	}
	if regions := UpdateSelectionRegions(UpdateViewData{Width: 100, Height: 24, Phase: "confirm"}); len(regions) != 0 {
		t.Fatal("update confirmation exposed background or prompt selection")
	}
	graph := graphFixture()
	graph.Width, graph.Height = 120, 24
	regions := GraphOverlaySelectionRegions(graph)
	if len(regions) != 1 || regions[0].ID != "fleet.graph" {
		t.Fatalf("graph modal regions = %#v", regions)
	}
}

func TestSelectionRegionsCoverReadOnlyRendererFamilies(t *testing.T) {
	graph := graphFixture()
	graph.Width, graph.Height = 120, 24
	fleet := ViewData{Width: 120, Height: 24}
	tests := []struct {
		name    string
		content string
		regions []SelectionRegion
	}{
		{"Fleet", Render(fleet), FleetSelectionRegions(fleet)},
		{"Fleet help", Render(ViewData{Width: 120, Height: 24, Help: true}), FleetSelectionRegions(ViewData{Width: 120, Height: 24, Help: true})},
		{"Jobs", RenderJobs(JobsViewData{Width: 120, Height: 24, Selected: "jid", Items: []JobSummary{{JID: "jid"}}}), JobsSelectionRegions(JobsViewData{Width: 120, Height: 24, Selected: "jid", Items: []JobSummary{{JID: "jid"}}})},
		{"Jobs help", RenderJobs(JobsViewData{Width: 120, Height: 24, Help: true}), JobsSelectionRegions(JobsViewData{Width: 120, Height: 24, Help: true})},
		{"Assignments", RenderAssignments(AssignmentsViewData{Width: 120, Height: 24}), AssignmentsSelectionRegions(AssignmentsViewData{Width: 120, Height: 24})},
		{"Assignments help", RenderAssignments(AssignmentsViewData{Width: 120, Height: 24, Help: true}), AssignmentsSelectionRegions(AssignmentsViewData{Width: 120, Height: 24, Help: true})},
		{"Events", RenderEvents(EventsViewData{Width: 120, Height: 24, Family: "all"}), EventsSelectionRegions(EventsViewData{Width: 120, Height: 24, Family: "all"})},
		{"Events help", RenderEvents(EventsViewData{Width: 120, Height: 24, Family: "all", Help: true}), EventsSelectionRegions(EventsViewData{Width: 120, Height: 24, Family: "all", Help: true})},
		{"Keys", RenderKeys(KeysViewData{Width: 120, Height: 24}), KeysSelectionRegions(KeysViewData{Width: 120, Height: 24})},
		{"Keys help", RenderKeys(KeysViewData{Width: 120, Height: 24, Help: true}), KeysSelectionRegions(KeysViewData{Width: 120, Height: 24, Help: true})},
		{"Console", RenderConsole(ConsoleViewData{Width: 120, Height: 24, Entries: []ConsoleEntry{{Command: "echo ok", Stdout: "ok"}}}), ConsoleSelectionRegions(ConsoleViewData{Width: 120, Height: 24, Entries: []ConsoleEntry{{Command: "echo ok", Stdout: "ok"}}})},
		{"Target", RenderTarget(TargetViewData{Width: 120, Height: 24}), TargetSelectionRegions(TargetViewData{Width: 120, Height: 24})},
		{"Highstate", RenderHighstate(HighstateViewData{Width: 120, Height: 24}), HighstateSelectionRegions(HighstateViewData{Width: 120, Height: 24})},
		{"Highstate help", RenderHighstate(HighstateViewData{Width: 120, Height: 24, Help: true}), HighstateSelectionRegions(HighstateViewData{Width: 120, Height: 24, Help: true})},
		{"Update", RenderSelfUpdate(UpdateViewData{Width: 120, Height: 24}), UpdateSelectionRegions(UpdateViewData{Width: 120, Height: 24})},
		{"Graph overlay", RenderGraphOverlay(Render(fleet), graph), GraphOverlaySelectionRegions(graph)},
	}
	for _, test := range tests {
		t.Run(test.name, func(t *testing.T) {
			if len(test.regions) == 0 {
				t.Fatalf("no selectable read-only panel found:\n%s", ansi.Strip(test.content))
			}
			frame := SelectionFrame{Content: test.content, Regions: test.regions}
			cells := selectionCellLines(test.content)
			for _, region := range test.regions {
				if got := cellText(cells[region.Y-1], region.X-2); got != "╭" {
					t.Fatalf("region %s left border = %q; want ╭", region.ID, got)
				}
				if got := cellText(cells[region.Y-1], region.X+region.Width+1); got != "╮" {
					t.Fatalf("region %s right border = %q; want ╮", region.ID, got)
				}
				endCell := min(3, region.Width-1)
				line := selectionRegionLines(cells, region)[0]
				want := line.slice(0, line.graphemeAtCell(endCell))
				var selection TextSelection
				if !selection.Begin(frame, region.X, region.Y) {
					t.Fatalf("region %s rejected pointer", region.ID)
				}
				selection.Extend(frame, region.X+endCell, region.Y)
				text, ok := selection.End(frame, region.X+endCell, region.Y)
				if !ok || text != want || text == "" {
					t.Fatalf("region %s payload = %q, %t; want %q", region.ID, text, ok, want)
				}
			}
		})
	}
}

func TestSelectionNarrowAndTinyLayouts(t *testing.T) {
	for _, size := range [][2]int{{80, 10}, {68, 10}, {36, 10}, {20, 10}, {5, 10}, {1, 10}, {20, 3}} {
		width, height := size[0], size[1]
		data := JobsViewData{Width: width, Height: height, Items: []JobSummary{{JID: "jid", Function: "test.ping"}}}
		frame := SelectionFrame{Content: RenderJobs(data), Regions: JobsSelectionRegions(data)}
		if len(frame.Regions) == 0 {
			t.Fatalf("width %d lost its explicit narrow/tiny panel region", width)
		}
		region := frame.Regions[0]
		var selection TextSelection
		if !selection.Begin(frame, region.X, region.Y) {
			t.Fatalf("width %d region rejected pointer", width)
		}
		selection.Extend(frame, region.X, region.Y)
		if text, ok := selection.End(frame, region.X+region.Width, region.Y); !ok || text == "" {
			t.Fatalf("width %d tiny/narrow payload = %q, %t", width, text, ok)
		}
		rendered := selection.Render(frame)
		before, after := strings.Split(frame.Content, "\n"), strings.Split(rendered, "\n")
		for i := range before {
			if ansi.StringWidth(before[i]) != ansi.StringWidth(after[i]) {
				t.Fatalf("width %d height %d row %d changed geometry", width, height, i)
			}
		}
	}
}

func TestGraphSelectionUsesFallbackGeometryAndTitleFeedback(t *testing.T) {
	for _, width := range []int{120, 80, 5} {
		t.Run(fmt.Sprintf("width=%d", width), func(t *testing.T) {
			graph := graphFixture()
			graph.Width, graph.Height = width, 4
			fleet := ViewData{Width: width, Height: 4}
			frame := SelectionFrame{Content: RenderGraphOverlay(Render(fleet), graph), Regions: GraphOverlaySelectionRegions(graph)}
			if len(frame.Regions) != 1 {
				t.Fatalf("regions = %#v", frame.Regions)
			}
			region := frame.Regions[0]
			w, h := GraphOverlaySize(width, 4)
			if region.X != (width-w)/2 || region.Y != (4-h)/2 || region.Width != w || region.Height != h {
				t.Fatalf("fallback region = %#v; want full %dx%d overlay", region, w, h)
			}
			var selection TextSelection
			if !selection.Begin(frame, region.X, region.Y) {
				t.Fatal("fallback graph rejected first-row drag")
			}
			text, ok := selection.End(frame, region.X+region.Width, region.Y+region.Height-1)
			fallbackLine := clip("esc closes · resize", w)
			want := strings.TrimRight(strings.Join([]string{fallbackLine, fallbackLine, fallbackLine}, "\n"), " ")
			if h == 3 && (!ok || text != want) {
				t.Fatalf("three-row graph payload = %q, %t; want %q", text, ok, want)
			}
		})
	}

	graph := graphFixture()
	graph.Width, graph.Height = 120, 24
	frame := SelectionFrame{Content: RenderGraphOverlay(Render(ViewData{Width: 120, Height: 24}), graph), Regions: GraphOverlaySelectionRegions(graph)}
	region := frame.Regions[0]
	var selection TextSelection
	selection.Begin(frame, region.X, region.Y)
	if _, ok := selection.End(frame, region.X+5, region.Y); !ok {
		t.Fatal("normal graph selection failed")
	}
	before := strings.Split(ansi.Strip(frame.Content), "\n")
	after := strings.Split(ansi.Strip(selection.Render(frame)), "\n")
	if len(before) != len(after) {
		t.Fatal("graph feedback changed frame height")
	}
	if !strings.Contains(after[region.Y-1], selectionCopyNotice) {
		t.Fatalf("graph title row lacks feedback: %q", after[region.Y-1])
	}
	if after[region.Y] != before[region.Y] {
		t.Fatalf("graph summary row changed:\nbefore %q\nafter  %q", before[region.Y], after[region.Y])
	}
	for i := range before {
		if ansi.StringWidth(before[i]) != ansi.StringWidth(after[i]) {
			t.Fatalf("graph feedback changed row %d width", i)
		}
	}
}
