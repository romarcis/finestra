package main

import (
	"bytes"
	"math/rand/v2"
	"net/url"
	"os"
	"os/exec"
	"path/filepath"
	"strings"
	"testing"
	"time"

	"github.com/jezek/xgb/xproto"
)

// startSlow gives the real screen something to show.
func startSlow(t *testing.T) {
	needX(t)
	run(t, "", "xsetroot", "-solid", "#28a03c")
}

func testEncoder(t *testing.T) {
	if err := loadGst(); err != nil {
		t.Skip(err)
	}
}

// needX: these tests move the pointer, type and change the clipboard, so
// they only run on a display meant for them (Xvfb, 24 bit).
func needX(t *testing.T) *xConn {
	t.Helper()
	if os.Getenv("FINESTRA_TEST_X") == "" {
		t.Skip("FINESTRA_TEST_X non impostato")
	}
	c, err := openX()
	if err != nil {
		t.Fatal(err)
	}
	return c
}

func run(t *testing.T, stdin string, name string, args ...string) string {
	t.Helper()
	cmd := exec.Command(name, args...)
	if stdin != "" { // xclip stays behind to give it: do not wait for its output
		cmd.Stdin = strings.NewReader(stdin)
		if err := cmd.Run(); err != nil {
			t.Fatalf("%s %v: %v", name, args, err)
		}
		return ""
	}
	out, err := cmd.Output()
	if err != nil {
		t.Fatalf("%s %v: %v", name, args, err)
	}
	return string(out)
}

func TestXInput(t *testing.T) {
	c := needX(t)
	w, h := screenSize()
	inj := newInjector()
	ch := make(chan inputEvent, 100)
	watch := newCapture()
	if err := watch.Start(ch); err != nil {
		t.Fatal(err)
	}
	defer watch.Stop()
	for _, f := range [][2]uint16{{32768, 32768}, {0, 0}, {65535, 65535}, {16384, 49152}} {
		inj.MouseAbs(f[0], f[1])
		p, err := xproto.QueryPointer(c.Conn, c.root).Reply()
		if err != nil {
			t.Fatal(err)
		}
		if x, y := int(f[0])*(w-1)/65535, int(f[1])*(h-1)/65535; abs(int(p.RootX)-x) > 1 || abs(int(p.RootY)-y) > 1 {
			t.Errorf("%v: puntatore in %d,%d invece di %d,%d", f, p.RootX, p.RootY, x, y)
		}
	}
	held := func(code uint16) bool {
		k, _ := xproto.QueryKeymap(c.Conn).Reply()
		return k.Keys[(code+8)/8]&(1<<((code+8)%8)) != 0
	}
	inj.Key(keyLeftCtrl, 1)
	if !held(keyLeftCtrl) {
		t.Error("Ctrl non premuto")
	}
	inj.Key(keyLeftCtrl, 0)
	if held(keyLeftCtrl) {
		t.Error("Ctrl rimasto premuto")
	}
	for b, mask := range map[uint8]uint16{btnLeft: xproto.ButtonMask1, btnMiddle: xproto.ButtonMask2, btnRight: xproto.ButtonMask3} {
		inj.Button(b, true)
		p, _ := xproto.QueryPointer(c.Conn, c.root).Reply()
		inj.Button(b, false)
		if p.Mask&mask == 0 {
			t.Errorf("pulsante %d non premuto", b)
		}
	}
	time.Sleep(100 * time.Millisecond)
	if len(ch) != 0 {
		t.Errorf("l'input ripetuto sembra di chi è seduto qui: %+v", <-ch)
	}
}

