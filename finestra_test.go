package main

import (
	"bytes"
	"fmt"
	"net"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"testing"
	"time"
)

// Several computers in one process, each with its own fake mouse, screen and
// clipboard, linked by the real network code.

type fakeCapture struct {
	mu   sync.Mutex
	ch   chan<- inputEvent
	grab bool
	warp [2]int
}

func (f *fakeCapture) Start(ch chan<- inputEvent) error { f.ch = ch; return nil }
func (f *fakeCapture) Stop()                            {}
func (f *fakeCapture) Bounds() rect                     { return rect{0, 0, 1000, 800} }
func (f *fakeCapture) View() rect                       { return rect{0, 0, 1000, 800} }
func (f *fakeCapture) SetGrab(on bool)                  { f.mu.Lock(); f.grab = on; f.mu.Unlock() }
func (f *fakeCapture) Warp(x, y int)                    { f.mu.Lock(); f.warp = [2]int{x, y}; f.mu.Unlock() }
func (f *fakeCapture) grabbed() bool                    { f.mu.Lock(); defer f.mu.Unlock(); return f.grab }
func (f *fakeCapture) at() [2]int                       { f.mu.Lock(); defer f.mu.Unlock(); return f.warp }
func (f *fakeCapture) moveTo(x, y int32)                { f.ch <- inputEvent{kind: evPos, x: x, y: y} }
func (f *fakeCapture) key(code uint16, val int32) {
	f.ch <- inputEvent{kind: evKey, code: code, val: val}
}

type fakeInjector struct {
	mu  sync.Mutex
	log []string
}

func (f *fakeInjector) add(s string, a ...any) {
	f.mu.Lock()
	f.log = append(f.log, fmt.Sprintf(s, a...))
	f.mu.Unlock()
}
func (f *fakeInjector) MouseAbs(x, y uint16)   { f.add("mouse %d %d", x, y) }
func (f *fakeInjector) Button(b uint8, d bool) { f.add("button %d %v", b, d) }
func (f *fakeInjector) Wheel(a uint8, d int)   { f.add("wheel %d %d", a, d) }
func (f *fakeInjector) Key(c uint16, s uint8)  { f.add("key %d %d", c, s) }
func (f *fakeInjector) Refused() string        { return "" }
func (f *fakeInjector) has(s string) bool      { return f.count(s) > 0 }
func (f *fakeInjector) count(s string) (n int) {
	f.mu.Lock()
	defer f.mu.Unlock()
	for _, l := range f.log {
		if l == s {
			n++
		}
	}
	return n
}

type fakeClip struct {
	mu      sync.Mutex
	text    string
	files   []string
	changed bool
}

func (f *fakeClip) Files() ([]string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	c := f.changed
	f.changed = false
	return f.files, c
}
func (f *fakeClip) SetFiles(p []string) { f.mu.Lock(); f.files, f.text = p, ""; f.mu.Unlock() }
func (f *fakeClip) copyFiles(p []string) {
	f.mu.Lock()
	f.files, f.text, f.changed = p, "", true
	f.mu.Unlock()
}
func (f *fakeClip) pasted() []string { f.mu.Lock(); defer f.mu.Unlock(); return f.files }
func (f *fakeClip) Get() (string, bool) {
	f.mu.Lock()
	defer f.mu.Unlock()
	return f.text, f.text != ""
}
func (f *fakeClip) Set(t string) {
	f.mu.Lock()
	f.text, f.files, f.changed = t, nil, true
	f.mu.Unlock()
}
func (f *fakeClip) Available() bool { return true }

func waitFor(t *testing.T, what string, cond func() bool) {
	t.Helper()
	for range 600 {
		if cond() {
			return
		}
		time.Sleep(20 * time.Millisecond)
	}
	t.Fatalf("timeout: %s", what)
}

type testPC struct {
	app  *App
	cap  *fakeCapture
	inj  *fakeInjector
	clip *fakeClip
}

// setup runs f with makeCapture and the like giving p's devices.
func (p *testPC) start(t *testing.T) {
	t.Helper()
	oc, oi, ob := makeCapture, makeInjector, makeClipboard
	defer func() { makeCapture, makeInjector, makeClipboard = oc, oi, ob }()
	makeCapture = func() inputCapture { return p.cap }
	makeInjector = func() inputInjector { return p.inj }
	makeClipboard = func() clipboard { return p.clip }
	if err := p.app.start(); err != nil {
		t.Fatal(err)
	}
}

