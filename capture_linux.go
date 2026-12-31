package main

import (
	"bytes"
	"errors"
	"time"

	"github.com/jezek/xgb/shm"
	"github.com/jezek/xgb/xproto"
	"golang.org/x/sys/unix"
)

// The screen is copied by the X server into memory shared with Finestra,
// without the pointer, which the viewer draws.

var (
	openScreen = func() (screenGrabber, error) { return openXScreen() }
	reopenFast = func() (screenGrabber, error) { return nil, errors.New("non serve") }
)

type xScreen struct {
	c    *xConn
	view rect
	seg  shm.Seg
	mem  []byte
	prev []byte

	reads int
	spent time.Duration // reading
}

func openXScreen() (screenGrabber, error) {
	c, err := openX()
	if err != nil {
		return nil, err
	}
	if s := xproto.Setup(c.Conn).Roots[0]; s.RootDepth != 24 {
		return nil, errors.New("lo schermo non è a 24 bit")
	}
	s := &xScreen{c: c, view: *c.view.Load()}
	id, err := unix.SysvShmGet(unix.IPC_PRIVATE, s.view.w*s.view.h*4, unix.IPC_CREAT|0o600)
	if err != nil {
		return nil, err
	}
	defer unix.SysvShmCtl(id, unix.IPC_RMID, nil) // gone when both let go
	if s.mem, err = unix.SysvShmAttach(id, 0, 0); err != nil {
		return nil, err
	}
	if s.seg, err = shm.NewSegId(c.Conn); err == nil {
		err = shm.AttachChecked(c.Conn, s.seg, uint32(id), false).Check()
	}
	if err != nil {
		unix.SysvShmDetach(s.mem)
		return nil, err
	}
	return s, nil
}

func (s *xScreen) Name() string { return "X11" }

// ReadMs is how long a reading took on average since the last call.
func (s *xScreen) ReadMs() float64 {
	v := ms(s.spent, s.reads)
	s.reads, s.spent = 0, 0
	return v
}

func (s *xScreen) Close() {
	shm.Detach(s.c.Conn, s.seg)
	unix.SysvShmDetach(s.mem)
	s.mem = nil
}

func (s *xScreen) Grab(wait time.Duration, use func([]byte, int, int, int)) (bool, error) {
	for end := time.Now().Add(wait); ; {
		v := s.view
		if *s.c.view.Load() != v {
			return false, errSize
		}
		t := time.Now()
		if _, err := shm.GetImage(s.c.Conn, xproto.Drawable(s.c.root), int16(v.x), int16(v.y), uint16(v.w), uint16(v.h),
			0xFFFFFFFF, xproto.ImageFormatZPixmap, s.seg, 0).Reply(); err != nil {
			return false, err
		}
		s.reads++
		s.spent += time.Since(t)
		pix := s.mem[:v.w*v.h*4]
		if s.prev == nil || !bytes.Equal(pix, s.prev) {
			s.prev = append(s.prev[:0], pix...)
			use(pix, v.w*4, v.w, v.h)
			return true, nil
		}
		if time.Until(end) < 5*time.Millisecond {
			return false, nil
		}
		time.Sleep(5 * time.Millisecond)
	}
}

// xCursors maps the names pointer themes give to shapes onto the CSS ones.
var xCursors = map[string]string{
	"left_ptr": "default", "default": "default", "arrow": "default",
	"xterm": "text", "text": "text", "ibeam": "text",
	"hand1": "pointer", "hand2": "pointer", "pointer": "pointer", "pointing_hand": "pointer",
	"watch": "wait", "wait": "wait", "left_ptr_watch": "progress", "progress": "progress",
	"crosshair": "crosshair", "cross": "crosshair", "tcross": "crosshair",
	"fleur": "move", "move": "move", "all-scroll": "move", "grab": "move", "grabbing": "move",
	"not-allowed": "not-allowed", "crossed_circle": "not-allowed", "no-drop": "not-allowed",
	"question_arrow": "help", "help": "help",
	"sb_v_double_arrow": "ns-resize", "ns-resize": "ns-resize", "n-resize": "ns-resize", "s-resize": "ns-resize",
	"top_side": "ns-resize", "bottom_side": "ns-resize", "row-resize": "ns-resize", "size_ver": "ns-resize",
	"sb_h_double_arrow": "ew-resize", "ew-resize": "ew-resize", "e-resize": "ew-resize", "w-resize": "ew-resize",
	"left_side": "ew-resize", "right_side": "ew-resize", "col-resize": "ew-resize", "size_hor": "ew-resize",
	"top_left_corner": "nwse-resize", "bottom_right_corner": "nwse-resize", "nwse-resize": "nwse-resize",
	"nw-resize": "nwse-resize", "se-resize": "nwse-resize", "size_fdiag": "nwse-resize",
	"top_right_corner": "nesw-resize", "bottom_left_corner": "nesw-resize", "nesw-resize": "nesw-resize",
	"ne-resize": "nesw-resize", "sw-resize": "nesw-resize", "size_bdiag": "nesw-resize",
}

func cursorName() string {
	if c := xIfOpen(); c != nil {
		if name, ok := xCursors[c.atomName(xproto.Atom(c.cursor.Load()))]; ok {
			return name
		}
	}
	return "default"
}
