# rcy-tracker

A minimal, solid-timing MIDI step sequencer for old-school hardware samplers.
Part of the `rcy-` family. Terminal UI, dependency-free (Go stdlib + macOS
CoreMIDI via cgo), built for live re-sequencing of sliced breaks on gear like
the Akai S2800/S3000.

## Why
Software trackers jitter (GIL / scheduler). rcy-tracker schedules each note
ahead with a CoreMIDI host-time timestamp, so the driver owns delivery timing —
tight enough that hardware retriggers lock to the grid. It can also slave to a
DAW's MIDI Beat Clock.

## Build / run

```bash
CGO_ENABLED=1 go build -o rcy-tracker .
./rcy-tracker --preset example            # plays presets/example.json
./rcy-tracker --list-presets
./rcy-tracker --list-ports
```

By default `--preset <name>` resolves in `./presets`. Point it at another set
(e.g. the curated jungle patterns in the rcy repo) with `--preset-dir`:

```bash
./rcy-tracker --preset-dir /path/to/rcy/presets/tracker --preset 06_original_nuttah
```

Full `.json` paths always work regardless of `--preset-dir`.

## Grid: write presets at 96 steps per bar
Written presets use `"steps_per_bar": 96`. Six steps are a sixteenth note.

- A bar is 96 MIDI clocks, so with `--sync` every step fires on a clock's own
  timestamp and none is placed by estimate.
- Every note length is a whole number of steps, so every release is sent on
  its end step and none is predicted.
- 96 divides by 16, 24 and 32: straight sixteenths, triplets and thirty-second
  rolls sit on one grid, and wheel values can be placed finely.

A `len` character reaches 35 steps, about a third of a bar at 96; longer holds
use `len_at`. A preset with no `steps_per_bar` still loads at 16, and coarser
grids keep working. See `presets/ninety-six.json`.

## The view
The terminal view is for watching the tracker run; patterns are written as
JSON. One row can stand for several steps, so a fine grid fits on a screen:

- It opens at 16 rows per bar when the grid is a multiple of 16. `z` steps
  through the other zooms, down to one row per step.
- ` k   C3` is a hit on the row's first step. ` k+3 C3` is a hit three steps
  into the row. ` sx3 D3` is three hits in the row, a roll.
- ` |` under a hit is the note still being held. `~` marks a pitch wheel value.
- Accents (velocity 113 and up) are bold; ghost notes (57 and down) are dim.
- Only the bars and tracks that fit the terminal are drawn. The window follows
  the playhead while playing and the cursor when stopped; the second line says
  which bars and tracks are showing.

## Controls
- `1-9` / `a-g` — place a piece on the cursor step; `space` — clear
- arrows or `j/k` (row) and `h/l` (track) — move the cursor; `z` — zoom
- `[` `]` — cycle the cursor track's pattern; `{` `}` — cycle scene (all tracks)
- `n` — clone the active pattern into a new slot
- `m` — mute the cursor track
- `enter` — play/stop; `+` `-` — tempo; `s` — save; `q` — quit

## DAW sync
```bash
./rcy-tracker --preset example --sync
```
Opens a CoreMIDI virtual destination named **rcy tracker**. Route your DAW's
MIDI clock to it (Logic: File ▸ Project Settings ▸ Synchronization ▸ MIDI ▸
Destination = rcy tracker, tick Clock). The DAW then drives transport + tempo.
Set the DAW tempo to match the tempo your samples were cut at.

With `--sync`, bars are 4/4: 96 clocks. Step k sits k*96/steps_per_bar clocks
after Start. Grids that divide 96 (8, 12, 16, 24, 32, 48, 96) fire on the
clock's own timestamp. Other grids (20, for example) keep the right bar length:
a step between two clocks fires that fraction of a clock after the earlier one,
using the recent clock interval, so its timing is an estimate. Stop, Continue
and Song Position drop the tempo history, so a pause is never measured as a
long step.

## Stopping
Events wait in the tracker's own queue and are given to CoreMIDI 10 ms before
their time (`--handoff-ms`). Stop drops what is still queued, sends a note-off
for every key that is sounding, centres any pitch wheel left bent and then
sends all-notes-off on each channel in use.
A note due within the handoff time of the stop has already left and cannot be
recalled; it is followed at once by its note-off. The same holds for a wheel
value: the reset is stamped just after it. CoreMIDI offers no way to
take back one client's events without cancelling every client's events for
that port.

## Preset format
A track is a bank of named patterns; a scene snapshots which pattern each track
plays. Each cell is `base_note + index`, sent on the track's MIDI channel.
`steps_per_bar` sets grid resolution (8 = 8th notes / 32 cells over 4 bars).
See `presets/example.json`. Curated content (classic jungle splits) lives in the
rcy repo, not here — this repo is the engine.

### Velocity and note length
All four fields are optional. A preset without them plays as it always did:
every hit at velocity 100 and no note-off.

- `vel`, beside `bars` and the same shape: one character per step. `1` to `9`
  set that hit's velocity (level d is MIDI velocity 14*d + 1, so 15 to 127);
  `.` keeps the track's `velocity`.
- `len`, beside `bars` and the same shape: note length in whole steps, `1` to
  `9` then `a` to `z` for 10 to 35; `.` keeps the track's `gate`.