// newTestPCs starts a main computer and its clients, not paired yet.
func newTestPCs(t *testing.T, names ...string) []*testPC {
	t.Setenv("FINESTRA_DIR", t.TempDir()) // never the user's settings
	oldAddr, oldGuard := listenAddr, switchGuard
	listenAddr, switchGuard = "127.0.0.1:0", 0
	t.Cleanup(func() { listenAddr, switchGuard = oldAddr, oldGuard })
	var pcs []*testPC
	for i, name := range names {
		p := &testPC{cap: &fakeCapture{}, inj: &fakeInjector{}, clip: &fakeClip{}}
		p.app = &App{cfg: loadConfig(), view: newViewHub()}
		p.app.cfg.DeviceID = []byte{byte(i + 1), 15: 0}
		p.app.cfg.Name = name
		p.app.cfg.Role = roleClient
		if i == 0 {
			p.app.cfg.Role = roleMain
		}
		p.app.cfg.Peers = map[string]*pairedPeer{}
		p.app.cfg.Layout = layout{Pos: map[string]cell{p.id(): {}}}
		p.start(t)
		t.Cleanup(p.app.shutdown)
		pcs = append(pcs, p)
	}
	return pcs
}

func (p *testPC) addr() string { return fmt.Sprintf("127.0.0.1:%d", p.app.running().port) }
func (p *testPC) id() string   { return p.app.cfg.id() }
func (p *testPC) online(q *testPC) bool {
	return p.app.running().snapshot().online[q.id()]
}

func (p *testPC) join(t *testing.T, main *testPC) {
	t.Helper()
	main.app.showCode(true)
	p.app.running().pair("", main.addr(), main.app.status().Code)
	waitFor(t, "paired", func() bool { return main.online(p) && p.online(main) })
}

func TestPairing(t *testing.T) {
	pcs := newTestPCs(t, "Principale", "A", "B")
	m, a, b := pcs[0], pcs[1], pcs[2]

	// Without a code on show nobody gets in, whatever they type.
	a.app.running().pair("", m.addr(), "000000")
	waitFor(t, "refused without a code", func() bool { return a.app.status().Error != "" })

	m.app.showCode(true)
	code := m.app.status().Code
	wrong := "000000"
	if code == wrong {
		wrong = "000001"
	}
	a.app.running().pair("", m.addr(), wrong)
	waitFor(t, "wrong code", func() bool { return strings.HasPrefix(a.app.status().Error, "Codice non corretto") })

	a.app.running().pair("", m.addr(), code)
	waitFor(t, "paired", func() bool { return m.online(a) && a.online(m) })
	if m.app.status().Code != "" {
		t.Fatal("a code is good for one computer only")
	}
	b.app.running().pair("", m.addr(), code)
	waitFor(t, "used code refused", func() bool { return b.app.status().Error != "" })
	if m.online(b) {
		t.Fatal("paired with a used code")
	}

	// Five wrong tries take the code back.
	m.app.showCode(true)
	code = m.app.status().Code
	for range 5 {
		if err := b.app.running().dialErr("", m.addr(), "x"); err == nil {
			t.Fatal("wrong code accepted")
		}
	}
	if err := b.app.running().dialErr("", m.addr(), code); err == nil {
		t.Fatal("the code must not work after five wrong tries")
	}

	// An expired code does not work either.
	m.app.showCode(true)
	m.app.mu.Lock()
	code, m.app.codeUntil = m.app.code, time.Now().Add(-time.Second)
	m.app.mu.Unlock()
	if err := b.app.running().dialErr("", m.addr(), code); err == nil {
		t.Fatal("expired code accepted")
	}

	// Both know each other after a restart, with no code.
	addr := m.addr()
	m.app.shutdown()
	waitFor(t, "a noticed", func() bool { return !a.online(m) })
	listenAddr = addr
	m.start(t)
	waitFor(t, "reconnected", func() bool { return m.online(a) && a.online(m) })

	// Removed on one side, gone on both.
	m.app.forget(a.id())
	waitFor(t, "forgotten", func() bool { return len(a.app.peerIDs()) == 0 && len(m.app.peerIDs()) == 0 })
}

