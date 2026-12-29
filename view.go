package main

import (
	"fmt"
	"os/exec"
	"sort"
	"strings"
)

// The terminal view. It only reads sequencer state; nothing here changes what
// is sent.

// preferredRowsPerBar is the zoom the view opens at when the grid allows it.
// Default: 16, a row per sixteenth, the resolution a break is usually read at.
const preferredRowsPerBar = 16

// Velocity display thresholds. A hit at or above accentVelocity is drawn bold,
// at or below ghostVelocity dim. Heuristics for display only: levels 8 and 9 of
// a vel row (113, 127) are accents, levels 1 to 4 (15 to 57) are ghosts.
const (
	accentVelocity = 113
	ghostVelocity  = 57
)

// Fallback terminal size when it cannot be read: the classic 80 by 24.
const (
	fallbackRows = 24
	fallbackCols = 80
)

// chromeRows is the number of rows the view uses besides the grid: four header
// rows and three footer rows, plus one spare so the last line does not scroll.
const chromeRows = 8

// zoomLevels lists the rows-per-bar choices for a grid: the usual musical
// divisions that divide it evenly, and the grid itself (one row per step).
func zoomLevels(spb int) []int {
	if spb < 1 {
		return []int{1}
	}
	set := map[int]bool{spb: true}
	for _, d := range []int{4, 8, 12, 16, 24, 32, 48} {
		if d < spb && spb%d == 0 {
			set[d] = true
		}
	}
	out := make([]int, 0, len(set))
	for d := range set {
		out = append(out, d)
	}
	sort.Ints(out)
	return out
}

// defaultRowsPerBar is preferredRowsPerBar when the grid is a multiple of it,
// otherwise one row per step.
func defaultRowsPerBar(spb int) int {
	if spb > preferredRowsPerBar && spb%preferredRowsPerBar == 0 {
		return preferredRowsPerBar
	}
	if spb < 1 {
		return 1
	}
	return spb
}

// nextZoom returns the level after cur, wrapping round.
func nextZoom(spb, cur int) int {
	levels := zoomLevels(spb)
	for i, d := range levels {
		if d == cur {
			return levels[(i+1)%len(levels)]
		}
	}
	return levels[0]
}

// rowSummary is what one view row says about one track: the hits among the
// steps the row stands for.
type rowSummary struct {
	hits   int  // hits in the row
	idx    int  // piece index of the first hit
	offset int  // steps from the row's first step to the first hit
	vel    int  // velocity of the first hit
	bend   bool // a pitch wheel value is sent somewhere in the row
	tail   bool // no hit, but an earlier note is still held at the row's first step
}

// heldSteps marks the steps that lie under a note started earlier in the
// pattern: after its hit and before its end. Holds that wrap round the loop are
// not drawn.
func heldSteps(t TrackInfo) []bool {
	out := make([]bool, len(t.Cells))
	end := 0.0
	for i, c := range t.Cells {
		if c >= 0 {
			end = 0
			if i < len(t.Lens) {
				end = float64(i) + t.Lens[i]
			}
			continue
		}
		out[i] = float64(i) < end
	}
	return out
}

// summariseRow describes steps [start, start+g) of a track.
func summariseRow(t TrackInfo, held []bool, start, g int) rowSummary {
	var r rowSummary
	for s := start; s < start+g && s < len(t.Cells); s++ {
		if s < len(t.Bends) && t.Bends[s] {
			r.bend = true
		}
		if t.Cells[s] < 0 {
			continue
		}
		if r.hits == 0 {
			r.idx, r.offset = t.Cells[s], s-start
			if s < len(t.Vels) {
				r.vel = t.Vels[s]
			}
		}
		r.hits++
	}
	if r.hits == 0 && start < len(held) {
		r.tail = held[start]
	}
	return r
}

// rowText renders a summary into a column: glyph, then "+n" when the hit sits n
// steps into the row or "xn" when the row holds n hits, then the note name, and
// "~" when the wheel moves.
func rowText(t TrackInfo, r rowSummary) string {
	wheel := " "
	if r.bend {
		wheel = "~"
	}
	switch {
	case r.hits == 0 && r.tail:
		return pad(" |      "+wheel, colW)
	case r.hits == 0:
		return pad(" .   ---"+wheel, colW)
	}
	g := t.Labels[r.idx]
	if g == "" {
		g = "?"
	}
	mark := "  "
	switch {
	case r.hits > 1:
		mark = fmt.Sprintf("x%d", r.hits)
	case r.offset > 0:
		mark = fmt.Sprintf("+%d", r.offset)
	}
	return pad(fmt.Sprintf(" %s%-3s%-4s%s", g, mark, noteName(t.BaseNote+r.idx), wheel), colW)
}

// rowWindow picks which view rows to draw: `avail` rows at most, containing
// focusRow. When whole bars fit, the window starts on a bar line and pages a
// screenful of bars at a time; otherwise it pages by rows.
func rowWindow(focusRow, totalRows, rowsPerBar, avail int) (first, count int) {
	if avail < 1 {
		avail = 1
	}
	if totalRows <= avail {
		return 0, totalRows
	}
	page := avail
	if rowsPerBar > 0 && rowsPerBar <= avail {
		page = avail / rowsPerBar * rowsPerBar
	}
	first = focusRow / page * page
	count = page
	if first+count > totalRows {
		count = totalRows - first
	}
	return first, count
}

// trackWindow picks which tracks to draw so the columns fit `cols`, containing
// the cursor track.
func trackWindow(curTrack, nTracks, cols int) (first, count int) {
	fit := (cols - 6) / (colW + 1)
	if fit < 1 {
		fit = 1
	}
	if nTracks <= fit {
		return 0, nTracks
	}
	first = curTrack / fit * fit
	count = fit
	if first+count > nTracks {
		count = nTracks - first
	}
	return first, count
}

// clip cuts a plain line to the terminal width so it cannot wrap and push the
// grid down.
func clip(s string, cols int) string {
	if r := []rune(s); cols > 0 && len(r) > cols {
		return string(r[:cols])
	}
	return s
}

// termSize reads the terminal's rows and columns through stty, as ttyRaw does.
func termSize() (rows, cols int) {
	out, err := exec.Command("stty", "-f", "/dev/tty", "size").Output()
	if err == nil {
		if n, _ := fmt.Sscanf(strings.TrimSpace(string(out)), "%d %d", &rows, &cols); n == 2 && rows > 0 && cols > 0 {
			return rows, cols
		}
	}
	return fallbackRows, fallbackCols
}
