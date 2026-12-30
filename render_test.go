package main

import (
	"fmt"
	"reflect"
	"strings"
	"testing"
)

func TestRenderGrids(t *testing.T) {
	var first *renderPlan
	for _, scale := range []int{1, 6} {
		spb := scale * 16
		row := "x" + strings.Repeat(".", scale-1) + "x" + strings.Repeat(".", spb-scale-1)
		p := &Preset{BPM: 164.484, StepsPerBar: spb, Tracks: []TrackSpec{{
			Channel: 2, BaseNote: 60, Pieces: map[string]int{"x": 0},
			Bars: []string{row}, Gate: float64(2 * scale),
			LenAt:  map[string]float64{"1:1": 1.5 * float64(scale)},
			BendAt: map[string]int{fmt.Sprintf("1:%d", scale+1): -1024},
		}}}
		plan, err := compileRender(p, 48000, 8, 0)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Frames != 560298 || len(plan.Events) != 40 {
			t.Fatalf("frames=%d events=%d", plan.Frames, len(plan.Events))
		}
		for i, kind := range []string{"note_on", "note_off", "pitch_bend", "note_on", "note_off"} {
			e := plan.Events[i]
			if e["type"] != kind || e["channel"] != 3 {
				t.Fatalf("event %d: %v", i, e)
			}
		}
		if plan.Events[2]["value"] != 7168 || plan.Events[1]["sample"] != plan.Events[3]["sample"] {
			t.Fatal(plan.Events[:5])
		}
		if first != nil && !reflect.DeepEqual(first, plan) {
			t.Fatal("16 and 96 step renders disagree")
		}
		first = plan
	}
}

func TestRenderTail(t *testing.T) {
	p := &Preset{BPM: 120, StepsPerBar: 16, Tracks: []TrackSpec{{
		BaseNote: 60, Pieces: map[string]int{"x": 0}, Gate: 1,
		Bars: []string{"...............x"},
	}}}
	for _, tail := range []int{0, 100} {
		plan, err := compileRender(p, 48000, 0, tail)
		if err != nil {
			t.Fatal(err)
		}
		if plan.Frames != 96000+48*tail || plan.Events[0]["sample"] != 90000 {
			t.Fatal(plan)
		}
		if tail == 0 && len(plan.Events) != 1 {
			t.Fatal("event outside audio range")
		}
		if tail > 0 && (len(plan.Events) != 2 || plan.Events[1]["sample"] != 96000) {
			t.Fatal("tail lost release or started another bar")
		}
	}
}