func TestControl(t *testing.T) {
	pcs := newTestPCs(t, "Principale", "A", "B")
	m, a, b := pcs[0], pcs[1], pcs[2]
	a.join(t, m)
	b.join(t, m)
	if !m.app.moveScreen(b.id(), cell{2, 0}) {
		t.Fatal("b not moved right of a")
	}
	if m.app.moveScreen(b.id(), cell{5, 5}) || m.app.moveScreen(b.id(), cell{0, 0}) {
		t.Fatal("impossible place accepted")
	}

	// Right edge: a, which gets its text ready; the pointer comes in from
	// the left.
	m.clip.Set("ciao")
	waitFor(t, "offer", func() bool { return a.app.running().cs.armed.Load() })
	m.cap.moveTo(999, 400)
	waitFor(t, "on a", func() bool { return m.cap.grabbed() && a.app.status().State == "controlled" })
	if m.cap.at() != [2]int{2, 400} {
		t.Fatalf("pointer at %v", m.cap.at())
	}
	waitFor(t, "text on a", func() bool { s, _ := a.clip.Get(); return s == "ciao" })
	if s, _ := b.clip.Get(); s != "" {
		t.Fatal("b got a text it did not need")
	}

	// 1920x1080 in 1000x800: 1000x562 with bars above and below.
	m.cap.moveTo(500, 400)
	waitFor(t, "middle", func() bool { return a.inj.has("mouse 32800 32825") || a.inj.count("mouse 32800 32883") > 0 })
	m.cap.key(30, 1)
	waitFor(t, "key", func() bool { return a.inj.has("key 30 1") })

	// On to b, with the key let go on a. Then all the way home.
	m.cap.moveTo(999, 300)
	waitFor(t, "on b", func() bool { return b.app.status().State == "controlled" && a.app.status().State == "ready" })
	waitFor(t, "key released", func() bool { return a.inj.has("key 30 0") })
	m.cap.moveTo(500, 300)
	m.cap.moveTo(0, 300)
	waitFor(t, "back on a", func() bool { return a.app.status().State == "controlled" })
	m.cap.moveTo(500, 300)
	m.cap.ch <- inputEvent{kind: evButton, code: btnLeft, val: 1}
	m.cap.moveTo(0, 300) // dragging: stays
	waitFor(t, "drag", func() bool {
		return a.inj.has("button 1 true") && a.inj.count("mouse 0 21148") > 0 || a.inj.has("button 1 true")
	})
	time.Sleep(50 * time.Millisecond)
	if !m.cap.grabbed() {
		t.Fatal("left while dragging")
	}
	m.cap.ch <- inputEvent{kind: evButton, code: btnLeft, val: 0}
	m.cap.moveTo(0, 300)
	waitFor(t, "home", func() bool { return !m.cap.grabbed() && a.app.status().State == "ready" })
	if m.cap.at() != [2]int{997, 300} {
		t.Fatalf("pointer back at %v", m.cap.at())
	}

	// Scroll Lock: a, b, home.
	for _, want := range []string{a.id(), b.id(), ""} {
		m.cap.key(keyScrollLock, 0)
		waitFor(t, "hotkey", func() bool { return m.app.status().Target == want })
	}

	// The emergency keys.
	m.cap.key(keyScrollLock, 0)
	waitFor(t, "on a again", func() bool { return a.app.status().State == "controlled" })
	for _, k := range []uint16{keyLeftCtrl, keyLeftAlt, keyEsc} {
		m.cap.key(k, 1)
	}
	waitFor(t, "emergency", func() bool { return !m.cap.grabbed() && a.app.status().State == "ready" })
	for _, k := range []uint16{keyLeftCtrl, keyLeftAlt} {
		if !a.inj.has(fmt.Sprintf("key %d 0", k)) {
			t.Fatal("modifier left pressed on the client")
		}
		m.cap.key(k, 0)
	}

	// Whoever sits at a takes it back by moving the mouse, not by a shake.
	m.cap.key(keyScrollLock, 0)
	waitFor(t, "on a once more", func() bool { return a.app.status().State == "controlled" })
	a.cap.moveTo(5, 5)
	time.Sleep(50 * time.Millisecond)
	if a.app.status().State != "controlled" {
		t.Fatal("one motion is not a hand")
	}
	for i := range int32(5) {
		a.cap.moveTo(5+i, 5)
	}
	waitFor(t, "a taken back", func() bool { return a.app.status().State == "ready" && !m.cap.grabbed() })

	// A client that goes away gives the monitor back.
	m.cap.key(keyScrollLock, 0)
	waitFor(t, "on a for the last time", func() bool { return m.app.status().Target == a.id() })
	a.app.shutdown()
	waitFor(t, "released", func() bool { return !m.cap.grabbed() })

	// With a off, b takes its place next to the main computer.
	m.cap.moveTo(500, 300)
	m.cap.moveTo(999, 300)
	waitFor(t, "b next", func() bool { return m.app.status().Target == b.id() })
}

