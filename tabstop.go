package uv

import "math/bits"

// DefaultTabInterval is the default tab interval.
const DefaultTabInterval = 8

// TabStops represents horizontal line tab stops.
type TabStops struct {
	stops    []int // a bit for each column, eight of them in one
	interval int
	width    int
}

// NewTabStops creates a new set of tab stops from a number of columns and an
// interval.
func NewTabStops(width, interval int) *TabStops {
	ts := new(TabStops)
	ts.interval = interval
	ts.width = width
	ts.stops = make([]int, (width+(interval-1))/interval)
	ts.init(0, width)
	return ts
}

// DefaultTabStops creates a new set of tab stops with the default interval.
func DefaultTabStops(cols int) *TabStops {
	return NewTabStops(cols, DefaultTabInterval)
}

// Resize resizes the tab stops to the given width.
func (ts *TabStops) Resize(width int) {
	if width == ts.width {
		return
	}

	if width < ts.width {
		size := (width + (ts.interval - 1)) / ts.interval
		ts.stops = ts.stops[:size]
	} else {
		size := (width - ts.width + (ts.interval - 1)) / ts.interval
		ts.stops = append(ts.stops, make([]int, size)...)
	}

	ts.init(ts.width, width)
	ts.width = width
}

// Width returns the width of the screen that the tab stops are set for.
func (ts *TabStops) Width() int {
	return ts.width
}

// IsStop returns true if the given column is a tab stop.
func (ts TabStops) IsStop(col int) bool {
	mask := ts.mask(col)
	i := col >> 3
	if i < 0 || i >= len(ts.stops) {
		return false
	}
	return ts.stops[i]&mask != 0
}

// Next returns the next tab stop after the given column.
func (ts TabStops) Next(col int) int {
	return ts.Find(col, 1)
}

// Prev returns the previous tab stop before the given column.
func (ts TabStops) Prev(col int) int {
	return ts.Find(col, -1)
}

// Find returns the prev/next tab stop before/after the given column and delta.
// If delta is positive, it returns the next tab stop after the given column.
// If delta is negative, it returns the previous tab stop before the given column.
// If delta is zero, it returns the given column.
func (ts TabStops) Find(col, delta int) int {
	for ; delta > 0 && col < ts.width-1; delta-- {
		col = ts.next(col)
	}
	for ; delta < 0 && col > 0; delta++ {
		col = ts.prev(col)
	}
	return col
}

// next returns the first tab stop after col, or the last column.
func (ts *TabStops) next(col int) int {
	col = max(col+1, 0)
	for i := col >> 3; i < len(ts.stops); i++ {
		if stops := ts.stops[i] >> (col & 7); stops != 0 {
			return min(col+bits.TrailingZeros(uint(stops)), ts.width-1) //nolint:gosec
		}
		col = (i + 1) << 3
	}
	return ts.width - 1
}

// prev returns the last tab stop before col, or the first column.
func (ts *TabStops) prev(col int) int {
	col = min(col, len(ts.stops)<<3) - 1
	for i := col >> 3; i >= 0; i-- {
		if stops := ts.stops[i] & (2<<(col&7) - 1); stops != 0 {
			return i<<3 + bits.Len(uint(stops)) - 1 //nolint:gosec
		}
		col = i<<3 - 1
	}
	return 0
}

// Set adds a tab stop at the given column.
func (ts *TabStops) Set(col int) {
	mask := ts.mask(col)
	ts.stops[col>>3] |= mask
}

// Reset removes the tab stop at the given column.
func (ts *TabStops) Reset(col int) {
	mask := ts.mask(col)
	ts.stops[col>>3] &= ^mask
}

// Clear removes all tab stops.
func (ts *TabStops) Clear() {
	ts.stops = make([]int, len(ts.stops))
}

// mask returns the mask for the given column.
func (ts *TabStops) mask(col int) int {
	return 1 << (col & 7)
}

// init initializes the tab stops starting from col until width.
func (ts *TabStops) init(col, width int) {
	for x := col; x < width; x++ {
		if x%ts.interval == 0 {
			ts.Set(x)
		} else {
			ts.Reset(x)
		}
	}
}
