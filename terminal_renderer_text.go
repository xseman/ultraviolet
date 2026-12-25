package uv

import (
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/x/ansi"
	"github.com/charmbracelet/x/ansi/parser"
)

// source is a piece of a styled string and the pen in use where it starts.
type source struct {
	text string
	pen  uint32
}

// DrawString draws str into buf, all of it, as a [StyledString] does that
// doesn't wrap. A row is known by its text: one that is in its place already is
// not touched, and one that a recent frame had, in any place, is not read again.
//
// The rows go to [TerminalRenderer.Render] without their cells. The Lines of
// buf hold those of a row once a method of the [RenderBuffer] itself has read or
// changed one.
func (s *TerminalRenderer) DrawString(buf ScreenBuffer, str string) {
	b := buf.RenderBuffer
	if s.drawn != b && s.drawn != nil {
		s.drawn.unset(0, s.drawn.Height()) // its rows are not kept from here on
	}
	s.drawn = b
	if b.book != &s.book {
		b.unset(0, b.Height())
		b.book = &s.book
	}

	width, height := b.Width(), b.Height()
	if len(b.rows) < height {
		b.rows = append(b.rows, make([]*row, height-len(b.rows))...)
	}
	if s.textWidth != width || s.textMethod != buf.Method {
		s.textWidth, s.textMethod = width, buf.Method
		s.runes = [256]runeInfo{}
		for _, r := range s.texts {
			r.last = 0
		}
		clear(s.texts)
		clear(b.rows)
	}
	s.strings++

	var pen uint32
	rest := str
	for y := range height {
		r := b.rows[y]
		if r != nil && r.source.pen == pen && startsWithLine(rest, r.source.text) {
			rest = rest[min(len(r.source.text)+1, len(rest)):]
		} else {
			var line string
			line, rest, _ = strings.Cut(rest, "\n")
			r = s.textRow(source{line, pen})
			if r == nil {
				clear(b.rows)
				b.Clear()
				NewStyledString(str).Draw(untracked{b.Buffer, buf.Method}, b.Bounds())
				return
			}
			b.rows[y] = r
			b.TouchLine(0, y, width)
		}
		r.last = s.strings
		pen = r.open
	}
}

// startsWithLine reports whether line is the first line of str.
func startsWithLine(str, line string) bool {
	return strings.HasPrefix(str, line) && (len(str) == len(line) || str[len(line)] == '\n')
}

// untracked draws into a buffer whose lines are all touched already, so it does
// not compare each cell with the one it replaces.
type untracked struct {
	*Buffer
	method WidthMethod
}

// WidthMethod implements [Screen].
func (u untracked) WidthMethod() WidthMethod {
	return u.method
}

// textRow returns the row a line of a styled string draws, or nil when more
// than a pen ties the line to those around it, see [TerminalRenderer.readText].
func (s *TerminalRenderer) textRow(from source) *row {
	if r := s.texts[from]; r != nil {
		return r
	}

	r := s.newRow(s.textWidth)
	if !s.readText(r, from) {
		s.free = append(s.free, r)
		return nil
	}
	from.text = strings.Clone(from.text) // it is a part of the whole frame
	r.source = from
	s.texts[from] = r
	return r
}

// readText sets the cells of r to those a line of a styled string draws and
// r.open to the pen it leaves in use. It reports false for a line that draws
// right only as a part of the whole string, since it:
//
//   - is not valid UTF-8, as a cut-off rune groups with what follows it;
//   - ends inside a sequence;
//   - carries a pass-through sequence, which rides on the next cell drawn, or
//     with none after it on the last one, either of which may be on another
//     line;
//   - has a zero-width mark before its first character, which joins the last
//     cell drawn on the line above;
//   - returns to its start and goes on from there.
//
// It reads the line by the rules [printString] draws by, so the two change
// together.
func (s *TerminalRenderer) readText(r *row, from source) bool {
	if !utf8.ValidString(from.text) {
		return false
	}

	b := &s.book
	width := len(r.cells)
	pen, ink := from.pen, code(from.pen)<<penShift
	x, last := 0, -1                           // where the next cell goes, and the last one drawn
	str := strings.TrimSuffix(from.text, "\r") // of a "\r\n"
	for str != "" {
		text, size, w := s.run(str)
		str = str[len(text):]
		switch {
		case text == "":
			to, n := s.step(str, pen)
			if n == 0 {
				return false
			}
			str = str[n:]
			pen, ink = to, code(to)<<penShift
		case w == 0:
			if last < 0 {
				return false
			}
			c := r.cells[last]
			r.cells[last] = c&^symbolMask | b.symbol(b.content(c)+text, b.width(c))
		case size == 1:
			if len(text) > width-x {
				text = text[:width-x]
			}
			for i := range len(text) {
				r.cells[x+i] = ink | 1<<runeBits | code(text[i])
			}
			x += len(text)
			if text != "" {
				last = x - 1
			}
		default:
			c := ink | b.symbol(text[:size], w)
			for ; text != "" && x < width; text = text[size:] {
				last = x
				if x+w <= width {
					r.cells[x] = c
					clear(r.cells[x+1 : x+w])
					x += w
					continue
				}

				// A wide cell cut by the end of the line leaves blanks.
				for ; x < width; x++ {
					r.cells[x] = ink | emptyCode
				}
			}
		}
	}

	for ; x < width; x++ {
		r.cells[x] = emptyCode
	}
	r.open = pen
	b.describe(r)
	return true
}

