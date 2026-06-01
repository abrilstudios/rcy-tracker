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

## Controls
- `1-9` / `a-g` — place a piece on the cursor step; `space` — clear
- arrows or `j/k` (step) and `h/l` (track) — move the cursor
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

## Preset format
A track is a bank of named patterns; a scene snapshots which pattern each track
plays. Each cell is `base_note + index`, sent on the track's MIDI channel.
`steps_per_bar` sets grid resolution (8 = 8th notes / 32 cells over 4 bars).
See `presets/example.json`. Curated content (classic jungle splits) lives in the
rcy repo, not here — this repo is the engine.

## Relationship to rcy
rcy-tracker is the sequencer engine. The `rcy` repo holds the breakbeat slicer,
hardware-sampler control, and the curated preset content it loads via
`--preset-dir`. Loosely coupled by the preset JSON format only.
