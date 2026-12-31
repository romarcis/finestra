package main

import (
	"bytes"
	"errors"
	"fmt"
	"os"
	"syscall"
	"time"
	"unsafe"
)

// The screen is captured with DXGI desktop duplication, which hands over
// each new image from the graphics card, without the pointer. Where that is
// not available (some virtual machines, rotated screens) GDI copies it.

var (
	d3d11               = syscall.NewLazyDLL("d3d11.dll")
	dxgi                = syscall.NewLazyDLL("dxgi.dll")
	gdi32               = syscall.NewLazyDLL("gdi32.dll")
	pD3D11CreateDevice  = d3d11.NewProc("D3D11CreateDevice")
	pCreateDXGIFactory1 = dxgi.NewProc("CreateDXGIFactory1")
	pGetDC              = user32.NewProc("GetDC")
	pReleaseDC          = user32.NewProc("ReleaseDC")
	pCreateCompatibleDC = gdi32.NewProc("CreateCompatibleDC")
	pCreateDIBSection   = gdi32.NewProc("CreateDIBSection")
	pSelectObject       = gdi32.NewProc("SelectObject")
	pBitBlt             = gdi32.NewProc("BitBlt")
	pDeleteObject       = gdi32.NewProc("DeleteObject")
	pDeleteDC           = gdi32.NewProc("DeleteDC")

	iidDXGIFactory1 = guid{0x770aae78, 0xf26f, 0x4dba, [8]byte{0xa8, 0x29, 0x25, 0x3c, 0x83, 0xd1, 0xb3, 0x87}}
	iidDXGIOutput1  = guid{0x00cddea8, 0x939b, 0x4b83, [8]byte{0xa3, 0x40, 0xa6, 0x85, 0x22, 0x66, 0x66, 0xcc}}
	iidTexture2D    = guid{0x6f15aaf2, 0xd208, 0x4e89, [8]byte{0x9a, 0xb4, 0x48, 0x95, 0x35, 0xd3, 0x4f, 0x9c}}
)

var openScreen = func() (screenGrabber, error) {
	if os.Getenv("FINESTRA_CAPTURE") != "gdi" {
		d, err := openDuplication()
		if err == nil {
			return d, nil
		}
		logf("cattura DXGI non disponibile, uso GDI: %v", err)
	}
	return openGDI()
}

type duplication struct {
	dev, ctx, dup *comObj
	staging       *comObj
	w, h          int
	first         bool
}

type outputDesc struct {
	name                     [32]uint16
	left, top, right, bottom int32
	attached                 int32
	rotation                 uint32
	monitor                  uintptr
}

type frameInfo struct {
	present, mouse             int64
	frames, coalesced, masked  uint32
	px, py, visible            int32
	metadataSize, shapeBufSize uint32
}

type textureDesc struct {
	w, h, mips, array, format, samples, quality, usage, bind, cpu, misc uint32
}

type mappedResource struct {
	data              unsafe.Pointer
	rowPitch, depthPt uint32
}

const (
	dxgiWaitTimeout = hresult(0x887A0027)
	formatBGRA8     = 87
)

// reopenFast tries desktop duplication again for a stream that fell back to
// GDI: Windows refuses it for a while when the desktop changes hands.
var reopenFast = func() (screenGrabber, error) {
	if os.Getenv("FINESTRA_CAPTURE") == "gdi" {
		return nil, errors.New("GDI richiesto")
	}
	d, err := openDuplication()
	if err != nil {
		return nil, err // not d: it would be a non-nil interface
	}
	return d, nil
}

var (
	pOpenInputDesktop = user32.NewProc("OpenInputDesktop")
	pSetThreadDesktop = user32.NewProc("SetThreadDesktop")
	pCloseDesktop     = user32.NewProc("CloseDesktop")
	pGetUserObjInfo   = user32.NewProc("GetUserObjectInformationW")

	inputDesktop uintptr // the one the video thread is on; video thread only
)

// followDesktop puts the calling thread on the desktop now shown, the only
// one Windows lets it duplicate. It returns the desktop's name, or why not.
func followDesktop() string {
	h, _, err := pOpenInputDesktop.Call(0, 0, 0x01FF) // what a desktop allows
	if h == 0 {
		return "non accessibile: " + err.Error()
	}
	var name [64]uint16
	var n uint32
	pGetUserObjInfo.Call(h, 2, uintptr(unsafe.Pointer(&name)), unsafe.Sizeof(name), uintptr(unsafe.Pointer(&n)))
	if r, _, err := pSetThreadDesktop.Call(h); r == 0 {
		pCloseDesktop.Call(h)
		return syscall.UTF16ToString(name[:]) + " (" + err.Error() + ")"
	}
	if inputDesktop != 0 {
		pCloseDesktop.Call(inputDesktop)
	}
	inputDesktop = h
	return syscall.UTF16ToString(name[:])
}