// run returns the run of characters str starts with, each size bytes long and
// width columns wide, or 0 for a combining mark cut off from its base. It
// returns "" when a control character or a sequence is next.
func (s *TerminalRenderer) run(str string) (text string, size, width int) {
	n := 0
	for n < len(str) && str[n] >= ' ' && str[n] < ansi.DEL {
		n++
	}
	if n > 0 && n < len(str) && str[n] >= 0xc0 {
		n-- // the last one may be the base of a combining mark
	}
	if n > 0 {
		return str[:n], 1, 1
	}
	if str[0] < ' ' || str[0] >= ansi.DEL && str[0] < 0xc0 {
		return "", 0, 0
	}

	if text, size, width = s.runeRun(str); text == "" {
		text, width = ansi.FirstGraphemeCluster(str, s.textMethod)
		size = len(text)
	}
	return text, size, width
}

// runeInfo is how a rune is drawn, as far as that can be told ahead of the
// text around it.
type runeInfo struct {
	r       rune
	width   uint8 // before anything ASCII or the end, 0 if it joins that or has none
	repeats bool  // it doesn't join another one of itself
}

// runeRun returns the run of one rune str starts with, and the rune's size and
// width. Most characters that are not ASCII are the lines of a border or a lone
// icon. The run is empty when the segmenter has to tell how the rune groups with
// what follows it.
func (s *TerminalRenderer) runeRun(str string) (text string, size, width int) {
	c, size := utf8.DecodeRuneInString(str)
	info := &s.runes[uint32(c)*0x9e3779b1>>24] //nolint:gosec // the top 8 bits, for 256 entries
	if info.r != c {
		alone, w := ansi.FirstGraphemeCluster(str[:size]+"a", s.textMethod)
		twice, _ := ansi.FirstGraphemeCluster(str[:size]+str[:size], s.textMethod)
		*info = runeInfo{r: c, repeats: len(twice) == size}
		if len(alone) == size {
			info.width = uint8(w) //nolint:gosec // a rune is at most 2 columns
		}
	}
	if info.width == 0 {
		return "", 0, 0
	}

	n := size
	for info.repeats && strings.HasPrefix(str[n:], str[:size]) {
		n += size
	}
	if n < len(str) && str[n] >= utf8.RuneSelf {
		n -= size // the last one may join what follows
	}
	return str[:n], size, int(info.width)
}

// maxSteps is how many sequences the codebook remembers.
const maxSteps = 4096

// step returns the pen in use after the escape sequence or control character str
// starts with, pen before it, and the length of that. A program draws with a few
// sequences over and over, so most are looked up. The length is 0 for one that
// does more than change the pen, or does not end.
func (s *TerminalRenderer) step(str string, pen uint32) (to uint32, n int) {
	b := &s.book
	from := source{pen: pen}
	if end := strings.IndexByte(str[:min(len(str), 64)], 'm') + 1; end > 0 && str[0] == ansi.ESC {
		from.text = str[:end]
		if to, ok := b.steps[from]; ok {
			return to, end
		}
	}

	p := ansi.GetParser()
	defer ansi.PutParser(p)
	seq, _, n, state := s.textMethod.DecodeSequenceInString(str, parser.GroundState, p)
	style, link := b.pens[pen].Style, b.pens[pen].Link
	switch {
	case state != parser.GroundState || seq == "\r" || passThrough(seq):
		return 0, 0
	case ansi.HasCsiPrefix(seq) && p.Command() == 'm':
		ReadStyle(p.Params(), &style)
	case ansi.HasOscPrefix(seq) && p.Command() == 8:
		ReadLink(p.Data(), &link)
	}

	to = b.pen(&style, &link)
	if n == len(from.text) {
		if len(b.steps) >= maxSteps {
			clear(b.steps)
		}
		from.text = strings.Clone(from.text)
		b.steps[from] = to
	}
	return to, n
}

// content returns the content of a cell.
func (b *codebook) content(c code) string {
	switch r := c & runeMask; {
	case c&clusterFlag != 0:
		return b.clusters[r].content
	case r == 0:
		return ""
	case r < utf8.RuneSelf:
		return string([]byte{byte(r)}) // unlike a rune's, a byte's string is not allocated
	default:
		return string(rune(r)) //nolint:gosec // 21 bits
	}
}

// line returns the cells of r.
func (b *codebook) line(r *row) Line {
	l := make(Line, len(r.cells))
	for x, c := range r.cells {
		pen := &b.pens[c.pen()]
		l[x] = Cell{Content: b.content(c), Style: pen.Style, Link: pen.Link, Width: b.width(c)}
	}
	return l
}
