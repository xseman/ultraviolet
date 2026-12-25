package uv

import (
	"image"
	"slices"
	"strings"

	"github.com/charmbracelet/x/ansi"
)

// Position represents a position in a coordinate system.
type Position = image.Point

// Pos is a shorthand for creating a new [Position].
func Pos(x, y int) Position {
	return Position{X: x, Y: y}
}

// Rectangle represents a rectangular area.
type Rectangle = image.Rectangle

// Rect is a shorthand for creating a new [Rectangle].
func Rect(x, y, w, h int) Rectangle {
	return Rectangle{Min: image.Point{X: x, Y: y}, Max: image.Point{X: x + w, Y: y + h}}
}

// Line represents cells in a line.
type Line []Cell

// NewLine creates a new line with the given width, filled with empty cells.
func NewLine(width int) Line {
	l := make(Line, width)
	for i := range l {
		l[i] = EmptyCell
	}
	return l
}

// Set sets the cell at the given x position. A wide cell that the new cell
// only partly covers is replaced with blanks in its style, so no part of it is
// left behind.
func (l Line) Set(x int, c *Cell) {
	l.set(x, c)
}

// set is [Line.Set], returning the columns it changed, [lo, hi). The range
// reaches past the new cell when a wide cell it partly covered was blanked, and
// it is empty when x is out of bounds.
func (l Line) set(x int, c *Cell) (lo, hi int) {
	if x < 0 || x >= len(l) {
		return x, x
	}

	w := 1
	if c != nil && c.Width > 1 {
		w = c.Width
	}
	end := min(x+w, len(l))
	lo, hi = l.cutEdges(x, end)

	switch {
	case c == nil:
		// Nil cells are treated as blank empty cells.
		l[x] = EmptyCell
	case x+w > len(l):
		// If the cell is too wide, we write blanks with the same style.
		for i := x; i < end; i++ {
			l[i] = *c
			l[i].Empty()
		}
	default:
		l[x] = *c
		// Mark wide cells with zero-width placeholder cells.
		for i := x + 1; i < end; i++ {
			l[i] = Cell{}
		}
	}
	return lo, hi
}

// fill writes c across the columns [x0, x1), one cell width apart, and returns
// the columns it changed. The range is empty, lo >= hi, when it changed none.
func (l Line) fill(c *Cell, x0, x1 int) (lo, hi int) {
	if c == nil || c.Width <= 1 {
		x0, x1 = max(x0, 0), min(x1, len(l))
		if x0 >= x1 {
			return len(l), 0
		}

		// Only the wide cells across the ends outlast the fill, so nothing
		// between them needs looking at.
		lo, hi = l.cutEdges(x0, x1)
		if c == nil {
			c = &EmptyCell
		}
		l[x0] = *c
		for n := x0 + 1; n < x1; n += n - x0 { // whole runs of cells at once
			copy(l[n:x1], l[x0:n])
		}
		return lo, hi
	}

	lo, hi = len(l), 0
	for x := x0; x < x1; x += c.Width {
		if s, e := l.set(x, c); s < e {
			lo, hi = min(lo, s), max(hi, e)
		}
	}
	return lo, hi
}

// cutEdges blanks the wide cells that cross column x0 or x1, so that rewriting
// the columns between them can't leave part of one behind. It returns [x0, x1)
// widened to take in the cells it blanked.
func (l Line) cutEdges(x0, x1 int) (lo, hi int) {
	lo, hi = l.cut(x0)
	s, e := l.cut(x1)
	return min(lo, s), max(hi, e)
}

// cut blanks the wide cell that crosses column x, one that starts before x and
// ends after it, keeping its style. It returns the columns it blanked, or the
// empty range at x when no cell crosses x.
func (l Line) cut(x int) (lo, hi int) {
	if x <= 0 || x >= len(l) || l[x].Width != 0 {
		return x, x
	}
	h := x - 1
	for h > 0 && l[h].Width == 0 {
		h--
	}
	wide := l[h]
	if h+wide.Width <= x {
		return x, x
	}
	hi = min(h+wide.Width, len(l))
	for i := h; i < hi; i++ {
		l[i] = wide
		l[i].Empty()
	}
	return h, hi
}

// At returns the cell at the given x position.
// If the cell does not exist, it returns nil.
func (l Line) At(x int) *Cell {
	if x < 0 || x >= len(l) {
		return nil
	}

	return &l[x]
}

// String returns the string representation of the line. Any trailing spaces
// are removed.
func (l Line) String() string {
	return string(l.appendString(nil))
}

// appendString appends the text of the line to buf.
func (l Line) appendString(buf []byte) []byte {
	blanks := 0
	for i := range l {
		c := &l[i] // not a copy: a cell is 112 bytes
		plain := c.Style.IsZero() && c.Link.IsZero()
		if plain && c.Width == 0 && c.Content == "" { // the rest of a wide cell
			continue
		}
		if plain && c.Width == 1 && c.Content == " " { // EmptyCell
			blanks++
			continue
		}
		if blanks > 0 {
			buf = appendSpaces(buf, blanks)
			blanks = 0
		}
		buf = append(buf, c.Content...)
	}
	return buf
}

