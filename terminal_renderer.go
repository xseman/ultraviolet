package uv

import (
	"bytes"
	"errors"
	"io"
	"math"
	"slices"
	"strconv"
	"strings"
	"unicode/utf8"

	"github.com/charmbracelet/colorprofile"
	"github.com/charmbracelet/x/ansi"
)

// ErrInvalidDimensions is returned when the dimensions of a window are invalid
// for the operation.
var ErrInvalidDimensions = errors.New("invalid dimensions")

// capabilities represents a mask of supported ANSI escape sequences.
type capabilities uint

const (
	// Vertical Position Absolute [ansi.VPA].
	capVPA capabilities = 1 << iota
	// Horizontal Position Absolute [ansi.HPA].
	capHPA
	// Cursor Horizontal Absolute [ansi.CHA].
	capCHA
	// Cursor Horizontal Tab [ansi.CHT].
	capCHT
	// Cursor Backward Tab [ansi.CBT].
	capCBT
	// Repeat Previous Character [ansi.REP].
	capREP
	// Erase Character [ansi.ECH].
	capECH
	// Insert Character [ansi.ICH].
	capICH
	// Scroll Down [ansi.SD].
	capSD
	// Scroll Up [ansi.SU].
	capSU
	// These capabilities depend on the tty termios settings and are not
	// enabled by default.
	// Tabulation [ansi.HT].
	capHT
	// Backspace [ansi.BS].
	capBS

	noCaps  capabilities = 0
	allCaps              = capVPA | capHPA | capCHA | capCHT | capCBT | capREP | capECH | capICH | capSD | capSU
)

// Set sets the given capabilities.
func (v *capabilities) Set(c capabilities) {
	*v |= c
}

// Reset resets the given capabilities.
func (v *capabilities) Reset(c capabilities) {
	*v &^= c
}

// Contains returns whether the capabilities contains the given capability.
func (v capabilities) Contains(c capabilities) bool {
	return v&c == c
}

// cursor represents a terminal cursor.
type cursor struct {
	pen uint32 // what it draws with, see [codebook]
	Position
}

// LineData represents the metadata for a line.
type LineData struct {
	// First and last changed cell indices.
	FirstCell, LastCell int
	// Old index used for scrolling
	oldIndex int //nolint:unused
}

// touched returns whether the application drew into the line since the last
// render. resetTouched leaves a {-1, -1} record rather than nil, so both mean
// unchanged.
func (ld *LineData) touched() bool {
	return ld != nil && (ld.FirstCell != -1 || ld.LastCell != -1)
}

// tFlag is a bitmask of terminal flags.
type tFlag uint

// Terminal writer flags.
const (
	tRelativeCursor tFlag = 1 << iota
	tFullscreen
	tMapNewline
	tScrollOptim
	// tGraphemeWidth indicates the terminal measures cell width using Unicode
	// grapheme clustering (DEC mode 2027 / Unicode core).
	tGraphemeWidth
)

// Set sets the given flags.
func (v *tFlag) Set(c tFlag) {
	*v |= c
}

// Reset resets the given flags.
func (v *tFlag) Reset(c tFlag) {
	*v &^= c
}

// Contains returns whether the terminal flags contains the given flags.
func (v tFlag) Contains(c tFlag) bool {
	return v&c == c
}

// TerminalRenderer is a terminal screen render and lazy writer that buffers
// the output until it is flushed. It handles rendering a screen from a
// [Buffer] to the terminal with the minimal necessary escape sequences to
// transition the terminal to the new buffer state. It uses various escape
// sequence optimizations to reduce the number of bytes sent to the terminal.
// It's designed to be lazy and only flush the output when necessary by calling
// the [TerminalRenderer.Flush] method.
//
// The renderer handles the terminal's alternate screen and cursor visibility
// via the [TerminalRenderer.EnterAltScreen], [TerminalRenderer.ExitAltScreen],
// [TerminalRenderer.ShowCursor] and [TerminalRenderer.HideCursor] methods.
// Using these methods will queue the appropriate escape sequences to enter or
// exit the alternate screen and show or hide the cursor respectively to be
// flushed to the terminal.
//
// Use the [io.Writer] and [io.StringWriter] interfaces to queue custom
// commands the renderer.
//
// The renderer is not thread-safe, the caller must protect the renderer when
// using it from multiple goroutines.
type TerminalRenderer struct {
	w            io.Writer
	buf          *bytes.Buffer // buffer for writing to the screen
	tabs         *TabStops
	moveBufs     [2][]byte    // the shortest cursor movement so far and the one tried
	hashtab      []hashmap    // the hashmap table
	oldnum       []int        // old indices from previous hash
	cur, saved   cursor       // the current and saved cursors
	flags        tFlag        // terminal writer flags.
	method       ansi.Method  // the width method used to measure cell width
	term         string       // the terminal type
	clear        bool         // whether to force clear the screen
	caps         capabilities // terminal control sequence capabilities
	atPhantom    bool         // whether the cursor is out of bounds and at a phantom cell
	noWrapLine   bool         // whether autowrap is off for the line currently being repainted
	driftRows    []bool       // rows holding a cell the terminal may measure differently
	termW, termH int          // the size [TerminalRenderer.Resize] was last told
	termResized  bool         // whether the terminal changed size since the last render
	damaged      []bool       // rows this render disturbed itself, see [TerminalRenderer.damage]
	painted      [][]span     // the cells of each row this render changed, see [TerminalRenderer.Painted]
	logger       Logger       // The logger used for debugging.

	// screen is the model of the screen, a row for each of its lines, width
	// columns wide.
	screen []*row
	width  int

	// frame is the rows of frameOf, the buffer rendered last, as that render
	// read them. A row of it the application did not touch since is not read
	// again.
	frame   []*row
	frameOf *RenderBuffer

	book   codebook
	booked int                // how much book held when it was last trimmed
	rows   []*row             // every row there is
	free   []*row             // the rows nothing uses
	blank  *row               // the last row of blanks asked for
	steps  map[uint64]penStep // how to get from one pen to another, see [TerminalRenderer.updatePen]
	erased []code             // what [TerminalRenderer.transformLine] left of a row it erased the start of

	// texts is the rows of the last strings [TerminalRenderer.DrawString] drew,
	// all measured with textMethod and textWidth columns wide, and runes what
	// that method says about the runes met last, by a hash. strings is how many
	// strings there were, and drawn the buffer the last one went into.
	texts      map[source]*row
	textMethod ansi.Method
	textWidth  int
	runes      [256]runeInfo
	strings    int
	drawn      *RenderBuffer

	// profile is the color profile to use when downsampling colors. This is
	// used to determine the appropriate color the terminal can display.
	profile colorprofile.Profile
}

// NewTerminalRenderer returns a new [TerminalRenderer] that uses the given
// writer, terminal type, and initializes the width of the terminal. The
// terminal type is used to determine the capabilities of the terminal and
// should be set to the value of the TERM environment variable.
//
// The renderer will try to detect the color profile from the output and the
// given environment variables. Use [TerminalRenderer.SetColorProfile] method
// to set a specific color profile for downsampling.
//
// See [TerminalRenderer] for more information on how to use the renderer.
func NewTerminalRenderer(w io.Writer, env []string) (s *TerminalRenderer) {
	s = new(TerminalRenderer)
	s.w = w
	s.profile = colorprofile.Detect(w, env)
	s.buf = new(bytes.Buffer)
	s.term = Environ(env).Getenv("TERM")
	s.caps = xtermCaps(s.term)
	s.cur = cursor{Position: Pos(-1, -1)} // start at -1 to force a move
	s.saved = s.cur
	s.book = newCodebook()
	s.texts = make(map[source]*row)
	s.steps = make(map[uint64]penStep)
	return
}

// SetLogger sets the logger to use for debugging. If nil, no logging will be
// performed.
func (s *TerminalRenderer) SetLogger(logger Logger) {
	s.logger = logger
}

// SetColorProfile sets the color profile to use for downsampling colors. This
// is used to determine the appropriate color the terminal can display.
func (s *TerminalRenderer) SetColorProfile(profile colorprofile.Profile) {
	s.profile = profile
	clear(s.steps)
}

// SetScrollOptim sets whether to use hard scroll optimizations.
func (s *TerminalRenderer) SetScrollOptim(v bool) {
	if v {
		s.flags.Set(tScrollOptim)
	} else {
		s.flags.Reset(tScrollOptim)
	}
}

// SetMapNewline sets whether the terminal is currently mapping newlines to
// CRLF or carriage return and line feed. This is used to correctly determine
// how to move the cursor when writing to the screen.
func (s *TerminalRenderer) SetMapNewline(v bool) {
	if v {
		s.flags.Set(tMapNewline)
	} else {
		s.flags.Reset(tMapNewline)
	}
}

// SetWidthMethod sets the width method the renderer uses to measure the
// display width of strings. This should match the width method configured on
// the screen so that the renderer doesn't disagree with the cell widths it is
// asked to draw.
func (s *TerminalRenderer) SetWidthMethod(method ansi.Method) {
	s.method = method
}

