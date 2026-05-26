package main

import (
	"path/filepath"
	"reflect"
	"testing"
)

// Save -> reload reproduces the same bars (round-trips with the JSON format
// the Python tracker also reads/writes).
func TestSaveRoundTrip(t *testing.T) {
	src := "../../presets/tracker/06_original_nuttah.json"
	p, err := loadPreset(src)
	if err != nil {
		t.Fatalf("load: %v", err)
	}
	cells, labels := p.cells()

	tmp := filepath.Join(t.TempDir(), "rt.json")
	seq := NewSequencer(destination{}, p, cells, labels, tmp)
	if _, err := seq.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}

	reloaded, err := loadPreset(tmp)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !reflect.DeepEqual(reloaded.Bars, p.Bars) {
		t.Errorf("bars changed on round-trip:\n got  %v\n want %v", reloaded.Bars, p.Bars)
	}
	if reloaded.StepsPerBar != p.StepsPerBar || int(reloaded.BPM) != int(p.BPM) {
		t.Errorf("meta changed: spb %d->%d bpm %v->%v",
			p.StepsPerBar, reloaded.StepsPerBar, p.BPM, reloaded.BPM)
	}
}

// Editing a cell then saving reflects the edit; unlabeled indices use entry keys.
func TestEditAndSaveGlyphs(t *testing.T) {
	p := &Preset{
		Name: "t", BPM: 172, BaseNote: 36, Channel: 0, StepsPerBar: 8,
		Pieces: map[string]int{"k": 0, "s": 1},
		Bars:   []string{"k.s....."},
	}
	cells, labels := p.cells()
	tmp := filepath.Join(t.TempDir(), "e.json")
	seq := NewSequencer(destination{}, p, cells, labels, tmp)
	seq.SetCell(4, 9) // index 9 has no label -> entry key 'a'
	out, err := seq.Save()
	if err != nil || out != "e.json" {
		t.Fatalf("save: %v (%s)", err, out)
	}
	reloaded, _ := loadPreset(tmp)
	if reloaded.Bars[0] != "k.s.a..." {
		t.Errorf("got %q want %q", reloaded.Bars[0], "k.s.a...")
	}
	if reloaded.Pieces["a"] != 9 {
		t.Errorf("piece 'a' not recorded: %v", reloaded.Pieces)
	}
}
