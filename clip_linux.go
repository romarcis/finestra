package main

import (
	"net/url"
	"path/filepath"
	"slices"
	"strings"
	"sync"
	"time"

	"github.com/jezek/xgb"
	"github.com/jezek/xgb/xfixes"
	"github.com/jezek/xgb/xproto"
)

// The X clipboard belongs to the program that copied last, which hands its
// content over on request. Finestra asks for each new copy as it is made, so
// Get and Files answer at once, and answers the others for what it put there.

const (
	clipChunk   = 128 << 10 // more than this goes in pieces (INCR)
	gnomeCopied = "x-special/gnome-copied-files"
	uriList     = "text/uri-list"
	plainUTF8   = "text/plain;charset=utf-8"
)

type xClipboard struct {
	c *xConn

	mu    sync.Mutex
	text  string
	files []string
	gen   uint64 // grows at every change
	seen  uint64 // the last one Files told about

	kick   chan struct{} // someone else copied
	answer chan xproto.SelectionNotifyEvent
	piece  chan struct{} // a piece of a long answer is there

	// Event loop only: long answers being given.
	sending map[sendKey]*sendState
}

type sendKey struct {
	win  xproto.Window
	prop xproto.Atom
}

type sendState struct {
	kind xproto.Atom
	data []byte
}

func newClipboard() clipboard {
	c, err := openX()
	if err != nil {
		return noClipboard{}
	}
	c.mu.Lock()
	defer c.mu.Unlock()
	if c.clip == nil { // one for the whole life of the connection
		c.clip = &xClipboard{c: c, kick: make(chan struct{}, 1), answer: make(chan xproto.SelectionNotifyEvent, 4),
			piece: make(chan struct{}, 64), sending: map[sendKey]*sendState{}}
		go c.clip.follow()
	}
	return c.clip
}

type noClipboard struct{}

func (noClipboard) Get() (string, bool) { return "", false }
func (noClipboard) Set(string)          {}
func (noClipboard) Available() bool     { return false }

func (x *xClipboard) Available() bool { return true }

func (x *xClipboard) Get() (string, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	return x.text, x.text != ""
}

func (x *xClipboard) Files() ([]string, bool) {
	x.mu.Lock()
	defer x.mu.Unlock()
	changed := x.gen != x.seen
	x.seen = x.gen
	return x.files, changed
}

func (x *xClipboard) Set(text string) { x.own(toLF(text), nil) }

func (x *xClipboard) SetFiles(paths []string) { x.own("", paths) }

// own puts something on the clipboard; it is not reported as a copy.
func (x *xClipboard) own(text string, files []string) {
	x.mu.Lock()
	x.text, x.files = text, files
	x.gen++
	x.seen = x.gen
	x.mu.Unlock()
	xproto.SetSelectionOwner(x.c.Conn, x.c.win, x.c.atom("CLIPBOARD"), xproto.TimeCurrentTime)
}

// ---------- reading what others copied ----------

func (x *xClipboard) follow() {
	xfixes.SelectSelectionInput(x.c.Conn, x.c.win, x.c.atom("CLIPBOARD"),
		xfixes.SelectionEventMaskSetSelectionOwner|xfixes.SelectionEventMaskSelectionWindowDestroy|xfixes.SelectionEventMaskSelectionClientClose)
	x.fetch()
	for range x.kick {
		x.fetch()
	}
}

func (x *xClipboard) fetch() {
	owner := func() xproto.Window {
		r, err := xproto.GetSelectionOwner(x.c.Conn, x.c.atom("CLIPBOARD")).Reply()
		if err != nil {
			return 0
		}
		return r.Owner
	}
	if owner() == x.c.win {
		return
	}
	var text string
	var files []string
	targets := x.ask("TARGETS")
	has := func(name string) bool {
		a := uint32(x.c.atom(name))
		for i := 0; i+4 <= len(targets); i += 4 {
			if xgb.Get32(targets[i:]) == a {
				return true
			}
		}
		return false
	}
	switch {
	case has(gnomeCopied):
		files = parseURIs(string(x.ask(gnomeCopied)))
	case has(uriList):
		files = parseURIs(string(x.ask(uriList)))
	}
	if len(files) == 0 {
		for _, t := range []string{"UTF8_STRING", plainUTF8} {
			if has(t) {
				text = toLF(strings.TrimRight(string(x.ask(t)), "\x00"))
				break
			}
		}
	}
	if owner() == x.c.win {
		return // replaced by us meanwhile
	}
	x.mu.Lock()
	defer x.mu.Unlock()
	if text != x.text || !slices.Equal(files, x.files) || len(files) > 0 {
		x.text, x.files = text, files
		x.gen++
	}
}