// SetGraphemeWidth sets whether the terminal measures cell width using Unicode
// grapheme clustering (DEC mode 2027 / Unicode core). When enabled, the
// renderer measures string width using [ansi.GraphemeWidth]; otherwise it
// falls back to [ansi.WcWidth].
func (s *TerminalRenderer) SetGraphemeWidth(v bool) {
	if v {
		s.flags.Set(tGraphemeWidth)
		s.method = ansi.GraphemeWidth
	} else {
		s.flags.Reset(tGraphemeWidth)
		s.method = ansi.WcWidth
	}
}

// SetBackspace sets whether to use backspace as a movement optimization.
func (s *TerminalRenderer) SetBackspace(v bool) {
	if v {
		s.caps.Set(capBS)
	} else {
		s.caps.Reset(capBS)
	}
}

// SetTabStops sets the tab stops for the terminal and enables hard tabs
// movement optimizations. Use -1 to disable hard tabs. This option is ignored
// when the terminal type is "linux" as it does not support hard tabs.
func (s *TerminalRenderer) SetTabStops(width int) {
	if width < 0 || strings.HasPrefix(s.term, "linux") {
		// Linux terminal does not support hard tabs.
		s.caps.Reset(capHT)
	} else {
		s.caps.Set(capHT)
		s.tabs = DefaultTabStops(width)
	}
}

// SetFullscreen sets whether whole screen is being used. This is usually
// paired with the alternate screen mode, and used to control cursor movements
// and optimizations when the terminal is occupying the whole screen.
func (s *TerminalRenderer) SetFullscreen(v bool) {
	if v {
		s.flags.Set(tFullscreen)
	} else {
		s.flags.Reset(tFullscreen)
	}
}

// Fullscreen returns whether whole screen is being used. This is usually
// paired with the alternate screen mode, and used to control cursor movements
// and optimizations when the terminal is occupying the whole screen.
func (s *TerminalRenderer) Fullscreen() bool {
	return s.flags.Contains(tFullscreen)
}

// SetRelativeCursor sets whether to use relative cursor movements.
func (s *TerminalRenderer) SetRelativeCursor(v bool) {
	if v {
		s.flags.Set(tRelativeCursor)
	} else {
		s.flags.Reset(tRelativeCursor)
	}
}

// SaveCursor saves the current cursor position and styles. This can be used
// when a program enters the alternate screen buffer mode using DECSET 1049
// [ansi.ModeAltScreenSaveCursor] and wants to restore the cursor position and
// styles later.
func (s *TerminalRenderer) SaveCursor() {
	s.saved = s.cur
}

// RestoreCursor restores the saved cursor position and styles. This can be
// used when a program exits the alternate screen buffer mode using DECRST 1049
// [ansi.ModeAltScreenSaveCursor] and wants to restore the cursor position and
// styles saved earlier.
func (s *TerminalRenderer) RestoreCursor() {
	s.cur = s.saved
}

// EnterAltScreen is a helper that queues the [ansi.ModeAltScreenSaveCursor]
// escape sequence to enter the alternate screen buffer and save cursor mode.
//
// It saves the current cursor properties, enables
// [TerminalRenderer.SetFullscreen] flag, and disables
// [TerminalRenderer.SetRelativeCursor] flag. On the next call to
// [TerminalRenderer.Render], it will move the cursor home and clear the screen
// to prepare for rendering the new buffer.
//
// Note: you might want to reapply the cursor visibility state after calling
// this method, as some terminals reset the cursor visibility when switching to
// the alternate screen.
func (s *TerminalRenderer) EnterAltScreen() {
	s.SaveCursor()
	s.buf.WriteString(ansi.SetModeAltScreenSaveCursor)
	s.SetFullscreen(true)
	s.SetRelativeCursor(false)
	s.Erase()
}

// ExitAltScreen is a helper that queues the [ansi.ModeAltScreenSaveCursor]
// escape sequence to exit the alternate screen buffer and restore cursor mode.
//
// It restores the saved cursor properties, disables
// [TerminalRenderer.SetFullscreen] flag, and enables
// [TerminalRenderer.SetRelativeCursor] flag. On the next call to
// [TerminalRenderer.Render], it will move the cursor to the first line and
// clear everything below the cursor to prepare for rendering the new buffer.
//
// Note: you might want to reapply the cursor visibility state after calling
// this method, as some terminals reset the cursor visibility when switching to
// the alternate screen.
func (s *TerminalRenderer) ExitAltScreen() {
	s.Erase()
	s.SetRelativeCursor(true)
	s.SetFullscreen(false)
	s.buf.WriteString(ansi.ResetModeAltScreenSaveCursor)
	s.RestoreCursor()
}

// PrependString adds the lines of the given string to the top of the terminal
// screen. The lines prepended are not managed by the renderer and will not be
// cleared or updated by the renderer.
//
// Using this when the terminal is using the alternate screen or when occupying
// the whole screen may not produce any visible effects. This is because
// once the terminal writes the prepended lines, they will get overwritten
// by the next frame.
func (s *TerminalRenderer) PrependString(newbuf *RenderBuffer, str string) {
	if len(str) == 0 {
		return
	}

	// TODO: Use scrolling region if available.
	// TODO: Use [Screen.Write] [io.Writer] interface.

	// We need to scroll the screen up by the number of lines in the queue.
	// We can't use [ansi.SU] because we want the cursor to move down until
	// it reaches the bottom of the screen.
	w, h := newbuf.Width(), newbuf.Height()
	s.move(newbuf, 0, h-1)
	lines := strings.Split(str, "\n")
	offset := 0
	for _, line := range lines {
		lineWidth := s.method.StringWidth(line)
		if w > 0 && lineWidth > w {
			offset += (lineWidth / w)
		}
		if lineWidth == 0 || lineWidth%w != 0 {
			offset++
		}
	}

	s.buf.WriteString(strings.Repeat("\n", offset))
	s.cur.Y += offset
	// XXX: Now go to the top of the screen, insert new lines, and write
	// the queued strings. It is important to use [Screen.moveCursor]
	// instead of [Screen.move] because we don't want to perform any checks
	// on the cursor position.
	s.moveCursor(newbuf, 0, 0, false)
	s.buf.WriteString(ansi.InsertLine(offset))
	for _, line := range lines {
		s.buf.WriteString(line)
		s.buf.WriteString("\r\n")
	}
}

// moveCursor moves the cursor to the specified position.
//
// It is safe to call this function with a nil [Buffer], in that case, it won't
// be using any optimizations that depend on the buffer.
func (s *TerminalRenderer) moveCursor(newbuf *RenderBuffer, x, y int, overwrite bool) {
	if !s.flags.Contains(tFullscreen) && s.flags.Contains(tRelativeCursor) &&
		s.cur.X == -1 && s.cur.Y == -1 {
		// First cursor movement in inline mode, move the cursor to the first
		// column before moving to the target position.
		_ = s.buf.WriteByte('\r')
		s.cur.X, s.cur.Y = 0, 0
	}
	seq, from := s.shortestMove(newbuf, x, y, overwrite)
	_, _ = s.buf.Write(seq)
	if from >= 0 {
		s.paint(y, from, x)
	}
	s.cur.X, s.cur.Y = x, y
}

// move moves the cursor to the specified position in the buffer.
//
// It is safe to call this function with a nil [Buffer], in that case, it won't
// be using any optimizations that depend on the buffer.
func (s *TerminalRenderer) move(newbuf *RenderBuffer, x, y int) {
	// XXX: Make sure we use the max height and width of the buffer in case
	// we're in the middle of a resize operation.
	width, height := s.width, len(s.screen)
	if newbuf != nil {
		width = max(newbuf.Width(), width)
		height = max(newbuf.Height(), height)
	}

	if width > 0 && x >= width {
		// Handle autowrap
		y += (x / width)
		x %= width
	}

	// XXX: Disable styles if there's any
	// Some move operations such as [ansi.LF] can apply styles to the new
	// cursor position, thus, we need to reset the styles before moving the
	// cursor.
	if y != s.cur.Y {
		s.updatePen(0)
	}

	// Reset wrap around (phantom cursor) state
	if s.atPhantom {
		s.cur.X = 0
		_ = s.buf.WriteByte('\r')
		s.atPhantom = false // reset phantom cell state
	}

	// TODO: Investigate if we need to handle this case and/or if we need the
	// following code.
	//
	// if width > 0 && s.cur.X >= width {
	// 	l := (s.cur.X + 1) / width
	//
	// 	s.cur.Y += l
	// 	if height > 0 && s.cur.Y >= height {
	// 		l -= s.cur.Y - height - 1
	// 	}
	//
	// 	if l > 0 {
	// 		s.cur.X = 0
	// 		s.buf.WriteString("\r" + strings.Repeat("\n", l)) //nolint:errcheck
	// 	}
	// }

	if height > 0 {
		// Only clamp the remembered cursor row in fullscreen mode, where the
		// buffer covers the whole screen. In relative mode the terminal
		// screen extends beyond the frame buffer: after a shrink the
		// real cursor can legitimately sit below the new frame's last row,
		// and clamping the model here would skip the cursor-up move and leave
		// the old frame's top lines on screen.
		if !s.flags.Contains(tRelativeCursor) && s.cur.Y > height-1 {
			s.cur.Y = height - 1
		}
		if y > height-1 {
			y = height - 1
		}
	}

	if x == s.cur.X && y == s.cur.Y {
		// We give up later because we need to run checks for the phantom cell
		// and others before we can determine if we can give up.
		return
	}

	// We set the new cursor in tscreen.moveCursor].
	s.moveCursor(newbuf, x, y, true) // Overwrite cells if possible
}

