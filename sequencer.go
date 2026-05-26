package main

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const entryKeys = "123456789abcdefg" // '1'-'9' -> idx 0-8, 'a'-'g' -> 9-15

// Sequencer plays (and holds) a step pattern, sending to a MIDI destination via
// CoreMIDI timestamp scheduling: each note is queued with a precise future
// host-time, so delivery jitter is owned by the driver, not our Go loop. The
// pattern cells are mutable for live editing, guarded by mu against the clock.
type Sequencer struct {
	dest        destination
	baseNote    int
	preset      *Preset
	presetPath  string
	labels      map[int]string

	mu          sync.Mutex
	cells       []int // slice index per step, -1 empty
	bpm         float64
	channel     int
	stepsPerBar int

	playing atomic.Bool
	curStep atomic.Int64
	stopCh  chan struct{}
}

func NewSequencer(dest destination, p *Preset, cells []int, labels map[int]string, path string) *Sequencer {
	return &Sequencer{
		dest:        dest,
		baseNote:    p.BaseNote,
		preset:      p,
		presetPath:  path,
		labels:      labels,
		cells:       cells,
		bpm:         p.BPM,
		channel:     p.Channel,
		stepsPerBar: p.StepsPerBar,
	}
}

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

func (s *Sequencer) NumSteps() int {
	s.mu.Lock()
	defer s.mu.Unlock()
	return len(s.cells)
}

// SetCell sets step i to slice index idx (-1 to clear).
func (s *Sequencer) SetCell(i, idx int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if i >= 0 && i < len(s.cells) {
		s.cells[i] = idx
	}
}

// Snapshot returns a copy of the cells for rendering.
func (s *Sequencer) Snapshot() []int {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]int, len(s.cells))
	copy(out, s.cells)
	return out
}

func (s *Sequencer) Playing() bool { return s.playing.Load() }
func (s *Sequencer) Step() int     { return int(s.curStep.Load()) }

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
	send3(s.dest, 0, 0xB0|byte(s.channel&0x0F), 123, 0) // all notes off
}

func (s *Sequencer) run(stop chan struct{}) {
	tps := float64(ticksPerSec())
	lookahead := uint64(0.05 * tps) // schedule up to 50ms ahead
	const velocity = 100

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
			n := len(s.cells)
			if n == 0 {
				s.mu.Unlock()
				return
			}
			idx := s.cells[int(counter%int64(n))]
			stepTicks := 240.0 / (s.bpm * float64(s.stepsPerBar)) * tps
			ch := byte(s.channel & 0x0F)
			s.curStep.Store(counter % int64(n))
			s.mu.Unlock()

			// No per-step note-off: the shared mute group chokes the previous
			// voice on note-on, and play-to-end ignores note length. Sending a
			// note-off here only adds MIDI-wire delay + a release-retrigger dip.
			// (All-notes-off is sent on Stop.)
			if idx >= 0 {
				send3(s.dest, uint64(nextFire), 0x90|ch, byte(s.baseNote+idx), velocity)
			}
			counter++
			nextFire += stepTicks
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Save serializes the current pattern back to its preset JSON, preserving the
// base metadata (name, notes). Returns the filename written.
func (s *Sequencer) Save() (string, error) {
	s.mu.Lock()
	spb := s.stepsPerBar
	if spb < 1 {
		spb = 1
	}
	pieces := map[string]int{}
	for g, idx := range s.preset.Pieces {
		pieces[g] = idx
	}
	bars := []string{}
	var b []byte
	for i := 0; i < len(s.cells); i++ {
		if i > 0 && i%spb == 0 {
			bars = append(bars, string(b))
			b = b[:0]
		}
		idx := s.cells[i]
		if idx < 0 {
			b = append(b, '.')
		} else {
			g := s.glyphFor(idx)
			b = append(b, g...)
			pieces[g] = idx
		}
	}
	if len(b) > 0 {
		bars = append(bars, string(b))
	}
	out := *s.preset
	out.BPM = float64(int(s.bpm + 0.5))
	out.BaseNote = s.baseNote
	out.Channel = s.channel
	out.StepsPerBar = spb
	out.Pieces = pieces
	out.Bars = bars
	path := s.presetPath
	s.mu.Unlock()

	if err := writePreset(path, &out); err != nil {
		return "", err
	}
	return filepath.Base(path), nil
}

// glyphFor is the save/display glyph for a slice index: its label, else its
// entry-key character (matching the Python tracker's round-trip behavior).
func (s *Sequencer) glyphFor(idx int) string {
	if g, ok := s.labels[idx]; ok {
		return g
	}
	if idx >= 0 && idx < len(entryKeys) {
		return string(entryKeys[idx])
	}
	return "?"
}