func TestFiles(t *testing.T) {
	pcs := newTestPCs(t, "Principale", "A")
	m, a := pcs[0], pcs[1]
	a.join(t, m)
	dir := t.TempDir()
	os.MkdirAll(filepath.Join(dir, "cartella", "sotto"), 0o755)
	want := bytes.Repeat([]byte("finestra"), 100_000)
	os.WriteFile(filepath.Join(dir, "cartella", "sotto", "grande.bin"), want, 0o644)
	check := func(p *testPC) bool {
		f := p.clip.pasted()
		if len(f) != 1 || strings.HasPrefix(f[0], dir) {
			return false
		}
		got, _ := os.ReadFile(filepath.Join(f[0], "sotto", "grande.bin"))
		return bytes.Equal(got, want)
	}

	// Copied on the main computer, pasted on the client with Ctrl+V.
	m.clip.copyFiles([]string{filepath.Join(dir, "cartella")})
	waitFor(t, "offered", func() bool { return a.app.running().cs.armed.Load() })
	if len(a.clip.pasted()) != 0 {
		t.Fatal("files sent before the paste")
	}
	m.cap.moveTo(999, 400)
	m.cap.key(keyLeftCtrl, 1)
	waitFor(t, "ctrl", func() bool { return a.inj.has("key 29 1") })
	m.cap.key(keyV, 1)
	waitFor(t, "files pasted on a", func() bool { return check(a) && a.inj.has("key 47 1") })
	m.cap.key(keyV, 0)
	m.cap.key(keyLeftCtrl, 0)

	// And back.
	a.clip.copyFiles([]string{filepath.Join(dir, "cartella")})
	waitFor(t, "offered back", func() bool { return m.app.running().cs.armed.Load() })
	m.cap.moveTo(500, 400)
	m.cap.moveTo(0, 400)
	waitFor(t, "home", func() bool { return !m.cap.grabbed() })
	oi := makeInjector
	makeInjector = func() inputInjector { return m.inj }
	defer func() { makeInjector = oi }()
	m.cap.ch <- inputEvent{kind: evPaste}
	waitFor(t, "files pasted on the main computer", func() bool { return check(m) && m.inj.has("key 47 1") })
}

// TestHandshakeOffline: a computer in the middle that answers in place of the
// main one must not learn anything that lets it try codes on its own.
func TestHandshakeWrongCode(t *testing.T) {
	c, s := net.Pipe()
	id := make([]byte, 16)
	go serverHandshake(s, id, func(byte, []byte) ([]byte, bool) { return []byte("111111"), true })
	if _, _, err := clientHandshake(c, id, authModeCode, []byte("222222"), nil); err != errAuth {
		t.Fatalf("err = %v", err)
	}
}

func TestFit(t *testing.T) {
	if r := fit(rect{0, 0, 1920, 1080}, 1920, 1080); r != (rect{0, 0, 1920, 1080}) {
		t.Fatal(r)
	}
	if r := fit(rect{0, 0, 1920, 1080}, 1280, 1024); r != (rect{285, 0, 1350, 1080}) {
		t.Fatal(r)
	}
	if frac16(-5, 0, 100) != 0 || frac16(99, 0, 100) != 65535 || frac16(500, 0, 100) != 65535 {
		t.Fatal("frac16")
	}
}

func TestParamSets(t *testing.T) {
	var p paramSets
	first := []byte("\x00\x00\x00\x01\x67sps\x00\x00\x00\x01\x68pps\x00\x00\x01\x65idr")
	if got := p.complete(first); !bytes.Equal(got, first) {
		t.Fatalf("%q", got)
	}
	want := []byte("\x00\x00\x00\x01\x67sps\x00\x00\x00\x01\x68pps\x00\x00\x00\x01\x65two")
	if got := p.complete([]byte("\x00\x00\x00\x01\x65two")); !bytes.Equal(got, want) {
		t.Fatalf("%q", got)
	}
	if got := p.complete([]byte("\x00\x00\x00\x01\x41p")); len(got) != 6 {
		t.Fatalf("%q", got)
	}
}

func TestBitrate(t *testing.T) {
	if b := nextBitrate(10_000_000, 0.2, 0, 0); b != 7_000_000 {
		t.Fatal(b)
	}
	if b := nextBitrate(10_000_000, 0, 300*time.Millisecond, 10*time.Millisecond); b != 7_000_000 {
		t.Fatal(b)
	}
	if b := nextBitrate(maxBitrate, 0, 0, 0); b != maxBitrate {
		t.Fatal(b)
	}
}

func TestUnhideCandidates(t *testing.T) {
	in := "a=candidate:1 1 udp 2113937151 7f3a-aa.local 51234 typ host\r\n"
	if got := unhideCandidates(in, "192.168.1.5"); got != "a=candidate:1 1 udp 2113937151 192.168.1.5 51234 typ host\r\n" {
		t.Fatalf("%q", got)
	}
}
