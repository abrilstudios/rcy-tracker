package main

import (
	"fmt"
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const entryKeys = "123456789abcdefg" // '1'-'9' -> idx 0-8, 'a'-'g' -> 9-15

// pattern is one named cell sequence in a track's bank.
// vels and lens run parallel to cells: MIDI velocity and note length in steps for
// the hit on that step, 0 meaning the track default.
type pattern struct {
	name  string
	cells []int
	vels  []int
	lens  []int
}

// Track is one runtime voice: its own channel, base note, glyph labels, and a
// bank of patterns. `active` is the playing pattern; `pending` latches in at the
// next bar boundary. note = baseNote + cell index, sent on channel.
type Track struct {
	name     string
	channel  int
	baseNote int
	labels   map[int]string
	pieces   map[string]int // original glyph->index map, for save
	patterns []pattern
	active   int
	pending  int
	muted    bool
	velocity int     // default velocity of a hit
	gate     float64 // default note length in steps; 0 = no note-off
}

func (t *Track) glyphFor(idx int) string {
	if g, ok := t.labels[idx]; ok {
		return g
	}
	if idx >= 0 && idx < len(entryKeys) {
		return string(entryKeys[idx])
	}
	return "?"
}

func (t *Track) cells() []int { return t.patterns[t.active].cells }

// scene is a snapshot of which pattern each track plays (by index).
type scene struct {
	name   string
	active []int
}

// Sequencer plays N tracks to one MIDI destination via CoreMIDI timestamp
// scheduling. Pattern/scene swaps latch at the next bar boundary. State is
// guarded by mu against the clock goroutine.
type Sequencer struct {
	dest       destination
	presetPath string
	presetName string
	notes      string
	multi      bool

	mu          sync.Mutex
	tracks      []*Track
	scenes      []scene
	sceneIdx    int
	bpm         float64
	stepsPerBar int

	playing atomic.Bool
	curStep atomic.Int64
	stopCh  chan struct{}

	// send delivers one 3-byte message at host-time ts (0 = now). It is send3 to
	// dest except in tests, which record what would be sent.
	send func(ts uint64, a, b, c byte)
}

func NewSequencer(dest destination, p *Preset, path string) *Sequencer {
	specs := p.trackSpecs()
	tracks := make([]*Track, 0, len(specs))
	for _, sp := range specs {
		labels := labelsFor(sp.Pieces)
		var pats []pattern
		for _, ps := range sp.patternSpecs() {
			name := ps.Name
			if name == "" {
				name = "main"
			}
			cells := barsToCells(ps.Bars, sp.Pieces)
			pats = append(pats, pattern{
				name: name, cells: cells,
				vels: rowsToVels(ps.Vel, len(cells)), lens: rowsToLens(ps.Len, len(cells)),
			})
		}
		name := sp.Name
		if name == "" {
			name = "track"
		}
		vel := sp.Velocity
		if vel <= 0 {
			vel = defaultVelocity
		}
		if vel > 127 {
			vel = 127
		}
		gate := sp.Gate
		if gate <= 0 {
			gate = defaultGateSteps
		}
		tracks = append(tracks, &Track{
			name: name, channel: sp.Channel, baseNote: sp.BaseNote,
			labels: labels, pieces: sp.Pieces, patterns: pats,
			velocity: vel, gate: gate,
		})
	}

	scenes := make([]scene, 0, len(p.Scenes))
	for _, sc := range p.Scenes {
		scenes = append(scenes, scene{name: sc.Name, active: append([]int(nil), sc.Active...)})
	}

	s := &Sequencer{
		dest: dest, presetPath: path, presetName: p.Name, notes: p.Notes,
		multi:  len(p.Tracks) > 0,
		tracks: tracks, scenes: scenes, bpm: p.BPM, stepsPerBar: p.StepsPerBar,
	}
	s.send = func(ts uint64, a, b, c byte) { send3(s.dest, ts, a, b, c) }
	if len(scenes) > 0 {
		s.applyScene(0)
	}
	return s
}

// applyScene sets each track's active+pending pattern from a scene (caller holds
// no lock requirement; used at construction and resolved at bar latch).
func (s *Sequencer) applyScene(idx int) {
	if idx < 0 || idx >= len(s.scenes) {
		return
	}
	s.sceneIdx = idx
	for ti, t := range s.tracks {
		if ti < len(s.scenes[idx].active) {
			p := s.scenes[idx].active[ti]
			if p >= 0 && p < len(t.patterns) {
				t.active, t.pending = p, p
			}
		}
	}
}

func (s *Sequencer) NumTracks() int { return len(s.tracks) }

// NumSteps is the max active-pattern length across tracks (for display).
func (s *Sequencer) NumSteps() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	mx := 0
	for _, t := range s.tracks {
		if n := len(t.cells()); n > mx {
			mx = n
		}
	}
	return mx
}

