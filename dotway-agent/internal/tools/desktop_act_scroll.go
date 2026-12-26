package tools

import (
	"image"
	"math"
	"math/bits"
)

// actScrollMoved reports whether the content around (x, y) moved the way a
// scroll by dy would move it. It is a port of scrollMoved in OpenSky's
// app/controls/outcome.js (MIT, see third_party/OpenSky-LICENSE).
//
// The picture is cut into narrow columns. Each short piece of a row that
// changed is looked up in the other picture and votes for how far it moved.
// A piece that fits nearly everywhere says nothing. Looking up and down from
// the pointer, a list ends where something clearly stayed.
func actScrollMoved(before, after *image.RGBA, x, y float64, dy int) bool {
	if before == nil || after == nil || before.Rect != after.Rect || dy == 0 ||
		x < 0 || y < 0 || x > 1000 || y > 1000 {
		return false
	}
	s := &actScroll{width: before.Rect.Dx(), height: before.Rect.Dy(), before: before, after: after}
	if s.width < 32 || s.height < 32 {
		return false
	}
	s.cx = int(math.Round(x * float64(s.width-1) / 1000))
	s.cy = int(math.Round(y * float64(s.height-1) / 1000))
	return s.moved(dy)
}

const (
	actScrollCommon = 40  // a piece that fits in more places is ignored
	actScrollEnough = 100 // this many pieces are plenty to decide
	actScrollStill  = 2   // this many pieces that stayed end the pane
	// The mouse pointer can be in the picture and stays on top of what moves.
	actCursorLeft, actCursorRight, actCursorAbove, actCursorBelow = 12, 24, 16, 28
)

type actScroll struct {
	width, height int
	before, after *image.RGBA
	cx, cy        int

	wide, gap, points int
	farthest          int
	votes             []float64
	columns, parts    []uint32
	now, then         []float64 // possible votes per row
	radius, pace      int
	band              int
	top, bottom       int
	low, high         int
	total             float64
}

// column samples one strip. Neighbouring points use another colour, and rows
// are blurred a little because scaled text can move by half a pixel.
func (s *actScroll) column(img *image.RGBA, left int) []uint8 {
	rows := make([]uint8, s.height*s.points)
	for p := range s.points {
		offset := (left+p*s.gap)*4 + p%3
		for row := range s.height {
			at := func(r int) int { return int(img.Pix[min(s.height-1, max(0, r))*img.Stride+offset]) }
			rows[row*s.points+p] = uint8((at(row-1) + 2*at(row) + at(row+1)) >> 2)
		}
	}
	return rows
}

func (s *actScroll) difference(from []uint8, row int, to []uint8, other int, limit float64) float64 {
	a, b := from[row*s.points:(row+1)*s.points], to[other*s.points:(other+1)*s.points]
	sum := 0
	for p := range a {
		sum += desktopAbsInt(int(a[p]) - int(b[p]))
		if float64(sum) > limit {
			break
		}
	}
	return float64(sum)
}

// flat reports one colour all along, such as a line between two list rows.
func (s *actScroll) flat(from []uint8, row int) bool {
	for p := row*s.points + 3; p < (row+1)*s.points; p++ {
		if desktopAbsInt(int(from[p])-int(from[p-3])) > 6 {
			return false
		}
	}
	return true
}

// places lists how far away a piece of a row fits. nil means it says nothing.
func (s *actScroll) places(from, to []uint8, row int, change float64) []int {
	moved := change >= float64(s.points)*2.2
	limit, near := float64(s.points)*1.3, 4
	if moved {
		limit, near = max(limit, change*0.4), 2
	}
	fits := []int{}
	for other := max(s.top, row-s.farthest); other < min(s.bottom, row+s.farthest+1); other++ {
		if desktopAbsInt(other-row) >= near && s.difference(from, row, to, other, limit) <= limit {
			if fits = append(fits, other-row); len(fits) > actScrollCommon {
				return nil
			}
		}
	}
	return fits
}

func (s *actScroll) worth(from []uint8, row int, fits []int) float64 {
	weight := 1.0
	if s.flat(from, row) {
		weight = 0.1 // lines between rows all look alike
	}
	return weight / float64(max(1, len(fits)))
}

