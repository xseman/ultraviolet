package uv

import (
	"bytes"
	"fmt"
	"image/color"
	"io"
	"math/rand/v2"
	"slices"
	"strings"
	"testing"

	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
)

// Whatever writes to a buffer does to rows drawn from a string what it does to
// their cells.
func TestRenderBufferWritesToDrawnRows(t *testing.T) {
	x := &Cell{Content: "x", Width: 1}
	for name, write := range map[string]func(b *RenderBuffer){
		"SetCell":        func(b *RenderBuffer) { b.SetCell(1, 1, x) },
		"Fill":           func(b *RenderBuffer) { b.Fill(x) },
		"FillArea":       func(b *RenderBuffer) { b.FillArea(x, Rect(1, 0, 2, 3)) },
		"Clear":          func(b *RenderBuffer) { b.Clear() },
		"ClearArea":      func(b *RenderBuffer) { b.ClearArea(Rect(1, 1, 1, 1)) },
		"InsertLine":     func(b *RenderBuffer) { b.InsertLine(0, 1, x) },
		"DeleteLine":     func(b *RenderBuffer) { b.DeleteLine(0, 1, x) },
		"InsertLineArea": func(b *RenderBuffer) { b.InsertLineArea(0, 1, x, Rect(1, 0, 2, 3)) },
		"DeleteLineArea": func(b *RenderBuffer) { b.DeleteLineArea(0, 1, x, Rect(1, 0, 2, 3)) },
		"InsertCell":     func(b *RenderBuffer) { b.InsertCell(1, 1, 1, x) },
		"DeleteCell":     func(b *RenderBuffer) { b.DeleteCell(1, 1, 1, x) },
		"narrower":       func(b *RenderBuffer) { b.Resize(3, 3) }, // through a wide cell
		"wider":          func(b *RenderBuffer) { b.Resize(6, 3) },
		"there and back": func(b *RenderBuffer) { b.Resize(3, 2); b.Resize(4, 3) },
	} {
		t.Run(name, func(t *testing.T) {
			const str = "a世b\nefgh\n世世"
			drawn, cells := NewScreenBuffer(4, 3), NewScreenBuffer(4, 3)
			r := NewTerminalRenderer(io.Discard, nil)
			r.DrawString(drawn, str)
			NewStyledString(str).Draw(cells, cells.Bounds())

			for _, b := range []ScreenBuffer{drawn, cells} {
				write(b.RenderBuffer)
				b.SetCell(1, 1, x) // a row that was moved, too
			}
			r.Render(drawn.RenderBuffer)
			if got, want := screenCells(r).Render(), cells.Render(); got != want {
				t.Errorf("the screen is\n%q\nwant\n%q", got, want)
			}

			if drawn.Bounds() != cells.Bounds() {
				t.Fatalf("the size is %v, want %v", drawn.Bounds(), cells.Bounds())
			}
			for y := range cells.Height() {
				if got, want := drawn.Line(y), cells.Line(y); !slices.Equal(got, want) {
					t.Errorf("row %d is %q, want %q", y, got.Render(), want.Render())
				}
			}
		})
	}
}

// TestPenSequences holds what pens read and write themselves to ReadStyle and
// to the diff of their styles, over random sequences one after another.
func TestPenSequences(t *testing.T) {
	params := strings.Fields(`0 1 2 3 4 5 6 7 8 9 21 22 23 24 25 27 28 29 30 37 38 39 40 47 48 49 58 59 90 97 100 107 108
		255 256 300 99999999999 38;5;3 38;5;250 48;5;0 48;5;16 38;2;1;20;255 48;2;0;0;0 38;2;1;20 48;5 38;5; 38;2;256;1;2
		4:3 4:0 38:5:9 48:2:1:2:3 48:2::1:2:3 58;2;4;5;6 58:5:1 38;3;1;2;3 38;1 38;6;1;2;3;4 48;2;255;255;255 38;5;231`)
	params = append(params, "", "")
	rng := rand.New(rand.NewPCG(1, 2))
	s := NewTerminalRenderer(io.Discard, nil)
	b := &s.book
	parsed, written := 0, 0
	var id uint32
	for range 100000 {
		seq := "\x1b["
		for i := range rng.IntN(rng.IntN(20) + 1) {
			if i > 0 {
				seq += ";"
			}
			seq += params[rng.IntN(len(params))]
		}
		seq += "m"

		want := b.style(id)
		p := ansi.GetParser()
		ansi.DecodeSequence(seq, 0, p)
		ReadStyle(p.Params(), &want)
		ansi.PutParser(p)

		next, n := s.step(seq+"1m", id)
		if got := b.style(next); n != len(seq) || got != want {
			t.Fatalf("%q after %+v gives %+v, %d, want %+v", seq, b.style(id), got, n, want)
		}
		if p := b.pens[id]; p.readSGR(seq) > 0 {
			parsed++
		}

		if next != id {
			was := b.style(id)
			if got := b.appendStep([]byte("x"), &b.pens[id], &b.pens[next]); got != nil {
				written++
				if exp := want.AppendDiff([]byte("x"), &was); !bytes.Equal(got, exp) {
					t.Fatalf("from %+v to %+v is %q, want %q", was, want, got, exp)
				}
			}
		}
		id = next
	}
	if parsed < 20000 || written < 20000 {
		t.Fatalf("only %d sequences read and %d written", parsed, written)
	}
}

