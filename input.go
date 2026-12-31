package main

import "time"

// Platform-neutral input events. Key codes are Linux evdev codes on every
// platform, so both sides agree on physical keys regardless of layout.
type inputEvent struct {
	kind uint8
	x, y int32  // evPos: position on this computer's screens
	code uint16 // evKey: key code; evButton: button; evWheel: axis
	val  int32  // evKey: 0 up, 1 down, 2 repeat; evButton: 0/1; evWheel: delta (120 = notch)
}

const (
	evPos    = 1
	evButton = 3
	evWheel  = 4
	evKey    = 5
	// evPaste: Ctrl+V pressed here while content copied on another computer
	// is on offer. The capture held the V back; the content comes first.
	evPaste = 7
)

const keyScrollLock = 70 // hotkey: jump to the next computer

const keyV = 47

const (
	keyEsc       = 1
	keyLeftCtrl  = 29
	keyRightCtrl = 97
	keyLeftAlt   = 56
	keyRightAlt  = 100
)

// peerTimeout is how long another computer may stay silent before it is
// considered gone (each side pings every second).
const peerTimeout = 3 * time.Second

type rect struct{ x, y, w, h int }

// inputCapture reads this computer's physical mouse and keyboard; what
// Finestra itself replays is not reported.
type inputCapture interface {
	Start(ch chan<- inputEvent) error
	Stop()
	// Bounds is the area of all this computer's monitors.
	Bounds() rect
	// View is the monitor the other computers are shown on.
	View() rect
	// SetGrab stops (or restores) delivering clicks and keys to this
	// computer. The pointer keeps moving, inside View.
	SetGrab(on bool)
	Warp(x, y int)
}

// pasteHolder is a capture that can hold back Ctrl+V while armed reports
// that clipboard content from another computer is on offer, sending evPaste
// instead (Windows).
type pasteHolder interface {
	HoldPaste(armed func() bool)
}

// inputInjector replays the main computer's input on a client.
type inputInjector interface {
	// MouseAbs moves the pointer on the main monitor, 0..65535 on each axis.
	MouseAbs(x, y uint16)
	Button(b uint8, down bool)
	Wheel(axis uint8, delta int)
	Key(code uint16, state uint8)
	// Refused says why the system is not taking the input, or "".
	Refused() string
}

// setupError is a problem the user can fix; help explains how.
type setupError struct {
	msg  string
	help string
}

func (e *setupError) Error() string { return e.msg }

// Replaced in tests.
var (
	makeCapture  = newCapture
	makeInjector = newInjector
)
