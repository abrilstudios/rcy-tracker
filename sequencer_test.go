package main

import (
	"path/filepath"
	"reflect"
	"strings"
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

	// RunSync reads the channel on its own goroutine, so each check waits for
	// the state it expects instead of sleeping a fixed time: a fixed 1 ms per
	// event was too short on a loaded CI runner. syncTestWait bounds the wait;
	// 2 s is far beyond any healthy run and only ends a test that would hang.
	const syncTestWait = 2 * time.Second
	waitFor := func(cond func() bool) bool {
		deadline := time.Now().Add(syncTestWait)
		for !cond() {
			if time.Now().After(deadline) {
				return false
			}
			time.Sleep(time.Millisecond)
		}
		return true
	}
	ch <- clockEvent{status: 0xFA}
	if !waitFor(seq.Playing) {
		t.Fatal("not playing after FA")
	}
	// 25 clocks: ticks 0..24 -> step boundaries at 0, 12, 24 -> step index 2.
	for i := 0; i < 25; i++ {
		ch <- clockEvent{status: 0xF8}
	}
	if !waitFor(func() bool { return seq.Step() == 2 }) {
		t.Errorf("after 25 clocks expected step 2, got %d", seq.Step())
	}
	ch <- clockEvent{status: 0xFC}
	if !waitFor(func() bool { return !seq.Playing() }) {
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
	seq.mu.Lock()
	seq.manualDispatch = true
	seq.send = func(ts uint64, a, b, c byte) { out = append(out, sentMsg{ts, a, b, c}) }
	seq.mu.Unlock()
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
	seq.drain()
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
	seq.drain()
	want := []sentMsg{ // in timestamp order
		{0, 0x90, 60, 127}, {500_000 - lead, 0x80, 60, 0}, // level 9, gate 0.5
		{1_000_000, 0x90, 60, 90},                                  // track velocity, len 2: would end at step 3,
		{2_000_000 - lead, 0x80, 60, 0},                            // but the same key is struck at step 2, which ends it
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
	seq.drain()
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

// #2: cloning a pattern in a top-level single-track preset and saving keeps
// both patterns with their vel and len rows.
func TestCloneThenSaveTopLevelPreset(t *testing.T) {
	p := &Preset{
		Name: "legacy", BPM: 150, StepsPerBar: 16, BaseNote: 60, Velocity: 90,
		Pieces: map[string]int{"k": 0},
		Bars:   []string{"k....k.........."},
		Vel:    []string{"3....7.........."},
		Len:    []string{"2..............."},
	}
	tmp := filepath.Join(t.TempDir(), "legacy.json")
	seq := NewSequencer(destination{}, p, tmp)
	seq.NewPattern(0)
	if _, err := seq.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	re, err := loadPreset(tmp)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	pats := re.trackSpecs()[0].patternSpecs()
	if len(pats) != 2 {
		t.Fatalf("want 2 patterns, got %d: %+v", len(pats), re)
	}
	for i, ps := range pats {
		if !reflect.DeepEqual(ps.Bars, p.Bars) || !reflect.DeepEqual(ps.Vel, p.Vel) || !reflect.DeepEqual(ps.Len, p.Len) {
			t.Errorf("pattern %d changed: %+v", i, ps)
		}
	}
	if got := re.trackSpecs()[0].Velocity; got != 90 {
		t.Errorf("velocity %d, want 90", got)
	}
}

// #8: a fractional tempo survives save and reload.
func TestFractionalBPMRoundTrip(t *testing.T) {
	p := &Preset{Name: "t", BPM: 165.5, StepsPerBar: 16, BaseNote: 60,
		Pieces: map[string]int{"k": 0}, Bars: []string{"k..............."}}
	tmp := filepath.Join(t.TempDir(), "bpm.json")
	seq := NewSequencer(destination{}, p, tmp)
	if _, err := seq.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	re, err := loadPreset(tmp)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	if re.BPM != 165.5 {
		t.Errorf("bpm %v, want 165.5", re.BPM)
	}
}

// syncPreset is a hit on every step, on key 60 of channel 0.
func syncPreset(spb int, gate float64) *Preset {
	bar := ""
	for i := 0; i < spb; i++ {
		bar += "k"
	}
	return &Preset{Name: "sync", BPM: 150, StepsPerBar: spb, BaseNote: 60, Gate: gate,
		Pieces: map[string]int{"k": 0}, Bars: []string{bar}}
}

// runSync feeds events to RunSync and returns when it has consumed them all.
func runSync(seq *Sequencer, evs []clockEvent) {
	ch := make(chan clockEvent, len(evs))
	for _, e := range evs {
		ch <- e
	}
	close(ch)
	seq.RunSync(ch)
}

func onsOffs(msgs []sentMsg) (ons, offs []uint64) {
	for _, m := range msgs {
		switch {
		case m.a&0xF0 == 0x90 && m.c > 0:
			ons = append(ons, m.ts)
		case m.a&0xF0 == 0x80:
			offs = append(offs, m.ts)
		}
	}
	return
}

// #3: Stop while an external clock is running does not panic and releases the
// sounding note.
func TestStopDuringSync(t *testing.T) {
	seq := NewSequencer(destination{}, syncPreset(16, 1), "")
	got := capture(seq)
	runSync(seq, []clockEvent{{status: 0xFA}, {status: 0xF8, ts: 1000}})
	seq.drain()
	seq.Stop()
	if seq.Playing() {
		t.Error("still playing")
	}
	_, offs := onsOffs(*got)
	if len(offs) != 1 {
		t.Errorf("want the open note released once, got %v", *got)
	}
}

// #4: after Stop, a pause and Continue, the first resumed note's length comes
// from the tempo before the pause, not from the pause.
func TestContinueDoesNotCountThePause(t *testing.T) {
	const tick = 1_000_000 // host ticks per clock
	seq := NewSequencer(destination{}, syncPreset(16, 0.5), "")
	got := capture(seq)
	evs := []clockEvent{{status: 0xFA}}
	ts := uint64(tick)
	for i := 0; i < 24; i++ {
		evs = append(evs, clockEvent{status: 0xF8, ts: ts})
		ts += tick
	}
	evs = append(evs, clockEvent{status: 0xFC}, clockEvent{status: 0xFB})
	ts += 600 * tick // the pause
	for i := 0; i < 12; i++ {
		evs = append(evs, clockEvent{status: 0xF8, ts: ts})
		ts += tick
	}
	runSync(seq, evs)
	seq.drain()
	lead := uint64(noteOffLeadSec * float64(ticksPerSec()))
	want := uint64(3*tick) - lead // half of a 6-clock step
	var on uint64
	for _, m := range *got {
		switch {
		case m.a&0xF0 == 0x90:
			on = m.ts
		case m.a&0xF0 == 0x80 && m.ts != 0 && on != 0:
			if d := m.ts - on; d != want {
				t.Fatalf("note at %d lasted %d ticks, want %d", on, d, want)
			}
			on = 0
		}
	}
}

// #5: with an external clock whose steps alternate long and short, a gate-1
// note still ends before the next note-on of the same key.
func TestGateOneFollowsAChangingClock(t *testing.T) {
	seq := NewSequencer(destination{}, syncPreset(16, 1), "")
	got := capture(seq)
	evs := []clockEvent{{status: 0xFA}}
	ts := uint64(10_000_000)
	for step := 0; step < 10; step++ {
		dur := uint64(1_000_000) // per clock: 6 ms-ish steps alternate 100% and 98%
		if step%2 == 1 {
			dur = 980_000
		}
		for i := 0; i < 6; i++ {
			evs = append(evs, clockEvent{status: 0xF8, ts: ts})
			ts += dur
		}
	}
	runSync(seq, evs)
	seq.drain()
	ons, offs := onsOffs(*got)
	if len(ons) != 10 || len(offs) != 9 {
		t.Fatalf("want 10 ons and 9 offs, got %d and %d", len(ons), len(offs))
	}
	for i, off := range offs {
		if !(ons[i] < off && off < ons[i+1]) {
			t.Errorf("off %d at %d is not between ons %d and %d", i, off, ons[i], ons[i+1])
		}
	}
}

// #6 and #7: stopping drops what has not been handed to CoreMIDI, ends the keys
// that have, and leaves nothing behind for the next run.
func TestHaltDropsQueuedAndReleasesOpenKeys(t *testing.T) {
	p := &Preset{Name: "h", BPM: 150, StepsPerBar: 16, BaseNote: 60,
		Tracks: []TrackSpec{
			{Name: "long", Channel: 0, BaseNote: 60, Gate: 4, Pieces: map[string]int{"k": 0}, Bars: []string{"k..............."}},
			{Name: "shot", Channel: 1, BaseNote: 40, Pieces: map[string]int{"k": 0}, Bars: []string{"kkkkkkkkkkkkkkkk"}},
		}}
	seq := NewSequencer(destination{}, p, "")
	got := capture(seq)
	far := nowTicks() + 100*ticksPerSec() // well ahead of real time
	step := uint64(1_000_000)
	for i := int64(0); i < 3; i++ {
		seq.emitStep(i, far+uint64(i)*step, float64(step))
	}
	seq.mu.Lock()
	seq.handoffDue(far) // only step 0 has left: both its note-ons
	seq.mu.Unlock()
	if len(*got) != 2 {
		t.Fatalf("want 2 messages handed over, got %v", *got)
	}
	seq.halt(true)
	seq.drain()
	lead := uint64(noteOffLeadSec*float64(ticksPerSec())) + 1
	var offs, ons, ccs int
	for _, m := range (*got)[2:] {
		switch m.a & 0xF0 {
		case 0x80:
			offs++
			if m.ts != far+lead { // the note-ons are still ahead, so the off follows them
				t.Errorf("off at %d, want %d", m.ts, far+lead)
			}
		case 0x90:
			ons++
		case 0xB0:
			ccs++
		}
	}
	if ons != 0 || offs != 2 || ccs != 2 {
		t.Errorf("after halt: %d note-ons, %d note-offs, %d all-notes-off; want 0, 2, 2", ons, offs, ccs)
	}
	// A new run gets no release left over from the old one.
	before := len(*got)
	for i := int64(0); i < 5; i++ {
		seq.emitStep(i, far+uint64(100+i)*step, float64(step))
	}
	seq.drain()
	_, late := onsOffs((*got)[before:])
	if len(late) != 1 || late[0] != far+104*step-(lead-1) {
		t.Errorf("want one release, at the new note's fourth step; got %v", late)
	}
}

// #9: a grid that does not divide 96 clocks keeps its bar length. 20 steps per
// bar is 4.8 clocks per step.
func TestSyncGridThatDoesNotDivideTheBar(t *testing.T) {
	const tick = 1_000_000
	seq := NewSequencer(destination{}, syncPreset(20, 0), "")
	got := capture(seq)
	evs := []clockEvent{{status: 0xFA}}
	for i := 0; i < 96; i++ {
		evs = append(evs, clockEvent{status: 0xF8, ts: uint64(10_000_000 + i*tick)})
	}
	runSync(seq, evs)
	seq.drain()
	ons, _ := onsOffs(*got)
	if len(ons) != 20 {
		t.Fatalf("want 20 steps in 96 clocks, got %d", len(ons))
	}
	for k, on := range ons {
		want := uint64(10_000_000 + k*4_800_000)
		if d := int64(on) - int64(want); d < -1 || d > 1 {
			t.Errorf("step %d at %d, want %d", k, on, want)
		}
	}
}

// #10: len_at gives one hit a fractional length, overriding len and gate.
func TestLenAtFractional(t *testing.T) {
	p := &Preset{Name: "f", BPM: 166, StepsPerBar: 16,
		Tracks: []TrackSpec{{Name: "amen", Channel: 0, BaseNote: 60, Gate: 0.5,
			Pieces: map[string]int{"a": 2, "b": 15, "c": 29},
			Bars:   []string{"a...b...c......."},
			Len:    []string{"........1......."},
			LenAt:  map[string]float64{"1:5": 0.75, "1:9": 0.25},
		}}}
	if err := p.validate(); err != nil {
		t.Fatal(err)
	}
	seq := NewSequencer(destination{}, p, "")
	got := capture(seq)
	const step = 1_200_000.0
	for i := int64(0); i < 16; i++ {
		seq.emitStep(i, uint64(float64(i)*step), step)
	}
	seq.drain()
	lead := uint64(noteOffLeadSec * float64(ticksPerSec()))
	ons, offs := onsOffs(*got)
	wantOns := []uint64{0, 4_800_000, 9_600_000}
	wantOffs := []uint64{600_000 - lead, 4_800_000 + 900_000 - lead, 9_600_000 + 300_000 - lead}
	if !reflect.DeepEqual(ons, wantOns) || !reflect.DeepEqual(offs, wantOffs) {
		t.Errorf("ons %v offs %v\nwant %v %v", ons, offs, wantOns, wantOffs)
	}
}

// #11: len_at holds a note longer than a len character can, across a bar line.
func TestLenAtLongHold(t *testing.T) {
	bar := "b" + strings.Repeat(".", 95)
	p := &Preset{Name: "h", BPM: 166, StepsPerBar: 96,
		Tracks: []TrackSpec{{Name: "tail", Channel: 2, BaseNote: 60, Gate: 36,
			Pieces: map[string]int{"b": 0},
			Bars:   []string{bar, bar},
			LenAt:  map[string]float64{"2:1": 120},
		}}}
	if err := p.validate(); err != nil {
		t.Fatal(err)
	}
	seq := NewSequencer(destination{}, p, "")
	got := capture(seq)
	const step = 1000.0
	lead := uint64(noteOffLeadSec * float64(ticksPerSec()))
	for i := int64(0); i < 96*2+30; i++ {
		seq.emitStep(i, 1_000_000+uint64(i)*1000, step)
	}
	seq.drain()
	ons, offs := onsOffs(*got)
	// Bar 1 holds 36 steps (gate). Bar 2 holds 120, past the end of the pattern,
	// so it is still sounding when bar 1 strikes the same key again at step 192,
	// which ends it there.
	wantOns := []uint64{1_000_000, 1_096_000, 1_192_000}
	wantOffs := []uint64{1_036_000 - lead, 1_192_000 - lead}
	if !reflect.DeepEqual(ons, wantOns) || !reflect.DeepEqual(offs, wantOffs) {
		t.Errorf("ons %v offs %v\nwant %v %v", ons, offs, wantOns, wantOffs)
	}
}

// #12: bend_at sends the wheel on occupied and empty steps, after the release
// of a note ending on that step and before the step's note-on, and the wheel is
// centred when the transport halts.
func TestBendAt(t *testing.T) {
	p := &Preset{Name: "b", BPM: 166, StepsPerBar: 16,
		Tracks: []TrackSpec{{Name: "tail", Channel: 2, BaseNote: 60, Gate: 1,
			Pieces: map[string]int{"a": 0, "f": 5},
			Bars:   []string{"a.....f........."},
			Len:    []string{"6.....4........."},
			BendAt: map[string]int{"1:1": 0, "1:3": -2048, "1:7": 0, "1:9": 4096},
		}}}
	if err := p.validate(); err != nil {
		t.Fatal(err)
	}
	seq := NewSequencer(destination{}, p, "")
	got := capture(seq)
	const step = 1_000_000
	lead := uint64(noteOffLeadSec * float64(ticksPerSec()))
	for i := int64(0); i < 9; i++ {
		seq.emitStep(i, uint64(10*step+i*step), step)
	}
	seq.drain()
	wheel := func(v int) (byte, byte) { w := v + 8192; return byte(w & 0x7F), byte(w >> 7) }
	c0, c1 := wheel(0)
	d0, d1 := wheel(-2048)
	u0, u1 := wheel(4096)
	want := []sentMsg{
		{10 * step, 0xE2, c0, c1}, {10 * step, 0x92, 60, 100},
		{12 * step, 0xE2, d0, d1}, // empty step
		{16*step - lead, 0x82, 60, 0}, {16 * step, 0xE2, c0, c1}, {16 * step, 0x92, 65, 100},
		{18 * step, 0xE2, u0, u1},
	}
	if !reflect.DeepEqual(*got, want) {
		t.Fatalf("got %v\nwant %v", *got, want)
	}
	before := len(*got)
	seq.halt(false)
	rest := (*got)[before:]
	var centred, released bool
	for _, m := range rest {
		if m.a == 0xE2 && m.b == c0 && m.c == c1 {
			centred = true
		}
		if m.a == 0x82 && m.b == 65 {
			released = true
		}
	}
	if !centred || !released {
		t.Errorf("halt should centre the wheel and release key 65, sent %v", rest)
	}
}

// len_at and bend_at survive clone, save and reload; bad entries fail at load.
func TestLenAtBendAtRoundTripAndValidation(t *testing.T) {
	p := &Preset{Name: "r", BPM: 166, StepsPerBar: 16, BaseNote: 60, Gate: 0.5,
		Pieces: map[string]int{"a": 0},
		Bars:   []string{"a...a...a.......", "a..............."},
		LenAt:  map[string]float64{"1:5": 0.667, "2:1": 48},
		BendAt: map[string]int{"1:3": -2048, "2:16": 0},
	}
	tmp := filepath.Join(t.TempDir(), "at.json")
	seq := NewSequencer(destination{}, p, tmp)
	seq.NewPattern(0)
	if _, err := seq.Save(); err != nil {
		t.Fatalf("save: %v", err)
	}
	re, err := loadPreset(tmp)
	if err != nil {
		t.Fatalf("reload: %v", err)
	}
	pats := re.trackSpecs()[0].patternSpecs()
	if len(pats) != 2 {
		t.Fatalf("want 2 patterns, got %d", len(pats))
	}
	for i, ps := range pats {
		if !reflect.DeepEqual(ps.LenAt, p.LenAt) || !reflect.DeepEqual(ps.BendAt, p.BendAt) {
			t.Errorf("pattern %d: len_at %v bend_at %v", i, ps.LenAt, ps.BendAt)
		}
	}
	bad := []Preset{
		{StepsPerBar: 16, Pieces: map[string]int{"a": 0}, Bars: []string{"a..............."}, LenAt: map[string]float64{"5": 1}},
		{StepsPerBar: 16, Pieces: map[string]int{"a": 0}, Bars: []string{"a..............."}, LenAt: map[string]float64{"1:17": 1}},
		{StepsPerBar: 16, Pieces: map[string]int{"a": 0}, Bars: []string{"a..............."}, LenAt: map[string]float64{"2:1": 1}},
		{StepsPerBar: 16, Pieces: map[string]int{"a": 0}, Bars: []string{"a..............."}, LenAt: map[string]float64{"1:1": 0}},
		{StepsPerBar: 16, Pieces: map[string]int{"a": 0}, Bars: []string{"a..............."}, BendAt: map[string]int{"1:1": 9000}},
		{StepsPerBar: 16, Pieces: map[string]int{"a": 0}, Bars: []string{"a..............."}, BendAt: map[string]int{"1:1x": 0}},
	}
	for i := range bad {
		if err := bad[i].validate(); err == nil {
			t.Errorf("bad preset %d was accepted", i)
		}
	}
}

// #15: a bend already handed to CoreMIDI for a time still ahead is followed by
// the reset, not preceded by it.
func TestHaltCentresWheelAfterHandedBend(t *testing.T) {
	p := &Preset{Name: "w", BPM: 150, StepsPerBar: 16,
		Tracks: []TrackSpec{{Name: "tail", Channel: 2, BaseNote: 60, Gate: 4,
			Pieces: map[string]int{"b": 0}, Bars: []string{"b..............."},
			BendAt: map[string]int{"1:2": 4096}}}}
	seq := NewSequencer(destination{}, p, "")
	got := capture(seq)
	far := nowTicks() + 100*ticksPerSec()
	step := uint64(1_000_000)
	seq.emitStep(0, far, float64(step))
	seq.emitStep(1, far+step, float64(step))
	seq.drain() // the bend at step 1 has left, stamped ahead of real time
	before := len(*got)
	seq.halt(true)
	lead := uint64(noteOffLeadSec*float64(ticksPerSec())) + 1
	var reset *sentMsg
	for i := range (*got)[before:] {
		m := (*got)[before+i]
		if m.a == 0xE2 {
			reset = &m
		}
	}
	if reset == nil || reset.b != 0 || reset.c != 0x40 || reset.ts != far+step+lead {
		t.Fatalf("want centre at %d, got %v in %v", far+step+lead, reset, (*got)[before:])
	}
}

// #16: a hit on a key that an earlier note still holds releases the earlier
// note just before the attack and withdraws its later release, for whole and
// fractional lengths. Another key leaves the hold alone.
func TestRetriggerRetiresEarlierRelease(t *testing.T) {
	for _, length := range []float64{21, 21.5} {
		p := &Preset{Name: "r", BPM: 150, StepsPerBar: 16,
			Tracks: []TrackSpec{{Name: "tail", Channel: 2, BaseNote: 60, Gate: 4,
				Pieces: map[string]int{"b": 0}, Bars: []string{"b..............."},
				LenAt: map[string]float64{"1:1": length}}}}
		seq := NewSequencer(destination{}, p, "")
		got := capture(seq)
		const step = 1_000_000
		lead := uint64(noteOffLeadSec * float64(ticksPerSec()))
		for i := int64(0); i < 40; i++ {
			seq.emitStep(i, uint64(10*step+i*step), step)
		}
		seq.drain()
		ons, offs := onsOffs(*got)
		wantOns := []uint64{10 * step, 26 * step, 42 * step}
		wantOffs := []uint64{26*step - lead, 42*step - lead} // the third note is still held at step 40
		if length != float64(int64(length)) {
			// a fractional end is predicted at the note-on, so it is already queued
			wantOffs = append(wantOffs, 42*step+uint64(length*step)-lead)
		}
		if !reflect.DeepEqual(ons, wantOns) || !reflect.DeepEqual(offs, wantOffs) {
			t.Errorf("len %v: ons %v offs %v\nwant %v %v", length, ons, offs, wantOns, wantOffs)
		}
	}

	p := &Preset{Name: "k", BPM: 150, StepsPerBar: 16,
		Tracks: []TrackSpec{{Name: "tail", Channel: 2, BaseNote: 60, Gate: 1,
			Pieces: map[string]int{"a": 0, "b": 7},
			Bars:   []string{"a...............", "b..............."},
			LenAt:  map[string]float64{"1:1": 21}}}}
	seq := NewSequencer(destination{}, p, "")
	got := capture(seq)
	const step = 1_000_000
	lead := uint64(noteOffLeadSec * float64(ticksPerSec()))
	for i := int64(0); i < 30; i++ {
		seq.emitStep(i, uint64(10*step+i*step), step)
	}
	seq.drain()
	var aOff uint64
	for _, m := range *got {
		if m.a == 0x82 && m.b == 60 {
			aOff = m.ts
		}
	}
	if aOff != 31*step-lead {
		t.Errorf("hold on key 60 under key 67 should end at step 21 (%d), ended at %d", 31*step-lead, aOff)
	}
}