// Every frame below has colors, links and clusters never seen before. The
// codebook lets go of the old ones, and the terminal still shows the frame.
func TestRendererTrimsCodebook(t *testing.T) {
	const w, h = 40, 10
	var out bytes.Buffer
	r := NewTerminalRenderer(&out, []string{"TERM=xterm-256color"})
	r.SetColorProfile(colorprofile.TrueColor)
	r.SetGraphemeWidth(true)
	r.SetFullscreen(true)
	r.Resize(w, h)
	buf := NewRenderBuffer(w, h)
	screen := newFuzzTerminal(w, h, ansi.GraphemeWidth)

	for frame := range 100 {
		for i := range w * h / 2 { // the lower half stays from frame to frame
			n := uint8(i)
			c := Cell{Content: fmt.Sprintf("e%c", 0x300+(frame*7+i)%0x50), Width: 1}
			c.Style.Fg = color.RGBA{R: n, G: uint8(frame), B: uint8(i >> 8), A: 255}
			if i%50 == 0 {
				c.Link.URL = fmt.Sprintf("https://%d/%d", frame, i)
			}
			if frame == 0 {
				buf.SetCell(i%w, h/2+i/w, &c)
			}
			buf.SetCell(i%w, i/w, &c)
		}
		for y := range h {
			buf.TouchLine(0, y, w)
		}
		r.Render(buf)
		if err := r.Flush(); err != nil {
			t.Fatal(err)
		}
		if err := screen.write(out.Bytes()); err != nil {
			t.Fatal(err)
		}
		out.Reset()

		if frame > 0 && r.Painted(Rect(0, h/2, w, h/2)) {
			t.Fatalf("frame %d: the half that did not change was written again", frame)
		}
		for y := range h {
			for x := range w {
				if got, want := screen.CellAt(x, y), buf.CellAt(x, y); !sameVisible(got, want) {
					t.Fatalf("frame %d: cell %d,%d shows %+v, not %+v", frame, x, y, got, want)
				}
			}
		}
	}
	if n := len(r.book.pens); n > maxPens+w*h {
		t.Errorf("the codebook holds %d pens", n)
	}
}

// scrollFrames returns frames of a 200x50 listing in several colors that moves
// up by three rows a frame.
func scrollFrames(n int) []string {
	frames := make([]string, n)
	var b strings.Builder
	for k := range n {
		b.Reset()
		for y := range 50 {
			i := (3*k + y) % (3 * n)
			fmt.Fprintf(&b, "\x1b[38;5;244m%4d │\x1b[m \x1b[38;2;200;120;%dmfunc\x1b[m \x1b[1mstep%d\x1b[m(ctx, %q)%s\n",
				i, i%256, i*i, strings.Repeat("ab", i%40), strings.Repeat(" ", 200))
		}
		frames[k] = b.String()
	}
	return frames
}

// The frames of two programs drawn as whole strings, against the rows that
// changed being drawn into the buffer each time.
func BenchmarkRenderStrings(b *testing.B) {
	const w, h = 200, 50
	for name, frames := range map[string][]string{"typing": typingFrames(64), "scroll": scrollFrames(64)} {
		rows := make([][]string, len(frames))
		for i, frame := range frames {
			rows[i] = strings.Split(frame, "\n")[:h]
		}

		for _, mode := range []string{"string", "rows"} {
			b.Run(name+"/"+mode, func(b *testing.B) {
				r := NewTerminalRenderer(io.Discard, []string{"TERM=xterm-256color"})
				r.SetFullscreen(true)
				r.SetScrollOptim(true)
				r.Resize(w, h)
				buf := NewScreenBuffer(w, h)
				was := make([]string, h)
				b.ReportAllocs()
				for i := 0; b.Loop(); i++ {
					if mode == "string" {
						r.DrawString(buf, frames[i%len(frames)])
					} else {
						for y, row := range rows[i%len(rows)] {
							if row != was[y] {
								was[y] = row
								NewStyledString(row).Draw(buf, Rect(0, y, w, 1))
							}
						}
					}
					r.Render(buf.RenderBuffer)
					if err := r.Flush(); err != nil {
						b.Fatal(err)
					}
				}
			})
		}
	}
}