// Render renders the line to a string with all the required attributes and
// styles.
func (l Line) Render() string {
	var r LineRenderer
	r.Write(l)
	return r.Render(0)
}

// LineRenderer renders a line to a string with all the required attributes and
// styles as its cells come, from the left: what it has after each of them is
// what [Line.Render] gives for the cells so far. A caller that writes a line in
// order has its text without going over the cells again. The zero value is an
// empty line, and a copy is the line up to there, to go back to.
type LineRenderer struct {
	buf    []byte
	pen    Style // what the text so far leaves set
	link   Link
	styled bool // either of them is
	blanks int  // plain blanks at the end, not in buf yet
}

// Reset empties the line, keeping its memory for the next one.
func (r *LineRenderer) Reset() {
	*r = LineRenderer{buf: r.buf[:0]}
}

// Write adds cells to the line.
func (r *LineRenderer) Write(cells Line) {
	for i := range cells {
		c := &cells[i] // not a copy: a cell is 112 bytes
		if !c.Style.IsZero() || len(c.Link.URL) != 0 || len(c.Link.Params) != 0 {
			if r.blanks > 0 {
				r.flushBlanks()
			}
			r.restyle(&c.Style, &c.Link)
			r.buf = append(r.buf, c.Content...)
			continue
		}

		if len(c.Content) == 1 {
			if c.Content[0] == ' ' && c.Width == 1 { // EmptyCell
				r.blanks++
				continue
			}
			if r.blanks > 0 || r.styled {
				r.flushBlanks()
				r.restyle(&c.Style, &c.Link)
			}
			r.buf = append(r.buf, c.Content[0])
			continue
		}

		if len(c.Content) == 0 && c.Width == 0 { // the rest of a wide cell
			continue
		}
		r.flushBlanks()
		r.restyle(&c.Style, &c.Link)
		r.buf = append(r.buf, c.Content...)
	}
}

// WriteText adds a cell of width 1 for each byte of text, printable ASCII, all
// with the style and link given. It does what [LineRenderer.Write] does with
// those cells.
func (r *LineRenderer) WriteText(text []byte, style *Style, link *Link) {
	n := len(text)
	if style.IsZero() && link.IsZero() {
		for n > 0 && text[n-1] == ' ' {
			n--
		}
	}
	if n > 0 {
		r.flushBlanks()
		r.restyle(style, link)
		r.buf = append(r.buf, text[:n]...)
	}
	r.blanks += len(text) - n
}

// WriteCell adds n cells like c. It does what [LineRenderer.Write] does with
// them.
func (r *LineRenderer) WriteCell(c *Cell, n int) {
	if n <= 0 {
		return
	}
	plain := c.Style.IsZero() && c.Link.IsZero()
	switch {
	case plain && c.Width == 1 && c.Content == " ": // EmptyCell
		r.blanks += n
	case plain && c.Width == 0 && c.Content == "": // the rest of a wide cell
	default:
		r.flushBlanks()
		r.restyle(&c.Style, &c.Link)
		if c.Content == " " {
			r.buf = appendSpaces(r.buf, n)
			return
		}
		for range n {
			r.buf = append(r.buf, c.Content...)
		}
	}
}

// Render returns the line followed by n more blank cells.
func (r *LineRenderer) Render(n int) string {
	var tmp [1024]byte // most lines fit: only the string is allocated
	return string(r.appendTail(append(tmp[:0], r.buf...), n))
}

// appendTail appends the blanks at the end of the line and n more, or what
// closes it when there are none.
func (r *LineRenderer) appendTail(buf []byte, n int) []byte {
	if n += r.blanks; n > 0 {
		return appendSpaces(r.appendReset(buf), n)
	}
	return r.appendEnd(buf)
}

// RenderTrimmed returns the line without the blank cells at its end.
func (r *LineRenderer) RenderTrimmed() string {
	if !r.styled {
		return string(r.buf)
	}
	var tmp [1024]byte
	return string(r.appendEnd(append(tmp[:0], r.buf...)))
}

// appendReset appends what brings the pen and the link back to none before a
// plain cell.
func (r *LineRenderer) appendReset(buf []byte) []byte {
	if !r.pen.IsZero() {
		buf = append(buf, ansi.ResetStyle...)
	}
	if !r.link.IsZero() {
		buf = append(buf, resetHyperlink...)
	}
	return buf
}

// appendEnd appends what closes the line after its last cell.
func (r *LineRenderer) appendEnd(buf []byte) []byte {
	if r.link.URL != "" {
		buf = append(buf, resetHyperlink...)
	}
	if !r.pen.IsZero() {
		buf = append(buf, ansi.ResetStyle...)
	}
	return buf
}