func (s *Sequencer) Playing() bool { return s.playing.Load() }
func (s *Sequencer) Step() int     { return int(s.curStep.Load()) }

func (s *Sequencer) BPM() float64 {
	s.mu.Lock()
	defer s.mu.Unlock()
	return s.bpm
}

func (s *Sequencer) AdjustBPM(delta float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.bpm += delta
	if s.bpm < 40 {
		s.bpm = 40
	} else if s.bpm > 300 {
		s.bpm = 300
	}
}

// CyclePattern queues a pattern change on one track (latches at next bar).
func (s *Sequencer) CyclePattern(track, delta int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if track < 0 || track >= len(s.tracks) {
		return
	}
	t := s.tracks[track]
	n := len(t.patterns)
	if n <= 1 {
		return
	}
	t.pending = ((t.pending+delta)%n + n) % n
	if !s.playing.Load() {
		t.active = t.pending // apply immediately when stopped
	}
}

// NewPattern clones the cursor track's active pattern into a new slot and makes
// it active (immediately if stopped, else latched at the next bar). Returns the
// new pattern's name.
func (s *Sequencer) NewPattern(track int) string {
	s.mu.Lock()
	defer s.mu.Unlock()
	if track < 0 || track >= len(s.tracks) {
		return ""
	}
	t := s.tracks[track]
	src := t.patterns[t.active]
	clone := pattern{
		name:  fmt.Sprintf("p%d", len(t.patterns)+1),
		cells: append([]int(nil), src.cells...),
		vels:  append([]int(nil), src.vels...),
		lens:  append([]int(nil), src.lens...),
	}
	t.patterns = append(t.patterns, clone)
	t.pending = len(t.patterns) - 1
	if !s.playing.Load() {
		t.active = t.pending
	}
	return clone.name
}

// CycleScene queues a scene change (all tracks switch at next bar).
func (s *Sequencer) CycleScene(delta int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	n := len(s.scenes)
	if n == 0 {
		return
	}
	s.sceneIdx = ((s.sceneIdx+delta)%n + n) % n
	sc := s.scenes[s.sceneIdx]
	for ti, t := range s.tracks {
		if ti < len(sc.active) {
			p := sc.active[ti]
			if p >= 0 && p < len(t.patterns) {
				t.pending = p
				if !s.playing.Load() {
					t.active = p
				}
			}
		}
	}
}

// TrackInfo is a read-only snapshot for rendering.
type TrackInfo struct {
	Name        string
	BaseNote    int
	Channel     int
	Cells       []int
	Labels      map[int]string
	Muted       bool
	PatternName string
	PatternIdx  int
	NumPatterns int
	Pending     bool // pending pattern differs from active
}

func (s *Sequencer) Snapshot() []TrackInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]TrackInfo, len(s.tracks))
	for i, t := range s.tracks {
		c := append([]int(nil), t.cells()...)
		out[i] = TrackInfo{
			Name: t.name, BaseNote: t.baseNote, Channel: t.channel,
			Cells: c, Labels: t.labels, Muted: t.muted,
			PatternName: t.patterns[t.active].name, PatternIdx: t.active,
			NumPatterns: len(t.patterns), Pending: t.pending != t.active,
		}
	}
	return out
}

// SceneInfo for the header.
type SceneInfo struct {
	Name  string
	Idx   int
	Count int
}

func (s *Sequencer) SceneInfo() SceneInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	if len(s.scenes) == 0 {
		return SceneInfo{Count: 0}
	}
	return SceneInfo{Name: s.scenes[s.sceneIdx].name, Idx: s.sceneIdx, Count: len(s.scenes)}
}

// ToggleMute flips a track's mute (all-notes-off on its channel when muting).
func (s *Sequencer) ToggleMute(track int) {
	s.mu.Lock()
	var ch int
	muted := false
	if track >= 0 && track < len(s.tracks) {
		s.tracks[track].muted = !s.tracks[track].muted
		muted = s.tracks[track].muted
		ch = s.tracks[track].channel & 0x0F
	}
	s.mu.Unlock()
	if muted {
		send3(s.dest, 0, 0xB0|byte(ch), 123, 0)
	}
}

// SetCell edits the active pattern of a track.
func (s *Sequencer) SetCell(track, step, idx int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if track >= 0 && track < len(s.tracks) {
		c := s.tracks[track].cells()
		if step >= 0 && step < len(c) {
			c[step] = idx
		}
	}
}

