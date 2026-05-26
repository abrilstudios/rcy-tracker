package main

import (
	"encoding/json"
	"fmt"
	"os"
	"path/filepath"
)

// Preset mirrors the JSON format read/written by the tracker (presets/tracker/*.json).
type Preset struct {
	Name        string         `json:"name"`
	BPM         float64        `json:"bpm"`
	BaseNote    int            `json:"base_note"`
	Channel     int            `json:"channel"`
	StepsPerBar int            `json:"steps_per_bar"`
	Pieces      map[string]int `json:"pieces"`
	Notes       string         `json:"notes,omitempty"`
	Bars        []string       `json:"bars"`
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

// cells flattens the bar glyph-strings into one slice index per step
// (-1 = empty). labels maps a slice index back to its display glyph.
func (p *Preset) cells() (cells []int, labels map[int]string) {
	labels = map[int]string{}
	for g, idx := range p.Pieces {
		labels[idx] = g
	}
	for _, bar := range p.Bars {
		for _, r := range bar {
			ch := string(r)
			if ch == "." || ch == " " {
				cells = append(cells, -1)
				continue
			}
			if idx, ok := p.Pieces[ch]; ok {
				cells = append(cells, idx)
			} else {
				cells = append(cells, -1)
			}
		}
	}
	return cells, labels
}