// flushBlanks writes the blanks seen and not written yet.
func (r *LineRenderer) flushBlanks() {
	if r.blanks == 0 {
		return
	}
	if r.styled {
		r.buf = r.appendReset(r.buf)
		r.pen, r.link, r.styled = Style{}, Link{}, false
	}
	r.buf = appendSpaces(r.buf, r.blanks)
	r.blanks = 0
}

// restyle writes what changes the pen and the link to those of the next cell.
func (r *LineRenderer) restyle(style *Style, link *Link) {
	if !style.Equal(&r.pen) {
		r.buf = style.AppendDiff(r.buf, &r.pen)
		r.pen = *style
	}

	if *link != r.link {
		if r.link.URL != "" {
			r.buf = append(r.buf, resetHyperlink...)
			r.link = Link{}
		}
		if *link != r.link {
			r.buf = append(r.buf, ansi.SetHyperlink(link.URL, link.Params)...)
			r.link = *link
		}
	}

	r.styled = !r.pen.IsZero() || !r.link.IsZero()
}

var resetHyperlink = ansi.ResetHyperlink()

// spaces is a run of blanks for appendSpaces to append pending ones from.
const spaces = "                                                                "

// appendSpaces appends n spaces to buf.
func appendSpaces(buf []byte, n int) []byte {
	for ; n > len(spaces); n -= len(spaces) {
		buf = append(buf, spaces...)
	}
	return append(buf, spaces[:n]...)
}

// Lines represents a slice of lines.
type Lines []Line

// Height returns the height of the lines.
func (ls Lines) Height() int {
	return len(ls)
}

// Width returns the width of the widest line.
func (ls Lines) Width() int {
	maxWidth := 0
	for _, l := range ls {
		maxWidth = max(maxWidth, len(l))
	}
	return maxWidth
}

// String returns the string representation of the lines.
func (ls Lines) String() string {
	var buf []byte
	for i, l := range ls {
		buf = l.appendString(buf)
		if i < len(ls)-1 {
			buf = append(buf, '\n')
		}
	}
	return string(buf)
}

// Render renders the lines to a styled string with all the required attributes
// and styles.
func (ls Lines) Render() string {
	var buf strings.Builder
	var r LineRenderer
	for i, l := range ls {
		r.Reset()
		r.Write(l)
		buf.Write(r.appendTail(r.buf, 0))
		if i < len(ls)-1 {
			_ = buf.WriteByte('\n')
		}
	}
	return buf.String()
}

// Buffer represents a cell buffer that contains the contents of a screen.
type Buffer struct {
	// Lines is a slice of lines that make up the cells of the buffer.
	Lines []Line
}

var _ Drawable = (*Buffer)(nil)

// NewBuffer creates a new buffer with the given width and height.
// This is a convenience function that initializes a new buffer and resizes it.
func NewBuffer(width int, height int) *Buffer {
	b := new(Buffer)
	b.Lines = make([]Line, height)
	for i := range b.Lines {
		b.Lines[i] = make(Line, width)
		for j := range b.Lines[i] {
			b.Lines[i][j] = EmptyCell
		}
	}
	b.Resize(width, height)
	return b
}

// String returns the string representation of the buffer.
func (b *Buffer) String() string {
	return Lines(b.Lines).String()
}

// Render renders the buffer to a styled string with all the required
// attributes and styles.
func (b *Buffer) Render() string {
	return Lines(b.Lines).Render()
}

// Line returns a pointer to the line at the given y position.
// If the line does not exist, it returns nil.
func (b *Buffer) Line(y int) Line {
	if y < 0 || y >= len(b.Lines) {
		return nil
	}
	return b.Lines[y]
}

// CellAt returns the cell at the given position. It returns nil if the
// position is out of bounds.
func (b *Buffer) CellAt(x int, y int) *Cell {
	if y < 0 || y >= len(b.Lines) {
		return nil
	}
	return b.Lines[y].At(x)
}

// SetCell sets the cell at the given x, y position.
func (b *Buffer) SetCell(x, y int, c *Cell) {
	if y < 0 || y >= len(b.Lines) {
		return
	}

	b.Lines[y].Set(x, c)
}

// Height implements Screen.
func (b *Buffer) Height() int {
	return len(b.Lines)
}

// Width implements Screen.
func (b *Buffer) Width() int {
	if len(b.Lines) == 0 {
		return 0
	}
	return len(b.Lines[0])
}

// Bounds returns the bounds of the buffer.
// The origin is always at (0, 0) and the maximum coordinates are determined by
// the width and height of the buffer.
func (b *Buffer) Bounds() Rectangle {
	return Rect(0, 0, b.Width(), b.Height())
}

