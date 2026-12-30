package main

import (
	"embed"
	"encoding/json"
	"errors"
	"fmt"
	"os"
	"path/filepath"
	"sort"
)

// PatternSpec is one named pattern in a track's bank (a set of bar glyph-strings).
//
// Vel and Len are optional rows with the same shape as Bars, one character per
// step. Vel: '1'-'9' sets that hit's velocity level, '.' keeps the track default.
// Len: note length in whole steps, '1'-'9' then 'a'-'z' (10-35), '.' keeps the
// track default.
type PatternSpec struct {
	Name string   `json:"name"`
	Bars []string `json:"bars"`
	Vel  []string `json:"vel,omitempty"`
	Len  []string `json:"len,omitempty"`

	// LenAt and BendAt are keyed by position "bar:step", both counted from 1.
	// LenAt gives that hit's length in steps as a number, so it can be a
	// fraction or longer than a len character allows; it overrides len.
	// BendAt sends a pitch wheel value on the track's channel at that step,
	// whether or not the step has a hit: an offset from centre, -8192 to 8191,
	// 0 being centre.
	LenAt  map[string]float64 `json:"len_at,omitempty"`
	BendAt map[string]int     `json:"bend_at,omitempty"`
}

// TrackSpec is one track: its own channel, base note, glyph->index map, and a
// bank of patterns. note = base_note + index, sent on channel. Legacy presets
// use top-level `bars` (one pattern); new presets use `patterns`.
type TrackSpec struct {
	Name     string             `json:"name"`
	Channel  int                `json:"channel"`
	BaseNote int                `json:"base_note"`
	Pieces   map[string]int     `json:"pieces"`
	Patterns []PatternSpec      `json:"patterns,omitempty"`
	Bars     []string           `json:"bars,omitempty"`    // legacy single-pattern
	Vel      []string           `json:"vel,omitempty"`     // with Bars
	Len      []string           `json:"len,omitempty"`     // with Bars
	LenAt    map[string]float64 `json:"len_at,omitempty"`  // with Bars
	BendAt   map[string]int     `json:"bend_at,omitempty"` // with Bars

	// Velocity is the default velocity of this track's hits (0 = defaultVelocity).
	Velocity int `json:"velocity,omitempty"`
	// Gate is the default note length in steps, fractions allowed. 0 = send no
	// note-off (defaultGateSteps).
	Gate float64 `json:"gate,omitempty"`
}

// SceneSpec is a snapshot of which pattern each track plays (by index).
type SceneSpec struct {
	Name   string `json:"name"`
	Active []int  `json:"active"`
}

// patternSpecs returns the track's pattern bank, wrapping a legacy single
// `bars` into one pattern named "main".
func (t *TrackSpec) patternSpecs() []PatternSpec {
	if len(t.Patterns) > 0 {
		return t.Patterns
	}
	return []PatternSpec{{Name: "main", Bars: t.Bars, Vel: t.Vel, Len: t.Len, LenAt: t.LenAt, BendAt: t.BendAt}}
}

// Preset mirrors the JSON format read/written by the tracker. Supports the
// multi-track form ("tracks"), per-track pattern banks ("patterns"), scenes,
// and the legacy single-track form (top-level channel/base_note/pieces/bars).
type Preset struct {
	Name        string      `json:"name"`
	BPM         float64     `json:"bpm"`
	StepsPerBar int         `json:"steps_per_bar"`
	Notes       string      `json:"notes,omitempty"`
	Tracks      []TrackSpec `json:"tracks,omitempty"`
	Scenes      []SceneSpec `json:"scenes,omitempty"`

	// legacy single-track fields (used only when Tracks is empty)
	Channel  int                `json:"channel,omitempty"`
	BaseNote int                `json:"base_note,omitempty"`
	Pieces   map[string]int     `json:"pieces,omitempty"`
	Bars     []string           `json:"bars,omitempty"`
	Vel      []string           `json:"vel,omitempty"`
	Len      []string           `json:"len,omitempty"`
	LenAt    map[string]float64 `json:"len_at,omitempty"`
	BendAt   map[string]int     `json:"bend_at,omitempty"`
	Velocity int                `json:"velocity,omitempty"`
	Gate     float64            `json:"gate,omitempty"`
}

// trackSpecs returns the normalized track list (wrapping a legacy single-track
// preset into one track).
func (p *Preset) trackSpecs() []TrackSpec {
	if len(p.Tracks) > 0 {
		return p.Tracks
	}
	return []TrackSpec{{
		Name:     "track",
		Channel:  p.Channel,
		BaseNote: p.BaseNote,
		Pieces:   p.Pieces,
		Bars:     p.Bars,
		Vel:      p.Vel,
		Len:      p.Len,
		LenAt:    p.LenAt,
		BendAt:   p.BendAt,
		Velocity: p.Velocity,
		Gate:     p.Gate,
	}}
}