// cellEqual returns whether the two cells are equal. A nil cell is considered
// a [EmptyCell].
func cellEqual(a, b *Cell) bool {
	if a == b {
		return true
	}
	// TODO: This is needed to handle empty lines correctly when scroll
	// optimizations are enabled. Instead, a nil check should be equivalent to
	// checking for an [EmptyCell], should it?
	// Investigate why when we assign the pointers to &[EmptyCell], this causes
	// scroll optimization related artifacts where excess lines are left behind
	// in empty lines after scrolling.
	if a == nil || b == nil {
		return false
	}
	return a.Equal(b)
}

// putCell draws a cell at the current cursor position.
//
// The lower right corner is written with autowrap off, since a pending wrap
// there scrolls the screen as soon as anything else prints. A multi-codepoint
// cluster is the exception: with autowrap off the terminal never advances past
// the margin and reads the combining codepoints as belonging to the cell to the
// left, so the cluster keeps autowrap on and the wrap is cancelled after.
func (s *TerminalRenderer) putCell(cell code) {
	atMargin := s.cur.X == s.width-1 && !s.noWrapLine
	lowerRight := atMargin && s.flags.Contains(tFullscreen) && s.cur.Y == len(s.screen)-1

	// Only the corner cell can care, so the cluster is measured only there.
	if lowerRight && cell&clusterFlag != 0 && utf8.RuneCountInString(s.book.clusters[cell&runeMask].content) > 1 {
		s.putAttrCell(cell)
		// The cluster kept autowrap on so it landed whole, which leaves the
		// cursor pending wrap. On the last row there is no next row to wrap
		// onto, so the next print scrolls the screen instead. Cancel it here
		// rather than leave the frame ending in a state the model denies.
		if s.atPhantom {
			_ = s.buf.WriteByte('\r')
			s.cur.X = 0
			s.atPhantom = false
		}
		return
	}

	if lowerRight {
		s.putCellLR(cell)
	} else {
		s.putAttrCell(cell)
	}
}

// wrapCursor wraps the cursor to the next line.
func (s *TerminalRenderer) wrapCursor() {
	const autoRightMargin = true
	if autoRightMargin {
		// Assume we have auto wrap mode enabled.
		s.cur.X = 0
		s.cur.Y++
	} else {
		s.cur.X--
	}
}

func (s *TerminalRenderer) putAttrCell(cell code) {
	if cell.isWidePlaceholder() {
		// XXX: Zero width cells are special and should not be written to the
		// screen no matter what other attributes they have.
		// Zero width cells are used for wide characters that are split into
		// multiple cells.
		return
	}

	// We're at pending wrap state (phantom cell), incoming cell should
	// wrap.
	if s.atPhantom {
		s.wrapCursor()
		s.atPhantom = false
	}

	s.updatePen(cell.pen())
	cellWidth := s.book.width(cell)
	switch symbol := cell & runeMask; {
	case cell&clusterFlag != 0:
		_, _ = s.buf.WriteString(s.book.clusters[symbol].content)
	case symbol == 0: // no content
	case symbol < utf8.RuneSelf:
		_ = s.buf.WriteByte(byte(symbol))
	default:
		_, _ = s.buf.WriteRune(rune(symbol))
	}
	s.paint(s.cur.Y, s.cur.X, s.cur.X+cellWidth)

	s.cur.X += cellWidth
	if s.cur.X >= s.width {
		s.atPhantom = true
	}
}

// putCells draws cells one after another, as [TerminalRenderer.putCell] does.
func (s *TerminalRenderer) putCells(line []code) {
	for len(line) > 0 {
		// Before the last column nothing wraps, so runes of one column in the
		// same pen go out together.
		n, look := 0, line[0]&^runeMask
		if look&symbolMask == 1<<runeBits && !s.atPhantom {
			end := min(len(line), s.width-1-s.cur.X)
			for n < end && line[n]&^runeMask == look {
				n++
			}
		}
		if n == 0 {
			s.putCell(line[0])
			line = line[1:]
			continue
		}

		s.updatePen(look.pen())
		s.buf.Grow(n * utf8.UTFMax)
		seq := s.buf.AvailableBuffer()
		for _, c := range line[:n] {
			if r := rune(c & runeMask); r != 0 {
				seq = utf8.AppendRune(seq, r)
			}
		}
		_, _ = s.buf.Write(seq)
		s.paint(s.cur.Y, s.cur.X, s.cur.X+n)
		s.cur.X += n
		line = line[n:]
	}
}

// putCellLR draws a cell at the lower right corner of the screen.
func (s *TerminalRenderer) putCellLR(cell code) {
	// Optimize for the lower right corner cell.
	curX := s.cur.X
	if !cell.isWidePlaceholder() {
		_, _ = s.buf.WriteString(ansi.ResetModeAutoWrap)
		s.putAttrCell(cell)
		// Writing to lower-right corner cell should not wrap.
		s.atPhantom = false
		s.cur.X = curX
		_, _ = s.buf.WriteString(ansi.SetModeAutoWrap)
	}
}

// penStep is what takes the cursor from one pen to another.
type penStep struct {
	seq string
	// pen is the one the cursor has after. A style or link that looks the same
	// in the color profile is not taken over.
	pen uint32
}

// maxPenSteps bounds [TerminalRenderer.steps].
const maxPenSteps = 4096

// updatePen updates the cursor pen styles.
func (s *TerminalRenderer) updatePen(pen uint32) {
	if pen == s.cur.pen {
		return
	}

	if s.profile == colorprofile.TrueColor {
		seq := s.book.appendStep(s.buf.AvailableBuffer(), &s.book.pens[s.cur.pen], &s.book.pens[pen])
		if seq != nil {
			_, _ = s.buf.Write(seq)
			s.cur.pen = pen
			return
		}
	}

	key := uint64(s.cur.pen)<<32 | uint64(pen)
	step, ok := s.steps[key]
	if !ok {
		step = s.penStep(s.cur.pen, pen)
		if len(s.steps) >= maxPenSteps {
			clear(s.steps)
		}
		s.steps[key] = step
	}
	_, _ = s.buf.WriteString(step.seq)
	s.cur.pen = step.pen
}

// penStep works out how to get from one pen to another.
func (s *TerminalRenderer) penStep(from, to uint32) (step penStep) {
	oldStyle, oldLink := s.book.style(from), s.book.link(from)
	newStyle, newLink := s.book.style(to), s.book.link(to)

	// Downsample pen when we don't have a [colorprofile.TrueColor],
	// otherwise, use the original style.
	was, next := ConvertStyle(oldStyle, s.profile), ConvertStyle(newStyle, s.profile)
	if !next.Equal(&was) {
		step.seq = next.Diff(&was)
		oldStyle = newStyle
	}
	if link := ConvertLink(newLink, s.profile); link != ConvertLink(oldLink, s.profile) {
		step.seq += ansi.SetHyperlink(link.URL, link.Params)
		oldLink = newLink
	}
	step.pen = s.book.pen(&oldStyle, &oldLink)
	return step
}

// emitRange emits a range of cells to the buffer. It it equivalent to calling
// tscreen.putCell] for each cell in the range. This is optimized to use
// [ansi.ECH] and [ansi.REP].
// Returns whether the cursor is at the end of interval or somewhere in the
// middle.
func (s *TerminalRenderer) emitRange(newbuf *RenderBuffer, line []code, n int) (eoi bool) {
	line = line[:n]
	hasECH := s.caps.Contains(capECH)
	hasREP := s.caps.Contains(capREP)
	if !hasECH && !hasREP {
		s.putCells(line)
		return false
	}

	// Neither sequence is shorter than minRun cells.
	const minRun = len("\x1b[5b") + 1
	for start := 0; start+minRun <= len(line); {
		cell0 := line[start]
		count := 1
		for start+count < len(line) && line[start+count] == cell0 {
			count++
		}
		if count < minRun {
			start += count
			continue
		}

		s.putCells(line[:start])
		line, start = line[start:], 0
		if hasECH && count > csiLen(count)+cupLen(s.cur.X+count, s.cur.Y) && s.book.canClear(cell0) { //nolint:nestif
			s.updatePen(cell0.pen())
			s.writeCSI(count, 'X') // [ansi.ECH]
			s.paint(s.cur.Y, s.cur.X, s.cur.X+count)

			// If this is the last cell, we don't need to move the cursor.
			if count == len(line) {
				return true // cursor in the middle
			}
			s.move(newbuf, s.cur.X+count, s.cur.Y)
		} else if r := cell0 & runeMask; hasREP && count > csiLen(count) &&
			cell0&clusterFlag == 0 && r >= ansi.US && r < ansi.DEL {
			// We only support ASCII characters. Most terminals will handle
			// non-ASCII characters correctly, but some might not, ahem xterm.
			//
			// NOTE: [ansi.REP] only repeats the last rune and won't work
			// if the last cell contains multiple runes.

			wrapPossible := s.cur.X+count >= s.width
			repCount := count
			if wrapPossible {
				repCount--
			}

			s.putCell(cell0)
			repCount-- // cell0 is a single width cell ASCII character

			s.writeCSI(repCount, 'b') // [ansi.REP]
			s.paint(s.cur.Y, s.cur.X, s.cur.X+repCount)
			s.cur.X += repCount
			if wrapPossible {
				s.putCell(cell0)
			}
		} else {
			s.putCells(line[:count])
		}
		line = line[count:]
	}

	s.putCells(line)
	return false
}

