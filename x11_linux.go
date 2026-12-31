package main

import (
	"encoding/binary"
	"encoding/hex"
	"errors"
	"io"
	"net"
	"os"
	"path/filepath"
	"strconv"
	"strings"
	"sync"
	"sync/atomic"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/randr"
	"github.com/jezek/xgb/shape"
	"github.com/jezek/xgb/shm"
	"github.com/jezek/xgb/xfixes"
	"github.com/jezek/xgb/xproto"
	"github.com/jezek/xgb/xtest"
)

// On Linux everything goes through the X server, with one connection: the
// screen, the pointer and the keyboard, the clipboard. It needs neither
// administrator rights nor other programs.

type xConn struct {
	*xgb.Conn
	root   xproto.Window
	win    xproto.Window // ours, never shown: owns the clipboard
	xinput byte          // major opcode of the X Input extension
	view   atomic.Pointer[rect]
	cursor atomic.Uint32 // atom with the name of the pointer's shape

	mu    sync.Mutex
	atoms map[string]xproto.Atom
	names map[xproto.Atom]string
	clip  *xClipboard

	border xproto.Window // see showControlled
}

var xDisplay struct {
	sync.Mutex
	c *xConn
}

// openX returns the connection to the X server, made the first time.
func openX() (*xConn, error) {
	xDisplay.Lock()
	defer xDisplay.Unlock()
	if xDisplay.c != nil {
		return xDisplay.c, nil
	}
	if os.Getenv("XDG_SESSION_TYPE") == "wayland" {
		return nil, &setupError{
			msg:  "Finestra funziona solo con Xorg",
			help: "Questa sessione usa Wayland. Esci dalla sessione e, dove scrivi la password, scegli dall'ingranaggio in basso la voce con Xorg.",
		}
	}
	c, err := dialX(os.Getenv("DISPLAY"))
	if err != nil {
		return nil, &setupError{msg: "Schermo non raggiungibile", help: "Avvia Finestra dal desktop del PC, non da remoto. (" + err.Error() + ")"}
	}
	xDisplay.c = c
	return c, nil
}

// xIfOpen is the connection if there is one, else nil.
func xIfOpen() *xConn {
	xDisplay.Lock()
	defer xDisplay.Unlock()
	return xDisplay.c
}

func dialX(display string) (*xConn, error) {
	host, num, ok := strings.Cut(display, ":")
	num, _, _ = strings.Cut(num, ".")
	n, err := strconv.Atoi(num)
	if !ok || err != nil || (host != "" && host != "unix") {
		return nil, errors.New("DISPLAY non valido: " + display)
	}
	sock, err := net.Dial("unix", "/tmp/.X11-unix/X"+num)
	if err != nil {
		return nil, err
	}
	conn := &xStream{Conn: sock}
	var x *xgb.Conn
	if cookie := xCookie(num); cookie != "" {
		x, err = xgb.NewConnNetWithCookieHex(conn, cookie)
	} else {
		x, err = xgb.NewConnNet(conn)
	}
	if err != nil {
		sock.Close()
		return nil, err
	}
	x.DisplayNumber = n
	c := &xConn{Conn: x, atoms: map[string]xproto.Atom{}, names: map[xproto.Atom]string{}}
	if err := c.setup(); err != nil {
		x.Close()
		return nil, err
	}
	go c.loop()
	return c, nil
}

func (c *xConn) setup() error {
	c.root = xproto.Setup(c.Conn).Roots[0].Root
	// Before any event is asked for: Init writes tables the reader uses.
	for _, init := range []func(*xgb.Conn) error{shape.Init, shm.Init, xtest.Init, randr.Init, xfixes.Init} {
		if err := init(c.Conn); err != nil {
			return err
		}
	}
	if _, err := xfixes.QueryVersion(c.Conn, 5, 0).Reply(); err != nil {
		return err
	}
	if _, err := randr.QueryVersion(c.Conn, 1, 3).Reply(); err != nil {
		return err
	}
	xi, err := xproto.QueryExtension(c.Conn, 15, "XInputExtension").Reply()
	if err != nil || !xi.Present {
		return errors.New("manca l'estensione X Input")
	}
	c.xinput = xi.MajorOpcode
	if c.win, err = xproto.NewWindowId(c.Conn); err != nil {
		return err
	}
	if err := xproto.CreateWindowChecked(c.Conn, 0, c.win, c.root, -10, -10, 1, 1, 0,
		xproto.WindowClassInputOnly, 0, xproto.CwEventMask, []uint32{xproto.EventMaskPropertyChange}).Check(); err != nil {
		return err
	}
	c.readView()
	randr.SelectInput(c.Conn, c.root, randr.NotifyMaskScreenChange)
	xfixes.SelectCursorInput(c.Conn, c.root, xfixes.CursorNotifyMaskDisplayCursor)
	return nil
}

func (c *xConn) atom(name string) xproto.Atom {
	c.mu.Lock()
	defer c.mu.Unlock()
	if a, ok := c.atoms[name]; ok {
		return a
	}
	r, err := xproto.InternAtom(c.Conn, false, uint16(len(name)), name).Reply()
	if err != nil {
		return 0
	}
	c.atoms[name] = r.Atom
	return r.Atom
}

