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
static uint64_t ticks_per_sec() {
    if (g_ticks_per_sec == 0) init_timebase(); // callers before midiInit, such as tests
    return (uint64_t)g_ticks_per_sec;
}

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

// --- virtual destination (DAW -> us) ---------------------------------------
// goClockEvent is implemented in Go (//export). The CoreMIDI read callback
// forwards each system-realtime byte (and SPP) with the packet's host timestamp.
extern void goClockEvent(unsigned char status, unsigned char d1, unsigned char d2, unsigned long long ts);

static void readProc(const MIDIPacketList *pktList, void *readConRef, void *srcConRef) {
    const MIDIPacket *pkt = &pktList->packet[0];
    for (unsigned i = 0; i < pktList->numPackets; i++) {
        UInt64 ts = pkt->timeStamp;
        const Byte *d = pkt->data;
        for (UInt16 j = 0; j < pkt->length; j++) {
            Byte b = d[j];
            if (b >= 0xF8) {                       // system realtime, single byte
                goClockEvent(b, 0, 0, ts);
            } else if (b == 0xF2 && j + 2 < pkt->length) { // song position pointer
                goClockEvent(0xF2, d[j+1], d[j+2], ts);
                j += 2;
            }
        }
        pkt = MIDIPacketNext(pkt);
    }
}

static MIDIEndpointRef g_virt = 0;
static OSStatus open_virtual_dest(const char *name) {
    CFStringRef n = CFStringCreateWithCString(NULL, name, kCFStringEncodingUTF8);
    OSStatus st = MIDIDestinationCreate(g_client, n, readProc, NULL, &g_virt);
    CFRelease(n);
    return st;
}
*/
import "C"

import (
	"fmt"
	"strings"
	"unsafe"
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

// --- DAW clock input -------------------------------------------------------

// clockEvent is one decoded MIDI system message with its host-time timestamp.
type clockEvent struct {
	status byte
	d1, d2 byte
	ts     uint64
}

// clockEvents carries events from the CoreMIDI read callback to the sync loop.
// Buffered + non-blocking send: if the consumer stalls we drop ticks rather than
// block the realtime callback (the next FA/clock re-anchors anyway).
var clockEvents = make(chan clockEvent, 256)

//export goClockEvent
func goClockEvent(status, d1, d2 C.uchar, ts C.ulonglong) {
	select {
	case clockEvents <- clockEvent{byte(status), byte(d1), byte(d2), uint64(ts)}:
	default:
	}
}

// openVirtualDest creates a CoreMIDI virtual destination the DAW can route to.
func openVirtualDest(name string) error {
	cs := C.CString(name)
	defer C.free(unsafe.Pointer(cs))
	if st := C.open_virtual_dest(cs); st != C.noErr {
		return fmt.Errorf("CoreMIDI open_virtual_dest failed: %d", int(st))
	}
	return nil
}