func openDuplication() (_ *duplication, err error) {
	desktop := followDesktop()
	var factory *comObj
	r, _, _ := pCreateDXGIFactory1.Call(uintptr(unsafe.Pointer(&iidDXGIFactory1)), uintptr(unsafe.Pointer(&factory)))
	if err := hresult(r).err("CreateDXGIFactory1"); err != nil {
		return nil, err
	}
	defer factory.release()
	// The main monitor is the one at 0,0; the device must be on its adapter.
	adapter, output := mainOutput(factory)
	if output == nil {
		return nil, errors.New("schermo principale non trovato")
	}
	defer adapter.release()
	defer output.release()
	d := &duplication{first: true}
	defer func() {
		if err != nil {
			d.Close()
		}
	}()
	r, _, _ = pD3D11CreateDevice.Call(uintptr(unsafe.Pointer(adapter)), 0, 0, 0x20, 0, 0, 7,
		uintptr(unsafe.Pointer(&d.dev)), 0, uintptr(unsafe.Pointer(&d.ctx)))
	if err := hresult(r).err("D3D11CreateDevice"); err != nil {
		return nil, err
	}
	out1, hr := output.query(&iidDXGIOutput1)
	if err := hr.err("IDXGIOutput1"); err != nil {
		return nil, err
	}
	defer out1.release()
	hr = out1.call(22, uintptr(unsafe.Pointer(d.dev)), uintptr(unsafe.Pointer(&d.dup)))
	if err := hr.err("DuplicateOutput"); err != nil {
		return nil, fmt.Errorf("%w, desktop %s, in primo piano %s", err, desktop, frontProgram())
	}
	return d, nil
}

func mainOutput(factory *comObj) (adapter, output *comObj) {
	for i := uintptr(0); ; i++ {
		var a *comObj
		if factory.call(12, i, uintptr(unsafe.Pointer(&a))).failed() {
			return nil, nil
		}
		for j := uintptr(0); ; j++ {
			var o *comObj
			if a.call(7, j, uintptr(unsafe.Pointer(&o))).failed() {
				break
			}
			var desc outputDesc
			o.call(7, uintptr(unsafe.Pointer(&desc)))
			// Rotated screens come out sideways: left to GDI.
			if desc.attached != 0 && desc.left == 0 && desc.top == 0 && desc.rotation <= 1 {
				return a, o
			}
			o.release()
		}
		a.release()
	}
}

func (d *duplication) Name() string { return "DXGI" }

func (d *duplication) Close() {
	d.staging.release()
	d.dup.release()
	d.ctx.release()
	d.dev.release()
	*d = duplication{}
}

func (d *duplication) Grab(wait time.Duration, use func([]byte, int, int, int)) (bool, error) {
	for end := time.Now().Add(wait); ; {
		left := time.Until(end)
		if left < 0 {
			return false, nil
		}
		var info frameInfo
		var res *comObj
		hr := d.dup.call(8, uintptr(left.Milliseconds()), uintptr(unsafe.Pointer(&info)), uintptr(unsafe.Pointer(&res)))
		if hr == dxgiWaitTimeout {
			return false, nil
		}
		if err := hr.err("AcquireNextFrame"); err != nil {
			return false, err
		}
		if info.present == 0 && !d.first { // only the pointer moved
			res.release()
			d.dup.call(14)
			time.Sleep(2 * time.Millisecond)
			continue
		}
		err := d.copyOut(res, use)
		res.release()
		d.dup.call(14)
		d.first = false
		return err == nil, err
	}
}

// copyOut brings the image from the graphics card to memory.
func (d *duplication) copyOut(res *comObj, use func([]byte, int, int, int)) error {
	tex, hr := res.query(&iidTexture2D)
	if err := hr.err("ID3D11Texture2D"); err != nil {
		return err
	}
	defer tex.release()
	if d.staging == nil {
		var desc textureDesc
		tex.call(10, uintptr(unsafe.Pointer(&desc)))
		if desc.format != formatBGRA8 {
			return errors.New("formato dello schermo non previsto")
		}
		d.w, d.h = int(desc.w), int(desc.h)
		desc.mips, desc.array, desc.samples, desc.quality = 1, 1, 1, 0
		desc.usage, desc.bind, desc.cpu, desc.misc = 3, 0, 0x20000, 0 // staging, read
		hr := d.dev.call(5, uintptr(unsafe.Pointer(&desc)), 0, uintptr(unsafe.Pointer(&d.staging)))
		if err := hr.err("CreateTexture2D"); err != nil {
			return err
		}
	}
	d.ctx.call(47, uintptr(unsafe.Pointer(d.staging)), uintptr(unsafe.Pointer(tex)))
	var m mappedResource
	hr = d.ctx.call(14, uintptr(unsafe.Pointer(d.staging)), 0, 1, 0, uintptr(unsafe.Pointer(&m)))
	if err := hr.err("Map"); err != nil {
		return err
	}
	use(unsafe.Slice((*byte)(m.data), int(m.rowPitch)*d.h), int(m.rowPitch), d.w, d.h)
	d.ctx.call(15, uintptr(unsafe.Pointer(d.staging)), 0)
	return nil
}

