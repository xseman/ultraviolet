package uv

import (
	"image/color"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
)

// code is a cell reduced to a number: its style and link in the upper half, as
// an index into [codebook.pens], its content and width in the lower half. Two
// cells are equal when their codes are. A cell takes 112 bytes with colors
// behind interfaces, and the renderer compares every cell it diffs several
// times, so it reads a row into codes once and works on those.
//
// The lower half holds a rune in [runeBits], or 0 for no content, and the width
// above it. Content of more than one rune, or as wide as no rune is, is an
// index into [codebook.clusters] instead, marked with [clusterFlag].
type code uint64

const (
	runeBits         = 21
	runeMask    code = 1<<runeBits - 1
	widthMask   code = 3 << runeBits
	clusterFlag code = 1 << (runeBits + 2)
	symbolMask  code = 1<<penShift - 1
	penShift         = 32

	// placeholderCode and emptyCode are the zero [Cell] and [EmptyCell].
	placeholderCode code = 0
	emptyCode       code = 1<<runeBits | ' '
)

// pen returns the index of the style and link the cell is drawn with.
func (c code) pen() uint32 {
	return uint32(c >> penShift)
}

// withPen returns the cell drawn with another pen.
func (c code) withPen(pen uint32) code {
	return c&symbolMask | code(pen)<<penShift
}

// isWidePlaceholder is [Cell.isWidePlaceholder].
func (c code) isWidePlaceholder() bool {
	return c&widthMask == 0
}

// pen is a style and link cells are drawn with.
type pen struct {
	Style Style
	Link  Link

	// clears is whether a blank in this pen can be drawn by erasing.
	clears bool
}

// penKey is a [pen] as a map key. A color is its value and which of the kinds
// an SGR sequence tells apart it is: none, basic, indexed or RGB.
type penKey struct {
	colors           [3]uint64
	kinds            [3]uint8
	underline, attrs uint8
	link             Link
}

// cluster is the content of a cell that is no single rune.
type cluster struct {
	content string
	width   int
}

// codebook holds what the codes of a renderer stand for.
type codebook struct {
	pens     []pen
	penIDs   map[penKey]uint32
	clusters []cluster
	// clusterIDs finds the index of a cluster.
	clusterIDs map[cluster]uint32

	// unsure remembers for the runes met last whether [ansi.WcWidth] measures
	// them as the terminal may not, see [lineHasDrift]. An entry is the rune
	// shifted left by one, the lowest bit the answer.
	unsure [256]uint32
	// unsureClusters is the same for each of clusters.
	unsureClusters []bool

	// steps holds the pen in use after an escape sequence, see [codebook.step].
	steps map[source]uint32
}

// newCodebook returns a codebook whose pen 0 is no style and no link.
func newCodebook() codebook {
	b := codebook{
		penIDs:     make(map[penKey]uint32),
		clusterIDs: make(map[cluster]uint32),
		steps:      make(map[source]uint32),
	}
	b.pen(&Style{}, &Link{})
	return b
}

// pen returns the index of the pen with the given style and link.
func (b *codebook) pen(style *Style, link *Link) uint32 {
	key := penKey{underline: uint8(style.Underline), attrs: style.Attrs, link: *link}
	for i, c := range [...]color.Color{style.Fg, style.Bg, style.UnderlineColor} {
		switch c := c.(type) {
		case nil:
		case ansi.BasicColor:
			key.kinds[i], key.colors[i] = 1, uint64(c)
		case ansi.IndexedColor:
			key.kinds[i], key.colors[i] = 2, uint64(c)
		default:
			r, g, bl, a := c.RGBA()
			key.kinds[i], key.colors[i] = 3, uint64(r)<<48|uint64(g)<<32|uint64(bl)<<16|uint64(a)
		}
	}

	id, ok := b.penIDs[key]
	if !ok {
		id = uint32(len(b.pens))
		// The strings of a cell are often parts of a whole frame.
		own := Link{URL: strings.Clone(link.URL), Params: strings.Clone(link.Params)}
		key.link = own
		b.pens = append(b.pens, pen{Style: *style, Link: own, clears: clears(style, link)})
		b.penIDs[key] = id
	}
	return id
}

