package uv

import (
	"bytes"
	"fmt"
	"image/color"
	"slices"
	"testing"
	"unicode"
	"unicode/utf8"

	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
)

// fuzzTerminal is a terminal as far as the renderer uses one: what the
// sequences it writes do to a screen.
type fuzzTerminal struct {
	*Buffer
	method       ansi.Method
	x, y         int
	pendingWrap  bool
	pen          Cell // a blank in the current style and link
	last         Cell // the last one printed, and its column
	lastX        int
	top, bottom  int // the scroll region, bottom not in it
	wrap, insert bool
	parser       *ansi.Parser
}

func newFuzzTerminal(w, h int, method ansi.Method) *fuzzTerminal {
	return &fuzzTerminal{
		Buffer: NewBuffer(w, h), method: method, pen: EmptyCell, bottom: h, wrap: true, parser: ansi.NewParser(),
	}
}

// erased is what an erase leaves: the background color alone.
func (t *fuzzTerminal) erased() *Cell {
	return &Cell{Content: " ", Width: 1, Style: Style{Bg: t.pen.Style.Bg}}
}

func (t *fuzzTerminal) region() Rectangle {
	return Rect(0, t.top, t.Width(), t.bottom-t.top)
}

func (t *fuzzTerminal) moveTo(x, y int) {
	t.x, t.y = clamp(x, 0, t.Width()-1), clamp(y, 0, t.Height()-1)
	t.pendingWrap = false
}

func (t *fuzzTerminal) lineFeed() {
	if t.y == t.bottom-1 {
		t.DeleteLineArea(t.top, 1, t.erased(), t.region())
	} else if t.y < t.Height()-1 {
		t.y++
	}
}

func (t *fuzzTerminal) print(c Cell) {
	if t.pendingWrap || t.x+c.Width > t.Width() && t.wrap {
		t.x, t.pendingWrap = 0, false
		t.lineFeed()
	}
	if t.insert {
		t.InsertCell(t.x, t.y, c.Width, t.erased())
	}
	t.SetCell(t.x, t.y, &c)
	t.last, t.lastX = c, t.x
	t.x += c.Width
	if t.x >= t.Width() {
		t.x, t.pendingWrap = t.Width()-1, t.wrap
	}
}

// write does what the terminal does with p, and fails on what it doesn't know.
func (t *fuzzTerminal) write(p []byte) error {
	var state byte
	for len(p) > 0 {
		seq, width, n, next := t.method.DecodeSequence(p, state, t.parser)
		state, p = next, p[n:]
		if width > 0 {
			c := t.pen
			c.Content, c.Width = string(seq), width
			t.print(c)
			continue
		}
		if r, _ := utf8.DecodeRune(seq); unicode.Is(unicode.Mn, r) { // measured alone, it joins the last cell
			t.last.Content += string(seq)
			t.SetCell(t.lastX, t.y, &t.last)
			continue
		}
		if ansi.HasOscPrefix(seq) {
			ReadLink(t.parser.Data(), &t.pen.Link)
			continue
		}

		w := t.Width()
		param, _ := t.parser.Param(0, 1)
		param = max(param, 1)
		switch string(seq) {
		case "\n":
			t.lineFeed()
			continue
		case "\r":
			t.moveTo(0, t.y)
			continue
		case "\b":
			t.moveTo(t.x-1, t.y)
			continue
		case "\t":
			t.moveTo(DefaultTabStops(w).Next(t.x), t.y)
			continue
		case ansi.ReverseIndex:
			if t.y == t.top {
				t.InsertLineArea(t.top, 1, t.erased(), t.region())
			} else {
				t.moveTo(t.x, t.y-1)
			}
			continue
		case ansi.SetModeAutoWrap, ansi.ResetModeAutoWrap:
			t.wrap = string(seq) == ansi.SetModeAutoWrap
			continue
		case ansi.SetModeInsertReplace, ansi.ResetModeInsertReplace:
			t.insert = string(seq) == ansi.SetModeInsertReplace
			continue
		}

		if !ansi.HasCsiPrefix(seq) {
			return fmt.Errorf("unknown sequence %q", seq)
		}
		line := t.Line(t.y)
		switch cmd := ansi.Cmd(t.parser.Command()); cmd {
		case 'm':
			ReadStyle(t.parser.Params(), &t.pen.Style)
		case 'A':
			t.moveTo(t.x, t.y-param)
		case 'B':
			t.moveTo(t.x, t.y+param)
		case 'C':
			t.moveTo(t.x+param, t.y)
		case 'D':
			t.moveTo(t.x-param, t.y)
		case 'G', '`':
			t.moveTo(param-1, t.y)
		case 'd':
			t.moveTo(t.x, param-1)
		case 'H':
			col, _ := t.parser.Param(1, 1)
			t.moveTo(col-1, param-1)
		case 'Z':
			for range param {
				t.moveTo(DefaultTabStops(w).Prev(t.x), t.y)
			}
		case 'b':
			for range param {
				t.print(t.last)
			}
		case 'X':
			line.fill(t.erased(), t.x, min(t.x+param, w))
		case '@':
			t.InsertCell(t.x, t.y, param, t.erased())
		case 'P':
			t.DeleteCell(t.x, t.y, param, t.erased())
		case 'L':
			t.InsertLineArea(t.y, param, t.erased(), t.region())
		case 'M':
			t.DeleteLineArea(t.y, param, t.erased(), t.region())
		case 'S':
			t.DeleteLineArea(t.top, param, t.erased(), t.region())
		case 'T':
			t.InsertLineArea(t.top, param, t.erased(), t.region())
		case 'r':
			bottom, _ := t.parser.Param(1, t.Height())
			t.top, t.bottom = param-1, bottom
			t.moveTo(0, 0)
		case 'K':
			if mode, _ := t.parser.Param(0, 0); mode == 1 {
				line.fill(t.erased(), 0, t.x+1)
			} else {
				line.fill(t.erased(), t.x, w)
			}
		case 'J':
			if mode, _ := t.parser.Param(0, 0); mode == 2 {
				t.Fill(t.erased())
			} else {
				line.fill(t.erased(), t.x, w)
				t.FillArea(t.erased(), Rect(0, t.y+1, w, t.Height()-t.y-1))
			}
		default:
			return fmt.Errorf("unknown sequence %q", seq)
		}
	}
	return nil
}

