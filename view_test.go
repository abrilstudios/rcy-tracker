package main

import (
	"os"
	"reflect"
	"strings"
	"testing"
)

func TestZoomLevels(t *testing.T) {
	if got := zoomLevels(96); !reflect.DeepEqual(got, []int{4, 8, 12, 16, 24, 32, 48, 96}) {
		t.Errorf("96: %v", got)
	}
	if got := zoomLevels(16); !reflect.DeepEqual(got, []int{4, 8, 16}) {
		t.Errorf("16: %v", got)
	}
	if got := zoomLevels(20); !reflect.DeepEqual(got, []int{4, 20}) {
		t.Errorf("20: %v", got)
	}
	for spb, want := range map[int]int{96: 16, 32: 16, 16: 16, 8: 8, 20: 20} {
		if got := defaultRowsPerBar(spb); got != want {
			t.Errorf("default for %d: %d, want %d", spb, got, want)
		}
	}
	if got := nextZoom(96, 16); got != 24 {
		t.Errorf("next after 16: %d", got)
	}
	if got := nextZoom(96, 96); got != 4 {
		t.Errorf("next after 96 wraps: %d", got)
	}
}

// A row of six steps shows a hit on its first step plainly, a later hit with
// its offset, a roll with its count, a held note as a tail and a wheel mark.
func TestSummariseRow(t *testing.T) {
	cells := make([]int, 48)
	for i := range cells {
		cells[i] = -1
	}
	cells[0], cells[9] = 0, 1                 // row 0 on the step; row 1 three steps in
	cells[12], cells[14], cells[16] = 1, 1, 1 // row 2: a roll
	lens := make([]float64, 48)
	lens[16] = 20 // held through rows 3, 4 and 5 (steps 18 to 35)
	vels := make([]int, 48)
	vels[0], vels[9], vels[12] = 127, 43, 90
	bends := make([]bool, 48)
	bends[26] = true
	tr := TrackInfo{BaseNote: 60, Cells: cells, Vels: vels, Lens: lens, Bends: bends, Labels: map[int]string{0: "k", 1: "s"}}
	held := heldSteps(tr)
	want := []rowSummary{
		{hits: 1, idx: 0, offset: 0, vel: 127},
		{hits: 1, idx: 1, offset: 3, vel: 43},
		{hits: 3, idx: 1, offset: 0, vel: 90},
		{tail: true},
		{tail: true, bend: true},
		{tail: true},
		{},
		{},
	}
	var text []string
	for row := 0; row < 8; row++ {
		got := summariseRow(tr, held, row*6, 6)
		if got != want[row] {
			t.Errorf("row %d: %+v, want %+v", row, got, want[row])
		}
		text = append(text, strings.TrimRight(rowText(tr, got), " "))
	}
	wantText := []string{" k   C3", " s+3 C#3", " sx3 C#3", " |", " |      ~", " |", " .   ---", " .   ---"}
	if !reflect.DeepEqual(text, wantText) {
		t.Errorf("text %q\nwant %q", text, wantText)
	}
	for _, s := range wantText {
		if len(pad(s, colW)) != colW {
			t.Errorf("%q does not fit a column", s)
		}
	}
}

func TestWindows(t *testing.T) {
	// 4 bars at 16 rows per bar on a 24-row terminal: 16 grid rows, one bar a page.
	for focus, wantFirst := range map[int]int{0: 0, 15: 0, 16: 16, 40: 32, 63: 48} {
		first, count := rowWindow(focus, 64, 16, 24-chromeRows)
		if first != wantFirst || count != 16 {
			t.Errorf("focus %d: window %d+%d, want %d+16", focus, first, count, wantFirst)
		}
	}
	// One row per step at 96: a bar does not fit, so it pages by rows.
	if first, count := rowWindow(100, 192, 96, 16); first != 96 || count != 16 {
		t.Errorf("row paging: %d+%d", first, count)
	}
	if first, count := rowWindow(5, 8, 8, 16); first != 0 || count != 8 {
		t.Errorf("everything fits: %d+%d", first, count)
	}
	// 16 tracks in 80 columns: six columns of 12 after the 6-column gutter.
	if first, count := trackWindow(0, 16, 80); first != 0 || count != 6 {
		t.Errorf("tracks: %d+%d", first, count)
	}
	if first, count := trackWindow(13, 16, 80); first != 12 || count != 4 {
		t.Errorf("last page of tracks: %d+%d", first, count)
	}
}

// The shipped 96-step preset loads and its rows are as long as its grid.
func TestNinetySixPreset(t *testing.T) {
	p, err := loadPreset("presets/ninety-six.json")
	if err != nil {
		t.Fatal(err)
	}
	for _, tr := range p.Tracks {
		for _, rows := range [][]string{tr.Bars, tr.Vel, tr.Len} {
			for _, r := range rows {
				if len(r) != 96 {
					t.Errorf("track %s: row of %d characters", tr.Name, len(r))
				}
			}
		}
	}
}

// A downloaded build has no presets folder beside it: bare names must resolve
// to the presets compiled into the binary, and a save must land in the working
// directory, where the next run finds it ahead of the built-in copy.
func TestBuiltinPresetLoadsWithoutPresetsFolder(t *testing.T) {
	dir := t.TempDir()
	old, _ := os.Getwd()
	if err := os.Chdir(dir); err != nil {
		t.Fatal(err)
	}
	defer os.Chdir(old)

	p, err := loadPreset("ninety-six")
	if err != nil {
		t.Fatalf("built-in preset did not load: %v", err)
	}
	if p.StepsPerBar != 96 {
		t.Fatalf("steps per bar = %d, want 96", p.StepsPerBar)
	}
	path, err := resolvePresetPath("ninety-six")
	if err != nil || path != "ninety-six.json" {
		t.Fatalf("save path = %q, %v; want ninety-six.json in the working directory", path, err)
	}
	found := false
	for _, n := range listPresets() {
		found = found || n == "ninety-six"
	}
	if !found {
		t.Fatal("built-in preset missing from the list")
	}

	p.BPM = 123
	if err := writePreset(path, p); err != nil {
		t.Fatal(err)
	}
	again, err := loadPreset("ninety-six")
	if err != nil || again.BPM != 123 {
		t.Fatalf("saved copy not preferred over the built-in: bpm %v, err %v", again.BPM, err)
	}
	if _, err := loadPreset("no-such-preset"); err == nil {
		t.Fatal("unknown preset loaded")
	}
}