// Resize resizes the buffer to the given width and height.
func (b *Buffer) Resize(width int, height int) {
	curWidth, curHeight := b.Width(), b.Height()
	if curWidth == width && curHeight == height {
		// No need to resize if the dimensions are the same.
		return
	}

	if width > curWidth {
		line := make(Line, width-curWidth)
		for i := range line {
			line[i] = EmptyCell
		}
		for i := range b.Lines {
			b.Lines[i] = append(b.Lines[i], line...)
		}
	} else if width < curWidth {
		for i := range b.Lines {
			b.Lines[i].cut(width)
			b.Lines[i] = b.Lines[i][:width]
		}
	}

	if height > len(b.Lines) {
		for i := len(b.Lines); i < height; i++ {
			line := make(Line, width)
			for j := range line {
				line[j] = EmptyCell
			}
			b.Lines = append(b.Lines, line)
		}
	} else if height < len(b.Lines) {
		b.Lines = b.Lines[:height]
	}
}

// Fill fills the buffer with the given cell and rectangle.
func (b *Buffer) Fill(c *Cell) {
	b.FillArea(c, b.Bounds())
}

// FillArea fills the buffer with the given cell and rectangle.
func (b *Buffer) FillArea(c *Cell, area Rectangle) {
	for y := max(area.Min.Y, 0); y < min(area.Max.Y, len(b.Lines)); y++ {
		b.Lines[y].fill(c, area.Min.X, area.Max.X)
	}
}

// Clear clears the buffer with space cells and rectangle.
func (b *Buffer) Clear() {
	area := b.Bounds()
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; x++ {
			b.Lines[y][x] = EmptyCell
		}
	}
}

// ClearArea clears the buffer with space cells within the specified
// rectangles. Only cells within the rectangle's bounds are affected.
func (b *Buffer) ClearArea(area Rectangle) {
	b.FillArea(nil, area)
}

// CloneArea clones the area of the buffer within the specified rectangle. If
// the area is out of bounds, it returns nil.
func (b *Buffer) CloneArea(area Rectangle) *Buffer {
	bounds := b.Bounds()
	if !area.In(bounds) {
		return nil
	}
	n := NewBuffer(area.Dx(), area.Dy())
	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; {
			c := b.CellAt(x, y)
			if c == nil || c.IsZero() {
				x++
				continue
			}
			n.SetCell(x-area.Min.X, y-area.Min.Y, c)
			x += max(c.Width, 1)
		}
	}
	return n
}

// Clone clones the entire buffer into a new buffer.
func (b *Buffer) Clone() *Buffer {
	return b.CloneArea(b.Bounds())
}

// Draw draws the buffer to the given screen at the specified area.
// It implements the [Drawable] interface.
func (b *Buffer) Draw(scr Screen, area Rectangle) {
	if area.Empty() {
		return
	}

	// Ensure the area is within the bounds of the screen.
	bounds := scr.Bounds()
	if !area.Overlaps(bounds) {
		return
	}

	for y := area.Min.Y; y < area.Max.Y; y++ {
		for x := area.Min.X; x < area.Max.X; {
			c := b.CellAt(x-area.Min.X, y-area.Min.Y)
			if c == nil || c.IsZero() {
				x++
				continue
			}
			scr.SetCell(x, y, c)
			width := c.Width
			if width <= 0 {
				width = 1
			}
			x += width
		}
	}
}

// InsertLine inserts n lines at the given line position, with the given
// optional cell, within the specified rectangles. If no rectangles are
// specified, it inserts lines in the entire buffer. Only cells within the
// rectangle's horizontal bounds are affected. Lines are pushed out of the
// rectangle bounds and lost. This follows terminal [ansi.IL] behavior.
// It returns the pushed out lines.
func (b *Buffer) InsertLine(y, n int, c *Cell) {
	b.InsertLineArea(y, n, c, b.Bounds())
}

// InsertLineArea inserts new lines at the given line position, with the
// given optional cell, within the rectangle bounds. Only cells within the
// rectangle's horizontal bounds are affected. Lines are pushed out of the
// rectangle bounds and lost. This follows terminal [ansi.IL] behavior.
func (b *Buffer) InsertLineArea(y, n int, c *Cell, area Rectangle) {
	b.insertLineArea(y, n, c, area, nil)
}

// insertLineArea is [Buffer.InsertLineArea]. It passes touch the columns of
// each line it blanks a wide cell on, as [Buffer.cutSides] does.
func (b *Buffer) insertLineArea(y, n int, c *Cell, area Rectangle, touch func(x, y, n int)) {
	if n <= 0 || y < area.Min.Y || y >= area.Max.Y || y >= b.Height() {
		return
	}

	// Limit number of lines to insert to available space
	if y+n > area.Max.Y {
		n = area.Max.Y - y
	}
	b.cutSides(y, area, touch)

	// Move existing lines down within the bounds
	if b.fullWidth(area) {
		rotateLines(b.Lines[y:area.Max.Y], area.Max.Y-y-n)
	} else {
		for i := area.Max.Y - 1; i >= y+n; i-- {
			for x := area.Min.X; x < area.Max.X; x++ {
				// We don't need to clone c here because we're just moving lines down.
				b.Lines[i][x] = b.Lines[i-n][x]
			}
		}
	}

	// Clear the newly inserted lines within bounds
	for i := y; i < y+n; i++ {
		b.blankLine(i, c, area)
	}
}

