package uv

import (
	"image/color"
	"slices"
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

// pen is a style and link cells are drawn with, small and without pointers: a
// frame can have a new one for every other cell.
type pen struct {
	hues             [3]hue // of the text, the background and the underline
	link             uint32 // the index into [codebook.links]
	underline, attrs uint8
}

// hue is a color as a number: 0 for none, or in the upper byte which kind it is
// and below that its value, for [otherHue] the index into [codebook.others].
type hue uint32

const (
	basicHue   hue = 1 << 24
	indexedHue hue = 2 << 24
	rgbHue     hue = 3 << 24
	otherHue   hue = 4 << 24 // no opaque color of 8 bits a channel
	hueKind    hue = 0xff << 24
)

// rgb returns the hue of an opaque color.
func rgb(r, g, b uint8) hue {
	return rgbHue | hue(r)<<16 | hue(g)<<8 | hue(b)
}

// cluster is the content of a cell that is no single rune.
type cluster struct {
	content string
	width   int
}

// codebook holds what the codes of a renderer stand for.
type codebook struct {
	pens   []pen
	penIDs map[pen]uint32
	// links and others are the links and the colors that pens are an index of.
	links    []Link
	linkIDs  map[Link]uint32
	others   []color.Color
	otherIDs map[color.RGBA64]uint32
	clusters []cluster
	// clusterIDs finds the index of a cluster.
	clusterIDs map[cluster]uint32

	// unsure remembers for the runes met last whether [ansi.WcWidth] measures
	// them as the terminal may not, see [row.drifts]. An entry is the rune
	// shifted left by one, the lowest bit the answer.
	unsure [1024]uint32
	// unsureClusters is the same for each of clusters.
	unsureClusters []bool
}

// newCodebook returns a codebook whose pen 0 is no style and no link.
func newCodebook() codebook {
	return codebook{
		pens:       []pen{{}},
		penIDs:     make(map[pen]uint32),
		links:      []Link{{}},
		linkIDs:    make(map[Link]uint32),
		otherIDs:   make(map[color.RGBA64]uint32),
		clusterIDs: make(map[cluster]uint32),
	}
}

// pen returns the index of the pen with the given style and link.
func (b *codebook) pen(style *Style, link *Link) uint32 {
	p := pen{underline: uint8(style.Underline), attrs: style.Attrs}
	for i, c := range [...]color.Color{style.Fg, style.Bg, style.UnderlineColor} {
		p.hues[i] = b.hue(c)
	}
	if !link.IsZero() {
		id, ok := b.linkIDs[*link]
		if !ok {
			id = uint32(len(b.links))
			// The strings of a cell are often parts of a whole frame.
			own := Link{URL: strings.Clone(link.URL), Params: strings.Clone(link.Params)}
			b.links = append(b.links, own)
			b.linkIDs[own] = id
		}
		p.link = id
	}
	return b.penID(p)
}

// penID returns the index of a pen.
func (b *codebook) penID(p pen) uint32 {
	if p == (pen{}) { // half of the sequences in a frame reset it
		return 0
	}

	id, ok := b.penIDs[p]
	if !ok {
		id = uint32(len(b.pens))
		b.pens = append(b.pens, p)
		b.penIDs[p] = id
	}
	return id
}

// hue returns a color as a number.
func (b *codebook) hue(c color.Color) hue {
	switch c := c.(type) {
	case nil:
		return 0
	case ansi.BasicColor:
		return basicHue | hue(c)
	case ansi.IndexedColor:
		return indexedHue | hue(c)
	}

	r, g, bl, a := c.RGBA()
	if a == 0xffff && r == r&0xff*0x101 && g == g&0xff*0x101 && bl == bl&0xff*0x101 {
		return rgb(uint8(r), uint8(g), uint8(bl)) //nolint:gosec
	}
	key := color.RGBA64{R: uint16(r), G: uint16(g), B: uint16(bl), A: uint16(a)} //nolint:gosec
	id, ok := b.otherIDs[key]
	if !ok {
		id = uint32(len(b.others))
		b.others = append(b.others, c)
		b.otherIDs[key] = id
	}
	return otherHue | hue(id)
}

// color returns the color a hue stands for.
func (b *codebook) color(h hue) color.Color {
	switch h & hueKind {
	case 0:
		return nil
	case basicHue:
		return ansi.BasicColor(h) //nolint:gosec // the lowest byte
	case indexedHue:
		return ansi.IndexedColor(h) //nolint:gosec // the lowest byte
	case rgbHue:
		return color.RGBA{R: uint8(h >> 16), G: uint8(h >> 8), B: uint8(h), A: 0xff} //nolint:gosec
	default:
		return b.others[h&^hueKind]
	}
}

// style returns the style of a pen.
func (b *codebook) style(id uint32) Style {
	p := &b.pens[id]
	return Style{
		Fg:             b.color(p.hues[0]),
		Bg:             b.color(p.hues[1]),
		UnderlineColor: b.color(p.hues[2]),
		Underline:      Underline(p.underline),
		Attrs:          p.attrs,
	}
}

// link returns the link of a pen.
func (b *codebook) link(id uint32) Link {
	return b.links[b.pens[id].link]
}

// clears returns whether a blank in this pen can be drawn by clearing commands
// like [ansi.EL]. That needs a terminal that erases with the background color
// (bce), as all xterm-compatible ones do.
func (p *pen) clears() bool {
	return p.underline == uint8(UnderlineNone) &&
		p.attrs&^(AttrBold|AttrFaint|AttrItalic|AttrBlink|AttrRapidBlink) == 0 && p.link == 0
}

// readSGR applies the SGR sequence str starts with to p, as [ReadStyle] does,
// and returns its length. It returns 0, and p is of no use then, for what it
// leaves to ReadStyle: anything else and the less common sequences.
func (p *pen) readSGR(str string) int {
	if len(str) < 3 || str[0] != ansi.ESC || str[1] != '[' {
		return 0
	}

	var params [16]uint8
	last, end := 0, 2
	for ; end < len(str) && str[end] != 'm'; end++ {
		switch c := str[end]; {
		case c >= '0' && c <= '9':
			v := uint(params[last])*10 + uint(c-'0')
			if v > 0xff {
				return 0
			}
			params[last] = uint8(v)
		case c == ';' && last < len(params)-1:
			last++
		default:
			return 0
		}
	}
	if end == len(str) {
		return 0
	}

	for i := 0; i <= last; i++ {
		switch v := params[i]; v {
		case 0:
			*p = pen{link: p.link}
		case 1:
			p.attrs |= AttrBold
		case 2:
			p.attrs |= AttrFaint
		case 3:
			p.attrs |= AttrItalic
		case 4:
			p.underline = uint8(UnderlineSingle)
		case 7:
			p.attrs |= AttrReverse
		case 9:
			p.attrs |= AttrStrikethrough
		case 22:
			p.attrs &^= AttrBold | AttrFaint
		case 23:
			p.attrs &^= AttrItalic
		case 24:
			p.underline = uint8(UnderlineNone)
		case 27:
			p.attrs &^= AttrReverse
		case 29:
			p.attrs &^= AttrStrikethrough
		case 30, 31, 32, 33, 34, 35, 36, 37, 40, 41, 42, 43, 44, 45, 46, 47:
			p.hues[v/10-3] = basicHue | hue(v%10)
		case 90, 91, 92, 93, 94, 95, 96, 97, 100, 101, 102, 103, 104, 105, 106, 107:
			p.hues[v/10-9] = basicHue | hue(v%10+8)
		case 39, 49:
			p.hues[v/10-3] = 0
		case 38, 48:
			c := params[i+1:]
			switch h := &p.hues[v/10-3]; {
			case i+2 <= last && c[0] == 5:
				*h = indexedHue | hue(c[1])
				i += 2
			case i+4 <= last && c[0] == 2:
				*h = rgb(c[1], c[2], c[3])
				i += 4
			default:
				return 0
			}
		default:
			return 0
		}
	}
	return end + 1
}

// appendStep appends what takes a terminal from one pen to another in true
// color, as [Style.AppendDiff] does. It returns nil for pens it leaves to that:
// with another link, or with colors that are not the same but may look so.
func (b *codebook) appendStep(dst []byte, from, to *pen) []byte {
	if from.link != to.link {
		return nil
	}
	if *to == (pen{link: to.link}) {
		return append(dst, ansi.ResetStyle...)
	}

	dst = append(dst, "\x1b["...)
	start := len(dst)
	for i, h := range to.hues {
		was := from.hues[i]
		switch kind := '3' + byte(i); { //nolint:gosec
		case h == was:
		case h&hueKind == rgbHue && (was == 0 || was&hueKind == rgbHue):
			dst = append(dst, kind, '8', ';', '2', ';')
			dst = append(appendUint8(dst, uint8(h>>16)), ';') //nolint:gosec
			dst = append(appendUint8(dst, uint8(h>>8)), ';')  //nolint:gosec
			dst = append(appendUint8(dst, uint8(h)), ';')     //nolint:gosec
		case h != 0 && was != 0 && h&hueKind != was&hueKind:
			return nil
		default:
			dst = appendColor(dst, b.color(h), kind)
		}
	}
	if from.attrs != to.attrs || from.underline != to.underline {
		s := Style{Underline: Underline(to.underline), Attrs: to.attrs}
		dst = s.appendAttrs(dst, &Style{Underline: Underline(from.underline), Attrs: from.attrs})
	}

	if len(dst) == start { // an underline style without a code
		return append(dst, 'm')
	}
	dst[len(dst)-1] = 'm'
	return dst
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
	return c&symbolMask == emptyCode && b.pens[c.pen()].clears()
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
	var wide, unsure bool
	var hash uint64
	var differ, was code
	if len(r.cells) > 0 {
		was = r.cells[0]
	}
	for _, c := range r.cells {
		differ |= c ^ was
		was = c
		symbol := c & symbolMask
		hash = (hash ^ uint64(symbol)) * 0x9e3779b97f4a7c15

		// One printable ASCII byte is one column under every width model, and
		// a cell of no width or no content is not drawn.
		if symbol-emptyCode < 0x7f-' ' || c.isWidePlaceholder() || symbol&^widthMask == 0 {
			continue
		}
		if b.width(c) > 1 {
			wide = true
		} else if !unsure {
			unsure = b.isUnsure(c)
		}
	}
	r.hash, r.wide, r.unsure = hash, wide, unsure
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

// bare returns whether the cell surely has neither a style nor a link.
func (c *Cell) bare() bool {
	return c.Style.Fg == nil && c.Style.Bg == nil && c.Style.UnderlineColor == nil &&
		c.Style.Underline|c.Style.Attrs == 0 && len(c.Link.URL)|len(c.Link.Params) == 0
}

// isASCII returns whether the cell is one ASCII character.
func (c *Cell) isASCII() bool {
	return len(c.Content) == 1 && c.Width == 1 && c.Content[0]-1 < utf8.RuneSelf-1
}

// read sets the cells of r to those of l, blank past its end.
func (b *codebook) read(r *row, l Line) {
	l = l[:min(len(l), len(r.cells))]
	cells := r.cells[:len(l)]
	last := &EmptyCell // the last cell with a pen, and its pen
	var ink code
	for x := 0; x < len(l); x++ {
		// Most cells are bare characters, a loop of their own calls nothing.
		for x < len(l) && l[x].bare() && l[x].isASCII() {
			cells[x] = 1<<runeBits | code(l[x].Content[0])
			x++
		}
		if x == len(l) {
			break
		}

		c := &l[x]
		var cell code
		if !c.bare() {
			if !samePen(c, last) {
				ink = code(b.pen(&c.Style, &c.Link)) << penShift
			}
			last = c
			cell = ink
		}
		if c.isASCII() {
			cell |= 1<<runeBits | code(c.Content[0])
		} else {
			cell |= b.symbol(c.Content, c.Width)
		}
		cells[x] = cell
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
		r.cells = slices.Grow(r.cells[:0], width)[:width]
		return r
	}

	r := &row{cells: make([]code, width)}
	s.rows = append(s.rows, r)
	return r
}

// sweep frees the rows neither the screen nor the frame shows, nor one of the
// last two strings drawn. Until then those read from strings are at hand for a
// frame that shows one again.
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
	if newbuf.book == &s.book && y < len(newbuf.rows) {
		if r := newbuf.rows[y]; r != nil && len(r.cells) == s.width {
			return r
		}
	}

	r := s.newRow(s.width)
	s.book.read(r, newbuf.Line(y))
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
	ids := make([]uint32, len(old.pens)) // the new index of each pen, 0 until it has one
	renew := func(id uint32) uint32 {
		if ids[id] == 0 && id > 0 {
			style, link := old.style(id), old.link(id)
			ids[id] = s.book.pen(&style, &link)
		}
		return ids[id]
	}
	s.cur.pen, s.saved.pen = renew(s.cur.pen), renew(s.saved.pen)

	// The rows that stay are changed in place, as the buffer drawn last holds
	// some: those of the screen and of the last strings.
	for _, r := range s.screen {
		r.live = true
	}
	clear(s.texts)
	rows := s.rows
	s.rows, s.free = nil, nil
	for _, r := range rows {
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
			r.cells[x] = symbol.withPen(renew(c.pen()))
		}
		s.book.describe(r)
		s.rows = append(s.rows, r)
		if r.last > 0 {
			r.source.pen, r.open = renew(r.source.pen), renew(r.open)
			s.texts[r.source] = r
		}
	}
	s.booked = max(len(s.book.pens), len(s.book.clusters))
}