// putRange puts a range of cells from the old line to the new line.
// Returns whether the cursor is at the end of interval or somewhere in the
// middle.
func (s *TerminalRenderer) putRange(newbuf *RenderBuffer, oldLine, newLine []code, y, start, end int) (eoi bool) {
	inline := min(cupLen(start+1, y+1), csiLen(start+1)) // [ansi.HPA] and [ansi.CUF] are as long
	if (end - start + 1) > inline {                      //nolint:nestif
		same := 0
		next := newLine[:end+1]
		was := oldLine[:len(next)]
		for j := start; j < len(next); j++ {
			oldCell, newCell := was[j], next[j]
			if same == 0 && oldCell.isWidePlaceholder() && newCell.isWidePlaceholder() {
				continue
			}
			if oldCell == newCell {
				same++
				continue
			}
			// Moving the cursor past a run of unchanged cells is cheaper
			// than writing them again, and leaves them alone.
			if same > inline {
				s.emitRange(newbuf, newLine[start:], j-same-start)
				s.move(newbuf, j, y)
				start = j
			}
			same = 0
		}

		i := s.emitRange(newbuf, newLine[start:], end+1-same-start)

		// Always return 1 for the next [tScreen.move] after a
		// [tScreen.putRange] if we found identical characters at end of
		// interval.
		if same == 0 {
			return i
		}
		return true
	}

	return s.emitRange(newbuf, newLine[start:], end-start+1)
}

// clearToEnd clears the screen from the current cursor position to the end of
// line.
func (s *TerminalRenderer) clearToEnd(oldLine []code, blank code) {
	dirty := false
	for _, c := range oldLine[min(s.cur.X, len(oldLine)):] {
		if c != blank {
			dirty = true
			break
		}
	}
	if !dirty {
		return
	}

	s.updatePen(blank.pen())
	count := s.width - s.cur.X
	if s.el0Cost() <= count {
		_, _ = s.buf.WriteString(ansi.EraseLineRight)
		s.paint(s.cur.Y, s.cur.X, math.MaxInt)
	} else {
		for range count {
			s.putCell(blank)
		}
	}
}

// clearBlank returns a blank cell based on the current cursor background color.
func (s *TerminalRenderer) clearBlank() code {
	return emptyCode.withPen(s.cur.pen)
}

// insertCells inserts the given cells at the current cursor position.
func (s *TerminalRenderer) insertCells(line []code) {
	supportsICH := s.caps.Contains(capICH)
	if supportsICH {
		// Use [ansi.ICH] as an optimization.
		s.writeCSI(len(line), '@')
	} else {
		// Otherwise, use [ansi.IRM] mode.
		_, _ = s.buf.WriteString(ansi.SetModeInsertReplace)
	}
	// Everything right of the cursor moves.
	s.paint(s.cur.Y, s.cur.X, math.MaxInt)

	for _, c := range line {
		s.putAttrCell(c)
	}

	if !supportsICH {
		_, _ = s.buf.WriteString(ansi.ResetModeInsertReplace)
	}
}

// el0Cost returns the cost of using [ansi.EL] 0 i.e. [ansi.EraseLineRight]. If
// this terminal supports background color erase, it can be cheaper to use
// [ansi.EL] 0 i.e. [ansi.EraseLineRight] to clear
// trailing spaces.
func (s *TerminalRenderer) el0Cost() int {
	if s.caps != noCaps {
		return 0
	}
	return len(ansi.EraseLineRight)
}

// paintLine brings row y of the screen in line with newbuf. A drift-prone row,
// or any row when force is set, is repainted; every other row is diffed.
func (s *TerminalRenderer) paintLine(newbuf *RenderBuffer, y int, force bool) {
	was, next := s.screen[y], s.frame[y]
	drift := was.drifts(s.method) || next.drifts(s.method)
	s.markDrift(y, len(s.screen), drift)
	// A drift-prone row is repainted rather than diffed, but one that matches
	// the model and that this render did not disturb (see
	// [TerminalRenderer.damage]) is already on screen as is. Without this,
	// every touched row holding a wide cell is rewritten on every frame.
	if !force && (!drift || !s.damaged[y]) && (was == next || was.hash == next.hash && slices.Equal(was.cells, next.cells)) {
		return
	}
	switch {
	case drift && !s.flags.Contains(tGraphemeWidth):
		// Clip a cluster the terminal measures wider than the model instead of
		// letting it spill onto the next row, then put the cursor back.
		s.noWrapLine = true
		_, _ = s.buf.WriteString(ansi.ResetModeAutoWrap)
		s.repaintLine(newbuf, y)
		s.noWrapLine = false
		_, _ = s.buf.WriteString(ansi.SetModeAutoWrap)
		s.reanchorWideLine()
	case drift || force:
		s.repaintLine(newbuf, y)
	default:
		s.transformLine(newbuf, y)
	}
}

// repaintLine erases row y from column 0 and writes newbuf's cells, so the
// result does not depend on what the model believes is on screen.
func (s *TerminalRenderer) repaintLine(newbuf *RenderBuffer, y int) {
	newLine := s.frame[y].cells

	s.move(newbuf, 0, y)
	blank := s.clearBlank()
	_, _ = s.buf.WriteString(ansi.EraseLineRight)
	s.paint(s.cur.Y, 0, math.MaxInt)
	s.cur.X = 0

	// A cell whose width runs past the right margin cannot be shown, so stop
	// there. The buffer can hold one after a resize narrowed the line around
	// it, and painting it would put a clipped half-glyph on the screen.
	clipped := s.width
	for x, c := range newLine {
		if x+s.book.width(c) > s.width {
			clipped = x
			break
		}
	}

	// Write the content cells. The line was just erased, so trailing blanks
	// need no write, and writing them would risk wrapping past the right
	// margin if the terminal painted a wide cell wider than the model
	// measured.
	last := clipped - 1
	for last >= 0 && (newLine[last].isWidePlaceholder() || newLine[last] == blank) {
		last--
	}
	s.putCells(newLine[:last+1])

	// Adopt the new line as the model of what is on screen. The clipped tail
	// was never painted, so the model records it as blank: claiming otherwise
	// would let a later frame skip the cell, and a resize that widens the line
	// would leave the half-glyph on screen forever.
	s.screen[y] = s.frame[y]
	if clipped < s.width {
		r := s.newRow(s.width)
		clear(r.cells[copy(r.cells, newLine[:clipped]):])
		s.book.describe(r)
		s.screen[y] = r
	}
}

// markDrift records whether a row holds a cell the terminal may measure
// differently than the model, so a later width change knows which rows to
// repaint. Recorded here rather than rescanned later, because the diff already
// had to work it out.
func (s *TerminalRenderer) markDrift(y, height int, drift bool) {
	if y < 0 {
		return
	}
	if n := max(height, y+1); len(s.driftRows) < n {
		s.driftRows = append(s.driftRows, make([]bool, n-len(s.driftRows))...)
	}
	s.driftRows[y] = drift
}