// Velocity levels. A vel row holds one digit per step; level d plays at MIDI
// velocity velPerLevel*d + velBase, so '1' is 15 and '9' is 127.
// Default, not tuned: nine evenly spaced levels that end on full scale.
const (
	velPerLevel = 14
	velBase     = 1
)

// rowsToVels flattens vel rows into one MIDI velocity per step (0 = track
// default), padded or cut to n steps.
func rowsToVels(rows []string, n int) []int {
	out := make([]int, n)
	i := 0
	for _, row := range rows {
		for _, r := range row {
			if i >= n {
				return out
			}
			if r >= '1' && r <= '9' {
				out[i] = velPerLevel*int(r-'0') + velBase
			}
			i++
		}
	}
	return out
}

// rowsToLens flattens len rows into one note length in steps per step (0 = track
// default), padded or cut to n steps.
func rowsToLens(rows []string, n int) []int {
	out := make([]int, n)
	i := 0
	for _, row := range rows {
		for _, r := range row {
			if i >= n {
				return out
			}
			switch {
			case r >= '1' && r <= '9':
				out[i] = int(r - '0')
			case r >= 'a' && r <= 'z':
				out[i] = int(r-'a') + 10
			}
			i++
		}
	}
	return out
}

// velsToRows and lensToRows are the inverses, for save. They return nil when no
// step departs from the track default, so presets that do not use the feature
// are written as before.
func velsToRows(vels []int, spb int) []string {
	return valuesToRows(vels, spb, func(v int) byte {
		d := (v - velBase + velPerLevel/2) / velPerLevel
		if d < 1 {
			d = 1
		}
		if d > 9 {
			d = 9
		}
		return byte('0' + d)
	})
}

func lensToRows(lens []int, spb int) []string {
	return valuesToRows(lens, spb, func(v int) byte {
		if v > 35 {
			v = 35
		}
		if v < 10 {
			return byte('0' + v)
		}
		return byte('a' + v - 10)
	})
}

func valuesToRows(vals []int, spb int, glyph func(int) byte) []string {
	used := false
	for _, v := range vals {
		if v > 0 {
			used = true
			break
		}
	}
	if !used {
		return nil
	}
	var rows []string
	var b []byte
	for i, v := range vals {
		if i > 0 && i%spb == 0 {
			rows = append(rows, string(b))
			b = b[:0]
		}
		if v > 0 {
			b = append(b, glyph(v))
		} else {
			b = append(b, '.')
		}
	}
	if len(b) > 0 {
		rows = append(rows, string(b))
	}
	return rows
}

// barsToCells flattens bar glyph-strings into one index per step (-1 empty).
func barsToCells(bars []string, pieces map[string]int) []int {
	var cells []int
	for _, bar := range bars {
		for _, r := range bar {
			ch := string(r)
			if ch == "." || ch == " " {
				cells = append(cells, -1)
				continue
			}
			if idx, ok := pieces[ch]; ok {
				cells = append(cells, idx)
			} else {
				cells = append(cells, -1)
			}
		}
	}
	return cells
}

// labelsFor builds the index->glyph display map for a track's pieces.
func labelsFor(pieces map[string]int) map[int]string {
	labels := map[int]string{}
	for g, idx := range pieces {
		labels[idx] = g
	}
	return labels
}

// Pitch wheel range. A bend_at value is an offset from centre; the wire value is
// offset + bendCentre, 14 bits. Invariant of MIDI.
const (
	bendCentre = 8192
	bendMin    = -8192
	bendMax    = 8191
)

// parsePos turns a "bar:step" position, both counted from 1, into a step index
// from the start of the pattern.
func parsePos(key string, spb int) (int, error) {
	var bar, step int
	var rest string
	if n, _ := fmt.Sscanf(key, "%d:%d%s", &bar, &step, &rest); n != 2 {
		return 0, fmt.Errorf("position %q is not bar:step", key)
	}
	if bar < 1 || step < 1 || step > spb {
		return 0, fmt.Errorf("position %q is outside a bar of %d steps", key, spb)
	}
	return (bar-1)*spb + step - 1, nil
}

func formatPos(idx, spb int) string {
	return fmt.Sprintf("%d:%d", idx/spb+1, idx%spb+1)
}

// lenAtToSteps and bendAtToSteps convert the keyed forms to step indices,
// dropping entries that do not parse or fall outside the pattern. validate
// reports those at load, so here they are only skipped.
func lenAtToSteps(m map[string]float64, spb, n int) map[int]float64 {
	if len(m) == 0 {
		return nil
	}
	out := map[int]float64{}
	for k, v := range m {
		if i, err := parsePos(k, spb); err == nil && i < n && v > 0 {
			out[i] = v
		}
	}
	return out
}

func bendAtToSteps(m map[string]int, spb, n int) map[int]int {
	if len(m) == 0 {
		return nil
	}
	out := map[int]int{}
	for k, v := range m {
		if i, err := parsePos(k, spb); err == nil && i < n && v >= bendMin && v <= bendMax {
			out[i] = v
		}
	}
	return out
}