// ask gets the clipboard as target, or nil.
func (x *xClipboard) ask(target string) []byte {
	for { // late answers to an earlier question
		select {
		case <-x.answer:
			continue
		case <-x.piece:
			continue
		default:
		}
		break
	}
	c := x.c
	prop, kind := c.atom("FINESTRA_CLIP"), c.atom(target)
	xproto.DeleteProperty(c.Conn, c.win, prop)
	xproto.ConvertSelection(c.Conn, c.win, c.atom("CLIPBOARD"), kind, prop, xproto.TimeCurrentTime)
	timeout := time.After(2 * time.Second)
	for {
		select {
		case ev := <-x.answer:
			if ev.Target != kind {
				continue
			}
			if ev.Property == 0 {
				return nil
			}
		case <-timeout:
			return nil
		}
		break
	}
	for len(x.piece) > 0 {
		<-x.piece
	}
	read := func() ([]byte, xproto.Atom) {
		r, err := xproto.GetProperty(c.Conn, true, c.win, prop, 0, 0, (4*maxClipboard)/4).Reply()
		if err != nil {
			return nil, 0
		}
		return r.Value, r.Type
	}
	b, typ := read()
	if typ != c.atom("INCR") {
		return b
	}
	var all []byte
	for {
		select {
		case <-x.piece:
		case <-timeout:
			return nil
		}
		b, typ := read()
		if typ == 0 {
			continue // the notice of a piece already read
		}
		if len(b) == 0 {
			return all
		}
		if all = append(all, b...); len(all) > 4*maxClipboard {
			return nil
		}
	}
}

// parseURIs reads a list of file:// addresses. GNOME puts "copy" or "cut" on
// the first line: files being moved are not shared, or they would stay in
// both places.
func parseURIs(s string) []string {
	var out []string
	for i, line := range strings.Split(s, "\n") {
		line = strings.TrimSpace(line)
		if i == 0 && line == "cut" {
			return nil
		}
		if u, err := url.Parse(line); err == nil && u.Scheme == "file" && filepath.IsAbs(u.Path) {
			out = append(out, filepath.Clean(u.Path))
		}
	}
	return out
}

func uris(paths []string) []string {
	var out []string
	for _, p := range paths {
		out = append(out, (&url.URL{Scheme: "file", Path: p}).String())
	}
	return out
}

// ---------- answering ----------

// event runs in the event loop: it must not wait for other events.
func (x *xClipboard) event(ev xgb.Event) {
	switch ev := ev.(type) {
	case xfixes.SelectionNotifyEvent:
		if ev.Owner != x.c.win {
			select {
			case x.kick <- struct{}{}:
			default:
			}
		}
	case xproto.SelectionNotifyEvent:
		select {
		case x.answer <- ev:
		default:
		}
	case xproto.PropertyNotifyEvent:
		if ev.Window == x.c.win && ev.State == xproto.PropertyNewValue {
			select {
			case x.piece <- struct{}{}:
			default:
			}
		} else if ev.State == xproto.PropertyDelete {
			x.sendMore(sendKey{ev.Window, ev.Atom})
		}
	case xproto.SelectionRequestEvent:
		x.give(ev)
	}
}

func (x *xClipboard) give(ev xproto.SelectionRequestEvent) {
	c := x.c
	x.mu.Lock()
	text, files := x.text, x.files
	x.mu.Unlock()
	offers := []string{"UTF8_STRING", plainUTF8, "text/plain", "TEXT", "STRING"}
	if len(files) > 0 {
		offers = []string{gnomeCopied, uriList}
	}
	prop := ev.Property
	if prop == 0 {
		prop = ev.Target // old programs
	}
	name := c.atomName(ev.Target)
	switch {
	case name == "TARGETS":
		b := make([]byte, 4*(len(offers)+1))
		xgb.Put32(b, uint32(ev.Target))
		for i, o := range offers {
			xgb.Put32(b[4*(i+1):], uint32(c.atom(o)))
		}
		xproto.ChangeProperty(c.Conn, xproto.PropModeReplace, ev.Requestor, prop, xproto.AtomAtom, 32, uint32(len(b)/4), b)
	case slices.Contains(offers, name):
		data := text
		switch name {
		case gnomeCopied:
			data = "copy\n" + strings.Join(uris(files), "\n")
		case uriList:
			data = strings.Join(uris(files), "\r\n") + "\r\n"
		}
		kind := ev.Target
		if name == "TEXT" {
			kind = c.atom("UTF8_STRING")
		}
		if len(data) <= clipChunk {
			xproto.ChangeProperty(c.Conn, xproto.PropModeReplace, ev.Requestor, prop, kind, 8, uint32(len(data)), []byte(data))
			break
		}
		// In pieces: the next one each time the last was taken.
		if len(x.sending) > 16 {
			clear(x.sending) // programs that went away halfway
		}
		x.sending[sendKey{ev.Requestor, prop}] = &sendState{kind, []byte(data)}
		xproto.ChangeWindowAttributes(c.Conn, ev.Requestor, xproto.CwEventMask, []uint32{xproto.EventMaskPropertyChange})
		size := make([]byte, 4)
		xgb.Put32(size, uint32(len(data)))
		xproto.ChangeProperty(c.Conn, xproto.PropModeReplace, ev.Requestor, prop, c.atom("INCR"), 32, 1, size)
	default:
		prop = 0
	}
	n := xproto.SelectionNotifyEvent{Time: ev.Time, Requestor: ev.Requestor, Selection: ev.Selection, Target: ev.Target, Property: prop}
	xproto.SendEvent(c.Conn, false, ev.Requestor, 0, string(n.Bytes()))
}

func (x *xClipboard) sendMore(k sendKey) {
	s := x.sending[k]
	if s == nil {
		return
	}
	n := min(len(s.data), clipChunk)
	xproto.ChangeProperty(x.c.Conn, xproto.PropModeReplace, k.win, k.prop, s.kind, 8, uint32(n), s.data[:n])
	if s.data = s.data[n:]; n == 0 {
		delete(x.sending, k) // the empty piece says it is over
	}
}