// transformLine diffs row y against the model and writes only what changed,
// using [ansi.ICH] and [ansi.DCH] to shift cells. It must not see a drift-prone
// row; [TerminalRenderer.paintLine] routes those to a repaint.
func (s *TerminalRenderer) transformLine(newbuf *RenderBuffer, y int) {
	oldLine, newLine := s.screen[y].cells, s.frame[y].cells
	s.screen[y] = s.frame[y]

	// Find the first differing cell
	firstCell := s.width
	for x, c := range oldLine[:len(newLine)] {
		if c != newLine[x] {
			firstCell = x
			break
		}
	}

	// It might be cheaper to clear leading spaces with [ansi.EL] 1 i.e.
	// [ansi.EraseLineLeft].
	blank := newLine[0]
	nFirstCell := s.width
	for x, c := range newLine {
		if c != blank {
			nFirstCell = x
			break
		}
	}
	if nFirstCell-firstCell > len(ansi.EraseLineLeft) && s.book.canClear(blank) {
		if nFirstCell == s.width {
			s.move(newbuf, 0, y)
			s.updatePen(blank.pen())
			_, _ = s.buf.WriteString(ansi.EraseLineRight)
			s.paint(s.cur.Y, 0, math.MaxInt)
		} else {
			s.move(newbuf, nFirstCell-1, y)
			s.updatePen(blank.pen())
			_, _ = s.buf.WriteString(ansi.EraseLineLeft)
			s.paint(s.cur.Y, 0, s.cur.X+1)
		}

		// Rows are shared, so the erased cells go to a copy.
		s.erased = append(s.erased[:0], oldLine...)
		oldLine = s.erased
		copy(oldLine[:nFirstCell], newLine)
		firstCell = nFirstCell
	}

	// If we didn't find one, we're done
	if firstCell == s.width {
		return
	}

	blank = newLine[s.width-1]
	if !s.book.canClear(blank) {
		// Find the last differing cell
		nLastCell := s.width - 1
		for nLastCell > firstCell && newLine[nLastCell] == oldLine[nLastCell] {
			nLastCell--
		}

		s.move(newbuf, firstCell, y)
		s.putRange(newbuf, oldLine, newLine, y, firstCell, nLastCell)
		return
	}

	// Find last non-blank cell in the old and in the new line.
	oLastCell := lastOther(oldLine, blank, firstCell)
	nLastCell := lastOther(newLine, blank, firstCell)

	if nLastCell == firstCell && s.el0Cost() < oLastCell-nLastCell { //nolint:nestif
		s.move(newbuf, firstCell, y)
		if newLine[firstCell] != blank {
			s.putCell(newLine[firstCell])
		}
		s.clearToEnd(oldLine, blank)
	} else if nLastCell != oLastCell && newLine[nLastCell] != oldLine[oLastCell] {
		s.move(newbuf, firstCell, y)
		if oLastCell-nLastCell > s.el0Cost() {
			if s.putRange(newbuf, oldLine, newLine, y, firstCell, nLastCell) {
				s.move(newbuf, nLastCell+1, y)
			}
			s.clearToEnd(oldLine, blank)
		} else {
			n := max(nLastCell, oLastCell)
			s.putRange(newbuf, oldLine, newLine, y, firstCell, n)
		}
	} else {
		nLastNonBlank := nLastCell
		oLastNonBlank := oLastCell

		// Find the last cells that really differ.
		for nLastCell > 0 && oLastCell > 0 &&
			newLine[nLastCell] == oldLine[oLastCell] &&
			newLine[nLastCell-1] == oldLine[oLastCell-1] {
			nLastCell--
			oLastCell--
		}

		n := min(oLastCell, nLastCell)
		if n >= firstCell {
			s.move(newbuf, firstCell, y)
			s.putRange(newbuf, oldLine, newLine, y, firstCell, n)
		}

		if oLastCell < nLastCell {
			m := max(nLastNonBlank, oLastNonBlank)
			if n != 0 {
				for n > 0 {
					if !newLine[n+1].isWidePlaceholder() {
						break
					}
					n--
					oLastCell--
				}
			} else if n >= firstCell && s.book.width(newLine[n]) > 1 {
				for n+1 < s.width && newLine[n+1].isWidePlaceholder() {
					n++
					oLastCell++
				}
			}

			// TODO: This can sometimes send unnecessary cursor movements with
			// negative or zero ranges. This could happen on a screen resize
			// where oLastCell < nLastCell and oLastCell is -1 or less.
			// Investigate and fix.
			s.move(newbuf, n+1, y)
			ichCost := 3 + nLastCell - oLastCell
			if s.caps.Contains(capICH) && (nLastCell < nLastNonBlank || ichCost > (m-n)) {
				s.putRange(newbuf, oldLine, newLine, y, n+1, m)
			} else {
				s.insertCells(newLine[n+1 : n+1+nLastCell-oLastCell])
			}
		} else if oLastCell > nLastCell {
			s.move(newbuf, n+1, y)
			dchCost := 3 + oLastCell - nLastCell
			if dchCost > len(ansi.EraseLineRight)+nLastNonBlank-(n+1) {
				if s.putRange(newbuf, oldLine, newLine, y, n+1, nLastNonBlank) {
					s.move(newbuf, nLastNonBlank+1, y)
				}
				s.clearToEnd(oldLine, blank)
			} else {
				s.updatePen(blank.pen())
				s.deleteCells(oLastCell - nLastCell)
			}
		}
	}
}

// reanchorWideLine re-anchors the cursor after a line that may have left it
// adrift. This is a best-effort fallback that bounds cursor desync to one line
// on terminals whose width model disagrees with ours. When the terminal
// negotiated Unicode grapheme width (mode 2027) the models agree, so no
// re-anchor is needed.
//
// The row is re-anchored along with the column. A terminal that measures a
// cluster wider than the model does runs past the right margin and wraps, so a
// line the model believes fits can leave the real cursor a row further down.
// Recovering the column alone would then leave every following line painted one
// row off, which is the drift this re-anchor exists to contain.
func (s *TerminalRenderer) reanchorWideLine() {
	// In relative cursor mode there is no absolute row to move to, so the
	// column is all that can be recovered.
	if s.flags.Contains(tRelativeCursor) {
		if s.atPhantom || s.cur.X < 0 || s.cur.X >= s.width {
			return
		}
		_, _ = s.buf.WriteString(ansi.CursorHorizontalAbsolute(s.cur.X + 1))
		return
	}

	if s.cur.X < 0 || s.cur.Y < 0 {
		return
	}

	// A pending wrap is as untrustworthy as the column: the terminal may have
	// already taken it. An absolute move cancels it and lands on a column the
	// model can name, so clamp into the line and record that.
	x := min(s.cur.X, s.width-1)
	_, _ = s.buf.Write(appendCUP(s.buf.AvailableBuffer(), x, s.cur.Y))
	s.cur.X = x
	s.atPhantom = false
}

// deleteCells deletes the count cells at the current cursor position and moves
// the rest of the line to the left. This is equivalent to [ansi.DCH].
func (s *TerminalRenderer) deleteCells(count int) {
	// [ansi.DCH] will shift in cells from the right margin so we need to
	// ensure that they are the right style.
	s.writeCSI(count, 'P')
	// Everything right of the cursor moves.
	s.paint(s.cur.Y, s.cur.X, math.MaxInt)
}

// lastOther returns the last cell of line after first that is not blank, or
// first.
func lastOther(line []code, blank code, first int) int {
	last := len(line) - 1
	for last > first && line[last] == blank {
		last--
	}
	return last
}

// clearToBottom clears the screen from the line of the cursor, which is at its
// start, to the end of the screen.
func (s *TerminalRenderer) clearToBottom(pen uint32) {
	row := max(s.cur.Y, 0)

	s.updatePen(pen)
	_, _ = s.buf.WriteString(ansi.EraseScreenBelow)
	s.paintRows(row, math.MaxInt)
	for y := row; y < len(s.screen); y++ {
		s.screen[y] = s.blankRow(emptyCode)
	}
}

// clearBottom tests if clearing the end of the screen would satisfy part of
// the screen update. Scan backwards through lines in the screen checking if
// each is blank and one or more are changed.
// It returns the top line.
func (s *TerminalRenderer) clearBottom(newbuf *RenderBuffer) (top int) {
	top = len(s.screen)
	blank := s.clearBlank()
	if s.width == 0 || !s.book.canClear(blank) {
		return top
	}

	for y := top - 1; y >= 0 && s.frame[y].isBlank(blank); y-- {
		if !s.screen[y].isBlank(blank) {
			top = y
		}
	}

	if top < len(s.screen) {
		// top is the first row of the trailing blank region, so the
		// erase starts there. Starting a row earlier would wipe a row
		// this frame did not touch, and the loop that repaints only
		// touched rows would never put it back.
		s.move(newbuf, 0, top)
		s.clearToBottom(blank.pen())
	}

	return top
}

// clearScreen clears the screen and put cursor at home.
func (s *TerminalRenderer) clearScreen() {
	_, _ = s.buf.WriteString(ansi.CursorHomePosition)
	_, _ = s.buf.WriteString(ansi.EraseEntireScreen)
	s.paintRows(0, math.MaxInt)
	s.cur.X, s.cur.Y = 0, 0
	for y := range s.screen {
		s.screen[y] = s.blankRow(s.clearBlank())
	}
}

// clearBelow clears everything below and including the row.
func (s *TerminalRenderer) clearBelow(newbuf *RenderBuffer, pen uint32, row int) {
	s.move(newbuf, 0, row)
	s.clearToBottom(pen)
}

// clearUpdate forces a screen redraw.
func (s *TerminalRenderer) clearUpdate(newbuf *RenderBuffer) {
	if s.flags.Contains(tFullscreen) {
		s.clearScreen()
	} else {
		// FIXME: Investigate the double [ansi.ClearScreenBelow] call.
		// Commenting the line below out seems to work but it might cause other
		// bugs.
		s.clearBelow(newbuf, s.cur.pen, 0)
	}
	nonEmpty := s.clearBottom(newbuf)
	for i := range nonEmpty {
		s.paintLine(newbuf, i, false)
	}
}

