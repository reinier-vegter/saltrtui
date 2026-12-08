package ui

import (
	"strings"

	"charm.land/bubbles/v2/textarea"
	uv "github.com/charmbracelet/ultraviolet"
	"github.com/charmbracelet/x/ansi"
	"github.com/rivo/uniseg"
)

const selectionCopyNotice = "copy requested; paste to verify"

// SelectionRegion identifies one explicitly selectable rectangle in terminal
// cells. Renderers own these descriptors; arbitrary box-drawing text is never
// reinterpreted as a panel. Z resolves intentionally overlapping overlays.
type SelectionRegion struct {
	ID                  string
	X, Y, Width, Height int
	Z                   int
	// NoticeRowOffset is zero for ordinary in-panel headings. Bordered graph
	// overlays use -1 to place feedback on their title border.
	NoticeRowOffset int
}

func (r SelectionRegion) area() int {
	return r.Width * r.Height
}

func (r SelectionRegion) contains(x, y int) bool {
	return x >= r.X && x < r.X+r.Width && y >= r.Y && y < r.Y+r.Height
}

// SelectionFrame couples the immutable unhighlighted frame with its explicitly
// declared read-only regions.
type SelectionFrame struct {
	Content string
	Regions []SelectionRegion
}

type selectionLine struct {
	graphemes []string
	widths    []int
}

func makeSelectionLine(text string) selectionLine {
	line := selectionLine{}
	graphemes := uniseg.NewGraphemes(text)
	for graphemes.Next() {
		text := graphemes.Str()
		line.graphemes = append(line.graphemes, text)
		line.widths = append(line.widths, ansi.StringWidth(text))
	}
	return line
}

func (l selectionLine) mapped() string {
	// One ASCII placeholder per original grapheme makes textarea selection
	// columns identical to whole-grapheme indexes. Pointer cell coordinates are
	// translated before calling Bubbles, so ZWJ emoji and combining sequences
	// cannot be split or measured as independent runes.
	return strings.Repeat("x", len(l.graphemes))
}

func (l selectionLine) graphemeAtCell(x int) int {
	if x <= 0 {
		return 0
	}
	cell := 0
	for i, width := range l.widths {
		if x < cell+width {
			return i
		}
		cell += width
	}
	return len(l.graphemes)
}

func (l selectionLine) cellAtGrapheme(index int) int {
	index = min(max(0, index), len(l.widths))
	cell := 0
	for _, width := range l.widths[:index] {
		cell += width
	}
	return cell
}

func (l selectionLine) slice(from, to int) string {
	from = min(max(0, from), len(l.graphemes))
	to = min(max(from, to), len(l.graphemes))
	return strings.Join(l.graphemes[from:to], "")
}

// TextSelection adapts Bubbles' textarea selection state to visible rows of a
// read-only rendered panel. The textarea is never edited, updated, or rendered:
// it supplies drag state and normalized ranges only. Payload and highlighting
// use the original whole graphemes and terminal-cell widths.
type TextSelection struct {
	frame    SelectionFrame
	region   SelectionRegion
	lines    []selectionLine
	editor   textarea.Model
	dragging bool
	active   bool
	notice   bool
}

// Reset forgets the selection and its copy feedback.
func (s *TextSelection) Reset() {
	*s = TextSelection{}
}

// HasState reports whether a drag, highlight, or notice can become stale.
func (s TextSelection) HasState() bool {
	return s.region.ID != ""
}

// InvalidateOnChange permanently forgets state after any intermediate frame
// change. The root calls this after updates so an A -> B -> A sequence cannot
// revive an old drag or notice merely because the original frame returned.
func (s *TextSelection) InvalidateOnChange(frame SelectionFrame) {
	if s.HasState() && !sameSelectionFrame(frame, s.frame) {
		s.Reset()
	}
}

