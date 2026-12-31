package main

import (
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// On Windows the physical input is read with low-level hooks, which can also
// swallow it while the other computer is controlled, and it is replayed with
// SendInput.

var (
	user32   = syscall.NewLazyDLL("user32.dll")
	kernel32 = syscall.NewLazyDLL("kernel32.dll")

	pSetWindowsHookEx     = user32.NewProc("SetWindowsHookExW")
	pUnhookWindowsHookEx  = user32.NewProc("UnhookWindowsHookEx")
	pCallNextHookEx       = user32.NewProc("CallNextHookEx")
	pGetMessage           = user32.NewProc("GetMessageW")
	pPostThreadMessage    = user32.NewProc("PostThreadMessageW")
	pSetCursorPos         = user32.NewProc("SetCursorPos")
	pGetSystemMetrics     = user32.NewProc("GetSystemMetrics")
	pGetCursorInfo        = user32.NewProc("GetCursorInfo")
	pGetForegroundWindow  = user32.NewProc("GetForegroundWindow")
	pGetWindowText        = user32.NewProc("GetWindowTextW")
	pGetClassName         = user32.NewProc("GetClassNameW")
	pSystemParametersInfo = user32.NewProc("SystemParametersInfoW")
	pSendInput            = user32.NewProc("SendInput")
	pSetDpiAwareCtx       = user32.NewProc("SetProcessDpiAwarenessContext")
	pSetDPIAware          = user32.NewProc("SetProcessDPIAware")
	pGetCurrentThreadId   = kernel32.NewProc("GetCurrentThreadId")
	pGetModuleHandle      = kernel32.NewProc("GetModuleHandleW")
	pGetTickCount         = kernel32.NewProc("GetTickCount")
)

const (
	whKeyboardLL = 13
	whMouseLL    = 14
	wmQuit       = 0x0012

	wmMouseMove   = 0x0200
	wmLButtonDown = 0x0201
	wmLButtonUp   = 0x0202
	wmRButtonDown = 0x0204
	wmRButtonUp   = 0x0205
	wmMButtonDown = 0x0207
	wmMButtonUp   = 0x0208
	wmMouseWheel  = 0x020A
	wmXButtonDown = 0x020B
	wmXButtonUp   = 0x020C
	wmMouseHWheel = 0x020E
	wmKeyDown     = 0x0100
	wmKeyUp       = 0x0101
	wmSysKeyDown  = 0x0104
	wmSysKeyUp    = 0x0105

	llkhfExtended = 0x01
	llkhfInjected = 0x10
	llmhfInjected = 0x01

	smCXScreen  = 0
	smCYScreen  = 1
	smXVirtual  = 76
	smYVirtual  = 77
	smCXVirtual = 78
	smCYVirtual = 79

	vkPause    = 0x13
	vkNumLock  = 0x90
	vkLControl = 0xA2
	vkRControl = 0xA3
	vkLMenu    = 0xA4 // Alt
	vkRMenu    = 0xA5
)

func init() {
	if pSetDpiAwareCtx.Find() == nil {
		pSetDpiAwareCtx.Call(^uintptr(3)) // DPI_AWARENESS_CONTEXT_PER_MONITOR_AWARE_V2 (-4)
	} else if pSetDPIAware.Find() == nil {
		pSetDPIAware.Call()
	}
}

type point struct{ x, y int32 }

type msllhook struct {
	pt        point
	mouseData uint32
	flags     uint32
	time      uint32
	extra     uintptr
}

type kbdllhook struct {
	vk, scan, flags, time uint32
	extra                 uintptr
}

func metric(i uintptr) int {
	r, _, _ := pGetSystemMetrics.Call(i)
	return int(int32(r))
}

func virtualScreen() (x, y, w, h int) {
	return metric(smXVirtual), metric(smYVirtual), metric(smCXVirtual), metric(smCYVirtual)
}

// Extended scan codes (E0 xx) and their evdev codes.
var extToEvdev = map[uint32]uint16{
	0x1C: 96, 0x1D: 97, 0x35: 98, 0x37: 99, 0x38: 100, 0x47: 102, 0x48: 103, 0x49: 104,
	0x4B: 105, 0x4D: 106, 0x4F: 107, 0x50: 108, 0x51: 109, 0x52: 110, 0x53: 111,
	0x5B: 125, 0x5C: 126, 0x5D: 127, 0x20: 113, 0x2E: 114, 0x30: 115,
	0x19: 163, 0x10: 165, 0x24: 166, 0x22: 164, 0x5E: 116, 0x5F: 142,
}

var evdevToExt = func() map[uint16]uint32 {
	m := map[uint16]uint32{}
	for k, v := range extToEvdev {
		m[v] = k
	}
	return m
}()

var modByVK = map[uint32]uint16{
	0xA0: 42, 0xA1: 54, 0x14: 58, // left Shift, right Shift, Caps Lock
	0xA2: 29, 0xA3: 97, 0xA4: 56, 0xA5: 100, // left/right Ctrl, left/right Alt
	0x5B: 125, 0x5C: 126, // left/right Windows
}

func winKeyToEvdev(k *kbdllhook) uint16 {
	switch k.vk {
	case vkPause:
		return 119
	case vkNumLock:
		return 69
	}
	if k.scan > 0xFF {
		return 0 // the fake Ctrl that Windows sends along with AltGr
	}
	// Modifiers by virtual key: their extended flag is not reliable (the
	// right Shift, for one, can come flagged as extended and was lost).
	if code := modByVK[k.vk]; code != 0 {
		return code
	}
	if k.flags&llkhfExtended != 0 {
		return extToEvdev[k.scan]
	}
	if k.scan >= 1 && k.scan <= 0x58 {
		return uint16(k.scan)
	}
	return 0
}

// ---------- capture ----------

type winCapture struct {
	ch       chan<- inputEvent
	grab     atomic.Bool
	moved    atomic.Uint32 // GetTickCount when Finestra last moved the pointer
	threadID uintptr
	done     chan struct{}
	down     map[uint32]bool // keys held, to tell repeats from presses
	paste    atomic.Pointer[func() bool]
	unknown  map[uint32]bool // keys not sent, already logged
}

var activeCapture atomic.Pointer[winCapture]

func newCapture() inputCapture {
	return &winCapture{down: map[uint32]bool{}, unknown: map[uint32]bool{}}
}

func (c *winCapture) Start(ch chan<- inputEvent) error {
	c.ch = ch
	c.done = make(chan struct{})
	activeCapture.Store(c)
	started := make(chan error)
	go c.run(started)
	return <-started
}

func (c *winCapture) run(started chan<- error) {
	runtime.LockOSThread()
	defer runtime.UnlockOSThread()
	defer close(c.done)
	tid, _, _ := pGetCurrentThreadId.Call()
	c.threadID = tid
	mod, _, _ := pGetModuleHandle.Call(0)
	mh, _, err := pSetWindowsHookEx.Call(whMouseLL, mouseHookCB, mod, 0)
	if mh == 0 {
		started <- &setupError{msg: "Impossibile leggere il mouse", help: err.Error()}
		return
	}
	kh, _, err := pSetWindowsHookEx.Call(whKeyboardLL, keyHookCB, mod, 0)
	if kh == 0 {
		pUnhookWindowsHookEx.Call(mh)
		started <- &setupError{msg: "Impossibile leggere la tastiera", help: err.Error()}
		return
	}
	started <- nil
	var msg [48]byte
	for {
		r, _, _ := pGetMessage.Call(uintptr(unsafe.Pointer(&msg[0])), 0, 0, 0)
		if r == 0 || int32(r) == -1 {
			break
		}
	}
	pUnhookWindowsHookEx.Call(kh)
	pUnhookWindowsHookEx.Call(mh)
}

func (c *winCapture) Stop() {
	c.SetGrab(false)
	pPostThreadMessage.Call(c.threadID, wmQuit, 0, 0)
	<-c.done
	activeCapture.CompareAndSwap(c, nil)
}

func (c *winCapture) Bounds() rect {
	x, y, w, h := virtualScreen()
	return rect{x, y, w, h}
}

// View is the main monitor, where the viewer opens.
func (c *winCapture) View() rect { return rect{0, 0, metric(smCXScreen), metric(smCYScreen)} }

func (c *winCapture) SetGrab(on bool) {
	c.grab.Store(on)
	c.markMoved()
}

func (c *winCapture) HoldPaste(armed func() bool) { c.paste.Store(&armed) }

// holdPaste tells whether to hold back this V: Ctrl+V while content copied on
// another computer are on offer. Hook thread only.
func (c *winCapture) holdPaste(vk uint32) bool {
	f := c.paste.Load()
	return vk == 'V' && f != nil && !c.grab.Load() &&
		(c.down[vkLControl] || c.down[vkRControl]) && !c.down[vkLMenu] && !c.down[vkRMenu] && (*f)()
}

func (c *winCapture) Warp(x, y int) {
	pSetCursorPos.Call(uintptr(x), uintptr(y))
	c.markMoved()
}

func (c *winCapture) markMoved() {
	t, _, _ := pGetTickCount.Call()
	c.moved.Store(uint32(t))
}

// stale tells whether a mouse event was generated before Finestra last moved
// the pointer. Windows computed its position from the old place: right after
// an edge was crossed it would look like the edge of the next screen.
func (c *winCapture) stale(m *msllhook) bool {
	d := int32(m.time - c.moved.Load())
	return d <= 0 && d > -1000
}

// hold keeps the pointer on the monitor with the viewer. It tells whether it
// had to: then the motion must not reach Windows.
func (c *winCapture) hold(p point) bool {
	v := c.View()
	x := min(max(int(p.x), v.x), v.x+v.w-1)
	y := min(max(int(p.y), v.y), v.y+v.h-1)
	if x == int(p.x) && y == int(p.y) {
		return false
	}
	pSetCursorPos.Call(uintptr(x), uintptr(y))
	return true
}

func (c *winCapture) send(ev inputEvent) {
	select {
	case c.ch <- ev:
	default:
	}
}

var mouseHookCB = syscall.NewCallback(func(nCode, wParam, lParam uintptr) uintptr {
	c := activeCapture.Load()
	if int32(nCode) < 0 || c == nil {
		r, _, _ := pCallNextHookEx.Call(0, nCode, wParam, lParam)
		return r
	}
	m := (*msllhook)(unsafe.Pointer(lParam))
	grab := c.grab.Load()
	if m.flags&llmhfInjected != 0 {
		// Replayed by Finestra (the main computer is using this one) or by
		// another program: not this computer's mouse.
		r, _, _ := pCallNextHookEx.Call(0, nCode, wParam, lParam)
		return r
	}
	switch wParam {
	case wmMouseMove:
		if c.stale(m) {
			return 1
		}
		c.send(inputEvent{kind: evPos, x: m.pt.x, y: m.pt.y})
		if grab && c.hold(m.pt) {
			return 1
		}
	case wmLButtonDown, wmLButtonUp:
		c.send(inputEvent{kind: evButton, code: btnLeft, val: b2i(wParam == wmLButtonDown)})
	case wmRButtonDown, wmRButtonUp:
		c.send(inputEvent{kind: evButton, code: btnRight, val: b2i(wParam == wmRButtonDown)})
	case wmMButtonDown, wmMButtonUp:
		c.send(inputEvent{kind: evButton, code: btnMiddle, val: b2i(wParam == wmMButtonDown)})
	case wmXButtonDown, wmXButtonUp:
		b := uint16(btnBack)
		if m.mouseData>>16 == 2 {
			b = btnForward
		}
		c.send(inputEvent{kind: evButton, code: b, val: b2i(wParam == wmXButtonDown)})
	case wmMouseWheel:
		c.send(inputEvent{kind: evWheel, code: 0, val: int32(int16(m.mouseData >> 16))})
	case wmMouseHWheel:
		c.send(inputEvent{kind: evWheel, code: 1, val: int32(int16(m.mouseData >> 16))})
	}
	if grab && wParam != wmMouseMove { // the pointer itself moves over the viewer
		return 1
	}
	r, _, _ := pCallNextHookEx.Call(0, nCode, wParam, lParam)
	return r
})

var keyHookCB = syscall.NewCallback(func(nCode, wParam, lParam uintptr) uintptr {
	c := activeCapture.Load()
	if int32(nCode) < 0 || c == nil {
		r, _, _ := pCallNextHookEx.Call(0, nCode, wParam, lParam)
		return r
	}
	k := (*kbdllhook)(unsafe.Pointer(lParam))
	if k.flags&llkhfInjected == 0 {
		if code := winKeyToEvdev(k); code != 0 {
			state := int32(0)
			if wParam == wmKeyDown || wParam == wmSysKeyDown {
				state = 1
				if c.down[k.vk] {
					state = 2
				}
				c.down[k.vk] = true
			} else {
				delete(c.down, k.vk)
			}
			c.send(inputEvent{kind: evKey, code: code, val: state})
			if state != 0 && c.holdPaste(k.vk) {
				if state == 1 {
					logf("   Ctrl+V trattenuto: aspetto gli appunti dell'altro computer")
					c.send(inputEvent{kind: evPaste})
				}
				return 1
			}
			if state == 1 && k.vk == 'V' && (c.down[vkLControl] || c.down[vkRControl]) && !c.grab.Load() {
				logf("   Ctrl+V lasciato a Windows")
			}
		} else if (wParam == wmKeyDown || wParam == wmSysKeyDown) && !c.unknown[k.vk] {
			c.unknown[k.vk] = true // once per key, not at every repeat
			logf("tasto non riconosciuto, non inviato: vk %#x scan %#x flag %#x", k.vk, k.scan, k.flags)
		}
	}
	if c.grab.Load() && k.flags&llkhfInjected == 0 {
		return 1
	}
	r, _, _ := pCallNextHookEx.Call(0, nCode, wParam, lParam)
	return r
})

func b2i(b bool) int32 {
	if b {
		return 1
	}
	return 0
}

// ---------- injection ----------

const (
	inputMouse    = 0
	inputKeyboard = 1

	mouseMove       = 0x0001
	mouseLeftDown   = 0x0002
	mouseLeftUp     = 0x0004
	mouseRightDown  = 0x0008
	mouseRightUp    = 0x0010
	mouseMiddleDown = 0x0020
	mouseMiddleUp   = 0x0040
	mouseXDown      = 0x0080
	mouseXUp        = 0x0100
	mouseWheel      = 0x0800
	mouseHWheel     = 0x1000
	mouseVirtDesk   = 0x4000
	mouseAbsolute   = 0x8000

	keyExtended = 0x0001
	keyUp       = 0x0002
	keyScancode = 0x0008
)

// INPUT structures as laid out on 64-bit Windows (40 bytes).
type mouseInput struct {
	typ       uint32
	_         uint32
	dx, dy    int32
	mouseData uint32
	flags     uint32
	time      uint32
	extra     uintptr
}

type keybdInput struct {
	typ   uint32
	_     uint32
	vk    uint16
	scan  uint16
	flags uint32
	time  uint32
	extra uintptr
	_     [8]byte
}

type winInjector struct{}

func newInjector() inputInjector { return &winInjector{} }

func (w *winInjector) Refused() string { return refusedReason() }

func screenSize() (int, int) { return metric(smCXScreen), metric(smCYScreen) }

func sendMouse(in mouseInput) {
	in.typ = inputMouse
	sendInput(unsafe.Pointer(&in), unsafe.Sizeof(in))
}

// MouseAbs moves the pointer on the main monitor: without the "virtual
// desktop" flag that is what Windows takes the coordinates for.
func (w *winInjector) MouseAbs(x, y uint16) {
	sendMouse(mouseInput{dx: int32(x), dy: int32(y), flags: mouseMove | mouseAbsolute})
}

func (w *winInjector) Button(b uint8, down bool) {
	var in mouseInput
	switch b {
	case btnLeft:
		in.flags = pick(down, mouseLeftDown, mouseLeftUp)
	case btnRight:
		in.flags = pick(down, mouseRightDown, mouseRightUp)
	case btnMiddle:
		in.flags = pick(down, mouseMiddleDown, mouseMiddleUp)
	case btnBack, btnForward:
		in.flags = pick(down, mouseXDown, mouseXUp)
		in.mouseData = 1
		if b == btnForward {
			in.mouseData = 2
		}
	default:
		return
	}
	sendMouse(in)
}

func pick(c bool, a, b uint32) uint32 {
	if c {
		return a
	}
	return b
}

func (w *winInjector) Wheel(axis uint8, delta int) {
	f := uint32(mouseWheel)
	if axis == 1 {
		f = mouseHWheel
	}
	sendMouse(mouseInput{mouseData: uint32(int32(delta)), flags: f})
}

var vkByCode = map[uint16]uint16{42: 0xA0, 54: 0xA1, 58: 0x14} // left Shift, right Shift, Caps Lock

func (w *winInjector) Key(code uint16, state uint8) {
	in := keybdInput{typ: inputKeyboard}
	switch {
	case vkByCode[code] != 0:
		// Shift and Caps Lock go with their virtual key too, so the
		// accessibility options (Tasti del mouse, Tasti permanenti) that
		// watch them recognise them.
		in.vk = vkByCode[code]
		in.scan = code
	case code == 119:
		in.vk = vkPause
	case code == 69:
		in.vk = vkNumLock
		in.flags = keyExtended
	case evdevToExt[code] != 0:
		in.scan = uint16(evdevToExt[code])
		in.flags = keyScancode | keyExtended
	case code >= 1 && code <= 0x58:
		in.scan = code
		in.flags = keyScancode
	default:
		return
	}
	if state == 0 {
		in.flags |= keyUp
	}
	sendInput(unsafe.Pointer(&in), unsafe.Sizeof(in))
}

var inputBlocked atomic.Bool

var (
	advapi32                = syscall.NewLazyDLL("advapi32.dll")
	pOpenProcessToken       = advapi32.NewProc("OpenProcessToken")
	pGetTokenInformation    = advapi32.NewProc("GetTokenInformation")
	pOpenProcess            = kernel32.NewProc("OpenProcess")
	pCloseHandle            = kernel32.NewProc("CloseHandle")
	pQueryFullProcessImage  = kernel32.NewProc("QueryFullProcessImageNameW")
	pGetWindowThreadProcess = user32.NewProc("GetWindowThreadProcessId")

	selfElevated = sync.OnceValue(func() bool {
		h, _, _ := pOpenProcess.Call(0x1000, 0, uintptr(os.Getpid()))
		defer pCloseHandle.Call(h)
		return processElevated(h)
	})
	front struct {
		sync.Mutex
		at   time.Time
		name string // program in front if it runs as administrator
	}
)

// processElevated tells whether the process runs as administrator.
func processElevated(h uintptr) bool {
	var tok uintptr
	if r, _, _ := pOpenProcessToken.Call(h, 0x0008, uintptr(unsafe.Pointer(&tok))); r == 0 { // TOKEN_QUERY
		return false
	}
	defer pCloseHandle.Call(tok)
	var elevated, n uint32
	pGetTokenInformation.Call(tok, 20, uintptr(unsafe.Pointer(&elevated)), 4, uintptr(unsafe.Pointer(&n))) // TokenElevation
	return elevated != 0
}

// elevatedInFront returns the program in front when it runs as
// administrator (checked at most twice a second).
func elevatedInFront() string {
	front.Lock()
	defer front.Unlock()
	if time.Since(front.at) < 500*time.Millisecond {
		return front.name
	}
	front.at, front.name = time.Now(), ""
	hwnd, _, _ := pGetForegroundWindow.Call()
	if hwnd == 0 {
		return ""
	}
	var pid uint32
	pGetWindowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	h, _, _ := pOpenProcess.Call(0x1000, 0, uintptr(pid)) // PROCESS_QUERY_LIMITED_INFORMATION
	if h == 0 {
		// Not even readable: it runs as the system (a service's window,
		// like the settings of Input Director), above administrator.
		front.name = "un programma di sistema"
		return front.name
	}
	defer pCloseHandle.Call(h)
	if processElevated(h) {
		front.name = processName(h)
	}
	return front.name
}

// frontProgram is the name of the program in front, for the log.
func frontProgram() string {
	hwnd, _, _ := pGetForegroundWindow.Call()
	var pid uint32
	pGetWindowThreadProcess.Call(hwnd, uintptr(unsafe.Pointer(&pid)))
	h, _, _ := pOpenProcess.Call(0x1000, 0, uintptr(pid))
	if h == 0 {
		return "?"
	}
	defer pCloseHandle.Call(h)
	return processName(h)
}

func processName(h uintptr) string {
	var buf [260]uint16
	n := uint32(len(buf))
	pQueryFullProcessImage.Call(h, 0, uintptr(unsafe.Pointer(&buf[0])), uintptr(unsafe.Pointer(&n)))
	return strings.TrimSuffix(filepath.Base(syscall.UTF16ToString(buf[:n])), ".exe")
}

// refusedReason says why Windows is not taking the input Finestra replays, or
// "" if it is. A program running as administrator in front discards it
// silently (Windows protects it from programs that are not), unless Finestra
// runs as administrator too.
func refusedReason() string {
	if inputBlocked.Load() {
		return "c'è una richiesta di amministratore o la schermata di blocco"
	}
	if !selfElevated() {
		if name := elevatedInFront(); name != "" {
			return "in primo piano c'è " + name + ", avviato come amministratore"
		}
	}
	return ""
}

// sendInput replays one event. Windows refuses it on the lock screen and
// while an administrator prompt is shown; the log tells when.
func sendInput(in unsafe.Pointer, size uintptr) {
	if n, _, _ := pSendInput.Call(1, uintptr(in), size); n == 0 {
		if !inputBlocked.Swap(true) {
			logf("Windows non accetta il mouse e la tastiera di Finestra (schermata di blocco o richiesta di amministratore?)")
		}
	} else if inputBlocked.Swap(false) {
		logf("Windows accetta di nuovo il mouse e la tastiera di Finestra")
	}
}