// visible returns c without the parts of its style that a blank does not show.
func visible(c *Cell) Cell {
	v := *c
	if v.Content == " " && v.Style.Underline == UnderlineNone && v.Style.Attrs&(AttrReverse|AttrStrikethrough|AttrConceal) == 0 {
		v.Style = Style{Bg: v.Style.Bg}
	}
	return v
}

func sameVisible(a, b *Cell) bool {
	va, vb := visible(a), visible(b)
	return va.Equal(&vb)
}

// fuzzInput reads choices from the bytes of the fuzzer, zeros when they end.
type fuzzInput []byte

func (in *fuzzInput) pick(n int) int {
	if len(*in) == 0 || n <= 0 {
		return 0
	}
	b := (*in)[0]
	*in = (*in)[1:]
	return int(b) % n
}

var (
	fuzzContents = []string{" ", " ", "a", "b", "~", "│", "é", "e\u0301", "世", "👩‍💻"}
	fuzzStyles   = []Style{
		{},
		{Fg: ansi.BasicColor(1)},
		{Fg: ansi.IndexedColor(1)},
		{Bg: ansi.IndexedColor(200)},
		{Fg: color.RGBA{255, 255, 255, 255}, Bg: color.RGBA{1, 2, 3, 255}, Attrs: AttrBold},
		{Fg: ansi.BasicColor(15), Attrs: AttrBold | AttrFaint},
		{Attrs: AttrReverse},
		{Underline: UnderlineCurly, UnderlineColor: ansi.IndexedColor(3)},
	}
	fuzzLinks = []Link{{}, {}, {}, {URL: "https://a"}, {URL: "https://b", Params: "id=1"}}
	fuzzTerms = []string{"xterm-256color", "tmux-256color", "linux", "screen", "alacritty", "dumb"}
)

// draw returns line with a run of one cell drawn into it.
func (in *fuzzInput) draw(line Line, method ansi.Method) Line {
	l := slices.Clone(line)
	contents := fuzzContents
	if method == ansi.WcWidth {
		contents = contents[:len(contents)-1] // it is several cells there
	}
	content := contents[in.pick(len(contents))]
	c := Cell{
		Content: content, Width: method.StringWidth(content),
		Style: fuzzStyles[in.pick(len(fuzzStyles))], Link: fuzzLinks[in.pick(len(fuzzLinks))],
	}
	x := in.pick(len(l))
	l.fill(&c, x, min(x+1+in.pick(len(l)), len(l)))
	return l
}