// DeleteLineArea deletes lines at the given line position, with the given
// optional cell, within the rectangle bounds. Only cells within the
// rectangle's bounds are affected. Lines are shifted up within the bounds and
// new blank lines are created at the bottom. This follows terminal [ansi.DL]
// behavior.
func (b *Buffer) DeleteLineArea(y, n int, c *Cell, area Rectangle) {
	b.deleteLineArea(y, n, c, area, nil)
}

// deleteLineArea is [Buffer.DeleteLineArea]. It passes touch the columns of
// each line it blanks a wide cell on, as [Buffer.cutSides] does.
func (b *Buffer) deleteLineArea(y, n int, c *Cell, area Rectangle, touch func(x, y, n int)) {
	if n <= 0 || y < area.Min.Y || y >= area.Max.Y || y >= b.Height() {
		return
	}

	// Limit deletion count to available space in scroll region
	if n > area.Max.Y-y {
		n = area.Max.Y - y
	}
	b.cutSides(y, area, touch)

	// Shift cells up within the bounds
	if b.fullWidth(area) {
		rotateLines(b.Lines[y:area.Max.Y], n)
	} else {
		for dst := y; dst < area.Max.Y-n; dst++ {
			src := dst + n
			for x := area.Min.X; x < area.Max.X; x++ {
				// We don't need to clone c here because we're just moving cells up.
				b.Lines[dst][x] = b.Lines[src][x]
			}
		}
	}

	// Fill the bottom n lines with blank cells
	for i := area.Max.Y - n; i < area.Max.Y; i++ {
		b.blankLine(i, c, area)
	}
}

// fullWidth reports whether area spans every column of the buffer, so moving
// its lines can move whole lines instead of their cells.
func (b *Buffer) fullWidth(area Rectangle) bool {
	return area.Min.X == 0 && area.Max.X == b.Width()
}

// blankLine sets the cells of line y within area to c. A narrow c over the
// whole width is assigned as is: every cell is overwritten, so no wide cell
// is left half drawn for SetCell to tidy up.
func (b *Buffer) blankLine(y int, c *Cell, area Rectangle) {
	if b.fullWidth(area) && (c == nil || c.Width <= 1) {
		cell := EmptyCell
		if c != nil {
			cell = *c
		}

		line := b.Lines[y]
		for x := range line {
			line[x] = cell
		}

		return
	}

	for x := area.Min.X; x < area.Max.X; x++ {
		b.SetCell(x, y, c)
	}
}

// rotateLines moves the first k lines of lines to its end, in place. Only the
// line headers move: a scroll costs the height of the area, not its cells.
func rotateLines(lines []Line, k int) {
	if k <= 0 || k >= len(lines) {
		return
	}

	slices.Reverse(lines[:k])
	slices.Reverse(lines[k:])
	slices.Reverse(lines)
}

// DeleteLine deletes n lines at the given line position, with the given
// optional cell, within the specified rectangles. If no rectangles are
// specified, it deletes lines in the entire buffer.
func (b *Buffer) DeleteLine(y, n int, c *Cell) {
	b.DeleteLineArea(y, n, c, b.Bounds())
}

// cutSides blanks the wide cells that cross the left or right side of area on
// lines [y, area.Max.Y), which moving cells between the lines would split. A
// non-nil touch is passed the columns of each line, from the area's columns
// widened to take in the cells it blanked.
func (b *Buffer) cutSides(y int, area Rectangle, touch func(x, y, n int)) {
	for i := max(y, 0); i < min(area.Max.Y, len(b.Lines)); i++ {
		lo, hi := b.Lines[i].cutEdges(area.Min.X, area.Max.X)
		if touch != nil {
			touch(lo, i, hi-lo)
		}
	}
}

// InsertCell inserts new cells at the given position, with the given optional
// cell, within the specified rectangles. If no rectangles are specified, it
// inserts cells in the entire buffer. This follows terminal [ansi.ICH]
// behavior.
func (b *Buffer) InsertCell(x, y, n int, c *Cell) {
	b.InsertCellArea(x, y, n, c, b.Bounds())
}

// InsertCellArea inserts new cells at the given position, with the given
// optional cell, within the rectangle bounds. Only cells within the
// rectangle's bounds are affected, following terminal [ansi.ICH] behavior.
func (b *Buffer) InsertCellArea(x, y, n int, c *Cell, area Rectangle) {
	b.insertCellArea(x, y, n, c, area)
}