// ---------- GDI ----------

type gdiScreen struct {
	dc, bmp, old uintptr
	pix          []byte
	prev         []byte
	w, h         int
}

func openGDI() (screenGrabber, error) {
	g := &gdiScreen{}
	g.w, g.h = screenSize()
	if g.w <= 0 || g.h <= 0 {
		return nil, errors.New("schermo non trovato")
	}
	// BITMAPINFOHEADER, top-down 32 bit.
	bi := struct {
		size           uint32
		w, h           int32
		planes, bits   uint16
		compression    uint32
		imageSize      uint32
		xppm, yppm     int32
		used, critical uint32
	}{40, int32(g.w), int32(-g.h), 1, 32, 0, 0, 0, 0, 0, 0}
	g.dc, _, _ = pCreateCompatibleDC.Call(0)
	var bits unsafe.Pointer
	g.bmp, _, _ = pCreateDIBSection.Call(g.dc, uintptr(unsafe.Pointer(&bi)), 0, uintptr(unsafe.Pointer(&bits)), 0, 0)
	if g.dc == 0 || g.bmp == 0 {
		g.Close()
		return nil, errors.New("GDI non disponibile")
	}
	g.old, _, _ = pSelectObject.Call(g.dc, g.bmp)
	g.pix = unsafe.Slice((*byte)(bits), g.w*g.h*4)
	return g, nil
}

func (g *gdiScreen) Name() string { return slowCapture }

func (g *gdiScreen) Close() {
	if g.old != 0 {
		pSelectObject.Call(g.dc, g.old)
	}
	if g.bmp != 0 {
		pDeleteObject.Call(g.bmp)
	}
	if g.dc != 0 {
		pDeleteDC.Call(g.dc)
	}
	*g = gdiScreen{}
}

func (g *gdiScreen) Grab(wait time.Duration, use func([]byte, int, int, int)) (bool, error) {
	if w, h := screenSize(); w != g.w || h != g.h {
		return false, errSize
	}
	screen, _, _ := pGetDC.Call(0)
	r, _, err := pBitBlt.Call(g.dc, 0, 0, uintptr(g.w), uintptr(g.h), screen, 0, 0, 0x00CC0020)
	pReleaseDC.Call(0, screen)
	if r == 0 {
		return false, err
	}
	if g.prev != nil && bytes.Equal(g.pix, g.prev) {
		time.Sleep(wait / 2)
		return false, nil
	}
	g.prev = append(g.prev[:0], g.pix...)
	use(g.pix, g.w*4, g.w, g.h)
	return true, nil
}

// ---------- pointer shape ----------

// cursorInfo is CURSORINFO.
type cursorInfo struct {
	size, flags uint32
	cursor      uintptr
	pt          point
}

var systemCursors = map[uintptr]string{
	32512: "default", 32513: "text", 32514: "wait", 32515: "crosshair", 32642: "nwse-resize", 32643: "nesw-resize",
	32644: "ew-resize", 32645: "ns-resize", 32646: "move", 32648: "not-allowed", 32649: "pointer", 32650: "progress", 32651: "help",
}

var cursorHandles map[uintptr]string // video thread only

// cursorName is the CSS name of the pointer's shape: the image does not
// include the pointer, the viewer draws it.
func cursorName() string {
	if cursorHandles == nil {
		cursorHandles = map[uintptr]string{}
		for id, name := range systemCursors {
			h, _, _ := pLoadCursor.Call(0, id)
			cursorHandles[h] = name
		}
	}
	ci := cursorInfo{}
	ci.size = uint32(unsafe.Sizeof(ci))
	if r, _, _ := pGetCursorInfo.Call(uintptr(unsafe.Pointer(&ci))); r == 0 {
		return "default"
	}
	if name, ok := cursorHandles[ci.cursor]; ok {
		return name
	}
	return "default"
}