func (s *TerminalRenderer) logf(format string, args ...any) {
	if s.logger == nil {
		return
	}
	s.logger.Printf(format, args...)
}

// Buffered returns the number of bytes buffered for the next flush.
func (s *TerminalRenderer) Buffered() int {
	return s.buf.Len()
}

// Flush flushes the buffer to the screen.
func (s *TerminalRenderer) Flush() (err error) {
	// Write the buffer
	if n := s.buf.Len(); n > 0 {
		bts := s.buf.Bytes()
		if s.logger != nil {
			s.logf("output: %q", bts)
		}
		_, err = s.w.Write(bts)
		s.buf.Reset()
	}
	return
}

// sizeChange is what a render owes to the screen or the frame having changed
// shape since the last one.
type sizeChange struct {
	// frameResized reports that the frame is a different shape than the model,
	// so the model has to be resized before anything is diffed against it.
	frameResized bool

	// repaintAll requires every row to be painted whatever the model says.
	repaintAll bool
}

// reconcileSize decides what a change of size costs, and is the only place that
// decides it.
//
// A terminal that changed size rewrapped what was on it, and a frame that
// changed shape leaves no row holding its old meaning. Either way the model
// cannot be trusted. What differs is how much of the screen is the renderer's to
// put right: fullscreen owns every cell and clears it, while an inline frame
// shares the screen with whatever came before and so repaints its own rows and
// leaves the rest alone.
func (s *TerminalRenderer) reconcileSize(newbuf *RenderBuffer) sizeChange {
	newWidth, newHeight := newbuf.Width(), newbuf.Height()
	curWidth, curHeight := s.width, len(s.screen)
	fullscreen := s.flags.Contains(tFullscreen)

	change := sizeChange{
		frameResized: curWidth != newWidth || curHeight != newHeight,
	}

	if s.termResized {
		if fullscreen {
			s.clear = true
		} else {
			change.repaintAll = true
		}
		s.termResized = false
	}

	if change.frameResized {
		// No row keeps its meaning. Inline uses the narrower partial clear in
		// Render instead.
		if fullscreen {
			s.clear = true
		}
		// Nor does the application's touch list, which never saw rows that
		// vanished and came back between two frames.
		s.damage(0, newHeight)
	}

	// The terminal clips a row it measures wider than the model does, and the
	// model believes it painted the whole row. Changing the width changes what
	// fits, so a row holding a cell the two might measure differently has to be
	// painted again. Rows of plain cells are measured the same by everyone, so an
	// ASCII screen pays nothing.
	if !fullscreen && curWidth != newWidth {
		for y, drifts := range s.driftRows {
			if drifts {
				s.damage(y, 1)
			}
		}
	}

	return change
}

// damage marks n rows from y as rows this render disturbed on its own: rows it
// scrolled, rows it erased, rows the terminal is about to measure differently
// than the model does. The diff loop paints a damaged row whether or not the
// application drew into it, because the application has no reason to redraw a
// row it did not change and no way to know the renderer moved it.
func (s *TerminalRenderer) damage(y, n int) {
	for i := max(y, 0); i < min(y+n, len(s.damaged)); i++ {
		s.damaged[i] = true
	}
}

// beginDamage starts a fresh account, sized to the screen this render is about
// to paint. A row outside it cannot be painted, so it cannot be damaged, and
// clamping here is what lets every reader index the record without checking.
// Reset on the way in rather than the way out, so no future exit path has to
// remember to do it. The slice is kept when the size holds, so a steady stream
// of frames allocates nothing.
func (s *TerminalRenderer) beginDamage(height int) {
	if len(s.damaged) != height {
		s.damaged = make([]bool, height)
		return
	}
	clear(s.damaged)
}

// span is the columns [start, end) of a row.
type span struct{ start, end int }

// beginPaint starts a fresh record of the cells this render changes, sized to
// the screen it is about to paint, see [TerminalRenderer.Painted]. The rows
// keep their slices when the size holds, so a steady stream of frames
// allocates nothing.
func (s *TerminalRenderer) beginPaint(height int) {
	if len(s.painted) != height {
		s.painted = make([][]span, height)
		return
	}
	for y := range s.painted {
		s.painted[y] = s.painted[y][:0]
	}
}

// paint records that this render changed the cells [x0, x1) of row y on
// screen: wrote them, erased them, or moved them.
func (s *TerminalRenderer) paint(y, x0, x1 int) {
	x0 = max(x0, 0)
	if y < 0 || y >= len(s.painted) || x0 >= x1 {
		return
	}
	// Cells are mostly written left to right, so a write usually extends the
	// last span of its row.
	row := s.painted[y]
	if n := len(row) - 1; n >= 0 && x0 <= row[n].end && x1 >= row[n].start {
		row[n] = span{min(row[n].start, x0), max(row[n].end, x1)}
		return
	}
	s.painted[y] = append(row, span{x0, x1})
}

// paintRows records that this render changed every cell of the rows [y0, y1).
func (s *TerminalRenderer) paintRows(y0, y1 int) {
	for y := max(y0, 0); y < min(y1, len(s.painted)); y++ {
		s.painted[y] = append(s.painted[y][:0], span{0, math.MaxInt})
	}
}

// Painted reports whether the last [TerminalRenderer.Render] changed any cell
// of area on screen: wrote it, erased it, or moved it by inserting, deleting,
// or scrolling. Whatever else was drawn over a cell the render left alone, such
// as an image, is still there.
func (s *TerminalRenderer) Painted(area Rectangle) bool {
	for y := max(area.Min.Y, 0); y < min(area.Max.Y, len(s.painted)); y++ {
		for _, sp := range s.painted[y] {
			if sp.start < area.Max.X && sp.end > area.Min.X {
				return true
			}
		}
	}
	return false
}

// Redraw forces a full redraw of the screen. It's equivalent to calling
// [TerminalRenderer.Erase] and [TerminalRenderer.Render].
func (s *TerminalRenderer) Redraw(newbuf *RenderBuffer) {
	s.clear = true
	s.Render(newbuf)
}

// Render renders changes of the screen to the internal buffer. Call
// [terminalWriter.Flush] to flush pending changes to the screen.
func (s *TerminalRenderer) Render(newbuf *RenderBuffer) {
	s.beginPaint(newbuf.Height())

	// Do we need to render anything? A latched resize counts: the terminal moved
	// content the application cannot know about, so a frame it considers
	// unchanged still has to be put back on screen.
	touchedLines := newbuf.TouchedLines()
	if !s.clear && !s.termResized && touchedLines == 0 {
		return
	}

	// Every reader below indexes the touch list by screen row, so the list has to
	// cover the screen before any of them run. Growing here is what lets them do
	// it without a length check each.
	newbuf.growTouched()

	newWidth, newHeight := newbuf.Width(), newbuf.Height()
	if s.width == 0 || len(s.screen) == 0 {
		// Initialize the model of the screen
		s.resizeScreen(newWidth, newHeight)
	}
	s.trimCodebook()
	curHeight := len(s.screen)

	s.beginDamage(newHeight)

	size := s.reconcileSize(newbuf)

	// TODO: Investigate whether this is necessary. Theoretically, terminals
	// can add/remove tab stops and we should be able to handle that. We could
	// use [ansi.DECTABSR] to read the tab stops, but that's not implemented in
	// most terminals :/
	// // Are we using hard tabs? If so, ensure tabs are using the
	// // default interval using [ansi.DECST8C].
	// if s.opts.HardTabs && !s.initTabs {
	// 	s.buf.WriteString(ansi.SetTabEvery8Columns)
	// 	s.initTabs = true
	// }

	// An inline frame that gives up rows has to erase what it no longer covers,
	// or the tail of the taller frame stays on screen below the shorter one.
	// Fullscreen has no such rows: it repaints the whole screen instead.
	//
	// The erase runs from the new last row to the bottom of the screen, so it
	// reaches that residue wherever the terminal moved it. A width change at
	// the same time is therefore a reason to erase rather than a reason to skip
	// it, since a terminal that rewrapped those rows has spread them further
	// than the model can account for.
	partialClear := !s.flags.Contains(tFullscreen) && s.cur.X != -1 && s.cur.Y != -1 &&
		curHeight > 0 &&
		curHeight > newHeight

	if !s.clear && partialClear {
		// From the first row the frame gave up, so the frame's own rows are left
		// alone: nothing it still owns needs putting back, and a frame that
		// collapsed to nothing starts at its own first row rather than the one
		// above, which belongs to whatever shared the screen first.
		s.clearBelow(newbuf, 0, newHeight)
	}

	// Resize the model before diffing so the loop below walks every row
	// of the new screen, including rows added by a grow.
	if size.frameResized {
		s.resizeScreen(newWidth, newHeight)
	}

	// A frame drawn over an erased screen is read whole: the application may
	// count on an erase to show what it did not say it touched.
	s.readFrame(newbuf, size.frameResized || size.repaintAll || s.clear)

	if s.clear { //nolint:nestif
		s.clearUpdate(newbuf)
		s.clear = false
	} else if touchedLines > 0 || size.repaintAll {
		// On Windows, there's a bug with Windows Terminal where [ansi.DECSTBM]
		// misbehaves and moves the cursor outside of the scrolling region. For
		// now, we disable the optimizations completely on Windows.
		// See https://github.com/microsoft/terminal/issues/19016
		if s.flags.Contains(tScrollOptim) && s.flags.Contains(tFullscreen) {
			// Optimize scrolling for the alternate screen buffer.
			// TODO: Should we optimize for inline mode as well? If so, we need
			// to know the actual cursor position to use [ansi.DECSTBM].
			s.scrollOptimize(newbuf)
		}

		nonEmpty := s.clearBottom(newbuf)
		for i := range nonEmpty {
			// A repaintAll row has to be put back whatever the model says.
			if size.repaintAll || s.damaged[i] || newbuf.Touched[i].touched() {
				s.paintLine(newbuf, i, size.repaintAll)
			}
		}
	}

	if !s.flags.Contains(tFullscreen) && size.frameResized {
		s.move(newbuf, 0, max(newHeight-1, 0))
	}

	// Sync windows and screen
	newbuf.growTouched()
	resetTouched(newbuf.Touched)

	s.updatePen(0)
}

