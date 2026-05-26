package main

import (
	"path/filepath"
	"reflect"
	"testing"
)

// Save -> reload reproduces the same bars for a single-track preset.
func TestSaveRoundTripSingleTrack(t *testing.T) {
	src := "../../presets/tracker/06_original_nuttah.json"
	p, err := loadPreset(src)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	want := p.trackSpecs()[0].Bars

	tmp := filepath.Join(t.TempDir(), "rt.json")
	seq := NewSequencer(destination{}, p, tmp)
	if _, err := seq.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	reloaded, err := loadPreset(tmp)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	got := reloaded.trackSpecs()[0].Bars
	if !reflect.DeepEqual(got, want) {
		t.Errorf("bars changed:\n got  %v\n want %v", got, want)
	}
	if reloaded.StepsPerBar != p.StepsPerBar {
		t.Errorf("spb %d -> %d", p.StepsPerBar, reloaded.StepsPerBar)
	}
}

// Editing a cell then saving reflects the edit; unlabeled indices use entry keys.
func TestEditAndSaveGlyphs(t *testing.T) {
	p := &Preset{
		Name: "t", BPM: 172, StepsPerBar: 8,
		BaseNote: 36, Channel: 0,
		Pieces: map[string]int{"k": 0, "s": 1},
		Bars:   []string{"k.s....."},
	}
	tmp := filepath.Join(t.TempDir(), "e.json")
	seq := NewSequencer(destination{}, p, tmp)
	seq.SetCell(0, 4, 9) // track 0, step 4, index 9 -> entry key 'a'
	if _, err := seq.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	reloaded, _ := loadPreset(tmp)
	bars := reloaded.trackSpecs()[0].Bars
	if bars[0] != "k.s.a..." {
		t.Errorf("got %q want %q", bars[0], "k.s.a...")
	}
}

// Multi-track preset: both tracks load with correct channels/notes.
func TestMultiTrackLoad(t *testing.T) {
	p := &Preset{
		Name: "m", BPM: 172, StepsPerBar: 8,
		Tracks: []TrackSpec{
			{Name: "drums", Channel: 0, BaseNote: 36, Pieces: map[string]int{"k": 0}, Bars: []string{"k......."}},
			{Name: "bass", Channel: 1, BaseNote: 28, Pieces: map[string]int{"1": 0}, Bars: []string{"1......."}},
		},
	}
	seq := NewSequencer(destination{}, p, "")
	if seq.NumTracks() != 2 {
		t.Fatalf("tracks = %d, want 2", seq.NumTracks())
	}
	snap := seq.Snapshot()
	if snap[0].Channel != 0 || snap[1].Channel != 1 {
		t.Errorf("channels: %d, %d", snap[0].Channel, snap[1].Channel)
	}
	if snap[0].Cells[0] != 0 || snap[1].Cells[0] != 0 {
		t.Errorf("step 0 not set on both tracks")
	}
	if snap[1].BaseNote != 28 {
		t.Errorf("bass base note %d, want 28", snap[1].BaseNote)
	}
}
