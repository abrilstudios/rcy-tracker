package main

import (
	"path/filepath"
	"reflect"
	"testing"
	"time"
)

// Save -> reload reproduces the same bars for a single-track preset.
func TestSaveRoundTripSingleTrack(t *testing.T) {
	src := "testdata/example.json"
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

// Pattern bank: a track loads multiple patterns; cycling changes the active one
// (immediately when stopped).
func TestPatternBankCycle(t *testing.T) {
	p := &Preset{
		Name: "p", BPM: 172, StepsPerBar: 8,
		Tracks: []TrackSpec{{
			Name: "drums", Channel: 0, BaseNote: 36,
			Pieces: map[string]int{"k": 0, "s": 1},
			Patterns: []PatternSpec{
				{Name: "main", Bars: []string{"k......."}},
				{Name: "fill", Bars: []string{"s.s.s.s."}},
			},
		}},
	}
	seq := NewSequencer(destination{}, p, "")
	if got := seq.Snapshot()[0]; got.NumPatterns != 2 || got.PatternIdx != 0 || got.PatternName != "main" {
		t.Fatalf("initial: %+v", got)
	}
	seq.CyclePattern(0, 1) // stopped -> applies immediately
	got := seq.Snapshot()[0]
	if got.PatternIdx != 1 || got.PatternName != "fill" {
		t.Errorf("after cycle: idx=%d name=%s", got.PatternIdx, got.PatternName)
	}
	if got.Cells[0] != 1 { // 's' at step 0 in fill
		t.Errorf("active pattern cells not switched: %v", got.Cells)
	}
}

// Sync transport: FA starts (first clock = downbeat = step 0), clocks advance
// steps every 96/stepsPerBar ticks, FC stops.
func TestSyncTransport(t *testing.T) {
	p := &Preset{
		Name: "s", BPM: 172, StepsPerBar: 8, // 8th grid => 12 clocks/step
		BaseNote: 36, Channel: 0,
		Pieces: map[string]int{"k": 0},
		Bars:   []string{"k.k.k.k."},
	}
	seq := NewSequencer(destination{}, p, "")
	ch := make(chan clockEvent, 512)
	go seq.RunSync(ch)

	send := func(ev clockEvent) { ch <- ev; time.Sleep(time.Millisecond) }
	send(clockEvent{status: 0xFA})
	if !seq.Playing() {
		t.Fatal("not playing after FA")
	}
	// 25 clocks: ticks 0..24 -> step boundaries at 0, 12, 24 -> step index 2.
	for i := 0; i < 25; i++ {
		send(clockEvent{status: 0xF8})
	}
	if got := seq.Step(); got != 2 {
		t.Errorf("after 25 clocks expected step 2, got %d", got)
	}
	send(clockEvent{status: 0xFC})
	if seq.Playing() {
		t.Error("still playing after FC")
	}
	close(ch)
}

// NewPattern on a single-pattern track clones it into a 2nd slot and switches.
func TestNewPatternClones(t *testing.T) {
	p := &Preset{
		Name: "n", BPM: 172, StepsPerBar: 8,
		BaseNote: 36, Channel: 0,
		Pieces: map[string]int{"k": 0},
		Bars:   []string{"k...k..."},
	}
	seq := NewSequencer(destination{}, p, "")
	if seq.Snapshot()[0].NumPatterns != 1 {
		t.Fatalf("expected 1 pattern initially")
	}
	seq.NewPattern(0)
	got := seq.Snapshot()[0]
	if got.NumPatterns != 2 {
		t.Fatalf("expected 2 patterns after new, got %d", got.NumPatterns)
	}
	if got.PatternIdx != 1 {
		t.Errorf("not switched to new pattern: idx=%d", got.PatternIdx)
	}
	// clone has identical cells to the source
	if got.Cells[0] != 0 || got.Cells[4] != 0 || got.Cells[1] != -1 {
		t.Errorf("clone cells differ from source: %v", got.Cells)
	}
	// editing the clone must not change the original
	seq.SetCell(0, 1, 0)
	seq.CyclePattern(0, -1) // back to original (stopped -> immediate)
	if seq.Snapshot()[0].Cells[1] != -1 {
		t.Errorf("editing clone leaked into original")
	}
}

// Scenes: cycling a scene sets each track's active pattern from the snapshot.
func TestSceneCycle(t *testing.T) {
	p := &Preset{
		Name: "s", BPM: 172, StepsPerBar: 8,
		Tracks: []TrackSpec{
			{Name: "drums", Channel: 0, BaseNote: 36, Pieces: map[string]int{"k": 0, "s": 1},
				Patterns: []PatternSpec{{Name: "a", Bars: []string{"k......."}}, {Name: "b", Bars: []string{"s......."}}}},
			{Name: "bass", Channel: 1, BaseNote: 28, Pieces: map[string]int{"1": 0, "2": 1},
				Patterns: []PatternSpec{{Name: "x", Bars: []string{"1......."}}, {Name: "y", Bars: []string{"2......."}}}},
		},
		Scenes: []SceneSpec{
			{Name: "A", Active: []int{0, 0}},
			{Name: "B", Active: []int{1, 1}},
		},
	}
	seq := NewSequencer(destination{}, p, "")
	if si := seq.SceneInfo(); si.Count != 2 || si.Idx != 0 {
		t.Fatalf("scene info: %+v", si)
	}
	seq.CycleScene(1) // stopped -> applies immediately
	snap := seq.Snapshot()
	if snap[0].PatternName != "b" || snap[1].PatternName != "y" {
		t.Errorf("scene B not applied: %s, %s", snap[0].PatternName, snap[1].PatternName)
	}
	if seq.SceneInfo().Idx != 1 {
		t.Errorf("scene idx not advanced")
	}
}

// Patterns + scenes survive a save -> reload round-trip.
func TestPatternSceneRoundTrip(t *testing.T) {
	p := &Preset{
		Name: "rt", BPM: 172, StepsPerBar: 8,
		Tracks: []TrackSpec{{
			Name: "drums", Channel: 0, BaseNote: 36, Pieces: map[string]int{"k": 0, "s": 1},
			Patterns: []PatternSpec{{Name: "main", Bars: []string{"k......."}}, {Name: "fill", Bars: []string{"s.s....."}}},
		}},
		Scenes: []SceneSpec{{Name: "A", Active: []int{0}}, {Name: "B", Active: []int{1}}},
	}
	tmp := filepath.Join(t.TempDir(), "rt.json")
	seq := NewSequencer(destination{}, p, tmp)
	if _, err := seq.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	r, err := loadPreset(tmp)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if len(r.Tracks[0].Patterns) != 2 {
		t.Errorf("patterns lost: %d", len(r.Tracks[0].Patterns))
	}
	if len(r.Scenes) != 2 || r.Scenes[1].Name != "B" || !reflect.DeepEqual(r.Scenes[1].Active, []int{1}) {
		t.Errorf("scenes lost: %+v", r.Scenes)
	}
}

type sentMsg struct {
	ts      uint64
	a, b, c byte
}

// capture replaces the sequencer's MIDI output with a recorder.
func capture(seq *Sequencer) *[]sentMsg {
	var out []sentMsg
	seq.send = func(ts uint64, a, b, c byte) { out = append(out, sentMsg{ts, a, b, c}) }
	return &out
}

// A preset with no vel, len, velocity or gate sends note-ons only, at 100.
func TestLegacyPresetSendsNoteOnOnly(t *testing.T) {
	p := &Preset{
		Name: "l", BPM: 165, StepsPerBar: 4, BaseNote: 60, Channel: 2,
		Pieces: map[string]int{"k": 0, "s": 1},
		Bars:   []string{"k.sk"},
	}
	seq := NewSequencer(destination{}, p, "")
	got := capture(seq)
	for i := int64(0); i < 4; i++ {
		seq.emitStep(i, uint64(1000+i*100), 100)
	}
	want := []sentMsg{{1000, 0x92, 60, 100}, {1200, 0x92, 61, 100}, {1300, 0x92, 60, 100}}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("got %v\nwant %v", *got, want)
	}
}