// Begin starts a left-button drag at terminal-cell coordinates. It returns
// false for borders, global chrome, modal backgrounds, and positions outside
// an explicitly declared read-only region.
func (s *TextSelection) Begin(frame SelectionFrame, x, y int) bool {
	s.Reset()
	region, lines, ok := selectionAt(frame, x, y)
	if !ok {
		return false
	}
	s.frame, s.region, s.lines = frame, region, lines
	s.editor = visibleSelectionEditor(lines)
	s.editor.BeginSelection(lines[y-region.Y].graphemeAtCell(x-region.X), y-region.Y)
	s.dragging = true
	return true
}

// Extend confines a drag to its originating region, even when the pointer has
// moved over another panel, a border, or application chrome.
func (s *TextSelection) Extend(frame SelectionFrame, x, y int) {
	if !s.dragging {
		return
	}
	if !sameSelectionFrame(frame, s.frame) {
		s.Reset()
		return
	}
	outsideRight := x >= s.region.X+s.region.Width
	x = min(max(x, s.region.X), s.region.X+s.region.Width-1)
	y = min(max(y, s.region.Y), s.region.Y+s.region.Height-1)
	grapheme := s.lines[y-s.region.Y].graphemeAtCell(x - s.region.X)
	if outsideRight {
		grapheme = len(s.lines[y-s.region.Y].graphemes)
	}
	s.editor.ExtendSelection(grapheme, y-s.region.Y)
	s.active = s.editor.HasSelection()
}

// End applies the release coordinate, revalidates the immutable frame, and
// returns the exact visible plain-text payload. Plain clicks and stale frames
// never request clipboard output.
func (s *TextSelection) End(frame SelectionFrame, x, y int) (string, bool) {
	if !s.dragging {
		return "", false
	}
	if !sameSelectionFrame(frame, s.frame) {
		s.Reset()
		return "", false
	}
	s.Extend(frame, x, y)
	if !s.dragging {
		return "", false
	}
	s.editor.EndSelection()
	s.dragging = false
	s.active = s.editor.HasSelection()
	text, ok := s.selectedText()
	if !s.active || !ok || text == "" {
		s.Reset()
		return "", false
	}
	s.notice = true
	return text, true
}

func (s TextSelection) selectedText() (string, bool) {
	start, end, ok := s.editor.Selection()
	if !ok {
		return "", false
	}
	rows := make([]string, 0, end.Row-start.Row+1)
	for row := start.Row; row <= end.Row && row < len(s.lines); row++ {
		if row < 0 {
			continue
		}
		from, to := 0, len(s.lines[row].graphemes)
		if row == start.Row {
			from = start.Col
		}
		if row == end.Row {
			to = end.Col
		}
		rows = append(rows, s.lines[row].slice(from, to))
	}
	return strings.Join(rows, "\n"), true
}

// Render applies reverse-video selection cells without discarding existing
// colors and attributes. Changed frames never inherit stale highlighting or
// feedback. The copy notice is replaced by the next input or frame change.
func (s TextSelection) Render(frame SelectionFrame) string {
	if frame.Content == "" || !sameSelectionFrame(frame, s.frame) {
		return frame.Content
	}
	lines := selectionCellLines(frame.Content)
	if s.active {
		s.renderRange(lines)
	}
	if s.notice {
		s.renderNotice(lines)
	}
	return uv.Lines(lines).Render()
}

func (s TextSelection) renderRange(lines []uv.Line) {
	start, end, ok := s.editor.Selection()
	if !ok {
		return
	}
	for row := start.Row; row <= end.Row && row < len(s.lines); row++ {
		if row < 0 {
			continue
		}
		from, to := 0, len(s.lines[row].graphemes)
		if row == start.Row {
			from = min(start.Col, len(s.lines[row].graphemes))
		}
		if row == end.Row {
			to = min(end.Col, len(s.lines[row].graphemes))
		}
		if from >= to {
			continue
		}
		y := s.region.Y + row
		if y < 0 || y >= len(lines) {
			continue
		}
		x1 := s.region.X + s.lines[row].cellAtGrapheme(from)
		x2 := s.region.X + s.lines[row].cellAtGrapheme(to)
		for x := x1; x < x2 && x < len(lines[y]); x++ {
			if x >= 0 {
				lines[y][x].Style.Attrs |= uv.AttrReverse
			}
		}
	}
}