// TestXOwnInput: with its devices no longer set apart, what XTEST replays
// passes for a real mouse and keyboard.
func TestXOwnInput(t *testing.T) {
	needX(t)
	watch := &xWatch{} // ignores nothing
	ch := make(chan inputEvent, 100)
	if err := watch.Start(ch); err != nil {
		t.Fatal(err)
	}
	defer watch.Stop()
	expect := func(want inputEvent) {
		t.Helper()
		select {
		case ev := <-ch:
			if ev != want {
				t.Errorf("%+v, atteso %+v", ev, want)
			}
		case <-time.After(2 * time.Second):
			t.Fatalf("manca %+v", want)
		}
	}
	inj := newInjector()
	inj.MouseAbs(1000, 1000)
	expect(inputEvent{kind: evPos})
	inj.Key(30, 1)
	expect(inputEvent{kind: evKey, code: 30, val: 1})
	inj.Key(30, 0)
	expect(inputEvent{kind: evKey, code: 30})
	inj.Button(btnLeft, true)
	expect(inputEvent{kind: evButton, code: 1, val: 1})
	inj.Button(btnLeft, false)
	expect(inputEvent{kind: evButton, code: 1})
	inj.Wheel(0, -120)
	expect(inputEvent{kind: evWheel, val: 120})
	watch.event(rawEvent(xiRawKeyPress, 38, 13, xiKeyRepeat))
	expect(inputEvent{kind: evKey, code: 30, val: 2})
}

func rawEvent(kind, detail, source, flags int) xiEvent {
	e := make(xiEvent, 32)
	e[0], e[8], e[16], e[20] = 35, byte(kind), byte(detail), byte(source)
	e[24], e[26] = byte(flags), byte(flags>>16)
	return e
}

func TestXScreen(t *testing.T) {
	needX(t)
	s, err := openScreen()
	if err != nil {
		t.Fatal(err)
	}
	defer s.Close()
	pixel := func(color string) (got [3]byte) {
		run(t, "", "xsetroot", "-solid", color)
		time.Sleep(50 * time.Millisecond)
		ok, err := s.Grab(time.Second, func(p []byte, stride, w, h int) {
			o := (h/2)*stride + w/2*4
			got = [3]byte{p[o+2], p[o+1], p[o]}
		})
		if !ok || err != nil {
			t.Fatal(ok, err)
		}
		return got
	}
	if c := pixel("#ff8000"); c != [3]byte{255, 128, 0} {
		t.Errorf("colore %v", c)
	}
	if c := pixel("#0000ff"); c != [3]byte{0, 0, 255} {
		t.Errorf("colore %v", c)
	}
	if ok, err := s.Grab(30*time.Millisecond, func([]byte, int, int, int) {}); ok || err != nil {
		t.Errorf("schermo fermo dato per nuovo (%v)", err)
	}
	run(t, "", "xsetroot", "-cursor_name", "xterm")
	time.Sleep(50 * time.Millisecond)
	t.Logf("puntatore: %s", cursorName())
}

func TestXClipboard(t *testing.T) {
	needX(t)
	cb := newClipboard().(*xClipboard)
	long := strings.Repeat("perché no? ", 60_000) // sent in pieces
	for _, text := range []string{"ciao è così", long} {
		run(t, text, "xclip", "-selection", "clipboard", "-i")
		waitFor(t, "testo copiato da un altro programma", func() bool { s, _ := cb.Get(); return s == text })
		if f, changed := cb.Files(); len(f) != 0 || !changed {
			t.Error("cambiamento non segnalato")
		}
	}
	for _, text := range []string{"dal PC principale", long} {
		cb.Set(text)
		if s, _ := cb.Get(); s != text {
			t.Fatal("Get dopo Set")
		}
		if _, changed := cb.Files(); changed {
			t.Error("quello che arriva non va rimandato indietro")
		}
		if got := run(t, "", "xclip", "-selection", "clipboard", "-o"); got != text {
			t.Fatalf("incollati %d byte invece di %d", len(got), len(text))
		}
	}

	path := filepath.Join(t.TempDir(), "così & cosà.txt")
	os.WriteFile(path, []byte("x"), 0o644)
	uri := (&url.URL{Scheme: "file", Path: path}).String()
	for _, c := range []struct{ target, data string }{{gnomeCopied, "copy\n" + uri}, {uriList, uri + "\r\n"}} {
		run(t, c.data, "xclip", "-selection", "clipboard", "-t", c.target, "-i")
		waitFor(t, "file copiato: "+c.target, func() bool { f, ok := cb.Files(); return ok && len(f) == 1 && f[0] == path })
	}
	cb.SetFiles([]string{path, "/tmp/due"})
	if got := run(t, "", "xclip", "-selection", "clipboard", "-t", gnomeCopied, "-o"); got != "copy\n"+uri+"\nfile:///tmp/due" {
		t.Errorf("%q", got)
	}
	if got := run(t, "", "xclip", "-selection", "clipboard", "-t", "TARGETS", "-o"); !strings.Contains(got, uriList) || strings.Contains(got, "UTF8") {
		t.Errorf("%q", got)
	}
	if parseURIs("cut\n"+uri) != nil {
		t.Error("file tagliati condivisi")
	}
}

