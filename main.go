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

	path, _ := resolvePresetPath(*preset)
	seq := NewSequencer(dest, p, path)
	runTUI(seq, p, dest.name)
}

const (
	keyUp    = 1000
	keyDown  = 1001
	keyLeft  = 1002
	keyRight = 1003
)

func runTUI(seq *Sequencer, p *Preset, portName string) {
	orig := ttyRaw()
	cleanup := func() {
		seq.Stop()
		ttyRestore(orig)
		fmt.Print("\033[?25h")
	}
	defer cleanup()

	sig := make(chan os.Signal, 1)
	signal.Notify(sig, os.Interrupt, syscall.SIGTERM)
	keys := make(chan int, 16)
	go readKeys(keys)

	curTrack, curStep := 0, 0
	message := ""
	fmt.Print("\033[?25l")
	ticker := time.NewTicker(33 * time.Millisecond)
	defer ticker.Stop()

	for {
		nSteps := seq.NumSteps()
		nTracks := seq.NumTracks()
		if nSteps == 0 || nTracks == 0 {
			return
		}
		select {
		case <-sig:
			return
		case k := <-keys:
			switch {
			case k == 'q' || k == 3:
				return
			case k == '\r' || k == '\n':
				if seq.Playing() {
					seq.Stop()
				} else {
					seq.Start()
				}
			case k == keyUp || k == 'k':
				curStep = (curStep - 1 + nSteps) % nSteps
			case k == keyDown || k == 'j':
				curStep = (curStep + 1) % nSteps
			case k == keyLeft || k == 'h':
				curTrack = (curTrack - 1 + nTracks) % nTracks
			case k == keyRight || k == 'l' || k == '\t':
				curTrack = (curTrack + 1) % nTracks
			case k == ' ':
				seq.SetCell(curTrack, curStep, -1)
				curStep = (curStep + 1) % nSteps
			case k == 'm':
				seq.ToggleMute(curTrack)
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
				seq.SetCell(curTrack, curStep, strings.IndexByte(entryKeys, byte(k)))
				curStep = (curStep + 1) % nSteps
			}
		case <-ticker.C:
			render(seq, p, portName, curTrack, curStep, message)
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
		if b == 27 {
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
				case 'C':
					keys <- keyRight
				case 'D':
					keys <- keyLeft
				}
				continue
			}
			keys <- int(b2)
			continue
		}
		keys <- int(b)
	}
}

func cellText(t TrackInfo, step int) string {
	if step >= len(t.Cells) || t.Cells[step] < 0 {
		return " .   --- "
	}
	idx := t.Cells[step]
	g := t.Labels[idx]
	if g == "" {
		g = "?"
	}
	return fmt.Sprintf(" %-2s  %-4s", g, noteName(t.BaseNote+idx))
}

func render(seq *Sequencer, p *Preset, portName string, curTrack, curStep int, message string) {
	tracks := seq.Snapshot()
	spb := p.StepsPerBar
	if spb < 1 {
		spb = 1
	}
	nSteps := seq.NumSteps()
	bars := nSteps / spb
	status := "STOP"
	if seq.Playing() {
		status = "PLAY"
	}
	var sb strings.Builder
	sb.WriteString("\033[2J\033[H")
	fmt.Fprintf(&sb, " rcy tracker (go)  %s  %.0f BPM  %dx%d-grid  -> %s\r\n", status, seq.BPM(), bars, spb, portName)
	hdr := p.Name
	if message != "" {
		hdr += "   [" + message + "]"
	}
	fmt.Fprintf(&sb, " %s\r\n", hdr)

	// track header row
	sb.WriteString("  st  ")
	for ti, t := range tracks {
		tag := fmt.Sprintf("ch%d", t.Channel+1)
		if t.Muted {
			tag = "MUTE"
		}
		col := fmt.Sprintf("%-9s", fmt.Sprintf("%s(%s)", t.Name, tag))
		if ti == curTrack {
			col = "\033[1m" + col + "\033[0m"
		} else if t.Muted {
			col = "\033[2m" + col + "\033[0m" // dim
		}
		sb.WriteString("|" + col)
	}
	sb.WriteString("\r\n")

	cur := seq.Step()
	for st := 0; st < nSteps; st++ {
		marker := " "
		if seq.Playing() && cur == st {
			marker = ">"
		}
		grid := " "
		cib := st % spb
		switch {
		case cib == 0:
			grid = "|"
		case spb >= 4 && cib%(spb/4) == 0:
			grid = ":"
		}
		fmt.Fprintf(&sb, "%s%s%d.%02d", marker, grid, st/spb+1, cib+1)
		for ti, t := range tracks {
			cell := cellText(t, st)
			if ti == curTrack && st == curStep {
				cell = "\033[7m" + cell + "\033[0m"
			} else if t.Muted {
				cell = "\033[2m" + cell + "\033[0m"
			}
			sb.WriteString("|" + cell)
		}
		sb.WriteString("\r\n")
	}
	sb.WriteString("\r\n 1-9/a-g place  space clear  j/k step  h/l track  m mute  enter play/stop  +/- tempo  s save  q quit\r\n")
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