func (s TextSelection) renderNotice(lines []uv.Line) {
	noticeY := s.region.Y + s.region.NoticeRowOffset
	if noticeY < 0 || noticeY >= len(lines) || s.region.Width <= 0 {
		return
	}
	styled := noticeStyle.Render(fixed(clip(selectionCopyNotice, s.region.Width), s.region.Width))
	painted := selectionCellLines(styled)
	if len(painted) == 0 {
		return
	}
	for len(lines[noticeY]) < s.region.X+s.region.Width {
		lines[noticeY] = append(lines[noticeY], uv.EmptyCell)
	}
	for i, cell := range painted[0] {
		if i >= s.region.Width {
			break
		}
		lines[noticeY].Set(s.region.X+i, &cell)
	}
}

func visibleSelectionEditor(lines []selectionLine) textarea.Model {
	editor := textarea.New()
	editor.Prompt = ""
	editor.ShowLineNumbers = false
	editor.MaxHeight = 0
	editor.MaxWidth = 0
	editor.MaxContentHeight = 0
	width, mapped := 1, make([]string, len(lines))
	for i, line := range lines {
		mapped[i] = line.mapped()
		width = max(width, len(line.graphemes)+1)
	}
	editor.SetWidth(width)
	editor.SetHeight(max(1, len(lines)))
	editor.SetValue(strings.Join(mapped, "\n"))
	editor.Blur()
	return editor
}

func selectionAt(frame SelectionFrame, x, y int) (SelectionRegion, []selectionLine, bool) {
	var chosen SelectionRegion
	found := false
	for _, region := range frame.Regions {
		if !region.contains(x, y) {
			continue
		}
		if !found || region.Z > chosen.Z || (region.Z == chosen.Z && region.area() < chosen.area()) {
			chosen, found = region, true
		}
	}
	if !found {
		return SelectionRegion{}, nil, false
	}
	return chosen, selectionRegionLines(selectionCellLines(frame.Content), chosen), true
}

func sameSelectionFrame(a, b SelectionFrame) bool {
	if a.Content != b.Content || len(a.Regions) != len(b.Regions) {
		return false
	}
	for i := range a.Regions {
		if a.Regions[i] != b.Regions[i] {
			return false
		}
	}
	return true
}

func selectionCellLines(content string) []uv.Line {
	if content == "" {
		return nil
	}
	styled := uv.NewStyledString(content)
	width, height := styled.UnicodeWidth(), styled.Height()
	if width <= 0 || height <= 0 {
		return nil
	}
	buffer := uv.NewScreenBuffer(width, height)
	buffer.Method = ansi.GraphemeWidth
	styled.Draw(buffer, buffer.Bounds())
	return buffer.Lines
}

func selectionRegionLines(lines []uv.Line, region SelectionRegion) []selectionLine {
	result := make([]selectionLine, 0, region.Height)
	for y := region.Y; y < region.Y+region.Height; y++ {
		if y < 0 || y >= len(lines) {
			result = append(result, selectionLine{})
			continue
		}
		result = append(result, makeSelectionLine(strings.TrimRight(lineRange(lines[y], region.X, region.Width), " ")))
	}
	return result
}

func lineRange(line uv.Line, x, width int) string {
	var b strings.Builder
	for i := 0; i < width; i++ {
		if x+i >= 0 && x+i < len(line) && line[x+i].Width == 0 {
			continue
		}
		text := cellText(line, x+i)
		if text == "" {
			text = " "
		}
		b.WriteString(text)
	}
	return b.String()
}

func cellText(line uv.Line, x int) string {
	if x < 0 || x >= len(line) || line[x].Width == 0 {
		return ""
	}
	return line[x].Content
}