// look compares one column up and down from the pointer and reports whether
// it stayed.
func (s *actScroll) look(left int, bit uint32) bool {
	before, after := s.column(s.before, left), s.column(s.after, left)
	type change struct {
		row  int
		size float64
	}
	var changed []change
	ends := [2]int{s.top, s.bottom}
	covered := left <= s.cx+actCursorRight && left+s.wide > s.cx-actCursorLeft
	var stayed, around, went float64
	for side, way := range [2]int{-1, 1} {
		quiet, edge := 0.0, -1
		row := s.cy
		if side == 0 {
			row -= s.pace
		}
		for i := 0; desktopAbsInt(row-s.cy) <= s.radius && row >= s.top && row < s.bottom; i, row = i+1, row+way*s.pace {
			if covered && row >= s.cy-actCursorAbove && row <= s.cy+actCursorBelow {
				continue
			}
			size := s.difference(after, row, before, row, math.Inf(1))
			if size >= float64(s.points)*2.2 {
				stayed += quiet
				quiet, edge = 0, -1
				changed = append(changed, change{row, size})
				s.low, s.high = min(s.low, row), max(s.high, row+s.pace)
				continue
			}
			if i%2 != 0 {
				continue
			}
			fits := s.places(after, before, row, size)
			if fits == nil {
				continue
			}
			if edge < 0 {
				edge = row
			}
			if quiet += s.worth(after, row, fits); quiet < actScrollStill {
				continue
			}
			ends[side] = edge
			if side == 0 {
				ends[side]++
			}
			break
		}
		around += quiet
	}
	// Beside the short words of a small list, what is around it shows the most.
	if s.total == 0 && float64(ends[1]-ends[0]) >= float64(s.height)*0.1 {
		s.top, s.bottom = ends[0], ends[1]
	} else {
		stayed += around
	}
	for _, c := range changed {
		for _, d := range []struct {
			from, to []uint8
			sign     int
			weights  []float64
		}{{after, before, 1, s.now}, {before, after, -1, s.then}} {
			fits := s.places(d.from, d.to, c.row, c.size)
			if fits == nil {
				continue
			}
			weight := s.worth(d.from, c.row, fits)
			went += weight
			s.total += weight
			d.weights[c.row] += weight
			for _, shift := range fits {
				at := shift*d.sign + s.farthest
				s.votes[at] += weight
				s.columns[at] |= bit
				was := c.row
				if d.sign > 0 {
					was += shift
				}
				s.parts[at] |= 1 << (was / s.band % 31)
			}
		}
	}
	return stayed >= 1 && stayed > went
}

func (s *actScroll) sum(weights []float64, first, last int) float64 {
	total := 0.0
	for row := max(0, first); row < min(s.height, last); row++ {
		total += weights[row]
	}
	return total
}

// best finds the strongest shift one way. Text and images must reappear
// together in several parts and columns.
func (s *actScroll) best(direction int) (score, share float64) {
	distance := 0
	at := func(values []uint32, i int) uint32 {
		if i < 0 || i >= len(values) {
			return 0
		}
		return values[i]
	}
	for shift := 2; shift <= min(s.farthest, int(float64(s.high-s.low)*0.88)); shift++ {
		i := s.farthest + shift*direction
		near := s.votes[i]
		if next := i + direction; next >= 0 && next < len(s.votes) {
			near += s.votes[next]
		}
		if near > score && bits.OnesCount32(s.columns[i]|at(s.columns, i+direction)) >= 2 &&
			bits.OnesCount32(s.parts[i]|at(s.parts, i+direction)) >= 3 {
			score, distance = near, shift*direction
		}
	}
	possible := s.sum(s.now, s.low-distance, s.high-distance) + s.sum(s.then, s.low+distance, s.high+distance)
	if possible == 0 {
		return score, 0
	}
	return score, score / possible
}

func (s *actScroll) moved(dy int) bool {
	s.wide = max(8, s.width/34)
	s.gap = max(1, s.wide/16)
	s.points = s.wide / s.gap
	s.farthest = int(float64(s.height) * 0.88)
	s.votes = make([]float64, 2*s.farthest+1)
	s.columns, s.parts = make([]uint32, len(s.votes)), make([]uint32, len(s.votes))
	s.now, s.then = make([]float64, s.height), make([]float64, s.height)
	s.radius = int(math.Ceil(float64(s.height) * 0.38))
	s.pace = max(1, int(math.Round(float64(s.height)/270)))
	s.band = s.pace * 4
	s.bottom, s.low = s.height, s.height

	// Start at the pointer and look outward. Whatever stayed belongs to
	// another pane, or to one that did not scroll.
	start := min(s.width-s.wide, max(0, s.cx-s.wide/2))
	if s.look(start, 1) {
		return false
	}
	open := [2]bool{true, true}
	rooms := [2][2]int{{s.top, s.bottom}, {s.top, s.bottom}}
	for i := 1; (open[0] || open[1]) && (i <= 2 || s.total < actScrollEnough); i++ {
		for side, way := range [2]int{-1, 1} {
			left := start + way*i*s.wide
			if s.total == 0 {
				s.top, s.bottom = rooms[side][0], rooms[side][1]
			}
			open[side] = open[side] && left >= 0 && left+s.wide <= s.width && !s.look(left, 1<<(1+(2*i+side)%30))
			if s.total == 0 {
				rooms[side] = [2]int{s.top, s.bottom}
			}
		}
	}
	// Close to where the search ended, it could go on after a blank line.
	if float64(s.low) < float64(s.cy)-float64(s.radius)*0.7 {
		s.low = s.top
	}
	if float64(s.high) > float64(s.cy)+float64(s.radius)*0.7 {
		s.high = s.bottom
	}
	// Reject periodic patterns and motion in the opposite direction.
	way := 1
	if dy < 0 {
		way = -1
	}
	score, share := s.best(way)
	against, againstShare := s.best(-way)
	return score >= 5 && share >= 0.4 && score*share > against*againstShare*3
}