- `velocity` on a track: default velocity of its hits (100 if absent).
- `gate` on a track: default note length in steps, fractions allowed (`0.5` is
  half a step). Absent or 0 means no note-off is sent.

```json
{ "name": "break", "channel": 0, "base_note": 60, "velocity": 90, "gate": 0.5,
  "pieces": {"k": 0, "s": 2},
  "bars": ["k...s...k.k.s..."],
  "vel":  ["9...9.....3.9..."],
  "len":  ["2...2.......2..."] }
```

### Exact lengths and pitch wheel: `len_at`, `bend_at`
Two optional objects beside `bars`, keyed by position `"bar:step"`, both
counted from 1 (`"2:5"` is the fifth step of the second bar):

- `len_at`: that hit's length in steps, as a number. It can be a fraction
  (`0.667`) or longer than a `len` character allows (`48`, or more than the
  pattern, in which case the note carries over the loop). It overrides `len`
  and `gate` for that hit.
- `bend_at`: a pitch wheel value sent on the track's channel at that step,
  whether or not the step has a hit. The value is an offset from centre,
  -8192 to 8191; 0 is centre. How far that bends is the sampler's bend range.
  On a step that also has a hit, the wheel moves before the note-on and after
  the release of a whole-step note ending there, so a reset to 0 lands between
  two notes. The wheel is centred when the transport stops. A muted track sends
  no wheel.

```json
{ "name": "tail", "channel": 2, "base_note": 36, "gate": 6,
  "pieces": {"b": 0},
  "bars": ["b...............", "................"],
  "len_at":  {"1:1": 28},
  "bend_at": {"1:1": 0, "1:9": -2048, "2:1": -4096, "2:13": 0} }
```

A position that is not `bar:step` or lies outside the pattern, a length that
is not positive, or a bend outside the range stops the preset from loading,
with a message naming the track and pattern. See
`presets/holds-and-bends.json`.

Where the note-off lands depends on the length:

- A whole number of steps (any `len`, or a whole `gate` or `len_at`): the note ends when
  that later step arrives, stamped 1 microsecond before the step. It cannot cut
  a new note on the same key, whatever the tempo did in between.
- A fraction (`gate` or `len_at` of 0.5, 1.5 and so on): the end is predicted at the
  note-on as length times the current step duration. If the tempo speeds up
  during the note, a predicted end can fall after the next note-on.

A key holds one note at a time. MIDI names a note by channel and key only, so
when a hit lands on a key that an earlier note is still holding (a `len_at`
longer than the loop, for example), the earlier note is released just before
the new attack and its own later release is withdrawn; the new note then runs
its full length. Left in place, that later release would end the new note
early. A different key is not affected, so a long hold under other notes still
works. One exception: a fractional length whose predicted end falls within the
handoff time (10 ms) after the new attack has already been given to CoreMIDI
and still arrives.

Velocity and length are set in the JSON; the terminal UI keeps them on
save but has no keys to edit them. See `presets/accents.json`.

## Relationship to rcy
rcy-tracker is the sequencer engine. The `rcy` repo holds the breakbeat slicer,
hardware-sampler control, and the curated preset content it loads via
`--preset-dir`. Loosely coupled by the preset JSON format only.

## Offline render with Atlantis

Build on macOS with Go 1.25, the C++17 toolchain and an adjacent Atlantis checkout.
The optional adapter links the same S950 and S1000 engine as Atlantis Headless.
Normal tracker builds do not require it.

```sh
CGO_ENABLED=1 go build -o rcy-tracker .
make -C offline ATLANTIS=../../atlantis
./rcy-tracker render preset.json --renderer ./offline/rcy-render \
  --program 1=backbeat.json --program 2=top.json --program 3=bottom.json \
  --out take.wav --stems
```

Supply your own preset and Atlantis program paths. Paths inside each program
resolve against the program directory. Map preset channels 0 through 15 to
MIDI channels 1 through 16. Tracks sharing a channel share a program and its
voice pool. Different channels render on independent sampler instances.
The command writes stereo float32 take.wav, take.plan.json and optionally
take.ch1.wav etc. Use a new output name each time. The mix sums channels
at unity. Peak values above 1 indicate overload for fixed-point playback.
Plans contain absolute program paths, so review them before sharing.

The first scene plays for the longest active pattern. Shorter patterns wrap.
Use --bars 8 for an explicit duration, --sr 48000 for sample rate and
--tail-ms 250 to let voices ring after the last step. A zero tail gives
exact loop length. Audio outside that window is cropped. No loop preroll,
external clock input or artificial note-offs are applied. The virtual clock
has no hardware handoff window, so pending fractional releases remain
cancellable until their event time. Events at a shared frame retain queue
order. Dense automation exceeding 200 events per channel per 4096 frames
is rejected to prevent late events in Atlantis.

Inspect events without audio, hardware or programs using

```sh
./rcy-tracker render presets/ninety-six.json --plan-only
```

With program mappings included, a saved plan can also be rendered directly
using `./offline/rcy-render take.plan.json fresh-directory --stems`.
The directory includes the mix, per-channel event traces and requested stems.

### Tests

```sh
go test -race ./...
make -C offline test TRACKER=../rcy-tracker
```

The integration tests generate test pulses in a temporary directory.
They check frame boundaries, compare stems against Atlantis's CLI, check
the mix and repeated renders, then compare equivalent 16 and 96 step
presets through the tracker. Omit TRACKER to test the adapter alone.
