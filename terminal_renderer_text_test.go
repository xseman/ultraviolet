package uv

import (
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/x/ansi"
)

// TestReadText checks which lines are read on their own, and what they leave in
// use for the next one, under either width method.
func TestReadText(t *testing.T) {
	for _, c := range []struct {
		line string
		ok   bool
		open Cell
	}{
		{"plain \x1b[1mbold\x1b[m tail", true, Cell{}},
		{"\x1b[38;2;1;2;3m│\x1b[m 世界", true, Cell{}},
		{"", true, Cell{}},
		{"x\x1b]8;;https://x.y\x1b\\link\x1b]8;;\x1b\\y", true, Cell{}},
		{"x\x1b]0;title\x07", true, Cell{}},
		{"e\u0301", true, Cell{}}, // a mark after its base
		{"x\r", true, Cell{}},     // a line that ended in "\r\n"
		{"\x1b[1mbold", true, Cell{Style: Style{Attrs: AttrBold}}},
		{"x\x1b]8;;https://x.y\x07link", true, Cell{Link: Link{URL: "https://x.y"}}},
		{"x\x1b]8;id=1;\x07y", true, Cell{Link: Link{Params: "id=1"}}},
		{"x\x1b[0\x1b[7m", true, Cell{Style: Style{Attrs: AttrReverse}}}, // a sequence cut short by the next
		{"x\x1b]8;;", false, Cell{}},                                     // a link left unterminated
		{"x\x1b[1", false, Cell{}},                                       // a sequence left open
		{"x\x1b_Gx\x1b\\", false, Cell{}},                                // a sequence waiting for a cell
		{"\u0301x\x1b[m", false, Cell{}},                                 // a mark for the line above
		{"\x1b[m\u0301x", false, Cell{}},                                 // the same, after a sequence
		{"\t\u0301x", false, Cell{}},                                     // the same, after a control
		{"x\xe4\xb8", false, Cell{}},                                     // a cut-off rune
		{"x\ry", false, Cell{}},                                          // it writes over its start
	} {
		for _, m := range []ansi.Method{ansi.WcWidth, ansi.GraphemeWidth} {
			s := NewTerminalRenderer(io.Discard, nil)
			s.textMethod = m
			r := s.newRow(20)

			ok := s.readText(r, source{text: c.line})
			if ok != c.ok {
				t.Errorf("method %d, %q: read on its own is %v, want %v", m, c.line, ok, c.ok)
			}
			if style, link := s.book.style(r.open), s.book.link(r.open); ok && (style != c.open.Style || link != c.open.Link) {
				t.Errorf("method %d, %q leaves %+v, %+v in use, want %+v", m, c.line, style, link, c.open)
			}
		}
	}
}

// textFragments are pieces of styled strings: harmless ones, and ones that a
// line read on its own would get wrong.
var textFragments = [2][]string{
	{
		"plain", "x", " ", "e\u0301", "1\ufe0f\u20e3", "世界", "😀", "\u00a0", "──", "│", "ž", "👨\u200d👩\u200d👧", "🇸🇰🇸", "각",
		"\x1b[1mbold\x1b[m", "\x1b[38;5;196mred\x1b[0m", "\x1b[48;2;10;20;30m bg \x1b[m",
		"\x1b[1;4mboth\x1b[22;24m", "\x1b[1m\x1b[m", "\x1b[0;38;2;1;2;3;1mx\x1b[;m", "\x1b[58;5;9;4:3mx\x1b[59;24m",
		"\x1b]8;;https://x.y\x07link\x1b]8;;\x07",
		"\x1b]8;;https://x.y/Ü\x1b\\link\x1b]8;;\x1b\\", // Ü ends in 0x9c, the 8-bit ST
		"\x1b[?25h", "\x1b7", "\x1b]0;title\x07", "\x1b]0;title\x1b\\", "\t",
	},
	{
		"\x1b[7m", "\x1b]8;;https://x.y\x07", "\x1b]8;id=1;\x07", "\r", "\x1b[2K more",
		"\x1b_Gx\x1b\\", "\x1bP1$r\x1b\\", "\x1b[1", "\x1b]0;title", "\x1b",
		"\xe4\xb8", "\x9d", "\u0301", "\u200d", "\ufe0f", "\u0600", "\u1100",
		"\u009b", "\u009d", "\u0090", "\u009f", "\x1b[38;2;1;2m", "\x1b[48:2::1:2:3m", "\x1b[38;5m", "\x1b[>4m", "\x1b[4 m",
	},
}