// clears returns whether a blank of the given style and link can be drawn by
// clearing commands like [ansi.EL]. That needs a terminal that erases with the
// background color (bce), as all xterm-compatible ones do.
func clears(style *Style, link *Link) bool {
	return style.Underline == UnderlineNone &&
		style.Attrs&^(AttrBold|AttrFaint|AttrItalic|AttrBlink|AttrRapidBlink) == 0 &&
		link.IsZero()
}

// symbol returns the lower half of a cell's code.
func (b *codebook) symbol(content string, width int) code {
	if width >= 0 && width <= 3 {
		if content == "" {
			return code(width) << runeBits
		}
		if r, n := utf8.DecodeRuneInString(content); n == len(content) && r != utf8.RuneError && r != 0 {
			return code(width)<<runeBits | code(r)
		}
	}

	c := cluster{content, width}
	id, ok := b.clusterIDs[c]
	if !ok {
		id = uint32(len(b.clusters))
		c.content = strings.Clone(content) // as in pen
		b.clusters = append(b.clusters, c)
		b.clusterIDs[c] = id
		b.unsureClusters = append(b.unsureClusters, ansi.WcWidth.StringWidth(content) != ansi.StringWidth(content))
	}
	if width < 0 || width > 3 {
		width = 3
	}
	return clusterFlag | code(width)<<runeBits | code(id)
}

// width returns how many columns the cell takes.
func (b *codebook) width(c code) int {
	if c&clusterFlag != 0 {
		return b.clusters[c&runeMask].width
	}
	return int(c & widthMask >> runeBits)
}

// canClear returns whether the cell is a blank that clearing commands draw.
func (b *codebook) canClear(c code) bool {
	return c&symbolMask == emptyCode && b.pens[c.pen()].clears
}

// isUnsure returns whether [ansi.WcWidth] and [ansi.GraphemeWidth] measure the
// content of the cell differently.
func (b *codebook) isUnsure(c code) bool {
	r := uint32(c & runeMask)
	if c&clusterFlag != 0 {
		return b.unsureClusters[r]
	}

	e := &b.unsure[r%uint32(len(b.unsure))]
	if *e>>1 != r {
		*e = r << 1
		if s := string(rune(r)); ansi.WcWidth.StringWidth(s) != ansi.StringWidth(s) {
			*e |= 1
		}
	}
	return *e&1 != 0
}

// row is a line of cells as codes. A row does not change once it is read, so
// the screen and the frame, or two rows of either, can share one.
type row struct {
	cells []code

	// hash is made of the content of the cells alone.
	hash uint64
	// uniform is whether all cells are equal.
	uniform bool
	// wide is whether a cell takes several columns, unsure whether one does
	// not have the same width under every width method.
	wide, unsure bool

	// line is the line the row was read from if it was given to
	// [RenderBuffer.SetLine], and so holds the same cells for good.
	line Line

	// source is what [TerminalRenderer.DrawString] read the row from, open the
	// pen it leaves in use, and last the last string that had it, 0 if none.
	source source
	open   uint32
	last   int

	// live is used by [TerminalRenderer.sweep].
	live bool
}

// drifts reports whether the row holds a cell that a cell-level diff cannot
// safely reposition across: a wide cell (width > 1), or a cell whose width the
// terminal may measure differently than the model, which measures with m. Wide
// cells occupy several columns, so a diff that lands on a continuation column
// splits the character; and a width disagreement means the model cannot know
// which column each glyph landed on.
func (r *row) drifts(m ansi.Method) bool {
	return r.wide || r.unsure && m != ansi.GraphemeWidth
}

// isBlank reports whether every cell of the row is the given blank.
func (r *row) isBlank(blank code) bool {
	return r.uniform && r.cells[0] == blank
}