func stepsToLenAt(m map[int]float64, spb int) map[string]float64 {
	if len(m) == 0 {
		return nil
	}
	out := map[string]float64{}
	for i, v := range m {
		out[formatPos(i, spb)] = v
	}
	return out
}

func stepsToBendAt(m map[int]int, spb int) map[string]int {
	if len(m) == 0 {
		return nil
	}
	out := map[string]int{}
	for i, v := range m {
		out[formatPos(i, spb)] = v
	}
	return out
}

// validate rejects len_at and bend_at entries that could not take effect: a
// position that is not bar:step or lies outside the pattern, a length that is
// not positive, a bend outside the wheel's range. Failing at load beats a
// preset that silently plays without them.
func (p *Preset) validate() error {
	spb := p.StepsPerBar
	for _, t := range p.trackSpecs() {
		for _, ps := range t.patternSpecs() {
			n := 0
			for _, bar := range ps.Bars {
				n += len([]rune(bar))
			}
			where := fmt.Sprintf("track %q pattern %q", t.Name, ps.Name)
			for k, v := range ps.LenAt {
				i, err := parsePos(k, spb)
				if err != nil {
					return fmt.Errorf("%s len_at: %w", where, err)
				}
				if i >= n {
					return fmt.Errorf("%s len_at: position %q is past the end of the pattern (%d steps)", where, k, n)
				}
				if v <= 0 {
					return fmt.Errorf("%s len_at %q: length %v is not positive", where, k, v)
				}
			}
			for k, v := range ps.BendAt {
				i, err := parsePos(k, spb)
				if err != nil {
					return fmt.Errorf("%s bend_at: %w", where, err)
				}
				if i >= n {
					return fmt.Errorf("%s bend_at: position %q is past the end of the pattern (%d steps)", where, k, n)
				}
				if v < bendMin || v > bendMax {
					return fmt.Errorf("%s bend_at %q: %d is outside %d to %d", where, k, v, bendMin, bendMax)
				}
			}
		}
	}
	return nil
}

func writePreset(path string, p *Preset) error {
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// presetDir is where bare preset names resolve on disk. Override with
// --preset-dir (e.g. point it at an rcy checkout's presets/tracker). Full .json
// paths always work regardless of this.
var presetDir = "presets"

// builtinPresets are the presets compiled into the binary, so a downloaded
// build runs without a presets folder beside it. A file on disk with the same
// name is found first.
//
//go:embed presets/*.json
var builtinPresets embed.FS

func builtinPreset(name string) ([]byte, bool) {
	data, err := builtinPresets.ReadFile("presets/" + name + ".json")
	return data, err == nil
}

// resolvePresetPath returns the file a preset is read from and saved to. The
// order is: the path as given, presetDir, the working directory, built in. A
// built-in preset has no file: its path is <name>.json in the working
// directory, which is where a save writes it and where the next run finds it.
func resolvePresetPath(nameOrPath string) (string, error) {
	if filepath.Ext(nameOrPath) == ".json" {
		if _, err := os.Stat(nameOrPath); err == nil {
			return nameOrPath, nil
		}
	}
	cand := filepath.Join(presetDir, nameOrPath+".json")
	if _, err := os.Stat(cand); err == nil {
		return cand, nil
	}
	local := nameOrPath + ".json"
	if _, err := os.Stat(local); err == nil {
		return local, nil
	}
	if _, ok := builtinPreset(nameOrPath); ok {
		return local, nil
	}
	return "", fmt.Errorf("no preset %q (looked for %s, %s and the built-in presets)", nameOrPath, cand, local)
}

func loadPreset(nameOrPath string) (*Preset, error) {
	path, err := resolvePresetPath(nameOrPath)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
	if errors.Is(err, os.ErrNotExist) {
		// resolvePresetPath named a file that is not there: a built-in preset.
		if builtin, ok := builtinPreset(nameOrPath); ok {
			data, err = builtin, nil
		}
	}
	if err != nil {
		return nil, err
	}
	var p Preset
	if err := json.Unmarshal(data, &p); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if p.StepsPerBar == 0 {
		p.StepsPerBar = 16
	}
	if err := p.validate(); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	return &p, nil
}

func listPresets() []string {
	seen := map[string]bool{}
	var names []string
	add := func(file string) {
		if filepath.Ext(file) != ".json" {
			return
		}
		n := file[:len(file)-len(".json")]
		if !seen[n] {
			seen[n] = true
			names = append(names, n)
		}
	}
	if entries, err := os.ReadDir(presetDir); err == nil {
		for _, e := range entries {
			add(e.Name())
		}
	}
	if entries, err := builtinPresets.ReadDir("presets"); err == nil {
		for _, e := range entries {
			add(e.Name())
		}
	}
	sort.Strings(names)
	return names
}