// insertCellArea is [Buffer.InsertCellArea], returning the columns of line y
// it changed, [lo, hi), or an empty range when it changed none.
func (b *Buffer) insertCellArea(x, y, n int, c *Cell, area Rectangle) (lo, hi int) {
	if n <= 0 || y < max(area.Min.Y, 0) || y >= area.Max.Y || y >= b.Height() ||
		x < max(area.Min.X, 0) || x >= area.Max.X || x >= b.Width() {
		return x, x
	}

	l := b.Lines[y]
	right := min(area.Max.X, len(l))
	n = min(n, right-x)

	// Blank the wide cells that cross either edge, or that the shift would
	// push across the right one, rather than split them.
	lo, hi = l.cutEdges(x, right)
	l.cut(right - n)
	copy(l[x+n:right], l[x:right-n])
	if s, e := l.fill(c, x, x+n); s < e {
		lo, hi = min(lo, s), max(hi, e)
	}
	return lo, hi
}

// DeleteCell deletes cells at the given position, with the given optional
// cell, within the specified rectangles. If no rectangles are specified, it
// deletes cells in the entire buffer. This follows terminal [ansi.DCH]
// behavior.
func (b *Buffer) DeleteCell(x, y, n int, c *Cell) {
	b.DeleteCellArea(x, y, n, c, b.Bounds())
}

// DeleteCellArea deletes cells at the given position, with the given
// optional cell, within the rectangle bounds. Only cells within the
// rectangle's bounds are affected, following terminal [ansi.DCH] behavior.
func (b *Buffer) DeleteCellArea(x, y, n int, c *Cell, area Rectangle) {
	b.deleteCellArea(x, y, n, c, area)
}

// deleteCellArea is [Buffer.DeleteCellArea], returning the columns of line y
// it changed, [lo, hi), or an empty range when it changed none.
func (b *Buffer) deleteCellArea(x, y, n int, c *Cell, area Rectangle) (lo, hi int) {
	if n <= 0 || y < max(area.Min.Y, 0) || y >= area.Max.Y || y >= b.Height() ||
		x < max(area.Min.X, 0) || x >= area.Max.X || x >= b.Width() {
		return x, x
	}

	l := b.Lines[y]
	right := min(area.Max.X, len(l))
	n = min(n, right-x)

	// Blank the wide cells that cross either edge, or that lose their first
	// column to the deletion, rather than split them.
	lo, hi = l.cutEdges(x, right)
	l.cut(x + n)
	copy(l[x:right-n], l[x+n:right])
	if s, e := l.fill(c, right-n, right); s < e {
		lo, hi = min(lo, s), max(hi, e)
	}
	return lo, hi
}

// ScreenBuffer is a buffer that can be used as a [Screen].
type ScreenBuffer struct {
	*RenderBuffer
	Method ansi.Method
}

var (
	_ Screen   = ScreenBuffer{}
	_ Drawable = ScreenBuffer{}
)

// NewScreenBuffer creates a new ScreenBuffer with the given width and height.
func NewScreenBuffer(width, height int) ScreenBuffer {
	return ScreenBuffer{
		RenderBuffer: NewRenderBuffer(width, height),
		Method:       ansi.WcWidth,
	}
}

// WidthMethod returns the width method used by the screen.
// It defaults to [ansi.WcWidth].
func (s ScreenBuffer) WidthMethod() WidthMethod {
	return s.Method
}

// TrimSpace trims trailing spaces from the end of each line in the given
// string.
func TrimSpace(s string) string {
	lines := strings.Split(s, "\n")
	for i, line := range lines {
		// Check if we have a trailing '\r' and preserve it
		hasCR := strings.HasSuffix(line, "\r")
		if hasCR {
			line = strings.TrimSuffix(line, "\r")
		}
		line = strings.TrimRight(line, " ")
		if hasCR {
			line = line + "\r"
		}
		lines[i] = line
	}
	return strings.Join(lines, "\n")
}

// RenderBuffer represents a buffer that keeps track of the current and new
// state of the screen, allowing for efficient rendering by only updating the
// parts of the screen that have changed.
type RenderBuffer struct {
	*Buffer

	// Touched records which lines changed since the last render. It holds at
	// least one entry per screen row, and a nil entry, or one whose FirstCell
	// and LastCell are both -1, means that row is unchanged. Shortening it is
	// not meaningful, since the rows still exist, so the renderer restores the
	// length rather than checking it at every read.
	Touched []*LineData

	// rows are the rows [TerminalRenderer.DrawString] put in place of Lines, nil
	// for the others, and book is what their codes stand for.
	rows []*row
	book *codebook
}

// NewRenderBuffer creates a new [RenderBuffer] with the given width and height.
func NewRenderBuffer(width, height int) *RenderBuffer {
	return &RenderBuffer{
		Buffer:  NewBuffer(width, height),
		Touched: make([]*LineData, height),
	}
}

// TouchLine marks a line n times starting at the given x position as touched.
func (b *RenderBuffer) TouchLine(x, y, n int) {
	if y < 0 || y >= len(b.Lines) {
		return
	}

	b.growTouched()

	ch := b.Touched[y]
	if ch == nil {
		ch = &LineData{FirstCell: x, LastCell: x + n}
	} else {
		ch.FirstCell = min(ch.FirstCell, x)
		ch.LastCell = max(ch.LastCell, x+n)
	}
	b.Touched[y] = ch
}