// describe works out what a row says about its cells.
func (b *codebook) describe(r *row) {
	r.wide, r.unsure = false, false
	var hash uint64
	var differ code
	for _, c := range r.cells {
		differ |= c ^ r.cells[0]
		symbol := c & symbolMask
		hash = (hash ^ uint64(symbol)) * 0x9e3779b97f4a7c15

		// One printable ASCII byte is one column under every width model, and
		// a cell of no width or no content is not drawn.
		if symbol-emptyCode < 0x7f-' ' || c.isWidePlaceholder() || symbol&^widthMask == 0 {
			continue
		}
		if b.width(c) > 1 {
			r.wide = true
		} else if !r.unsure {
			r.unsure = b.isUnsure(c)
		}
	}
	r.hash = hash
	r.uniform = differ == 0
}

// samePen reports whether two cells surely are drawn with the same pen: with
// colors of the kinds the SGR parser makes, and the same ones.
func samePen(a, b *Cell) bool {
	return a.Style.Attrs == b.Style.Attrs && a.Style.Underline == b.Style.Underline &&
		sameColor(a.Style.Fg, b.Style.Fg) && sameColor(a.Style.Bg, b.Style.Bg) &&
		sameColor(a.Style.UnderlineColor, b.Style.UnderlineColor) && a.Link == b.Link
}

func sameColor(a, b color.Color) bool {
	if a == nil || b == nil {
		return a == nil && b == nil
	}
	return sameValue(a, b)
}

// read sets the cells of r to those of l, blank past its end.
func (b *codebook) read(r *row, l Line) {
	l = l[:min(len(l), len(r.cells))]
	last := &EmptyCell // the last cell with a pen, and its pen
	var ink code
	for x := range l {
		c := &l[x]

		// Most cells have no style, and the rest mostly that of the last one.
		var cell code
		if c.Style.Fg != nil || c.Style.Bg != nil || c.Style.UnderlineColor != nil ||
			c.Style.Underline|c.Style.Attrs != 0 || len(c.Link.URL)|len(c.Link.Params) != 0 {
			if !samePen(c, last) {
				ink = code(b.pen(&c.Style, &c.Link)) << penShift
			}
			last = c
			cell = ink
		}

		if len(c.Content) == 1 && c.Width == 1 && c.Content[0]-1 < utf8.RuneSelf-1 {
			cell |= 1<<runeBits | code(c.Content[0])
		} else {
			cell |= b.symbol(c.Content, c.Width)
		}
		r.cells[x] = cell
	}
	for x := len(l); x < len(r.cells); x++ {
		r.cells[x] = emptyCode
	}
	b.describe(r)
}

// newRow returns a row of width cells to fill in and put on the screen or in the
// frame: before that, the next call may return it again.
func (s *TerminalRenderer) newRow(width int) *row {
	if len(s.free) == 0 && len(s.rows) >= 4*len(s.screen) {
		s.sweep()
	}
	if n := len(s.free) - 1; n >= 0 {
		r := s.free[n]
		s.free = s.free[:n]
		if len(r.cells) != width {
			r.cells = make([]code, width)
		}
		return r
	}

	r := &row{cells: make([]code, width)}
	s.rows = append(s.rows, r)
	return r
}

// sweep frees the rows neither the screen nor the frame shows, nor one of the
// last two strings drawn. Until then those read from strings and from set lines
// are at hand for a frame that shows one again.
func (s *TerminalRenderer) sweep() {
	for _, rows := range [...][]*row{s.screen, s.frame, {s.blank}} {
		for _, r := range rows {
			if r != nil {
				r.live = true
			}
		}
	}

	for _, r := range s.rows {
		if !r.live && (r.last == 0 || r.last < s.strings-1) {
			if r.line != nil {
				delete(s.lines, &r.line[0])
				r.line = nil
			}
			if r.last > 0 {
				delete(s.texts, r.source)
				r.source, r.last = source{}, 0
			}
			s.free = append(s.free, r)
		}
		r.live = false
	}
}

