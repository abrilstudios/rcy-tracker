package main

/*
#cgo darwin LDFLAGS: -framework CoreMIDI -framework CoreFoundation
#include <CoreMIDI/CoreMIDI.h>
#include <mach/mach_time.h>
#include <stdlib.h>
#include <string.h>

// --- name lookup -----------------------------------------------------------
static void endpoint_name(MIDIEndpointRef ep, char *buf, int buflen) {
    buf[0] = 0;
    CFStringRef name = NULL;
    if (MIDIObjectGetStringProperty(ep, kMIDIPropertyDisplayName, &name) == noErr && name) {
        CFStringGetCString(name, buf, buflen, kCFStringEncodingUTF8);
        CFRelease(name);
    }
}

// --- host time -------------------------------------------------------------
static double g_ticks_per_sec = 0;
static void init_timebase() {
    mach_timebase_info_data_t tb;
    mach_timebase_info(&tb);
    // mach_absolute_time() is in "ticks"; ticks * (numer/denom) = nanoseconds.
    g_ticks_per_sec = 1e9 * (double)tb.denom / (double)tb.numer;
}
static uint64_t now_ticks() { return mach_absolute_time(); }
static uint64_t ticks_per_sec() { return (uint64_t)g_ticks_per_sec; }

// --- client / port ---------------------------------------------------------
static MIDIClientRef g_client = 0;
static MIDIPortRef   g_port   = 0;

static OSStatus open_output() {
    OSStatus st = MIDIClientCreate(CFSTR("rcytracker"), NULL, NULL, &g_client);
    if (st != noErr) return st;
    return MIDIOutputPortCreate(g_client, CFSTR("out"), &g_port);
}

// Send a 3-byte channel message at host-time `ts` (0 = now).
static OSStatus send3(MIDIEndpointRef dest, uint64_t ts, Byte a, Byte b, Byte c) {
    Byte buffer[64];
    MIDIPacketList *pktList = (MIDIPacketList *)buffer;
    MIDIPacket *pkt = MIDIPacketListInit(pktList);
    Byte data[3] = { a, b, c };
    pkt = MIDIPacketListAdd(pktList, sizeof(buffer), pkt, (MIDITimeStamp)ts, 3, data);
    if (pkt == NULL) return -1;
    return MIDISend(g_port, dest, pktList);
}
*/
import "C"

import (
	"fmt"
	"strings"
)

// midiInit sets up the host timebase and a CoreMIDI output port.
func midiInit() error {
	C.init_timebase()
	if st := C.open_output(); st != C.noErr {
		return fmt.Errorf("CoreMIDI open_output failed: %d", int(st))
	}
	return nil
}

// destination is a resolved MIDI output endpoint.
type destination struct {
	ref  C.MIDIEndpointRef
	name string
}

func listDestinations() []destination {
	n := int(C.MIDIGetNumberOfDestinations())
	out := make([]destination, 0, n)
	buf := make([]C.char, 256)
	for i := 0; i < n; i++ {
		ref := C.MIDIGetDestination(C.ItemCount(i))
		C.endpoint_name(ref, &buf[0], 256)
		out = append(out, destination{ref: ref, name: C.GoString(&buf[0])})
	}
	return out
}

// resolveDestination picks a destination by case-insensitive substring; if
// requested is empty it prefers a "Volt" device, else the first available.
func resolveDestination(requested string) (destination, bool) {
	dests := listDestinations()
	if len(dests) == 0 {
		return destination{}, false
	}
	if requested != "" {
		for _, d := range dests {
			if strings.Contains(strings.ToLower(d.name), strings.ToLower(requested)) {
				return d, true
			}
		}
		return destination{}, false
	}
	for _, d := range dests {
		if strings.Contains(strings.ToLower(d.name), "volt") {
			return d, true
		}
	}
	return dests[0], true
}

func ticksPerSec() uint64 { return uint64(C.ticks_per_sec()) }
func nowTicks() uint64    { return uint64(C.now_ticks()) }

// send3 sends a 3-byte message to dest at host-time ts (0 = immediate).
func send3(dest destination, ts uint64, a, b, c byte) {
	C.send3(dest.ref, C.uint64_t(ts), C.Byte(a), C.Byte(b), C.Byte(c))
}