// readFrame reads the rows of newbuf: all of them, or those touched since the
// last render if that rendered newbuf too.
func (s *TerminalRenderer) readFrame(newbuf *RenderBuffer, all bool) {
	if s.frameOf != newbuf || len(s.frame) != len(s.screen) {
		all = true
		s.frameOf = newbuf
		s.frame = slices.Grow(s.frame[:0], len(s.screen))[:len(s.screen)]
	}
	for y := range s.frame {
		if all || newbuf.Touched[y].touched() {
			s.frame[y] = s.readLine(newbuf, y)
		}
	}
}

// Erase marks the screen to be fully erased on the next render.
func (s *TerminalRenderer) Erase() {
	s.clear = true
}

// Resize updates the terminal screen tab stops. This is used to calculate
// terminal tab stops for hard tab optimizations.
//
// Resize also invalidates the cursor model when the renderer can recover
// from it: a terminal may move the cursor on any resize, so the remembered
// position no longer matches reality, and the next move will be absolute.
//
// In relative cursor mode there is no absolute move to fall back on, and
// -1 there means "first move, assume the origin" rather than "unknown", so
// invalidating would assert a position instead of forgetting one. Keep the
// old model in that mode and let the next render diff against it.
//
// A resize also forces the next render to repaint, since the screen moves
// content around to fit and the model cannot see where it went. Whether that
// means the whole screen or only the frame's own rows is decided in
// [TerminalRenderer.Render].
func (s *TerminalRenderer) Resize(width, height int) {
	if s.tabs != nil {
		s.tabs.Resize(width)
	}

	// Latched against the size last reported, not against the model, because
	// Render sees only the size the application draws at: a screen that shrinks
	// and grows back between two frames looks unchanged by the time it gets
	// there. What the resize costs is decided in Render, which knows the mode.
	if width > 0 && height > 0 {
		s.termResized = s.termResized || (s.termW > 0 && (width != s.termW || height != s.termH))
		s.termW, s.termH = width, height
	}

	if !s.flags.Contains(tRelativeCursor) {
		s.cur.X, s.cur.Y = -1, -1
	}
}

// Position returns the cursor position in the screen buffer after applying any
// pending transformations from the underlying buffer.
func (s *TerminalRenderer) Position() (x, y int) {
	return s.cur.X, s.cur.Y
}

// SetPosition changes the logical cursor position. This can be used when we
// change the cursor position outside of the screen and need to update the
// screen cursor position.
// This changes the cursor position for both normal and alternate screen
// buffers.
func (s *TerminalRenderer) SetPosition(x, y int) {
	s.cur.X, s.cur.Y = x, y
}

// WriteString writes the given string to the underlying buffer.
func (s *TerminalRenderer) WriteString(str string) (int, error) {
	return s.buf.WriteString(str) //nolint:wrapcheck
}

// Write writes the given bytes to the underlying buffer.
func (s *TerminalRenderer) Write(b []byte) (int, error) {
	return s.buf.Write(b) //nolint:wrapcheck
}

// MoveTo calculates and writes the shortest sequence to move the cursor to the
// given position. It uses the current cursor position and the new position to
// calculate the shortest amount of sequences to move the cursor.
func (s *TerminalRenderer) MoveTo(x, y int) {
	s.move(nil, x, y)
}

// notLocal returns whether the coordinates are not considered local movement
// using the defined thresholds.
// This takes the number of columns, and the coordinates of the current and
// target positions.
func notLocal(cols, fx, fy, tx, ty int) bool {
	// The typical distance for a [ansi.CUP] sequence. Anything less than this
	// is considered local movement.
	const longDist = 8 - 1
	return (tx > longDist) &&
		(tx < cols-1-longDist) &&
		(abs(ty-fy)+abs(tx-fx) > longDist)
}

// csiLen returns the length of a control sequence with the count n, which is
// left out when it is one.
func csiLen(n int) int {
	if n <= 1 {
		return len("\x1b[A")
	}
	return len("\x1b[A") + digits(n)
}

// cupLen returns the length of [ansi.CursorPosition].
func cupLen(col, row int) int {
	if col <= 1 && row <= 1 {
		return len(ansi.CursorHomePosition)
	}
	n := len("\x1b[;H")
	if col > 0 {
		n += digits(col)
	}
	if row > 0 {
		n += digits(row)
	}
	return n
}

// digits returns how many digits the positive n is written with.
func digits(n int) int {
	d := 1
	for ; n >= 10; n /= 10 {
		d++
	}
	return d
}

// appendCSI appends the control sequence with the count n, as the functions of
// the ansi package write it.
func appendCSI(b []byte, n int, final byte) []byte {
	b = append(b, "\x1b["...)
	if n > 1 {
		b = strconv.AppendInt(b, int64(n), 10)
	}
	return append(b, final)
}

// writeCSI queues what [appendCSI] makes.
func (s *TerminalRenderer) writeCSI(n int, final byte) {
	_, _ = s.buf.Write(appendCSI(s.buf.AvailableBuffer(), n, final))
}

// appendCUP appends [ansi.CursorPosition] of the zero-based column and row.
func appendCUP(b []byte, x, y int) []byte {
	if x <= 0 && y <= 0 {
		return append(b, ansi.CursorHomePosition...)
	}
	b = append(b, "\x1b["...)
	if y >= 0 {
		b = strconv.AppendInt(b, int64(y+1), 10)
	}
	b = append(b, ';')
	if x >= 0 {
		b = strconv.AppendInt(b, int64(x+1), 10)
	}
	return append(b, 'H')
}

// writeMargins makes the rows from top to bot scroll [ansi.SetTopBottomMargins].
func (s *TerminalRenderer) writeMargins(top, bot int) {
	seq := append(s.buf.AvailableBuffer(), "\x1b["...)
	seq = strconv.AppendInt(seq, int64(top+1), 10)
	seq = append(seq, ';')
	seq = strconv.AppendInt(seq, int64(bot+1), 10)
	_, _ = s.buf.Write(append(seq, 'r'))
}

// appendRepeat appends c n times.
func appendRepeat(b []byte, c byte, n int) []byte {
	for range n {
		b = append(b, c)
	}
	return b
}