// readLine returns line y of newbuf as a row.
func (s *TerminalRenderer) readLine(newbuf *RenderBuffer, y int) *row {
	if newbuf.book == &s.book && y < len(newbuf.rows) && newbuf.rows[y] != nil {
		return newbuf.rows[y]
	}

	line := newbuf.Line(y)
	set := newbuf.isSet(y)
	if set {
		r := s.lines[&line[0]]
		if r != nil && len(r.line) == len(line) && len(r.cells) == s.width {
			return r
		}
	}

	r := s.newRow(s.width)
	s.book.read(r, line)
	if set {
		r.line = line
		s.lines[&line[0]] = r
	}
	return r
}

// blankRow returns a row of the given blank.
func (s *TerminalRenderer) blankRow(blank code) *row {
	if s.blank == nil || len(s.blank.cells) != s.width || s.width > 0 && s.blank.cells[0] != blank {
		r := s.newRow(s.width)
		for x := range r.cells {
			r.cells[x] = blank
		}
		s.book.describe(r)
		s.blank = r
	}
	return s.blank
}

// resizeScreen makes the model of the screen width columns wide and height
// rows high, as [Buffer.Resize] does.
func (s *TerminalRenderer) resizeScreen(width, height int) {
	was := s.width
	s.width = width
	s.screen = s.screen[:min(height, len(s.screen))]
	if width != was {
		for y, old := range s.screen {
			s.screen[y] = s.resizeRow(old, width)
		}
	}
	for len(s.screen) < height {
		s.screen = append(s.screen, s.blankRow(emptyCode))
	}
}

// resizeRow returns old cut or filled up with blanks to width columns. A wide
// cell the cut goes through is blanked, as [Line.cut] does.
func (s *TerminalRenderer) resizeRow(old *row, width int) *row {
	r := s.newRow(s.width)
	n := copy(r.cells, old.cells)
	for x := n; x < width; x++ {
		r.cells[x] = emptyCode
	}

	if n > 0 && n < len(old.cells) && old.cells[n].isWidePlaceholder() {
		x := n - 1
		for x > 0 && r.cells[x].isWidePlaceholder() {
			x--
		}
		if wide := r.cells[x]; x+s.book.width(wide) > n {
			for ; x < n; x++ {
				r.cells[x] = emptyCode.withPen(wide.pen())
			}
		}
	}
	s.book.describe(r)
	return r
}

// maxPens is how many pens or clusters the codebook takes before the renderer
// looks which ones are still in use.
const maxPens = 4096

// trimCodebook starts the codebook anew with the pens and clusters in use once
// it has grown to twice what it held after the last time.
func (s *TerminalRenderer) trimCodebook() {
	if max(len(s.book.pens), len(s.book.clusters)) < max(maxPens, 2*s.booked) {
		return
	}

	old := s.book
	s.book = newCodebook()
	clear(s.steps)
	s.frameOf = nil
	s.frame = s.frame[:0]
	s.blank = nil
	pen := func(id uint32) uint32 {
		return s.book.pen(&old.pens[id].Style, &old.pens[id].Link)
	}
	s.cur.pen, s.saved.pen = pen(s.cur.pen), pen(s.saved.pen)

	// The rows that stay are changed in place, as the buffer drawn last holds
	// some: those of the screen and of the last strings.
	for _, r := range s.screen {
		r.live = true
	}
	clear(s.lines)
	clear(s.texts)
	rows := s.rows
	s.rows, s.free = nil, nil
	for _, r := range rows {
		r.line = nil
		if r.last < s.strings-1 {
			r.source, r.last = source{}, 0
		}
		if !r.live && r.last == 0 {
			continue
		}

		r.live = false
		for x, c := range r.cells {
			symbol := c & symbolMask
			if c&clusterFlag != 0 {
				cl := &old.clusters[c&runeMask]
				symbol = s.book.symbol(cl.content, cl.width)
			}
			r.cells[x] = symbol.withPen(pen(c.pen()))
		}
		s.book.describe(r)
		s.rows = append(s.rows, r)
		if r.last > 0 {
			r.source.pen, r.open = pen(r.source.pen), pen(r.open)
			s.texts[r.source] = r
		}
	}
	s.booked = max(len(s.book.pens), len(s.book.clusters))
}
