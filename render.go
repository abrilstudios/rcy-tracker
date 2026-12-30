package main

import (
	"encoding/json"
	"flag"
	"fmt"
	"math"
	"os"
	"os/exec"
	"path/filepath"
	"strconv"
	"strings"
)

type renderProgram struct {
	Channel int    `json:"channel"`
	Path    string `json:"path"`
}

type renderPlan struct {
	SampleRate int              `json:"sample_rate"`
	Frames     int              `json:"frames"`
	Programs   []renderProgram  `json:"programs"`
	Events     []map[string]any `json:"events"`
}

// Drive the same queue as live playback using a virtual nanosecond clock.
// Starting one second in leaves room for releases just ahead of an attack.
func compileRender(p *Preset, sr, bars, tailMS int) (*renderPlan, error) {
	if !(p.BPM > 0 && p.BPM <= 1000) || p.StepsPerBar < 1 || p.StepsPerBar > 4096 ||
		sr < 8000 || sr > 192000 || bars < 0 || bars > 65536 || tailMS < 0 || tailMS > 60000 {
		return nil, fmt.Errorf("invalid render tempo, resolution, rate, bar count or tail")
	}
	for _, t := range p.trackSpecs() {
		if t.Channel < 0 || t.Channel > 15 {
			return nil, fmt.Errorf("preset channel %d outside 0..15", t.Channel)
		}
	}
	var dest destination
	s := newSequencerState(dest, p, "")
	s.manualDispatch = true
	n := s.NumSteps()
	if bars > 0 {
		n = bars * p.StepsPerBar
	}
	const hz = 1e9
	step := 240.0 / (p.BPM * float64(p.StepsPerBar))
	frames := math.Round((float64(n)*step + float64(tailMS)/1000) * float64(sr))
	if n < 1 || !(frames >= 1 && frames <= 536870907) {
		return nil, fmt.Errorf("empty pattern or render exceeds WAV size limit")
	}
	plan := &renderPlan{SampleRate: sr, Frames: int(frames), Events: []map[string]any{}}
	s.send = func(ts uint64, a, b, c byte) {
		at := int(math.Round((float64(ts) - hz) * float64(sr) / hz))
		if at >= plan.Frames {
			return
		}
		e := map[string]any{"sample": max(0, at), "channel": int(a&15) + 1}
		switch a & 0xf0 {
		case 0x90:
			e["type"], e["note"], e["velocity"] = "note_on", int(b), int(c)
		case 0x80:
			e["type"], e["note"] = "note_off", int(b)
		case 0xe0:
			e["type"], e["value"] = "pitch_bend", int(b)|int(c)<<7
		}
		plan.Events = append(plan.Events, e)
	}
	stamp := func(i int64) uint64 { return hz + uint64(math.Round(float64(i)*step*hz)) }
	for i := int64(0); i < int64(n); i++ {
		fire := stamp(i)
		s.emitAtRate(i, fire, step*hz, hz)
		// Keep future releases cancellable by the next retrigger.
		s.handoffDue(fire)
	}
	// Finish held notes without starting another loop during the tail.
	for _, h := range s.held {
		if h.endCounter >= int64(n) && float64(h.endCounter)*step <= frames/float64(sr) {
			s.schedule(stamp(h.endCounter)-uint64(noteOffLeadSec*hz), 0x80|h.ch, h.note, 0)
		}
	}
	s.handoffDue(^uint64(0))
	return plan, nil
}

func runRender(args []string) error {
	if len(args) == 0 {
		return fmt.Errorf("usage: rcy-tracker render PRESET --program 1=program.json --out mix.wav [--stems]")
	}
	f := flag.NewFlagSet("render", flag.ContinueOnError)
	out := f.String("out", "mix.wav", "new stereo WAV")
	sr := f.Int("sr", 48000, "sample rate")
	bars := f.Int("bars", 0, "bars to play, default longest active pattern")
	tail := f.Int("tail-ms", 0, "extra time for releases")
	stems := f.Bool("stems", false, "keep channel WAVs")
	engine := f.String("renderer", "rcy-render", "Atlantis adapter executable")
	planOnly := f.Bool("plan-only", false, "write the JSON plan to stdout and exit")
	var programs []renderProgram
	seen := map[int]bool{}
	f.Func("program", "MIDI channel=Atlantis program JSON", func(v string) error {
		key, path, ok := strings.Cut(v, "=")
		ch, err := strconv.Atoi(key)
		if !ok || err != nil || ch < 1 || ch > 16 || seen[ch] || path == "" {
			return fmt.Errorf("expected a unique 1..16=path")
		}
		abs, err := filepath.Abs(path)
		if err != nil {
			return err
		}
		seen[ch] = true
		programs = append(programs, renderProgram{ch, abs})
		return nil
	})
	if err := f.Parse(args[1:]); err != nil {
		return err
	}
	if f.NArg() != 0 {
		return fmt.Errorf("unexpected arguments %v", f.Args())
	}
	p, err := loadPreset(args[0])
	if err != nil {
		return err
	}
	plan, err := compileRender(p, *sr, *bars, *tail)
	if err != nil {
		return err
	}
	plan.Programs = programs
	if *planOnly {
		return json.NewEncoder(os.Stdout).Encode(plan)
	}
	for _, e := range plan.Events {
		if !seen[e["channel"].(int)] {
			return fmt.Errorf("missing --program for MIDI channel %v", e["channel"])
		}
	}
	if !strings.EqualFold(filepath.Ext(*out), ".wav") {
		return fmt.Errorf("--out must end in .wav")
	}
	work, err := os.MkdirTemp(filepath.Dir(*out), ".rcy-render-")
	if err != nil {
		return err
	}
	defer os.RemoveAll(work)
	data, err := json.Marshal(plan)
	if err != nil {
		return err
	}
	file := filepath.Join(work, "plan.json")
	if err := os.WriteFile(file, data, 0600); err != nil {
		return err
	}
	dir := filepath.Join(work, "audio")
	opts := []string{file, dir}
	if *stems {
		opts = append(opts, "--stems")
	}
	cmd := exec.Command(*engine, opts...)
	cmd.Stderr = os.Stderr
	result, err := cmd.Output()
	if err != nil {
		return fmt.Errorf("Atlantis render: %w", err)
	}
	base := strings.TrimSuffix(*out, filepath.Ext(*out))
	files := [][2]string{{file, base + ".plan.json"}}
	if *stems {
		for _, p := range programs {
			name := fmt.Sprintf("ch%d.wav", p.Channel)
			files = append(files, [2]string{filepath.Join(dir, name), base + "." + name})
		}
	}
	files = append(files, [2]string{filepath.Join(dir, "mix.wav"), *out})
	for i, pair := range files {
		if err := os.Link(pair[0], pair[1]); err != nil {
			for _, prev := range files[:i] {
				os.Remove(prev[1])
			}
			return err
		}
	}
	_, err = os.Stdout.Write(result)
	return err
}
