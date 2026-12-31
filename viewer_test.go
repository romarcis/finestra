package main

import (
	"encoding/json"
	"fmt"
	"net"
	"os"
	"os/exec"
	"path/filepath"
	"runtime"
	"strings"
	"testing"
	"time"
)

// quadrants is a screen with four colors and a square going around, so there
// is always something new.
type quadrants struct {
	pix  []byte
	step int
}

const qw, qh = 1280, 720

var quadColors = [4][3]byte{{200, 40, 40}, {40, 160, 60}, {40, 80, 200}, {230, 230, 230}} // RGB

func (q *quadrants) Name() string { return "prova" }
func (q *quadrants) Close()       {}
func (q *quadrants) Grab(_ time.Duration, use func([]byte, int, int, int)) (bool, error) {
	if q.pix == nil {
		q.pix = make([]byte, qw*qh*4)
	}
	q.step++
	sx, sy := (q.step*7)%(qw-60), qh/2-30
	for y := range qh {
		for x := range qw {
			c := quadColors[x*2/qw+y*2/qh*2]
			if x >= sx && x < sx+60 && y >= sy && y < sy+60 {
				c = [3]byte{255, 200, 0}
			}
			o := (y*qw + x) * 4
			q.pix[o], q.pix[o+1], q.pix[o+2] = c[2], c[1], c[0]
		}
	}
	use(q.pix, qw*4, qw, qh)
	return true, nil
}

// TestViewer runs the whole video path: capture, encoder, WebRTC and the
// viewer page in a real browser, whose colors must be the ones captured.
// FINESTRA_BROWSER is the browser's executable; FINESTRA_REAL_SCREEN=1
// captures the actual screen (then colors are not checked).
func TestViewer(t *testing.T) {
	browser := os.Getenv("FINESTRA_BROWSER")
	if browser == "" {
		t.Skip("FINESTRA_BROWSER non impostato")
	}
	real := os.Getenv("FINESTRA_REAL_SCREEN") != ""
	if !real {
		old := openScreen
		openScreen = func() (screenGrabber, error) { return &quadrants{}, nil }
		t.Cleanup(func() { openScreen = old })
	}
	if real {
		startSlow(t)
	}
	testEncoder(t)
	pcs := newTestPCs(t, "Principale", "A")
	m, a := pcs[0], pcs[1]
	m.app.cfg.ShowStats = true
	a.join(t, m)
	ln, err := net.Listen("tcp", "127.0.0.1:0")
	if err != nil {
		t.Fatal(err)
	}
	defer ln.Close()
	go serveUI(ln, m.app)
	n := m.app.running()
	n.call(func() { n.open(a.id()) })

	shot := os.Getenv("FINESTRA_SHOT")
	if shot == "" {
		shot = filepath.Join(t.TempDir(), "viewer.png")
	}
	url := fmt.Sprintf("http://%s/view?t=%s", ln.Addr(), m.app.cfg.UIToken)
	cmd := exec.Command("node", "testdata/viewer.cjs", url, browser, shot)
	cmd.Stderr = os.Stderr
	b, err := cmd.Output()
	if err != nil {
		t.Fatal(err)
	}
	var out struct {
		W, H   int
		Colors [4][3]int
		Stats  string
	}
	if err := json.Unmarshal(b, &out); err != nil {
		t.Fatal(err)
	}
	t.Logf("%dx%d %v\n%s", out.W, out.H, out.Colors, out.Stats)
	if out.W == 0 {
		t.Fatal("nessuna immagine")
	}
	if real {
		if runtime.GOOS == "linux" {
			if c := out.Colors[0]; abs(c[0]-40)+abs(c[1]-160)+abs(c[2]-60) > 25 {
				t.Errorf("colore dello schermo: %v", c)
			}
		} else if !strings.Contains(out.Stats, "DXGI") {
			t.Error("la cattura non è tornata veloce")
		}
		return
	}
	for i, c := range out.Colors {
		for j := range 3 {
			if d := abs(c[j] - int(quadColors[i][j])); d > 12 {
				t.Errorf("colore %d: %v, atteso %v", i, c, quadColors[i])
				break
			}
		}
	}
}
