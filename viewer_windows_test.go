package main

import (
	"testing"
	"time"
	"unsafe"
)

// testEncoder: on Windows the real encoder is what we want to test.
func testEncoder(*testing.T) {}

// startSlow makes the stream begin with GDI, as when Windows refuses desktop
// duplication: it must find its way back on its own.
func startSlow(t *testing.T) {
	old := openScreen
	openScreen = openGDI
	t.Cleanup(func() { openScreen = old })
}

// TestEncoder: the first image comes out at once, whole, and a whole image
// comes when asked.
func TestEncoder(t *testing.T) {
	defer videoThread()()
	e, err := openEncoder(qw, qh, startBitrate)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	t.Logf("codificatore: %s, scheda grafica: %v", e.Name(), e.Hardware())
	var q quadrants
	var img nv12
	var took time.Duration
	for i := range 60 {
		q.Grab(0, func(p []byte, s, w, h int) { img.from(p, s, w, h) })
		key := i == 0 || i == 40
		t0 := time.Now()
		out, err := e.Encode(img.pix, time.Duration(i)*time.Second/30, key)
		took += time.Since(t0)
		if err != nil {
			t.Fatal(err)
		}
		if len(out) != 1 {
			t.Fatalf("immagine %d: %d uscite", i, len(out))
		}
		idr := false
		for _, n := range nalUnits(out[0]) {
			idr = idr || len(n) > 0 && n[0]&0x1f == 5
		}
		if idr != key {
			t.Errorf("immagine %d: intera %v, chiesta %v", i, idr, key)
		}
		if i == 20 {
			e.SetBitrate(2_000_000)
		}
	}
	t.Logf("%.1f ms per immagine", ms(took, 60))
}

func TestCapture(t *testing.T) {
	defer videoThread()()
	for _, open := range []func() (screenGrabber, error){openScreen, openGDI} {
		s, err := open()
		if err != nil {
			t.Fatal(err)
		}
		w, h := screenSize()
		got := false
		for i := 0; i < 20 && !got; i++ {
			got, err = s.Grab(100*time.Millisecond, func(p []byte, stride, gw, gh int) {
				if gw != w || gh != h || len(p) < stride*gh {
					t.Errorf("%s: %dx%d, schermo %dx%d", s.Name(), gw, gh, w, h)
				}
			})
			if err != nil {
				t.Fatal(err)
			}
		}
		t.Logf("%s %dx%d: %v", s.Name(), w, h, got)
		if !got {
			t.Errorf("%s: nessuna immagine", s.Name())
		}
		s.Close()
	}
	t.Logf("puntatore: %s", cursorName())
}

// TestPointer: positions sent by the main computer land where they should.
func TestPointer(t *testing.T) {
	w, h := screenSize()
	for _, f := range [][2]uint16{{32768, 32768}, {0, 0}, {65535, 65535}, {16384, 49152}} {
		newInjector().MouseAbs(f[0], f[1])
		time.Sleep(50 * time.Millisecond)
		var p point
		pGetCursorPos.Call(uintptr(unsafe.Pointer(&p)))
		x, y := int(f[0])*(w-1)/65535, int(f[1])*(h-1)/65535
		if abs(int(p.x)-x) > 1 || abs(int(p.y)-y) > 1 {
			t.Errorf("%v: puntatore in %d,%d invece di %d,%d", f, p.x, p.y, x, y)
		}
	}
}

// TestReopenFast: desktop duplication can be opened again, thread and all.
func TestReopenFast(t *testing.T) {
	defer videoThread()()
	for range 3 {
		s, err := reopenFast()
		if err != nil {
			t.Fatal(err)
		}
		if ok, err := s.Grab(time.Second, func([]byte, int, int, int) {}); !ok || err != nil {
			t.Errorf("nessuna immagine: %v", err)
		}
		s.Close()
	}
	if d := followDesktop(); d != "Default" {
		t.Errorf("desktop: %s", d)
	}
	t.Logf("in primo piano: %s", frontProgram())
}
