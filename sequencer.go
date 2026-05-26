package main

import (
	"path/filepath"
	"sync"
	"sync/atomic"
	"time"
)

const entryKeys = "123456789abcdefg" // '1'-'9' -> idx 0-8, 'a'-'g' -> 9-15

// Track is one runtime voice: its own channel, base note, cells, and glyph
// labels. note = baseNote + cell index, sent on channel.
type Track struct {
	name     string
	channel  int
	baseNote int
	cells    []int
	labels   map[int]string
	pieces   map[string]int // original glyph->index map, for save
	muted    bool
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

// Sequencer plays N tracks to one MIDI destination via CoreMIDI timestamp
// scheduling. Cells are mutable for live editing, guarded by mu.
type Sequencer struct {
	dest       destination
	presetPath string
	presetName string
	notes      string
	multi      bool // loaded as a multi-track preset

	mu          sync.Mutex
	tracks      []*Track
	bpm         float64
	stepsPerBar int
	steps       int // total steps (assumed equal across tracks)

	playing atomic.Bool
	curStep atomic.Int64
	stopCh  chan struct{}
}

func NewSequencer(dest destination, p *Preset, path string) *Sequencer {
	specs := p.trackSpecs()
	tracks := make([]*Track, 0, len(specs))
	steps := 0
	for _, sp := range specs {
		cells, labels := sp.cells()
		if len(cells) > steps {
			steps = len(cells)
		}
		name := sp.Name
		if name == "" {
			name = "track"
		}
		tracks = append(tracks, &Track{
			name: name, channel: sp.Channel, baseNote: sp.BaseNote,
			cells: cells, labels: labels, pieces: sp.Pieces,
		})
	}
	return &Sequencer{
		dest: dest, presetPath: path, presetName: p.Name, notes: p.Notes,
		multi: len(p.Tracks) > 0,
		tracks: tracks, bpm: p.BPM, stepsPerBar: p.StepsPerBar, steps: steps,
	}
}

func (s *Sequencer) NumTracks() int { return len(s.tracks) }
func (s *Sequencer) NumSteps() int  { return s.steps }
func (s *Sequencer) Playing() bool  { return s.playing.Load() }
func (s *Sequencer) Step() int      { return int(s.curStep.Load()) }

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

// TrackInfo is a read-only snapshot for rendering.
type TrackInfo struct {
	Name     string
	BaseNote int
	Channel  int
	Cells    []int
	Labels   map[int]string
	Muted    bool
}

func (s *Sequencer) Snapshot() []TrackInfo {
	s.mu.Lock()
	defer s.mu.Unlock()
	out := make([]TrackInfo, len(s.tracks))
	for i, t := range s.tracks {
		c := make([]int, len(t.cells))
		copy(c, t.cells)
		out[i] = TrackInfo{Name: t.name, BaseNote: t.baseNote, Channel: t.channel,
			Cells: c, Labels: t.labels, Muted: t.muted}
	}
	return out
}

// ToggleMute flips a track's mute. When muting, an all-notes-off is sent on its
// channel so a held note doesn't hang.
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

func (s *Sequencer) SetCell(track, step, idx int) {
	s.mu.Lock()
	defer s.mu.Unlock()
	if track >= 0 && track < len(s.tracks) {
		t := s.tracks[track]
		if step >= 0 && step < len(t.cells) {
			t.cells[step] = idx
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
	s.mu.Lock()
	chans := map[int]bool{}
	for _, t := range s.tracks {
		chans[t.channel&0x0F] = true
	}
	s.mu.Unlock()
	for ch := range chans {
		send3(s.dest, 0, 0xB0|byte(ch), 123, 0) // all notes off
	}
}

func (s *Sequencer) run(stop chan struct{}) {
	tps := float64(ticksPerSec())
	lookahead := uint64(0.05 * tps)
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
			fire := uint64(nextFire)
			s.mu.Lock()
			stepTicks := 240.0 / (s.bpm * float64(s.stepsPerBar)) * tps
			for _, t := range s.tracks {
				n := len(t.cells)
				if n == 0 || t.muted {
					continue
				}
				idx := t.cells[int(counter%int64(n))]
				if idx >= 0 {
					note := t.baseNote + idx
					if note >= 0 && note <= 127 {
						send3(s.dest, fire, 0x90|byte(t.channel&0x0F), byte(note), velocity)
					}
				}
			}
			if s.steps > 0 {
				s.curStep.Store(counter % int64(s.steps))
			}
			s.mu.Unlock()
			counter++
			nextFire += stepTicks
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// Save serializes the current tracks back to the preset JSON, preserving form
// (multi-track vs legacy single-track) and metadata.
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
		var bars []string
		var b []byte
		for i := 0; i < len(t.cells); i++ {
			if i > 0 && i%spb == 0 {
				bars = append(bars, string(b))
				b = b[:0]
			}
			idx := t.cells[i]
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
		specs[ti] = TrackSpec{Name: t.name, Channel: t.channel, BaseNote: t.baseNote, Pieces: pieces, Bars: bars}
	}
	out := &Preset{Name: s.presetName, BPM: float64(int(s.bpm + 0.5)), StepsPerBar: spb, Notes: s.notes}
	if s.multi || len(specs) > 1 {
		out.Tracks = specs
	} else {
		out.Channel = specs[0].Channel
		out.BaseNote = specs[0].BaseNote
		out.Pieces = specs[0].Pieces
		out.Bars = specs[0].Bars
	}
	path := s.presetPath
	s.mu.Unlock()

	if err := writePreset(path, out); err != nil {
		return "", err
	}
	return filepath.Base(path), nil
}