func (s *Sequencer) Start() {
	if s.playing.Swap(true) {
		return
	}
	s.stopCh = make(chan struct{})
	go s.run(s.stopCh)
}

func (s *Sequencer) Stop() {
	if !s.playing.Swap(false) {
		return
	}
	close(s.stopCh)
	s.allNotesOff()
}

// defaultVelocity is the velocity of a hit when neither the step nor the track
// sets one. Default: 100, the fixed value used before velocity was settable, so
// existing presets play as they did.
const defaultVelocity = 100

// defaultGateSteps is a track's note length in steps when the preset sets none.
// Default: 0, meaning no note-off is sent, which is what the tracker did before
// note length existed. Samplers in one-shot mode ignore note-off; a preset for a
// gated program sets `gate` or `len`.
const defaultGateSteps = 0.0

// noteOffLeadSec pulls every note-off this much ahead of its nominal time.
// Invariant it protects: a note-off that ends on a step must not land after a
// note-on for the same key on that step, or it would cut the new note. The two
// timestamps are computed along different float paths and can differ by one host
// tick (about 42 ns on Apple silicon); 1 microsecond is well above that and far
// below anything audible.
const noteOffLeadSec = 1e-6

// emitStep latches pending swaps at the bar boundary, then sends the notes for
// the given global step counter at host-time `fire`. stepTicks is the duration
// of one step in host ticks; a hit with a note length gets its note-off stamped
// at fire + length*stepTicks, on the same clock as the note-on. Shared by the
// internal clock and the DAW-sync loop.
func (s *Sequencer) emitStep(counter int64, fire uint64, stepTicks float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if s.stepsPerBar > 0 && counter%int64(s.stepsPerBar) == 0 {
		for _, t := range s.tracks {
			t.active = t.pending
		}
	}
	maxLen := 0
	for _, t := range s.tracks {
		p := &t.patterns[t.active]
		c := p.cells
		n := len(c)
		if n > maxLen {
			maxLen = n
		}
		if n == 0 || t.muted {
			continue
		}
		step := int(counter % int64(n))
		idx := c[step]
		if idx >= 0 {
			note := t.baseNote + idx
			if note >= 0 && note <= 127 {
				vel := t.velocity
				if step < len(p.vels) && p.vels[step] > 0 {
					vel = p.vels[step]
				}
				length := t.gate
				if step < len(p.lens) && p.lens[step] > 0 {
					length = float64(p.lens[step])
				}
				ch := byte(t.channel & 0x0F)
				s.send(fire, 0x90|ch, byte(note), byte(vel))
				if length > 0 && stepTicks > 0 {
					// Sent now with a future timestamp; see noteOffLeadSec.
					lead := uint64(noteOffLeadSec * float64(ticksPerSec()))
					s.send(fire+uint64(length*stepTicks)-lead, 0x80|ch, byte(note), 0)
				}
			}
		}
	}
	if maxLen > 0 {
		s.curStep.Store(counter % int64(maxLen))
	}
}

