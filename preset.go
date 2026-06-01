package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// PatternSpec is one named pattern in a track's bank (a set of bar glyph-strings).
type PatternSpec struct {
	Name string   `json:"name"`
	Bars []string `json:"bars"`
}

// TrackSpec is one track: its own channel, base note, glyph->index map, and a
// bank of patterns. note = base_note + index, sent on channel. Legacy presets
// use top-level `bars` (one pattern); new presets use `patterns`.
type TrackSpec struct {
	Name     string         `json:"name"`
	Channel  int            `json:"channel"`
	BaseNote int            `json:"base_note"`
	Pieces   map[string]int `json:"pieces"`
	Patterns []PatternSpec  `json:"patterns,omitempty"`
	Bars     []string       `json:"bars,omitempty"` // legacy single-pattern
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
	return []PatternSpec{{Name: "main", Bars: t.Bars}}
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
	Channel  int            `json:"channel,omitempty"`
	BaseNote int            `json:"base_note,omitempty"`
	Pieces   map[string]int `json:"pieces,omitempty"`
	Bars     []string       `json:"bars,omitempty"`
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
	}}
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

func writePreset(path string, p *Preset) error {
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

// presetDir is where bare preset names resolve. Override with --preset-dir
// (e.g. point it at an rcy checkout's presets/tracker). Full .json paths always
// work regardless of this.
var presetDir = "presets"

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
	return "", fmt.Errorf("no preset %q (looked for %s)", nameOrPath, cand)
}

func loadPreset(nameOrPath string) (*Preset, error) {
	path, err := resolvePresetPath(nameOrPath)
	if err != nil {
		return nil, err
	}
	data, err := os.ReadFile(path)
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
	return &p, nil
}

func listPresets() []string {
	entries, err := os.ReadDir(presetDir)
	if err != nil {
		return nil
	}
	var names []string
	for _, e := range entries {
		if filepath.Ext(e.Name()) == ".json" {
			names = append(names, e.Name()[:len(e.Name())-len(".json")])
		}
	}
	return names
}