// vel sets velocity per step; len and gate set where the note-off lands.
func TestVelocityAndLength(t *testing.T) {
	p := &Preset{
		Name: "v", BPM: 165, StepsPerBar: 4,
		Tracks: []TrackSpec{{
			Name: "d", Channel: 0, BaseNote: 60, Velocity: 90, Gate: 0.5,
			Pieces: map[string]int{"k": 0},
			Bars:   []string{"kkk."},
			Vel:    []string{"9.3."},
			Len:    []string{".2.."},
		}},
	}
	seq := NewSequencer(destination{}, p, "")
	got := capture(seq)
	const step = 1_000_000.0 // host ticks per step, large so the lead is visible
	lead := uint64(noteOffLeadSec * float64(ticksPerSec()))
	for i := int64(0); i < 4; i++ {
		seq.emitStep(i, uint64(float64(i)*step), step)
	}
	want := []sentMsg{
		{0, 0x90, 60, 127}, {500_000 - lead, 0x80, 60, 0}, // level 9, gate 0.5
		{1_000_000, 0x90, 60, 90}, {3_000_000 - lead, 0x80, 60, 0}, // track velocity, len 2
		{2_000_000, 0x90, 60, 43}, {2_500_000 - lead, 0x80, 60, 0}, // level 3, gate 0.5
	}
	if !reflect.DeepEqual(*got, want) {
		t.Errorf("got %v\nwant %v", *got, want)
	}
}

