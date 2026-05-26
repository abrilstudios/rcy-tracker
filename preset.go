package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// TrackSpec is one track in a multi-track preset: its own channel, base note,
// glyph->index map, and bar grid. note = base_note + index, sent on channel.
type TrackSpec struct {
	Name     string         `json:"name"`
	Channel  int            `json:"channel"`
	BaseNote int            `json:"base_note"`
	Pieces   map[string]int `json:"pieces"`
	Bars     []string       `json:"bars"`
}

// Preset mirrors the JSON format read/written by the tracker. It supports both
// the new multi-track form ("tracks": [...]) and the legacy single-track form
// (top-level channel/base_note/pieces/bars).
type Preset struct {
	Name        string      `json:"name"`
	BPM         float64     `json:"bpm"`
	StepsPerBar int         `json:"steps_per_bar"`
	Notes       string      `json:"notes,omitempty"`
	Tracks      []TrackSpec `json:"tracks,omitempty"`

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

// cells flattens a track's bar glyph-strings into one index per step (-1 empty)
// and returns the glyph labels by index.
func (t *TrackSpec) cells() (cells []int, labels map[int]string) {
	labels = map[int]string{}
	for g, idx := range t.Pieces {
		labels[idx] = g
	}
	for _, bar := range t.Bars {
		for _, r := range bar {
			ch := string(r)
			if ch == "." || ch == " " {
				cells = append(cells, -1)
				continue
			}
			if idx, ok := t.Pieces[ch]; ok {
				cells = append(cells, idx)
			} else {
				cells = append(cells, -1)
			}
		}
	}
	return cells, labels
}

func writePreset(path string, p *Preset) error {
	data, err := json.MarshalIndent(p, "", "  ")
	if err != nil {
		return err
	}
	return os.WriteFile(path, append(data, '\n'), 0o644)
}

const presetDir = "presets/tracker"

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
