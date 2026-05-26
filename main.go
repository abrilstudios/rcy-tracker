package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strings"
	"syscall"
	"time"
)

func main() {
	preset := flag.String("preset", "", "pattern preset (name in presets/tracker, or path to .json)")
	port := flag.String("port", "", "MIDI output port substring (default: auto-detect Volt)")
	bpmOverride := flag.Float64("bpm", 0, "tempo override")
	spbOverride := flag.Int("steps-per-bar", 0, "grid resolution override")
	listPorts := flag.Bool("list-ports", false, "list MIDI destinations and exit")
	listPre := flag.Bool("list-presets", false, "list pattern presets and exit")
	flag.Parse()

	if err := midiInit(); err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}

	if *listPorts {
		for i, d := range listDestinations() {
			fmt.Printf("[%d] %s\n", i, d.name)
		}
		return
	}
	if *listPre {
		for _, n := range listPresets() {
			fmt.Println(n)
		}
		return
	}
	if *preset == "" {
		fmt.Fprintln(os.Stderr, "need --preset (or --list-presets)")
		os.Exit(1)
	}

	p, err := loadPreset(*preset)
	if err != nil {
		fmt.Fprintln(os.Stderr, err)
		os.Exit(1)
	}
	if *bpmOverride > 0 {
		p.BPM = *bpmOverride
	}
	if *spbOverride > 0 {
		p.StepsPerBar = *spbOverride
	}

	dest, ok := resolveDestination(*port)
	if !ok {
		fmt.Fprintln(os.Stderr, "no matching MIDI destination (try --list-ports)")
		os.Exit(1)
	}

	cells, labels := p.cells()
	path, _ := resolvePresetPath(*preset)
	seq := NewSequencer(dest, p, cells, labels, path)

	runTUI(seq, p, labels, dest.name)
}

const (
	keyUp   = 1000
	keyDown = 1001
)

// --- minimal TUI -----------------------------------------------------------

func runTUI(seq *Sequencer, p *Preset, labels map[int]string, portName string) {
	orig := ttyRaw()
	cleanup := func() {
		seq.Stop()
		ttyRestore(orig)
		fmt.Print("\033[?25h") // show cursor
	}
	defer cleanup()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)

	keys := make(chan int, 16)
	go readKeys(keys)

	cursor := 0
	message := ""
	fmt.Print("\033[?25l") // hide cursor
	ticker := time.NewTicker(33 * time.Millisecond)
	defer ticker.Stop()

	for {
		n := seq.NumSteps()
		select {
		case <-sig:
			return
		case k := <-keys:
			switch {
			case k == 'q' || k == 3: // q or ctrl-c
				return
			case k == '\r' || k == '\n':
				if seq.Playing() {
					seq.Stop()
				} else {
					seq.Start()
				}
			case k == keyUp || k == 'k':
				cursor = (cursor - 1 + n) % n
			case k == keyDown || k == 'j':
				cursor = (cursor + 1) % n
			case k == ' ': // clear
				seq.SetCell(cursor, -1)
				cursor = (cursor + 1) % n
			case k == '+' || k == '=':
				seq.AdjustBPM(1)
			case k == '-':
				seq.AdjustBPM(-1)
			case k == 's':
				if name, err := seq.Save(); err != nil {
					message = "save failed: " + err.Error()
				} else {
					message = "saved " + name
				}
			case k >= 0 && k < 256 && strings.IndexByte(entryKeys, byte(k)) >= 0:
				idx := strings.IndexByte(entryKeys, byte(k))
				if p.BaseNote+idx <= 127 {
					seq.SetCell(cursor, idx)
					cursor = (cursor + 1) % n
				}
			}
		case <-ticker.C:
			render(seq, p, labels, portName, cursor, message)
		}
	}
}

func readKeys(keys chan<- int) {
	r := bufio.NewReader(os.Stdin)
	for {
		b, err := r.ReadByte()
		if err != nil {
			return
		}
		if b == 27 { // ESC: maybe an arrow sequence
			b2, e2 := r.ReadByte()
			if e2 != nil {
				return
			}
			if b2 == '[' {
				b3, e3 := r.ReadByte()
				if e3 != nil {
					return
				}
				switch b3 {
				case 'A':
					keys <- keyUp
				case 'B':
					keys <- keyDown
				}
				continue
			}
			keys <- int(b2)
			continue
		}
		keys <- int(b)
	}
}

func render(seq *Sequencer, p *Preset, labels map[int]string, portName string, cursor int, message string) {
	cells := seq.Snapshot()
	spb := p.StepsPerBar
	if spb < 1 {
		spb = 1
	}
	bars := len(cells) / spb
	status := "STOP"
	if seq.Playing() {
		status = "PLAY"
	}
	var sb strings.Builder
	sb.WriteString("\033[2J\033[H") // clear + home
	fmt.Fprintf(&sb, " rcy tracker (go)  %s  %.0f BPM  ch%d  %dx%d-grid  -> %s\r\n",
		status, seq.BPM(), p.Channel+1, bars, spb, portName)
	hdr := p.Name
	if message != "" {
		hdr += "   [" + message + "]"
	}
	fmt.Fprintf(&sb, " %s\r\n", hdr)
	cur := seq.Step()
	for i, idx := range cells {
		glyph := ".."
		note := "---"
		if idx >= 0 {
			glyph = labels[idx]
			note = noteName(p.BaseNote + idx)
		}
		marker := " "
		if seq.Playing() && cur == i {
			marker = ">"
		}
		grid := " "
		cell := i % spb
		switch {
		case cell == 0:
			grid = "|"
		case spb >= 4 && cell%(spb/4) == 0:
			grid = ":"
		}
		line := fmt.Sprintf("%s%s%d.%02d  %-2s  %s", marker, grid, i/spb+1, cell+1, glyph, note)
		if i == cursor {
			line = "\033[7m" + line + "\033[0m" // reverse video = cursor
		}
		sb.WriteString(line + "\r\n")
	}
	sb.WriteString("\r\n 1-9/a-g place  space clear  j/k move  enter play/stop  +/- tempo  s save  q quit\r\n")
	os.Stdout.WriteString(sb.String())
}

var noteNames = []string{"C", "C#", "D", "D#", "E", "F", "F#", "G", "G#", "A", "A#", "B"}

func noteName(n int) string {
	return fmt.Sprintf("%s%d", noteNames[((n%12)+12)%12], n/12-2)
}

// --- raw terminal via stty (no external deps) ------------------------------

func ttyRaw() string {
	out, _ := exec.Command("stty", "-f", "/dev/tty", "-g").Output()
	orig := strings.TrimSpace(string(out))
	exec.Command("stty", "-f", "/dev/tty", "cbreak", "-echo").Run()
	return orig
}

func ttyRestore(orig string) {
	if orig != "" {
		exec.Command("stty", "-f", "/dev/tty", orig).Run()
	} else {
		exec.Command("stty", "-f", "/dev/tty", "sane").Run()
	}
}
