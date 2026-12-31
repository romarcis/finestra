package main

import (
	"encoding/binary"
	"sync"
	"sync/atomic"

	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

// ---------- whoever sits here ----------

// X Input 2 raw events: they come from the devices, whichever program has
// the keyboard or the pointer.
const (
	xiRawKeyPress      = 13
	xiRawKeyRelease    = 14
	xiRawButtonPress   = 15
	xiRawButtonRelease = 16
	xiRawMotion        = 17
	xiKeyRepeat        = 1 << 16
)

// xtestDevices are the pointer and keyboard behind XTEST, which replays the
// main computer's input. The X server always creates them first, after the
// two master devices.
var xtestDevices = [2]uint16{4, 5}

// xWatch notices the mouse and keyboard of this computer. For now Linux
// computers are only controlled: there is nothing to grab.
type xWatch struct {
	ch     chan<- inputEvent
	ignore [2]uint16 // devices that are not whoever sits here
}

var activeWatch atomic.Pointer[xWatch]

func newCapture() inputCapture { return &xWatch{ignore: xtestDevices} }

func (w *xWatch) Start(ch chan<- inputEvent) error {
	c, err := openX()
	if err != nil {
		return err
	}
	w.ch = ch
	activeWatch.Store(w)
	c.selectRaw(1<<xiRawKeyPress | 1<<xiRawKeyRelease | 1<<xiRawButtonPress | 1<<xiRawButtonRelease | 1<<xiRawMotion)
	return nil
}

func (w *xWatch) Stop() {
	activeWatch.CompareAndSwap(w, nil)
	if c := xIfOpen(); c != nil {
		c.selectRaw(0)
	}
}

func (w *xWatch) Bounds() rect  { return w.View() }
func (w *xWatch) View() rect    { x, y := screenSize(); return rect{0, 0, x, y} }
func (w *xWatch) SetGrab(bool)  {}
func (w *xWatch) Warp(int, int) {}

// selectRaw asks for raw events: XIQueryVersion 2.2, then XISelectEvents on
// the root window for all the master devices.
func (c *xConn) selectRaw(mask uint32) {
	le := binary.LittleEndian
	v := []byte{c.xinput, 47, 2, 0, 2, 0, 2, 0}
	cookie := c.NewCookie(true, true)
	c.NewRequest(v, cookie)
	cookie.Reply()
	b := make([]byte, 20)
	b[0], b[1] = c.xinput, 46
	le.PutUint16(b[2:], 5)
	le.PutUint32(b[4:], uint32(c.root))
	le.PutUint16(b[8:], 1)  // one mask
	le.PutUint16(b[12:], 1) // XIAllMasterDevices
	le.PutUint16(b[14:], 1) // mask length, in words
	le.PutUint32(b[16:], mask)
	cookie = c.NewCookie(true, false)
	c.NewRequest(b, cookie)
	if err := cookie.Check(); err != nil {
		logf("mouse e tastiera di questo computer non leggibili: %v", err)
	}
}

func (w *xWatch) event(e xiEvent) {
	le := binary.LittleEndian
	kind, detail, source, flags := le.Uint16(e[8:]), le.Uint32(e[16:]), le.Uint16(e[20:]), le.Uint32(e[24:])
	if source == w.ignore[0] || source == w.ignore[1] {
		return
	}
	var ev inputEvent
	switch kind {
	case xiRawMotion:
		ev = inputEvent{kind: evPos}
	case xiRawKeyPress, xiRawKeyRelease:
		if detail < 8 {
			return
		}
		ev = inputEvent{kind: evKey, code: uint16(detail - 8), val: b2i(kind == xiRawKeyPress)}
		if flags&xiKeyRepeat != 0 {
			ev.val = 2
		}
	case xiRawButtonPress, xiRawButtonRelease:
		down := kind == xiRawButtonPress
		if detail >= 4 && detail <= 7 {
			if !down {
				return
			}
			ev = inputEvent{kind: evWheel, val: 120}
		} else {
			ev = inputEvent{kind: evButton, code: uint16(detail), val: b2i(down)}
		}
	default:
		return
	}
	select {
	case w.ch <- ev:
	default:
	}
}

func b2i(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

// ---------- the main computer's input ----------

type xInjector struct {
	c     *xConn
	mu    sync.Mutex
	wheel [2]int // what is left of a notch, per axis
}

func newInjector() inputInjector {
	c, err := openX()
	if err != nil {
		logf("%v", err)
	}
	return &xInjector{c: c}
}

func (i *xInjector) fake(kind, detail byte, x, y int) {
	if i.c != nil {
		xtest.FakeInput(i.c.Conn, kind, detail, 0, i.c.root, int16(x), int16(y), 0)
	}
}

func (i *xInjector) MouseAbs(x, y uint16) {
	if i.c == nil {
		return
	}
	v := i.c.view.Load()
	i.fake(xproto.MotionNotify, 0, v.x+(int(x)*(v.w-1)+32767)/65535, v.y+(int(y)*(v.h-1)+32767)/65535)
}

func (i *xInjector) button(b byte, down bool) {
	kind := byte(xproto.ButtonRelease)
	if down {
		kind = xproto.ButtonPress
	}
	i.fake(kind, b, 0, 0)
}

func (i *xInjector) Button(b uint8, down bool) {
	if x, ok := map[uint8]byte{btnLeft: 1, btnMiddle: 2, btnRight: 3, btnBack: 8, btnForward: 9}[b]; ok {
		i.button(x, down)
	}
}

// Wheel: X knows whole notches only, as clicks of buttons 4 to 7.
func (i *xInjector) Wheel(axis uint8, delta int) {
	if axis > 1 {
		return
	}
	i.mu.Lock()
	i.wheel[axis] += delta
	n := i.wheel[axis] / 120
	i.wheel[axis] -= n * 120
	i.mu.Unlock()
	up, down := byte(4), byte(5)
	if axis == 1 {
		up, down = 7, 6
	}
	b := up
	if n < 0 {
		b, n = down, -n
	}
	for range min(n, 20) {
		i.button(b, true)
		i.button(b, false)
	}
}

func (i *xInjector) Key(code uint16, state uint8) {
	if code == 0 || code > 247 || state == 2 {
		return // the X server repeats held keys on its own
	}
	kind := byte(xproto.KeyRelease)
	if state == 1 {
		kind = xproto.KeyPress
	}
	i.fake(kind, byte(code+8), 0, 0)
}

func (i *xInjector) Refused() string { return "" }