func (s *Sequencer) run(stop chan struct{}) {
	tps := float64(ticksPerSec())
	lookahead := uint64(0.05 * tps)
	nextFire := float64(nowTicks())
	var counter int64
	for {
		select {
		case <-stop:
			return
		default:
		}
		now := nowTicks()
		for uint64(nextFire) <= now+lookahead {
			s.mu.Lock()
			stepTicks := 240.0 / (s.bpm * float64(s.stepsPerBar)) * tps
			s.mu.Unlock()
			s.emitStep(counter, uint64(nextFire), stepTicks)
			counter++
			nextFire += stepTicks
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// allNotesOff silences every channel in use (used on stop).
func (s *Sequencer) allNotesOff() {
	s.mu.Lock()
	chans := map[int]bool{}
	for _, t := range s.tracks {
		chans[t.channel&0x0F] = true
	}
	s.mu.Unlock()
	for ch := range chans {
		send3(s.dest, 0, 0xB0|byte(ch), 123, 0)
	}
}

// ticksPerStep is MIDI clocks (24 PPQ) per grid step: 96 clocks/bar / steps.
func (s *Sequencer) ticksPerStep() int64 {
	if s.stepsPerBar <= 0 {
		return 6
	}
	t := int64(96 / s.stepsPerBar)
	if t < 1 {
		t = 1
	}
	return t
}

// RunSync slaves the sequencer to incoming MIDI Beat Clock from `events`
// (the DAW). Steps fire on tick boundaries at each tick's host timestamp, so
// timing is owned by the DAW's clock, not our process scheduling.
func (s *Sequencer) RunSync(events <-chan clockEvent) {
	tps := s.ticksPerStep()
	var tickCount int64
	expectFirst := false
	// Step duration for note lengths. The DAW owns tempo here, so it is taken
	// from the interval between the last two steps; until two steps have been
	// seen, from the preset's bpm.
	var lastFire uint64
	s.mu.Lock()
	stepTicks := 240.0 / (s.bpm * float64(s.stepsPerBar)) * float64(ticksPerSec())
	s.mu.Unlock()
	for ev := range events {
		switch ev.status {
		case 0xFA: // start: reset to top, next clock is tick 0
			expectFirst = true
			lastFire = 0
			s.playing.Store(true)
		case 0xFB: // continue
			s.playing.Store(true)
		case 0xFC: // stop
			s.playing.Store(false)
			s.allNotesOff()
		case 0xF8: // clock tick
			if !s.playing.Load() {
				continue
			}
			if expectFirst {
				tickCount = 0
				expectFirst = false
			} else {
				tickCount++
			}
			if tickCount%tps == 0 {
				fire := ev.ts
				if fire == 0 {
					fire = nowTicks()
				}
				if lastFire != 0 && fire > lastFire {
					stepTicks = float64(fire - lastFire)
				}
				lastFire = fire
				s.emitStep(tickCount/tps, fire, stepTicks)
			}
		case 0xF2: // song position pointer: position in MIDI beats (16th notes)
			beats := int64(ev.d1) | int64(ev.d2)<<7
			// 16th note = 6 clocks; align tickCount so the next tick lands right.
			tickCount = beats*6 - 1
			expectFirst = false
		}
	}
}

// Save serializes the current tracks (all patterns) and scenes back to JSON.
func (s *Sequencer) Save() (string, error) {
	s.mu.Lock()
	spb := s.stepsPerBar
	if spb < 1 {
		spb = 1
	}
	specs := make([]TrackSpec, len(s.tracks))
	for ti, t := range s.tracks {
		pieces := map[string]int{}
		for g, idx := range t.pieces {
			pieces[g] = idx
		}
		pats := make([]PatternSpec, len(t.patterns))
		for pi, p := range t.patterns {
			pats[pi] = PatternSpec{
				Name: p.name, Bars: cellsToBars(p.cells, spb, t, pieces),
				Vel: velsToRows(p.vels, spb), Len: lensToRows(p.lens, spb),
			}
		}
		spec := TrackSpec{Name: t.name, Channel: t.channel, BaseNote: t.baseNote, Pieces: pieces}
		if t.velocity != defaultVelocity {
			spec.Velocity = t.velocity
		}
		if t.gate != defaultGateSteps {
			spec.Gate = t.gate
		}
		if len(pats) > 1 {
			spec.Patterns = pats
		} else {
			spec.Bars = pats[0].Bars // legacy form for single-pattern tracks
			spec.Vel, spec.Len = pats[0].Vel, pats[0].Len
		}
		specs[ti] = spec
	}
	var sceneSpecs []SceneSpec
	for _, sc := range s.scenes {
		sceneSpecs = append(sceneSpecs, SceneSpec{Name: sc.name, Active: append([]int(nil), sc.active...)})
	}
	out := &Preset{Name: s.presetName, BPM: float64(int(s.bpm + 0.5)), StepsPerBar: spb, Notes: s.notes, Scenes: sceneSpecs}
	if s.multi || len(specs) > 1 {
		out.Tracks = specs
	} else {
		out.Channel = specs[0].Channel
		out.BaseNote = specs[0].BaseNote
		out.Pieces = specs[0].Pieces
		out.Bars = specs[0].Bars
		out.Vel, out.Len = specs[0].Vel, specs[0].Len
		out.Velocity, out.Gate = specs[0].Velocity, specs[0].Gate
		out.Tracks = nil
	}
	path := s.presetPath
	s.mu.Unlock()

	if err := writePreset(path, out); err != nil {
		return "", err
	}
	return filepath.Base(path), nil
}

// cellsToBars renders a pattern's cells back to bar glyph-strings, recording any
// new glyphs into pieces.
func cellsToBars(cells []int, spb int, t *Track, pieces map[string]int) []string {
	var bars []string
	var b []byte
	for i := 0; i < len(cells); i++ {
		if i > 0 && i%spb == 0 {
			bars = append(bars, string(b))
			b = b[:0]
		}
		idx := cells[i]
		if idx < 0 {
			b = append(b, '.')
		} else {
			g := t.glyphFor(idx)
			b = append(b, g...)
			pieces[g] = idx
		}
	}
	if len(b) > 0 {
		bars = append(bars, string(b))
	}
	return bars
}
