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
	// lenAt overrides the length of the hit on a step, in steps (any positive
	// number). bendAt is a pitch wheel offset from centre to send on a step.
	lenAt  map[int]float64
	bendAt map[int]int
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

	// Output queue, guarded by mu. See handoffLeadSec.
	queue []queuedMsg
	qseq  uint64
	held  []heldNote       // whole-step notes waiting for their end step
	open  map[keyID]uint64 // keys with a note-on sent and no note-off yet -> note-on time
	bent  map[byte]uint64  // channels whose last wheel value sent is off centre -> its timestamp
	// manualDispatch stops events leaving on their own; tests set it and call
	// drain, so what is sent does not depend on wall-clock time.
	manualDispatch bool
}

func NewSequencer(dest destination, p *Preset, path string) *Sequencer {
	s := newSequencerState(dest, p, path)
	go s.dispatch()
	return s
}

// Offline renders own their queue and must never start the realtime dispatcher.
func newSequencerState(dest destination, p *Preset, path string) *Sequencer {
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
				lenAt:  lenAtToSteps(ps.LenAt, p.StepsPerBar, len(cells)),
				bendAt: bendAtToSteps(ps.BendAt, p.StepsPerBar, len(cells)),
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
	s.open = map[keyID]uint64{}
	s.bent = map[byte]uint64{}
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
	if len(src.lenAt) > 0 {
		clone.lenAt = map[int]float64{}
		for k, v := range src.lenAt {
			clone.lenAt[k] = v
		}
	}
	if len(src.bendAt) > 0 {
		clone.bendAt = map[int]int{}
		for k, v := range src.bendAt {
			clone.bendAt[k] = v
		}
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
	Vels        []int     // velocity each step's hit plays at
	Lens        []float64 // length in steps each step's hit plays for; 0 = no note-off
	Bends       []bool    // a pitch wheel value is sent on the step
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
		p := &t.patterns[t.active]
		c := append([]int(nil), p.cells...)
		vels := make([]int, len(c))
		lens := make([]float64, len(c))
		bends := make([]bool, len(c))
		for st := range c {
			vels[st], lens[st] = t.velocity, t.gate
			if st < len(p.vels) && p.vels[st] > 0 {
				vels[st] = p.vels[st]
			}
			if st < len(p.lens) && p.lens[st] > 0 {
				lens[st] = float64(p.lens[st])
			}
			if v, ok := p.lenAt[st]; ok {
				lens[st] = v
			}
			_, bends[st] = p.bendAt[st]
		}
		out[i] = TrackInfo{
			Name: t.name, BaseNote: t.baseNote, Channel: t.channel,
			Cells: c, Vels: vels, Lens: lens, Bends: bends, Labels: t.labels, Muted: t.muted,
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
		s.send(0, 0xB0|byte(ch), 123, 0)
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
	stop := make(chan struct{})
	s.mu.Lock()
	s.stopCh = stop
	s.mu.Unlock()
	go s.run(stop)
}

// Stop ends playback from either clock. With the internal clock it stops the
// run loop; in sync mode there is no run loop and stopCh is nil.
func (s *Sequencer) Stop() {
	wasPlaying := s.playing.Swap(false)
	s.mu.Lock()
	if s.stopCh != nil {
		close(s.stopCh)
		s.stopCh = nil
	}
	s.mu.Unlock()
	if wasPlaying {
		s.halt(true)
	}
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
// note-on for the same key on that step, or it would cut the new note. 1
// microsecond is far below anything audible. For whole-step lengths the off is
// stamped from the boundary step's own time, so the order holds at any tempo;
// for fractional lengths the end is predicted from the step duration at the
// note-on, and a tempo that speeds up during the note can still overrun.
const noteOffLeadSec = 1e-6

// handoffLeadSec is how long before its timestamp an event is given to CoreMIDI.
// Events wait in the sequencer's own queue until then, because CoreMIDI cannot
// take one client's event back: MIDIFlushOutput cancels every client's events
// for the destination (observed 2026-12-29, macOS 15.3, two processes sending to
// one virtual destination). So Stop can drop what is still queued, and only a
// note due within this lead of the stop has already left.
// Heuristic: 10 ms. Larger tolerates a longer stall of this process before an
// event goes out late; smaller narrows the window in which Stop is too late.
// The dispatcher polls every dispatchPollSec, so the margin against lateness is
// the difference. Set with --handoff-ms.
var handoffLeadSec = 0.010

// dispatchPollSec is how often the dispatcher looks for events that have come
// within handoffLeadSec of their timestamp. Heuristic: 1 ms, a tenth of the lead.
const dispatchPollSec = 0.001

// queuedMsg is one 3-byte message waiting for its handoff time.
type queuedMsg struct {
	ts      uint64
	seq     uint64 // insertion order, to keep equal timestamps in send order
	a, b, c byte
}

// heldNote is a note whose length is a whole number of steps. Its note-off is
// not predicted; it is sent when step endCounter arrives, stamped from that
// step's time.
type heldNote struct {
	endCounter int64
	ch, note   byte
}

type keyID struct{ ch, note byte }

// schedule queues a message for host-time ts and hands over anything already
// due. Caller holds mu.
func (s *Sequencer) schedule(ts uint64, a, b, c byte) {
	s.qseq++
	m := queuedMsg{ts: ts, seq: s.qseq, a: a, b: b, c: c}
	i := len(s.queue)
	for i > 0 && s.queue[i-1].ts > ts {
		i--
	}
	s.queue = append(s.queue, queuedMsg{})
	copy(s.queue[i+1:], s.queue[i:])
	s.queue[i] = m
	if !s.manualDispatch {
		s.handoffDue(nowTicks() + uint64(handoffLeadSec*float64(ticksPerSec())))
	}
}

// handoffDue sends every queued message stamped at or before limit, in order,
// and records which keys are open (note-on sent, note-off not yet). Caller
// holds mu.
func (s *Sequencer) handoffDue(limit uint64) {
	n := 0
	for n < len(s.queue) && s.queue[n].ts <= limit {
		m := s.queue[n]
		s.send(m.ts, m.a, m.b, m.c)
		k := keyID{m.a & 0x0F, m.b}
		switch {
		case m.a&0xF0 == 0x90 && m.c > 0:
			s.open[k] = m.ts
		case m.a&0xF0 == 0x80 || m.a&0xF0 == 0x90:
			delete(s.open, k)
		case m.a&0xF0 == 0xE0:
			if int(m.b)|int(m.c)<<7 == bendCentre {
				delete(s.bent, m.a&0x0F)
			} else {
				s.bent[m.a&0x0F] = m.ts
			}
		}
		n++
	}
	s.queue = s.queue[n:]
}

// dispatch hands queued events to CoreMIDI as they come within handoffLeadSec
// of their timestamps. One per sequencer, for its lifetime.
func (s *Sequencer) dispatch() {
	lead := uint64(handoffLeadSec * float64(ticksPerSec()))
	for {
		time.Sleep(time.Duration(dispatchPollSec * float64(time.Second)))
		s.mu.Lock()
		if !s.manualDispatch && len(s.queue) > 0 {
			s.handoffDue(nowTicks() + lead)
		}
		s.mu.Unlock()
	}
}

// halt silences this sequencer's output when the transport stops or jumps:
// events still queued are dropped, every key whose note-on has been sent gets a
// note-off, then, if allOff, all-notes-off goes to each channel in use. A
// note-on that was already handed to CoreMIDI for a time still ahead cannot be
// recalled; its note-off is stamped just after it, so it sounds for
// noteOffLeadSec at most.
func (s *Sequencer) halt(allOff bool) {
	s.mu.Lock()
	s.queue = s.queue[:0]
	s.held = s.held[:0]
	now := nowTicks()
	lead := uint64(noteOffLeadSec*float64(ticksPerSec())) + 1
	for k, onTs := range s.open {
		ts := uint64(0)
		if onTs > now {
			ts = onTs + lead
		}
		s.send(ts, 0x80|k.ch, k.note, 0)
		delete(s.open, k)
	}
	// A wheel left off centre would detune whatever plays the channel next. Like
	// a note-on, a bend already handed to CoreMIDI for a time still ahead cannot
	// be recalled, so the reset is stamped just after it; sent now, it would
	// arrive first and the bend would stand.
	for ch, bendTs := range s.bent {
		ts := uint64(0)
		if bendTs > now {
			ts = bendTs + lead
		}
		s.send(ts, 0xE0|ch, byte(bendCentre&0x7F), byte(bendCentre>>7))
		delete(s.bent, ch)
	}
	if allOff {
		chans := map[int]bool{}
		for _, t := range s.tracks {
			chans[t.channel&0x0F] = true
		}
		for ch := range chans {
			s.send(0, 0xB0|byte(ch), 123, 0)
		}
	}
	s.mu.Unlock()
}

// drain hands over everything queued, whatever its timestamp. For tests.
func (s *Sequencer) drain() {
	s.mu.Lock()
	s.handoffDue(^uint64(0))
	s.mu.Unlock()
}

// emitStep latches pending swaps at the bar boundary, then schedules the notes
// for the given global step counter at host-time `fire`. stepTicks is the
// duration of one step in host ticks, used to place the note-off of a hit whose
// length is not a whole number of steps. Shared by the internal clock and the
// DAW-sync loop.
func (s *Sequencer) emitStep(counter int64, fire uint64, stepTicks float64) {
	s.mu.Lock()
	defer s.mu.Unlock()
	s.emitStepLocked(counter, fire, stepTicks)
}

func (s *Sequencer) emitStepLocked(counter int64, fire uint64, stepTicks float64) {
	s.emitAtRate(counter, fire, stepTicks, float64(ticksPerSec()))
}

func (s *Sequencer) emitAtRate(counter int64, fire uint64, stepTicks, tickRate float64) {
	lead := uint64(noteOffLeadSec * tickRate)
	if lead < 1 {
		lead = 1
	}
	s.releaseHeld(counter, fire, lead)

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
		ch := byte(t.channel & 0x0F)
		// The wheel moves before this step's note-on and after the release of a
		// whole-step note ending here, so a reset lands between the two notes.
		if b, ok := p.bendAt[step]; ok {
			w := b + bendCentre
			s.schedule(fire, 0xE0|ch, byte(w&0x7F), byte(w>>7))
		}
		idx := c[step]
		if idx < 0 {
			continue
		}
		note := t.baseNote + idx
		if note < 0 || note > 127 {
			continue
		}
		vel := t.velocity
		if step < len(p.vels) && p.vels[step] > 0 {
			vel = p.vels[step]
		}
		length := t.gate
		if step < len(p.lens) && p.lens[step] > 0 {
			length = float64(p.lens[step])
		}
		if v, ok := p.lenAt[step]; ok {
			length = v
		}
		s.retireRelease(ch, byte(note), fire, lead)
		s.schedule(fire, 0x90|ch, byte(note), byte(vel))
		switch {
		case length <= 0:
			// no note-off
		case length == float64(int64(length)):
			s.held = append(s.held, heldNote{endCounter: counter + int64(length), ch: ch, note: byte(note)})
		case stepTicks > 0:
			s.schedule(fire+uint64(length*stepTicks)-lead, 0x80|ch, byte(note), 0)
		}
	}
	if maxLen > 0 {
		s.curStep.Store(counter % int64(maxLen))
	}
}

func (s *Sequencer) releaseHeld(counter int64, fire, lead uint64) {
	// Whole-step notes that end on this step are released first, stamped from
	// this step's time, so they precede any note-on here whatever the tempo did.
	kept := s.held[:0]
	for _, h := range s.held {
		if h.endCounter <= counter {
			s.schedule(fire-lead, 0x80|h.ch, h.note, 0)
		} else {
			kept = append(kept, h)
		}
	}
	s.held = kept
}

// retireRelease handles a note-on for a key that an earlier note is still
// holding. MIDI 1.0 names a note by channel and key only, so the earlier note's
// release, arriving later, would end the new note instead. The earlier note is
// therefore released just before the new attack at `fire` and its pending
// release is withdrawn. A key with no pending release (a note with no length)
// gets nothing. A predicted release already handed to CoreMIDI cannot be
// withdrawn; that needs a fractional length ending within handoffLeadSec after
// the new attack. Caller holds mu.
func (s *Sequencer) retireRelease(ch, note byte, fire, lead uint64) {
	pending := false
	kept := s.held[:0]
	for _, h := range s.held {
		if h.ch == ch && h.note == note {
			pending = true
			continue
		}
		kept = append(kept, h)
	}
	s.held = kept
	q := s.queue[:0]
	for _, m := range s.queue {
		if m.a == 0x80|ch && m.b == note && m.ts > fire-lead {
			pending = true
			continue
		}
		q = append(q, m)
	}
	s.queue = q
	if pending {
		s.schedule(fire-lead, 0x80|ch, note, 0)
	}
}

// lookaheadSec is how far ahead of real time the internal clock generates
// steps into the queue. Heuristic carried over from the first version: 50 ms,
// against a 5 ms sleep between passes.
const lookaheadSec = 0.05

func (s *Sequencer) run(stop chan struct{}) {
	tps := float64(ticksPerSec())
	lookahead := uint64(lookaheadSec * tps)
	nextFire := float64(nowTicks())
	var counter int64
	for {
		now := nowTicks()
		for uint64(nextFire) <= now+lookahead {
			s.mu.Lock()
			select {
			case <-stop:
				// Stop has run or is about to; anything scheduled now would
				// outlive halt.
				s.mu.Unlock()
				return
			default:
			}
			stepTicks := 240.0 / (s.bpm * float64(s.stepsPerBar)) * tps
			s.emitStepLocked(counter, uint64(nextFire), stepTicks)
			s.mu.Unlock()
			counter++
			nextFire += stepTicks
		}
		select {
		case <-stop:
			return
		case <-time.After(5 * time.Millisecond):
		}
	}
}

// clocksPerBar is the number of MIDI Beat Clock ticks in one bar: 24 per
// quarter note, four quarter notes. Invariant of the sync mode: bars are 4/4.
const clocksPerBar = 96

// syncTickWindow bounds how many recent clock intervals the tempo estimate
// averages. Heuristic: one quarter note of clocks. The estimate uses the clocks
// of the last step when a step is shorter than that.
const syncTickWindow = 24

// RunSync slaves the sequencer to incoming MIDI Beat Clock from `events`
// (the DAW). Step k sits k*96/steps_per_bar clocks after Start. When that is a
// whole number the step fires at that clock's host timestamp; when it is not
// (a grid that does not divide 96), it fires the fraction of a clock later,
// using the recent clock interval. Timing is owned by the DAW's clock, not our
// process scheduling.
func (s *Sequencer) RunSync(events <-chan clockEvent) {
	s.mu.Lock()
	spb := int64(s.stepsPerBar)
	if spb < 1 {
		spb = 1
	}
	// Clock interval before any has been measured: from the preset's bpm.
	tickInterval := float64(ticksPerSec()) * 60.0 / (s.bpm * 24.0)
	s.mu.Unlock()

	var tickCount int64  // index of the current clock since Start
	var nextStep int64   // next step index to emit
	var recent []uint64  // timestamps of clocks since the transport last started or resumed
	expectFirst := false // next clock is tick 0

	// A pause must not be measured as a long clock interval, so the history is
	// dropped whenever the transport starts, stops or resumes. tickInterval
	// keeps its last value, which seeds the first steps after Continue.
	for ev := range events {
		switch ev.status {
		case 0xFA: // start: reset to top, next clock is tick 0
			s.halt(false)
			expectFirst = true
			nextStep = 0
			recent = recent[:0]
			s.playing.Store(true)
		case 0xFB: // continue
			recent = recent[:0]
			s.playing.Store(true)
		case 0xFC: // stop
			recent = recent[:0]
			if s.playing.Swap(false) {
				s.halt(true)
			}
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
			ts := ev.ts
			if ts == 0 {
				ts = nowTicks()
			}
			recent = append(recent, ts)
			if len(recent) > syncTickWindow+1 {
				recent = recent[len(recent)-(syncTickWindow+1):]
			}
			if len(recent) >= 2 {
				m := int64(len(recent) - 1)
				if perStep := (clocksPerBar + spb - 1) / spb; m > perStep {
					m = perStep
				}
				first := recent[int64(len(recent))-1-m]
				if ts > first {
					tickInterval = float64(ts-first) / float64(m)
				}
			}
			// Emit every step k with tickCount <= k*96/spb < tickCount+1, in
			// integers: tickCount*spb <= k*96 < (tickCount+1)*spb.
			for nextStep*clocksPerBar < (tickCount+1)*spb {
				if pos := nextStep * clocksPerBar; pos >= tickCount*spb {
					frac := float64(pos-tickCount*spb) / float64(spb)
					fire := ts + uint64(frac*tickInterval)
					stepTicks := float64(clocksPerBar) / float64(spb) * tickInterval
					s.emitStep(nextStep, fire, stepTicks)
				}
				nextStep++
			}
		case 0xF2: // song position pointer: position in MIDI beats (16th notes)
			beats := int64(ev.d1) | int64(ev.d2)<<7
			// 16th note = 6 clocks; align tickCount so the next tick lands right.
			tickCount = beats*6 - 1
			expectFirst = false
			// First step at or after the next clock: ceil((tickCount+1)*spb/96).
			nextStep = ((tickCount+1)*spb + clocksPerBar - 1) / clocksPerBar
			recent = recent[:0]
			s.halt(false) // held notes belong to the position we left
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
				LenAt: stepsToLenAt(p.lenAt, spb), BendAt: stepsToBendAt(p.bendAt, spb),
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
			spec.LenAt, spec.BendAt = pats[0].LenAt, pats[0].BendAt
		}
		specs[ti] = spec
	}
	var sceneSpecs []SceneSpec
	for _, sc := range s.scenes {
		sceneSpecs = append(sceneSpecs, SceneSpec{Name: sc.name, Active: append([]int(nil), sc.active...)})
	}
	out := &Preset{Name: s.presetName, BPM: s.bpm, StepsPerBar: spb, Notes: s.notes, Scenes: sceneSpecs}
	// The top-level single-track form holds one pattern. A track that has a bank
	// is written in the tracks form, or its patterns would be lost.
	if s.multi || len(specs) > 1 || len(specs[0].Patterns) > 0 {
		out.Tracks = specs
	} else {
		out.Channel = specs[0].Channel
		out.BaseNote = specs[0].BaseNote
		out.Pieces = specs[0].Pieces
		out.Bars = specs[0].Bars
		out.Vel, out.Len = specs[0].Vel, specs[0].Len
		out.LenAt, out.BendAt = specs[0].LenAt, specs[0].BendAt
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