// FuzzTerminalRenderer renders frames that scroll, change and resize, and
// checks that the terminal then shows each one, in whichever way its rows came
// to the buffer. Inline, what was on the terminal above the frame must stay.
func FuzzTerminalRenderer(f *testing.F) {
	for seed := range byte(64) {
		data := make([]byte, 400)
		x := uint32(seed)*2654435761 + 1
		for i := range data {
			x ^= x << 13
			x ^= x >> 17
			x ^= x << 5
			data[i] = byte(x >> 8)
		}
		data[0] = seed
		f.Add(data)
	}
	f.Fuzz(func(t *testing.T, data []byte) {
		in := (*fuzzInput)(&data)
		fullscreen := in.pick(4) > 0
		term := fuzzTerms[in.pick(len(fuzzTerms))]
		method := ansi.Method(in.pick(2))
		w, h := 1+in.pick(40), 1+in.pick(12)

		above := 0 // the rows of the terminal over the frame, inline
		screen := newFuzzTerminal(w, h, method)
		var out bytes.Buffer
		r := NewTerminalRenderer(&out, []string{"TERM=" + term})
		r.SetColorProfile(colorprofile.TrueColor)
		r.SetGraphemeWidth(method == ansi.GraphemeWidth)
		r.SetScrollOptim(in.pick(4) > 0)
		r.SetBackspace(in.pick(2) > 0)
		if in.pick(2) > 0 {
			r.SetTabStops(w)
		}
		r.SetFullscreen(fullscreen)
		r.SetRelativeCursor(!fullscreen)
		if !fullscreen {
			above = in.pick(6)
			screen = newFuzzTerminal(w, 14, method)
			for y := range above {
				screen.SetCell(0, y, &Cell{Content: string(rune('0' + y)), Width: 1})
			}
			screen.y = above
		}
		r.Resize(w, screen.Height())

		buf := NewRenderBuffer(w, h)
		rows := make([]Line, h) // what the frame shows; a line in it is never written to
		for y := range rows {
			rows[y] = NewLine(w)
		}
		text := false              // whether this frame comes as text, over rows written in place in others
		past := slices.Clone(rows) // every line the frame showed
		put := func(y int, l Line) {
			rows[y] = l
			past = append(past, l)
			if text {
				return
			}
			if in.pick(2) > 0 {
				buf.ClearArea(Rect(0, y, w, 1))
				buf.TouchLine(0, y, w)
				copy(buf.Lines[y], l)
				return
			}
			for x := range l {
				if l[x].Width > 0 {
					buf.SetCell(x, y, &l[x])
				}
			}
		}

		buf.TouchLine(0, 0, w)
		for frame := 0; frame < 60 && len(data) > 0; frame++ {
			text = in.pick(2) > 0
			switch in.pick(12) {
			case 0, 1, 2, 3:
				for range 1 + in.pick(4) {
					y := in.pick(h)
					put(y, in.draw(rows[y], method))
				}
			case 4, 5: // rows move
				top := in.pick(h)
				bottom := top + 1 + in.pick(h-top)
				n := in.pick(2*(bottom-top)) - (bottom - top)
				was := slices.Clone(rows)
				for y := top; y < bottom; y++ {
					if from := y + n; from >= top && from < bottom {
						put(y, was[from])
					} else {
						put(y, in.draw(NewLine(w), method))
					}
				}
			case 6: // cells move
				y := in.pick(h)
				one := &Buffer{Lines: []Line{slices.Clone(rows[y])}}
				if x, n := in.pick(w), 1+in.pick(6); in.pick(2) > 0 {
					one.InsertCell(x, 0, n, nil)
				} else {
					one.DeleteCell(x, 0, n, nil)
				}
				put(y, one.Lines[0])
			case 7:
				for y := in.pick(h); y < h; y++ {
					put(y, NewLine(w))
				}
			case 8:
				r.Erase()
			case 10, 11: // lines come back
				for y := in.pick(h); y < h; y++ {
					if l := past[in.pick(256)*len(past)/256]; len(l) == w {
						put(y, l)
					}
				}
			case 9:
				h = 1 + in.pick(12)
				if fullscreen {
					w = 1 + in.pick(40)
					r.Resize(w, h)
					if screen.Bounds() != Rect(0, 0, w, h) { // what is left on a resized screen is not known
						screen = newFuzzTerminal(w, h, method)
						screen.Fill(&Cell{Content: "#", Width: 1})
					}
				}
				buf.Resize(w, h)
				rows = make([]Line, h)
				for y := range rows {
					put(y, in.draw(NewLine(w), method))
				}
			}

			if text {
				r.DrawString(ScreenBuffer{buf, method}, Lines(rows).Render())
			}

			was := screen.Clone()
			r.Render(buf)
			if err := r.Flush(); err != nil {
				t.Fatal(err)
			}
			if err := screen.write(out.Bytes()); err != nil {
				t.Fatalf("frame %d: %v", frame, err)
			}

			origin := 0
			if x, y := r.Position(); !fullscreen {
				if y < 0 { // nothing written yet
					continue
				}
				origin = screen.y - y
			} else if x >= 0 && (min(x, w-1) != screen.x || y != screen.y) {
				t.Fatalf("frame %d: the cursor is at %d,%d, not %d,%d, after %q", frame, screen.x, screen.y, x, y, out.Bytes())
			}
			for y, row := range rows {
				for x := range row {
					got, want := screen.CellAt(x, origin+y), &row[x]
					if got == nil { // inline, a blank row the terminal did not scroll for
						got = &EmptyCell
					}
					if !sameVisible(got, want) {
						t.Fatalf("frame %d (%s, %dx%d, fullscreen %v): cell %d,%d shows %+v, not %+v, after %q",
							frame, term, w, h, fullscreen, x, y, got, want, out.Bytes())
					}
					if fullscreen && !sameVisible(was.CellAt(x, y), screen.CellAt(x, y)) && !r.Painted(Rect(x, y, 1, 1)) {
						t.Fatalf("frame %d: cell %d,%d changed and is not painted, after %q", frame, x, y, out.Bytes())
					}
				}
			}
			for y := range origin {
				if got, want := screen.CellAt(0, y).Content, string(rune('0'+above-origin+y)); got != want {
					t.Fatalf("frame %d: row %d over the frame shows %q, not %q, after %q", frame, y, got, want, out.Bytes())
				}
			}
			out.Reset()
		}
	})
}
