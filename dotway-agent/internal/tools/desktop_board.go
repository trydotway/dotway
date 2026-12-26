package tools

import (
	"image"
	"slices"

	"dotway.dev/agent/internal/chess"
)

// A task session looks at a board as a grid of cells and never at anything
// around it. For each cell it needs to know whether something stands there, and
// whether that is light or dark. No model and no library of pictures is needed:
// a piece differs from the corners of its own cell, also when the cell is
// highlighted.

type cellLook struct {
	ink   float64 // part of the middle that differs from the corners
	light float64 // mean brightness of that part, 0 to 255
	tone  [16]uint8
}

const (
	inkOfPiece = 0.10
	tonesDiff  = 14 // mean difference of a cell that changed
)

func readBoard(img *image.RGBA, cols, rows int) []cellLook {
	cells := make([]cellLook, 0, cols*rows)
	size := img.Rect.Size()
	for row := range rows {
		for col := range cols {
			r := image.Rect(col*size.X/cols, row*size.Y/rows, (col+1)*size.X/cols, (row+1)*size.Y/rows).Add(img.Rect.Min)
			cells = append(cells, readCell(img, r))
		}
	}
	return cells
}

func brightness(p []uint8) float64 {
	return 0.299*float64(p[0]) + 0.587*float64(p[1]) + 0.114*float64(p[2])
}

func readCell(img *image.RGBA, r image.Rectangle) cellLook {
	w, h := r.Dx(), r.Dy()
	part := func(x0, y0, x1, y1 int) image.Rectangle { // in percent
		return image.Rect(r.Min.X+w*x0/100, r.Min.Y+h*y0/100, r.Min.X+w*x1/100, r.Min.Y+h*y1/100)
	}
	var ground [3]int
	for channel := range 3 {
		// A letter or a number can stand in one corner, so the middle two count.
		var corners []int
		for _, corner := range []image.Rectangle{part(6, 6, 15, 15), part(85, 6, 94, 15), part(6, 85, 15, 94), part(85, 85, 94, 94)} {
			sum, n := 0, 0
			for y := corner.Min.Y; y < corner.Max.Y; y++ {
				for x := corner.Min.X; x < corner.Max.X; x++ {
					sum += int(img.Pix[img.PixOffset(x, y)+channel])
					n++
				}
			}
			corners = append(corners, sum/max(n, 1))
		}
		slices.Sort(corners)
		ground[channel] = (corners[1] + corners[2]) / 2
	}
	var look cellLook
	middle := part(20, 16, 80, 86)
	ink, light := 0, 0.0
	var tones [16]float64
	var count [16]int
	for y := middle.Min.Y; y < middle.Max.Y; y++ {
		for x := middle.Min.X; x < middle.Max.X; x++ {
			p := img.Pix[img.PixOffset(x, y):]
			b := brightness(p)
			i := (y-middle.Min.Y)*4/middle.Dy()*4 + (x-middle.Min.X)*4/middle.Dx()
			tones[i] += b
			count[i]++
			if abs(int(p[0])-ground[0])+abs(int(p[1])-ground[1])+abs(int(p[2])-ground[2]) > 96 {
				ink++
				light += b
			}
		}
	}
	for i := range tones {
		look.tone[i] = uint8(tones[i] / float64(max(count[i], 1)))
	}
	if area := middle.Dx() * middle.Dy(); area > 0 {
		look.ink = float64(ink) / float64(area)
	}
	if ink > 0 {
		look.light = light / float64(ink)
	}
	return look
}

func abs(n int) int {
	if n < 0 {
		return -n
	}
	return n
}

// changedCells lists the cells that look different.
func changedCells(a, b []cellLook) []int {
	var changed []int
	for i := range a {
		sum := 0
		for j := range a[i].tone {
			sum += abs(int(a[i].tone[j]) - int(b[i].tone[j]))
		}
		if sum/len(a[i].tone) >= tonesDiff {
			changed = append(changed, i)
		}
	}
	return changed
}

// boardCell is the cell of a square on the screen. flipped means that Black
// sits at the bottom.
func boardCell(s chess.Square, flipped bool) int {
	file, rank := int(s)&7, int(s)>>3
	if flipped {
		return rank*8 + 7 - file
	}
	return (7-rank)*8 + file
}

// sideSplit is the brightness between dark and light pieces, learned from a
// position that is known. 0 means that the two cannot be told apart.
func sideSplit(cells []cellLook, p *chess.Position, flipped bool) float64 {
	lightest, darkest := 0.0, 255.0
	for s, c := range p.Board {
		if c == 0 {
			continue
		}
		light := cells[boardCell(chess.Square(s), flipped)].light
		if chess.SideOf(c) == chess.White {
			darkest = min(darkest, light)
		} else {
			lightest = max(lightest, light)
		}
	}
	if darkest-lightest < 20 {
		return 0
	}
	return (darkest + lightest) / 2
}

// wrongSquares lists where the picture does not show the position.
func wrongSquares(cells []cellLook, p *chess.Position, flipped bool, split float64) []string {
	var wrong []string
	for s, c := range p.Board {
		look := cells[boardCell(chess.Square(s), flipped)]
		stands := look.ink >= inkOfPiece
		if stands != (c != 0) || stands && split > 0 && (look.light > split) != (chess.SideOf(c) == chess.White) {
			wrong = append(wrong, chess.Square(s).String())
		}
	}
	return wrong
}