// Touch marks the cell at the given x, y position as touched.
func (b *RenderBuffer) Touch(x, y int) {
	b.TouchLine(x, y, 0)
}

// Line returns the line at the given y position, or nil if there is none.
func (b *RenderBuffer) Line(y int) Line {
	b.unset(y, y+1)
	return b.Buffer.Line(y)
}

// CellAt returns the cell at the given position. It returns nil if the
// position is out of bounds.
func (b *RenderBuffer) CellAt(x, y int) *Cell {
	b.unset(y, y+1)
	return b.Buffer.CellAt(x, y)
}

// unset puts the cells of the rows [y0, y1) that were drawn from a string in
// Lines, where they can be written to.
func (b *RenderBuffer) unset(y0, y1 int) {
	for y := max(y0, 0); y < min(y1, len(b.rows)); y++ {
		if r := b.rows[y]; r != nil {
			l := b.book.line(r)
			if len(l) != len(b.Lines[y]) { // resized since, see [RenderBuffer.Resize]
				l.cut(len(b.Lines[y]))
				blanks := b.Lines[y][copy(b.Lines[y], l):]
				blanks.fill(nil, 0, len(blanks))
				l = b.Lines[y]
			}
			b.Lines[y], b.rows[y] = l, nil
		}
	}
}

// TouchedLines returns the number of touched lines in the buffer.
func (b *RenderBuffer) TouchedLines() int {
	count := 0
	for _, t := range b.Touched {
		if t != nil {
			count++
		}
	}
	return count
}

// SetCell sets the cell at the given x, y position and marks the line as
// touched.
func (b *RenderBuffer) SetCell(x, y int, c *Cell) {
	if y < 0 || y >= len(b.Lines) {
		return
	}

	b.unset(y, y+1)
	l := b.Lines[y]
	// A line touched end to end stays so whatever the cell changes, so it
	// needs no comparing: after a Clear, which touches every line, that is
	// every cell of the frame drawn over it.
	if b.touchedWhole(y) {
		l.set(x, c)
		return
	}

	// Writing over a placeholder blanks the wide cell it belongs to, even when
	// the cells are equal.
	p := l.At(x)
	same := p != nil && p.Width > 0 && cellEqual(p, c)
	if lo, hi := l.set(x, c); lo < hi && !same {
		b.TouchLine(lo, y, hi-lo)
	}
}

// touchedWhole returns whether line y's touched span holds the whole line.
func (b *RenderBuffer) touchedWhole(y int) bool {
	if y >= len(b.Touched) || b.Touched[y] == nil {
		return false
	}
	t := b.Touched[y]
	return t.FirstCell <= 0 && t.LastCell >= len(b.Lines[y])
}

// InsertLine inserts n lines at the given line position, with the given
// optional cell, within the specified rectangles. If no rectangles are
// specified, it inserts lines in the entire buffer. Only cells within the
// rectangle's horizontal bounds are affected. Lines are pushed out of the
// rectangle bounds and lost. This follows terminal [ansi.IL] behavior.
func (b *RenderBuffer) InsertLine(y, n int, c *Cell) {
	b.InsertLineArea(y, n, c, b.Bounds())
}

// InsertLineArea inserts new lines at the given line position, with the given
// optional cell, within the rectangle bounds. Only cells within the
// rectangle's horizontal bounds are affected. Lines are pushed out of the
// rectangle bounds and lost. This follows terminal [ansi.IL] behavior.
func (b *RenderBuffer) InsertLineArea(y, n int, c *Cell, area Rectangle) {
	b.unset(y, area.Max.Y)
	b.insertLineArea(y, n, c, area, b.TouchLine)
	for i := area.Min.Y - n; i < area.Max.Y; i++ { // each row once: the area and the n above it
		b.TouchLine(area.Min.X, i, area.Max.X-area.Min.X)
	}
}

// DeleteLine deletes n lines at the given line position, with the given
// optional cell, within the specified rectangles. If no rectangles are
// specified, it deletes lines in the entire buffer.
func (b *RenderBuffer) DeleteLine(y, n int, c *Cell) {
	b.DeleteLineArea(y, n, c, b.Bounds())
}

// DeleteLineArea deletes lines at the given line position, with the given
// optional cell, within the rectangle bounds. Only cells within the
// rectangle's bounds are affected. Lines are shifted up within the bounds and
// new blank lines are created at the bottom. This follows terminal [ansi.DL]
// behavior.
func (b *RenderBuffer) DeleteLineArea(y, n int, c *Cell, area Rectangle) {
	b.unset(y, area.Max.Y)
	b.deleteLineArea(y, n, c, area, b.TouchLine)
	for i := area.Min.Y; i < area.Max.Y+n; i++ { // each row once: the area and the n below it
		b.TouchLine(area.Min.X, i, area.Max.X-area.Min.X)
	}
}

