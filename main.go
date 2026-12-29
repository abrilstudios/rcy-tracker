package main

import (
	"bufio"
	"flag"
	"fmt"
	"os"
	"os/exec"
	"os/signal"
	"strconv"
	"strings"
	"syscall"
	"time"
)

func main() {
	preset := flag.String("preset", "", "pattern preset (name in presets/tracker, or path to .json)")
	port := flag.String("port", "", "MIDI output port substring (default: auto-detect Volt)")
	bpmOverride := flag.Float64("bpm", 0, "tempo override")
	handoffMs := flag.Float64("handoff-ms", handoffLeadSec*1000, "how long before its time a note is given to CoreMIDI; a note due within this of a stop still sounds")
	spbOverride := flag.Int("steps-per-bar", 0, "grid resolution override")
	listPorts := flag.Bool("list-ports", false, "list MIDI destinations and exit")
	listPre := flag.Bool("list-presets", false, "list pattern presets and exit")
	sync := flag.Bool("sync", false, "slave to a DAW: receive MIDI Beat Clock on a virtual port 'rcy tracker'")
	presetDirFlag := flag.String("preset-dir", "", "directory bare preset names resolve in (default: ./presets)")
	flag.Parse()
	if *handoffMs > 0 {
		handoffLeadSec = *handoffMs / 1000
	}

	if *presetDirFlag != "" {
		presetDir = *presetDirFlag
	}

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

	if *sync {
		if err := openVirtualDest("rcy tracker"); err != nil {
			fmt.Fprintln(os.Stderr, err)
			os.Exit(1)
		}
		go seq.RunSync(clockEvents)
	}
	runTUI(seq, p, dest.name, *sync)
}

const (
	keyUp    = 1000
	keyDown  = 1001
	keyLeft  = 1002
	keyRight = 1003
	colW     = 11
)

func runTUI(seq *Sequencer, p *Preset, portName string, sync bool) {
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
				if sync {
					break // DAW drives transport in sync mode
				}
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
			case k == ']':
				seq.CyclePattern(curTrack, 1) // next pattern on this track
			case k == '[':
				seq.CyclePattern(curTrack, -1)
			case k == '}':
				seq.CycleScene(1) // next scene (all tracks)
			case k == '{':
				seq.CycleScene(-1)
			case k == 'n':
				name := seq.NewPattern(curTrack) // clone active pattern into a new slot
				message = "new pattern " + name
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
			render(seq, p, portName, curTrack, curStep, message, sync)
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
				// CSI: read any params until the final letter (so modified
				// arrows like ESC [ 1 ; 2 A are consumed cleanly, not leaked).
				var final byte
				for {
					c, e := r.ReadByte()
					if e != nil {
						return
					}
					if c >= '@' && c <= '~' {
						final = c
						break
					}
				}
				switch final {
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
		return pad(" .   ---", colW)
	}
	idx := t.Cells[step]
	g := t.Labels[idx]
	if g == "" {
		g = "?"
	}
	return pad(fmt.Sprintf(" %-2s  %-4s", g, noteName(t.BaseNote+idx)), colW)
}

// pad/truncate a plain string to exactly w columns.
func pad(s string, w int) string {
	if len(s) > w {
		return s[:w]
	}
	return s + strings.Repeat(" ", w-len(s))
}

func render(seq *Sequencer, p *Preset, portName string, curTrack, curStep int, message string, sync bool) {
	tracks := seq.Snapshot()
	scn := seq.SceneInfo()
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
	if sync {
		status = "SYNC:" + status // DAW-driven; PLAY/STOP reflects host transport
	}
	var sb strings.Builder
	sb.WriteString("\033[2J\033[H")
	line := fmt.Sprintf(" rcy tracker (go)  %s  %s BPM  %dx%d-grid", status, strconv.FormatFloat(seq.BPM(), 'f', -1, 64), bars, spb)
	if scn.Count > 0 {
		line += fmt.Sprintf("  scene %s(%d/%d)", scn.Name, scn.Idx+1, scn.Count)
	}
	line += "  -> " + portName
	fmt.Fprintf(&sb, "%s\r\n", line)
	hdr := p.Name
	if message != "" {
		hdr += "   [" + message + "]"
	}
	fmt.Fprintf(&sb, " %s\r\n", hdr)

	// track name + channel/mute row
	sb.WriteString("  st  ")
	for ti, t := range tracks {
		tag := fmt.Sprintf("ch%d", t.Channel+1)
		if t.Muted {
			tag = "MUTE"
		}
		col := pad(fmt.Sprintf("%s(%s)", t.Name, tag), colW)
		if ti == curTrack {
			col = "\033[1m" + col + "\033[0m"
		} else if t.Muted {
			col = "\033[2m" + col + "\033[0m"
		}
		sb.WriteString("|" + col)
	}
	sb.WriteString("\r\n")

	// pattern name + index row (with * when a swap is pending)
	sb.WriteString("      ")
	for ti, t := range tracks {
		star := ""
		if t.Pending {
			star = "*"
		}
		col := pad(fmt.Sprintf(" %s %d/%d%s", t.PatternName, t.PatternIdx+1, t.NumPatterns, star), colW)
		if ti == curTrack {
			col = "\033[1m" + col + "\033[0m"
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
	sb.WriteString("\r\n 1-9/a-g place  space clear  arrows/jk-hl move  [ ] pattern  n new(clone)  { } scene  m mute\r\n")
	if sync {
		sb.WriteString(" SYNC: DAW drives transport (route Logic clock -> 'rcy tracker')   s save  q quit\r\n")
	} else {
		sb.WriteString(" enter play/stop  +/- tempo  s save  q quit\r\n")
	}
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
