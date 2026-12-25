package uv

import "math/bits"

// hashmap counts the lines of one hash on the screen and in the frame.
type hashmap struct {
	value              uint64
	oldcount, newcount int32
	oldindex, newindex int32
}

// The value used to indicate lines created by insertions and scrolls.
const newIndex = -1

// updateHashmap finds the line of the screen each line of the frame was at, and
// puts it in oldnum. It returns false when no line moved.
func (s *TerminalRenderer) updateHashmap() bool {
	// A line that moved changes both the place it left and the one it took.
	changed := 0
	for i, r := range s.frame {
		s.oldnum[i] = newIndex // init old indices slice
		if r.hash != s.screen[i].hash {
			changed++
		}
	}
	if changed < 2 {
		return false
	}

	// Open addressing, at most half full, with the highest bits of the hash
	// as the place to start from.
	height := len(s.frame)
	size := 1 << bits.Len(uint(4*height))
	if len(s.hashtab) != size {
		s.hashtab = make([]hashmap, size)
	}
	clear(s.hashtab)
	entry := func(hash uint64) *hashmap {
		i := bits.RotateLeft64(hash, bits.Len(uint(size))-1) & uint64(size-1)
		for {
			e := &s.hashtab[i]
			if e.oldcount+e.newcount == 0 || e.value == hash {
				e.value = hash
				return e
			}
			i = (i + 1) & uint64(size-1)
		}
	}
	for i := range height {
		e := entry(s.screen[i].hash)
		e.oldcount++
		e.oldindex = int32(i)
	}
	for i := range height {
		e := entry(s.frame[i].hash)
		e.newcount++
		e.newindex = int32(i)
	}

	// Mark line pair corresponding to unique hash pairs.
	moved := false
	for i, r := range s.frame {
		if r.hash == s.screen[i].hash {
			continue
		}
		if e := entry(r.hash); e.oldcount == 1 && e.newcount == 1 {
			s.oldnum[i] = int(e.oldindex)
			moved = true
		}
	}
	if !moved {
		return false
	}

	s.growHunks()

	// Eliminate bad or impossible shifts. This includes removing those hunks
	// which could not grow because of conflicts, as well those which are to be
	// moved too far, they are likely to destroy more than carry.
	for i := 0; i < height; {
		var start, shift, size int
		for i < height && s.oldnum[i] == newIndex {
			i++
		}
		if i >= height {
			break
		}
		start = i
		shift = s.oldnum[i] - i
		i++
		for i < height && s.oldnum[i] != newIndex && s.oldnum[i]-i == shift {
			i++
		}
		size = i - start
		if size < 3 || size+min(size/8, 2) < abs(shift) {
			for start < i {
				s.oldnum[start] = newIndex
				start++
			}
		}
	}

	// After clearing invalid hunks, try grow the rest.
	s.growHunks()
	return true
}

func (s *TerminalRenderer) growHunks() {
	var (
		backLimit    int // limits for cells to fill
		backRefLimit int // limit for references
		i            int
		nextHunk     int
	)

	height := len(s.frame)
	for i < height && s.oldnum[i] == newIndex {
		i++
	}
	for ; i < height; i = nextHunk {
		var (
			forwardLimit    int
			forwardRefLimit int
			end             int
			start           = i
			shift           = s.oldnum[i] - i
		)

		// get forward limit
		i = start + 1
		for i < height &&
			s.oldnum[i] != newIndex &&
			s.oldnum[i]-i == shift {
			i++
		}

		end = i
		for i < height && s.oldnum[i] == newIndex {
			i++
		}

		nextHunk = i
		forwardLimit = i
		if i >= height || s.oldnum[i] >= i {
			forwardRefLimit = i
		} else {
			forwardRefLimit = s.oldnum[i]
		}

		i = start - 1

		// grow back
		if shift < 0 {
			backLimit = backRefLimit + (-shift)
		}
		for i >= backLimit {
			if s.frame[i].hash == s.screen[i+shift].hash ||
				s.costEffective(i+shift, i, shift < 0) {
				s.oldnum[i] = i + shift
			} else {
				break
			}
			i--
		}

		i = end
		// grow forward
		if shift > 0 {
			forwardLimit = forwardRefLimit - shift
		}
		for i < forwardLimit {
			if s.frame[i].hash == s.screen[i+shift].hash ||
				s.costEffective(i+shift, i, shift > 0) {
				s.oldnum[i] = i + shift
			} else {
				break
			}
			i++
		}

		backLimit = i
		backRefLimit = backLimit
		if shift > 0 {
			backRefLimit += shift
		}
	}
}

// costEffective returns true if the cost of moving line 'from' to line 'to' seems to be
// cost effective. 'blank' indicates whether the line 'to' would become blank.
func (s *TerminalRenderer) costEffective(from, to int, blank bool) bool {
	if from == to {
		return false
	}

	newFrom := s.oldnum[from]
	if newFrom == newIndex {
		newFrom = from
	}

	// On the left side of >= is the cost before moving. On the right side --
	// cost after moving.

	// Calculate costs before moving.
	var costBeforeMove int
	if blank {
		// Cost of updating blank line at destination.
		costBeforeMove = s.updateCostBlank(s.frame[to])
	} else {
		// Cost of updating exiting line at destination.
		costBeforeMove = updateCost(s.screen[to], s.frame[to])
	}

	// Add cost of updating source line
	costBeforeMove += updateCost(s.screen[newFrom], s.frame[from])

	// Calculate costs after moving.
	var costAfterMove int
	if newFrom == from {
		// Source becomes blank after move
		costAfterMove = s.updateCostBlank(s.frame[from])
	} else {
		// Source gets updated from another line
		costAfterMove = updateCost(s.screen[newFrom], s.frame[from])
	}

	// Add cost of moving source line to destination
	costAfterMove += updateCost(s.screen[from], s.frame[to])

	// Return true if moving is cost effective (costs less or equal)
	return costBeforeMove >= costAfterMove
}

func updateCost(from, to *row) (cost int) {
	if from == to {
		return 0
	}
	for i, c := range from.cells {
		if c != to.cells[i] {
			cost++
		}
	}
	return
}

func (s *TerminalRenderer) updateCostBlank(to *row) (cost int) {
	// This assumes bce capability.
	blank := s.clearBlank()
	for _, c := range to.cells {
		if c != blank {
			cost++
		}
	}
	return
}