// A note that lasts exactly one step ends before the same key's next note-on,
// with the timestamps the internal clock produces at an awkward tempo.
func TestNoteOffPrecedesNextNoteOn(t *testing.T) {
	p := &Preset{
		Name: "o", BPM: 165, StepsPerBar: 16, BaseNote: 60,
		Pieces: map[string]int{"k": 0},
		Bars:   []string{"kkkkkkkkkkkkkkkk"},
		Gate:   1,
	}
	seq := NewSequencer(destination{}, p, "")
	got := capture(seq)
	stepTicks := 240.0 / (165.0 * 16) * float64(ticksPerSec())
	next := 123456789.0
	for i := int64(0); i < 2000; i++ {
		seq.emitStep(i, uint64(next), stepTicks)
		next += stepTicks
	}
	var lastOff uint64
	for _, m := range *got {
		switch m.a & 0xF0 {
		case 0x80:
			lastOff = m.ts
		case 0x90:
			if lastOff != 0 && lastOff >= m.ts {
				t.Fatalf("note-off at %d does not precede note-on at %d", lastOff, m.ts)
			}
		}
	}
}

// vel, len, velocity and gate survive save and reload.
func TestVelLenRoundTrip(t *testing.T) {
	p := &Preset{
		Name: "r", BPM: 170, StepsPerBar: 8,
		Tracks: []TrackSpec{{
			Name: "d", Channel: 1, BaseNote: 36, Velocity: 80, Gate: 0.5,
			Pieces: map[string]int{"k": 0, "s": 1},
			Patterns: []PatternSpec{
				{Name: "a", Bars: []string{"k.s.k.s.", "kks.k.s."}, Vel: []string{"9.5.....", ".3......"}, Len: []string{"2.......", "......c."}},
				{Name: "b", Bars: []string{"k......."}},
			},
		}},
	}
	tmp := filepath.Join(t.TempDir(), "vl.json")
	seq := NewSequencer(destination{}, p, tmp)
	if _, err := seq.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	re, err := loadPreset(tmp)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if !reflect.DeepEqual(re.Tracks, p.Tracks) {
		t.Errorf("tracks changed:\n got  %+v\n want %+v", re.Tracks, p.Tracks)
	}
}