// InsertCell inserts new cells at the given position, with the given optional
// cell, within the specified rectangles. If no rectangles are specified, it
// inserts cells in the entire buffer. This follows terminal [ansi.ICH]
// behavior.
func (b *RenderBuffer) InsertCell(x, y, n int, c *Cell) {
	b.InsertCellArea(x, y, n, c, b.Bounds())
}

// InsertCellArea inserts new cells at the given position, with the given
// optional cell, within the rectangle bounds. Only cells within the
// rectangle's bounds are affected, following terminal [ansi.ICH] behavior.
func (b *RenderBuffer) InsertCellArea(x, y, n int, c *Cell, area Rectangle) {
	b.unset(y, y+1)
	if lo, hi := b.insertCellArea(x, y, n, c, area); lo < hi {
		b.TouchLine(lo, y, hi-lo)
	}
}

// DeleteCell deletes cells at the given position, with the given optional
// cell, within the specified rectangles. If no rectangles are specified, it
// deletes cells in the entire buffer. This follows terminal [ansi.DCH]
// behavior.
func (b *RenderBuffer) DeleteCell(x, y, n int, c *Cell) {
	b.DeleteCellArea(x, y, n, c, b.Bounds())
}

// DeleteCellArea deletes cells at the given position, with the given
// optional cell, within the rectangle bounds. Only cells within the
// rectangle's bounds are affected, following terminal [ansi.DCH] behavior.
func (b *RenderBuffer) DeleteCellArea(x, y, n int, c *Cell, area Rectangle) {
	b.unset(y, y+1)
	if lo, hi := b.deleteCellArea(x, y, n, c, area); lo < hi {
		b.TouchLine(lo, y, hi-lo)
	}
}

// Resize resizes the buffer and touches every cell it creates, since the
// screen there still shows whatever the last render left. It also touches the
// blanks left by a wide cell that the new right edge cuts through.
//
// A row drawn from a string stays as wide as it was: nearly always the next
// thing done to a resized buffer is to draw another string into it.
func (b *RenderBuffer) Resize(width, height int) {
	curWidth, curHeight := b.Width(), b.Height()
	clear(b.rows[min(height, len(b.rows)):])
	for y, r := range b.rows {
		switch {
		case r == nil || width == curWidth:
		case len(r.cells) != curWidth:
			b.unset(y, y+1)
		case r.wide && width < curWidth:
			b.TouchLine(0, y, width)
		}
	}
	if width < curWidth {
		for y := range min(curHeight, height) {
			if lo, _ := b.Lines[y].cut(width); lo < width {
				b.TouchLine(lo, y, width-lo)
			}
		}
	}
	b.Buffer.Resize(width, height)

	if width > curWidth {
		for y := range min(curHeight, height) {
			b.TouchLine(curWidth, y, width-curWidth)
		}
	}
	for y := curHeight; y < height; y++ {
		b.TouchLine(0, y, width)
	}
}

// Clear clears the buffer with space cells and marks all lines as touched.
func (b *RenderBuffer) Clear() {
	b.unset(0, len(b.Lines))
	b.Buffer.Clear()
	w := b.Width()
	for y := range b.Lines {
		b.TouchLine(0, y, w)
	}
}

// ClearArea clears the buffer with space cells within the specified rectangle
// and marks the affected lines as touched.
func (b *RenderBuffer) ClearArea(area Rectangle) {
	b.FillArea(nil, area)
}

// Fill fills the buffer with the given cell and marks all lines as touched.
func (b *RenderBuffer) Fill(c *Cell) {
	b.FillArea(c, b.Bounds())
}

// FillArea fills the buffer with the given cell within the specified rectangle
// and marks the affected lines as touched.
func (b *RenderBuffer) FillArea(c *Cell, area Rectangle) {
	b.unset(area.Min.Y, area.Max.Y)
	for y := max(area.Min.Y, 0); y < min(area.Max.Y, len(b.Lines)); y++ {
		if lo, hi := b.Lines[y].fill(c, area.Min.X, area.Max.X); lo < hi {
			b.TouchLine(lo, y, hi-lo)
		}
	}
}

// growTouched restores the one-entry-per-row invariant, which an application is
// free to break by shortening or dropping the list.
//
// Only ever grows. Truncating to the screen would be the tidier rule, but
// [RenderBuffer.TouchedLines] counts non-nil records rather than touched ones,
// so discarding the entries of a frame that collapsed makes it look untouched
// and skips the erase that clears the rows it gave up. Growing is enough: every
// reader indexes by screen row, and a longer list has an entry for each.
func (b *RenderBuffer) growTouched() {
	if len(b.Touched) >= len(b.Lines) {
		return
	}
	touched := make([]*LineData, len(b.Lines))
	copy(touched, b.Touched)
	b.Touched = touched
}