func TestGst(t *testing.T) {
	testEncoder(t)
	e, err := openEncoder(qw, qh, startBitrate)
	if err != nil {
		t.Fatal(err)
	}
	defer e.Close()
	var q quadrants
	var img nv12
	var took time.Duration
	for i := range 60 {
		q.Grab(0, func(p []byte, s, w, h int) { img.from(p, s, w, h) })
		key := i == 1 || i == 40
		t0 := time.Now()
		out, err := e.Encode(img.pix, 0, key)
		took += time.Since(t0)
		if err != nil || len(out) != 1 {
			t.Fatal(i, len(out), err)
		}
		if idr := bytes.Contains(out[0], []byte{0, 0, 1, 0x65}); idr != key {
			t.Errorf("immagine %d: intera %v, chiesta %v", i, idr, key)
		}
		if i == 20 {
			e.SetBitrate(2_000_000)
		}
	}
	t.Logf("%s: %.1f ms per immagine", e.Name(), ms(took, 60))
}

// TestGstFailure: an encoder that refuses its settings must say why.
func TestGstFailure(t *testing.T) {
	testEncoder(t)
	e, err := openGst(len(gstKinds)-1, 641, 481, startBitrate) // odd sizes cannot be 4:2:0
	if err == nil {
		defer e.Close()
		err = e.try(641, 481)
	}
	if err == nil {
		t.Skip("accettato")
	}
	t.Log(err)
}

// TestHoldRate: x264 at a fixed quality stands in for the Intel encoder that
// cannot hold a bitrate. Noise takes far more than allowed.
func TestHoldRate(t *testing.T) {
	testEncoder(t)
	old := gstKinds
	defer func() { gstKinds = old }()
	k := gstKinds[len(gstKinds)-1]
	k.desc += " pass=quant"
	k.qp = "quantizer"
	gstKinds = append(old[:len(old):len(old)], k)
	const w, h, bps = 640, 480, 8_000_000
	e, err := openGst(len(gstKinds)-1, w, h, bps)
	if err != nil {
		t.Fatal(err)
	}
	defer func() { e.Close() }()
	// Prepared before: with the race detector noise takes longer than a frame.
	var frames [8][]byte
	rnd := rand.New(rand.NewPCG(1, 2))
	for f := range frames {
		frames[f] = make([]byte, w*h*3/2)
		for i := range frames[f] {
			frames[f][i] = 128 + byte(rnd.IntN(40))
		}
	}
	second := func() float64 {
		n, start := 0, time.Now()
		for i := range 60 {
			out, err := e.Encode(frames[i%len(frames)], 0, false)
			if err != nil || len(out) == 0 {
				t.Fatal(len(out), err)
			}
			for _, b := range out {
				n += len(b)
			}
			time.Sleep(time.Until(start.Add(time.Duration(i+1) * time.Second / 60)))
		}
		return float64(n*8) / time.Since(start).Seconds() / 1e6
	}
	first := second()
	for range 4 {
		second()
	}
	last := second()
	t.Logf("da %.1f a %.1f Mbit/s, qualità %d", first, last, e.hold.qp)
	if last > 1.4*bps/1e6 || e.hold.qp == bestQP {
		t.Error("il limite non è rispettato")
	}

	// Back to the best quality once there is room, one step every 8 seconds.
	r, now := holdRate{qp: 32}, time.Now()
	for range 60 * 20 {
		if now = now.Add(time.Second / 60); r.next != 0 {
			r = holdRate{qp: r.next}
		}
		r.sent(100, bps, now)
	}
	if r.qp != bestQP {
		t.Errorf("qualità rimasta a %d", r.qp)
	}
}