// appendRelativeMove appends to seq the relative cursor movement sequence using
// one or two of the following sequences [ansi.CUU], [ansi.CUD], [ansi.CUF],
// [ansi.CUB], [ansi.VPA], [ansi.HPA].
// When overwrite is true, this will try to optimize the sequence by using the
// screen cells values to move the cursor instead of using escape sequences.
//
// It is safe to call this function with a nil [Buffer]. In that case, it won't
// use any optimizations that require the new buffer such as overwrite.
//
// It also returns the column of row ty the sequence starts writing cells at to
// overwrite them, or -1 if it writes none.
func (s *TerminalRenderer) appendRelativeMove(seq []byte, newbuf *RenderBuffer, fx, fy, tx, ty int, overwrite, useTabs, useBackspace bool) ([]byte, int) {
	if ty != fy { //nolint:nestif
		cost := math.MaxInt
		if s.caps.Contains(capVPA) && !s.flags.Contains(tRelativeCursor) {
			cost = len("\x1b[d") + digits(ty+1)
		}

		n := abs(ty - fy)
		vertical := csiLen(n) < cost // [ansi.CUD] or [ansi.CUU]
		cost = min(cost, csiLen(n))
		switch {
		case ty > fy && (!s.flags.Contains(tFullscreen) || n < cost): // n is the cost of using newline characters
			seq = appendRepeat(seq, '\n', n)
			if s.flags.Contains(tMapNewline) {
				fx = 0
			}
		case ty < fy && n == 1 && fy-1 > 0:
			// TODO: Ensure we're not unintentionally scrolling the screen up.
			seq = append(seq, ansi.ReverseIndex...)
		case !vertical:
			seq = append(seq, "\x1b["...)
			seq = strconv.AppendInt(seq, int64(ty+1), 10)
			seq = append(seq, 'd')
		case ty > fy:
			seq = appendCSI(seq, n, 'B')
		default:
			seq = appendCSI(seq, n, 'A')
		}
	}
	if tx == fx {
		return seq, -1
	}

	// The absolute column is [ansi.HPA] or [ansi.CHA], which are as long.
	var column byte
	cost := math.MaxInt
	if !s.flags.Contains(tRelativeCursor) {
		if s.caps.Contains(capHPA) {
			column = '`'
		} else if s.caps.Contains(capCHA) {
			column = 'G'
		}
		if column != 0 {
			cost = len("\x1b[G") + digits(tx+1)
		}
	}

	var n int
	var relative byte
	if tx > fx { //nolint:nestif
		n, relative = tx-fx, 'C'
		if useTabs && s.tabs != nil {
			var tabs int
			var col int
			for col = fx; s.tabs.Next(col) <= tx; col = s.tabs.Next(col) {
				tabs++
				if col == s.tabs.Next(col) || col >= s.tabs.Width()-1 {
					break
				}
			}

			if tabs > 0 {
				// TODO: The linux console and some terminals such as
				// Alacritty don't support [ansi.CHT]. Use it for many tabs
				// when we have a way to detect this, or after 5 years when
				// we're sure everyone has updated their terminals :P
				seq = appendRepeat(seq, '\t', tabs)
				n = tx - col
				fx = col
			}
		}

		// If we have no attribute and style changes, overwrite is cheaper.
		if overwrite && newbuf != nil && fx >= 0 && ty >= 0 {
			if over, ok := s.appendCells(seq, fx, ty, n, min(cost, csiLen(n))); ok {
				return over, fx
			}
		}
	} else {
		n, relative = fx-tx, 'D'
		if useTabs && s.tabs != nil && s.caps.Contains(capCBT) {
			// VT100 does not support backward tabs [ansi.CBT].

			col := fx

			var cbt int // cursor backward tabs count
			for s.tabs.Prev(col) >= tx {
				col = s.tabs.Prev(col)
				cbt++
				if col == s.tabs.Prev(col) || col <= 0 {
					break
				}
			}

			if cbt > 0 {
				seq = appendCSI(seq, cbt, 'Z')
				n = col - tx
			}
		}

		if useBackspace && n < min(cost, csiLen(n)) {
			return appendRepeat(seq, '\b', n), -1
		}
	}

	if csiLen(n) < cost {
		return appendCSI(seq, n, relative), -1
	}
	seq = append(seq, "\x1b["...)
	seq = strconv.AppendInt(seq, int64(tx+1), 10)
	return append(seq, column), -1
}

// appendCells appends the content of the n cells of the frame at x, y, which
// moves the cursor over them, if that takes less than limit bytes and no other
// pen than the cursor has.
func (s *TerminalRenderer) appendCells(seq []byte, x, y, n, limit int) (_ []byte, ok bool) {
	limit += len(seq)
	for _, c := range s.frame[y].cells[x : x+n] {
		if c.isWidePlaceholder() {
			continue
		}
		if c.pen() != s.cur.pen {
			return nil, false
		}
		if symbol := c & runeMask; c&clusterFlag != 0 {
			seq = append(seq, s.book.clusters[symbol].content...)
		} else if symbol != 0 {
			seq = utf8.AppendRune(seq, rune(symbol))
		}
		if len(seq) >= limit {
			return nil, false
		}
	}
	return seq, true
}

// shortestMove returns the cursor movement sequence to move the cursor to the
// specified position.
// When overwrite is true, this will try to optimize the sequence by using the
// screen cells values to move the cursor instead of using escape sequences.
//
// It is safe to call this function with a nil [Buffer]. In that case, it won't
// use any optimizations that require the new buffer such as overwrite.
//
// It also returns the column of row y the sequence starts writing cells at to
// overwrite them, or -1 if it writes none. The sequence is valid until the next
// call.
func (s *TerminalRenderer) shortestMove(newbuf *RenderBuffer, x, y int, overwrite bool) (seq []byte, from int) {
	fx, fy := s.cur.X, s.cur.Y
	from = -1
	seq, try := s.moveBufs[0][:0], s.moveBufs[1][:0]

	if !s.flags.Contains(tRelativeCursor) {
		width := -1 // Use -1 to indicate that we don't know the width of the screen.
		if s.tabs != nil {
			width = s.tabs.Width()
		}
		if newbuf != nil && width == -1 {
			// Even though this might not be accurate, we can use the new
			// buffer width as a fallback. Technically, if the new buffer
			// didn't have the width of the terminal, this would give us a
			// wrong result from [notLocal].
			width = newbuf.Width()
		}
		// Method #0: Use [ansi.CUP] if the distance is long.
		seq = appendCUP(seq, x, y)
		if fx == -1 || fy == -1 || width == -1 || notLocal(width, fx, fy, x, y) {
			s.moveBufs[0] = seq
			return seq, from
		}
	}

	// Optimize based on options.
	trials := 0
	if s.caps.Contains(capHT) {
		trials |= 2 // 0b10 in binary
	}
	if s.caps.Contains(capBS) {
		trials |= 1 // 0b01 in binary
	}

	// Try all possible combinations of hard tabs and backspace optimizations.
	for i := 0; i <= trials; i++ {
		// Skip combinations that are not enabled.
		if i & ^trials != 0 {
			continue
		}

		useHardTabs := i&2 != 0
		useBackspace := i&1 != 0
		var at int

		// Method #1: Use local movement sequences.
		try, at = s.appendRelativeMove(try[:0], newbuf, fx, fy, x, y, overwrite, useHardTabs, useBackspace)
		if (i == 0 && len(seq) == 0) || len(try) < len(seq) {
			seq, try, from = try, seq, at
		}

		// Method #2: Use [ansi.CR] and local movement sequences.
		try = append(try[:0], '\r')
		try, at = s.appendRelativeMove(try, newbuf, 0, fy, x, y, overwrite, useHardTabs, useBackspace)
		if len(try) < len(seq) {
			seq, try, from = try, seq, at
		}

		if !s.flags.Contains(tRelativeCursor) {
			// Method #3: Use [ansi.CursorHomePosition] and local movement sequences.
			try = append(try[:0], ansi.CursorHomePosition...)
			try, at = s.appendRelativeMove(try, newbuf, 0, 0, x, y, overwrite, useHardTabs, useBackspace)
			if len(try) < len(seq) {
				seq, try, from = try, seq, at
			}
		}
	}

	s.moveBufs = [2][]byte{seq, try}
	return seq, from
}

// xtermCaps returns whether the terminal is xterm-like. This means that the
// terminal supports ECMA-48 and ANSI X3.64 escape sequences.
// xtermCaps returns a list of control sequence capabilities for the given
// terminal type. This only supports a subset of sequences that can
// be different among terminals.
// NOTE: A hybrid approach would be to support Terminfo databases for a full
// set of capabilities.
func xtermCaps(termtype string) (v capabilities) {
	parts := strings.Split(termtype, "-")
	if len(parts) == 0 {
		return v
	}

	switch parts[0] {
	case
		"contour",
		"foot",
		"ghostty",
		"kitty",
		"rio",
		"st",
		"tmux",
		"wezterm":
		v = allCaps
	case "xterm":
		switch {
		case len(parts) > 1 && parts[1] == "ghostty":
			fallthrough
		case len(parts) > 1 && parts[1] == "kitty":
			fallthrough
		case len(parts) > 1 && parts[1] == "rio":
			// These terminals can be defined as xterm- variants for
			// compatibility with applications that check for xterm.
			v = allCaps
		default:
			// NOTE: We exclude capHPA from allCaps because terminals like
			// Konsole don't support it. Xterm terminfo defines HPA as CHA
			// which means we can use CHA instead of HPA.
			v = allCaps
			v &^= capHPA
			v &^= capCHT
			v &^= capREP
		}
	case "alacritty":
		v = allCaps
		v &^= capCHT // NOTE: alacritty added support for [ansi.CHT] in 2024-12-28 #62d5b13.
	case "screen":
		// See https://www.gnu.org/software/screen/manual/screen.html#Control-Sequences-1
		v = allCaps
		v &^= capREP
	case "linux":
		// See https://man7.org/linux/man-pages/man4/console_codes.4.html
		v = capVPA | capCHA | capHPA | capECH | capICH
	}

	return v
}

// resetTouched marks every line as untouched, reusing the records already there
// rather than allocating a new one per line on every render.
func resetTouched(touched []*LineData) {
	for i, ld := range touched {
		if ld == nil {
			touched[i] = &LineData{FirstCell: -1, LastCell: -1}
			continue
		}
		ld.FirstCell, ld.LastCell = -1, -1
	}
}