func (c *xConn) atomName(a xproto.Atom) string {
	if a == 0 {
		return ""
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if s, ok := c.names[a]; ok {
		return s
	}
	r, err := xproto.GetAtomName(c.Conn, a).Reply()
	if err != nil {
		return ""
	}
	c.names[a] = r.Name
	return r.Name
}

// readView finds the main monitor.
func (c *xConn) readView() {
	s := xproto.Setup(c.Conn).Roots[0]
	v := rect{0, 0, int(s.WidthInPixels), int(s.HeightInPixels)}
	if g, err := xproto.GetGeometry(c.Conn, xproto.Drawable(c.root)).Reply(); err == nil {
		v.w, v.h = int(g.Width), int(g.Height)
	}
	var primary randr.Output
	if p, err := randr.GetOutputPrimary(c.Conn, c.root).Reply(); err == nil {
		primary = p.Output
	}
	if res, err := randr.GetScreenResourcesCurrent(c.Conn, c.root).Reply(); err == nil {
		found := false
		for _, o := range res.Outputs {
			info, err := randr.GetOutputInfo(c.Conn, o, res.ConfigTimestamp).Reply()
			if err != nil || info.Crtc == 0 {
				continue
			}
			crtc, err := randr.GetCrtcInfo(c.Conn, info.Crtc, res.ConfigTimestamp).Reply()
			if err != nil || crtc.Width == 0 {
				continue
			}
			if !found || o == primary {
				v, found = rect{int(crtc.X), int(crtc.Y), int(crtc.Width), int(crtc.Height)}, true
			}
		}
	}
	c.view.Store(&v)
}

func (c *xConn) loop() {
	for {
		ev, xerr := c.WaitForEvent()
		if ev == nil && xerr == nil {
			logf("lo schermo si è chiuso: esco") // the session ended
			exit()
			return
		}
		switch ev := ev.(type) {
		case xiEvent:
			if w := activeWatch.Load(); w != nil {
				w.event(ev)
			}
		case randr.ScreenChangeNotifyEvent:
			go c.readView()
		case xfixes.CursorNotifyEvent:
			c.cursor.Store(uint32(ev.Name))
		default:
			c.mu.Lock()
			clip := c.clip
			c.mu.Unlock()
			if clip != nil && ev != nil {
				clip.event(ev)
			}
		}
	}
}

func screenSize() (int, int) {
	if c := xIfOpen(); c != nil {
		v := c.view.Load()
		return v.w, v.h
	}
	return 1920, 1080
}

// xCookie reads the key to display num from the user's Xauthority file.
func xCookie(num string) string {
	path := os.Getenv("XAUTHORITY")
	if path == "" {
		home, _ := os.UserHomeDir()
		path = filepath.Join(home, ".Xauthority")
	}
	b, err := os.ReadFile(path)
	if err != nil {
		return ""
	}
	host, _ := os.Hostname()
	field := func() string {
		if len(b) < 2 {
			b = nil
			return ""
		}
		n := int(binary.BigEndian.Uint16(b))
		if len(b) < 2+n {
			b = nil
			return ""
		}
		s := string(b[2 : 2+n])
		b = b[2+n:]
		return s
	}
	best := ""
	for len(b) > 2 {
		family := binary.BigEndian.Uint16(b)
		b = b[2:]
		addr, disp, name, data := field(), field(), field(), field()
		if name != "MIT-MAGIC-COOKIE-1" || len(data) != 16 || (disp != "" && disp != num) {
			continue
		}
		if addr == host && family == 256 {
			return hex.EncodeToString([]byte(data))
		}
		if best == "" {
			best = hex.EncodeToString([]byte(data))
		}
	}
	return best
}

// xStream feeds xgb the server's messages one by one, so that it can cut the
// tail of the long events of X Input 2, which xgb does not know about. What
// Finestra needs is in the first 32 bytes.
type xStream struct {
	net.Conn
	setup bool // the server's greeting has gone by
	buf   []byte
}

func (s *xStream) Read(p []byte) (int, error) {
	if len(s.buf) == 0 {
		size, at := 32, 4
		if !s.setup {
			size, at = 8, 6
		}
		head := make([]byte, size)
		if _, err := io.ReadFull(s.Conn, head); err != nil {
			return 0, err
		}
		more := 0
		switch {
		case !s.setup:
			more = int(binary.LittleEndian.Uint16(head[at:])) * 4
		case head[0] == 1 || head[0]&127 == 35: // reply, generic event
			more = int(binary.LittleEndian.Uint32(head[at:])) * 4
		}
		tail := make([]byte, more)
		if _, err := io.ReadFull(s.Conn, tail); err != nil {
			return 0, err
		}
		s.buf = head
		if !s.setup || head[0] == 1 {
			s.buf = append(head, tail...)
		}
		s.setup = true
	}
	n := copy(p, s.buf)
	s.buf = s.buf[n:]
	return n, nil
}

func init() {
	xgb.Logger.SetOutput(io.Discard)
	xgb.NewEventFuncs[35] = func(b []byte) xgb.Event { return xiEvent(b) }
}

// xiEvent is the start of an X Input 2 raw event.
type xiEvent []byte

func (e xiEvent) Bytes() []byte  { return e }
func (e xiEvent) String() string { return "XI2" }