// checkDrawn fails unless buf holds in the given rows what
// [StyledString.Draw] draws for str.
func checkDrawn(t *testing.T, buf ScreenBuffer, str string, rows ...int) {
	t.Helper()
	want := NewScreenBuffer(buf.Width(), buf.Height())
	want.Method = buf.Method
	NewStyledString(str).Draw(want, want.Bounds())
	for _, y := range rows {
		if got := buf.Line(y); !slices.EqualFunc(got, want.Line(y), func(a, b Cell) bool { return a.Equal(&b) }) {
			t.Fatalf("method %d, width %d: row %d of %q is\n%q, want\n%q", buf.Method, buf.Width(), y, str, got.Render(), want.Line(y).Render())
		}
	}
}

// FuzzDrawString holds DrawString to [StyledString.Draw], cell for cell, for
// two strings one after the other.
func FuzzDrawString(f *testing.F) {
	rng := rand.New(rand.NewPCG(1, 2))
	pool := slices.Concat([]string{"\n", "\r\n"}, textFragments[0], textFragments[1])
	for range 200 {
		var strs [2]strings.Builder
		for i := range strs {
			for range rng.IntN(12) {
				strs[i].WriteString(pool[rng.IntN(len(pool))])
			}
		}
		f.Add(strs[0].String(), strs[1].String(), uint8(rng.IntN(256)), rng.IntN(2) > 0)
	}

	f.Fuzz(func(t *testing.T, first, second string, size uint8, graphemes bool) {
		buf := NewScreenBuffer(int(size%32), int(size/32))
		if graphemes {
			buf.Method = ansi.GraphemeWidth
		}
		s := NewTerminalRenderer(io.Discard, nil)
		for _, str := range []string{first, second} {
			s.DrawString(buf, str)
			checkDrawn(t, buf, str, 0, 2, 3, 5) // the others stay without cells
		}
	})
}

// TestDrawString holds DrawString to [StyledString.Draw]: the same cells for a
// string drawn after others that had some of its rows in other places, over
// cells written in between, another size, method or buffer, and with the pens
// numbered anew. The rows are random runs of fragments, most of them harmless.
func TestDrawString(t *testing.T) {
	harmless, harmful := textFragments[0], textFragments[1]
	rng := rand.New(rand.NewPCG(1, 2))
	s := NewTerminalRenderer(io.Discard, nil)
	bufs := []ScreenBuffer{NewScreenBuffer(12, 5), NewScreenBuffer(12, 5)}
	lines := make([]string, 6)
	apart, runs := 0, 40000
	for range runs {
		buf := &bufs[min(rng.IntN(8), 1)]
		switch rng.IntN(100) {
		case 0, 1, 2, 3, 4:
			buf.Resize(rng.IntN(20), rng.IntN(7))
		case 5, 6, 7, 8, 9:
			buf.Method = ansi.Method(rng.IntN(2))
		case 10: // Render trims the codebook
			for i := range max(maxPens, 2*s.booked) {
				s.book.pen(&Style{}, &Link{URL: string(rune('a' + i))})
			}
		case 11, 12, 13, 14, 15:
			buf.SetCell(rng.IntN(12), rng.IntN(5), &Cell{Content: "#", Width: 1})
		}
		for range rng.IntN(4) {
			var row strings.Builder
			for range rng.IntN(6) {
				from := harmless
				if rng.IntN(40) == 0 {
					from = harmful
				}
				row.WriteString(from[rng.IntN(len(from))])
			}
			lines[rng.IntN(len(lines))] = row.String()
		}
		rng.Shuffle(len(lines), func(i, j int) { lines[i], lines[j] = lines[j], lines[i] })
		str := strings.Join(lines[:rng.IntN(len(lines)+1)], "\n")

		s.DrawString(*buf, str)
		if h := buf.Height(); h > 0 && !slices.Contains(buf.rows[:h], nil) {
			apart++
		}
		if rng.IntN(2) > 0 {
			s.Render(buf.RenderBuffer)
			s.buf.Reset()
		}

		checkDrawn(t, *buf, str, rng.IntN(7)) // one row, to leave the others without cells
	}
	// The harmful fragments must not crowd out what is being checked.
	if apart < runs/4 {
		t.Fatalf("only %d of %d strings had their rows read apart", apart, runs)
	}
}
