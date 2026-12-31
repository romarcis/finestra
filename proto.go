package main

import (
	"encoding/binary"
	"errors"
)

// Messages exchanged inside the encrypted channel. The first byte is the type.
// The main computer (whose mouse, keyboard and monitor are used) listens; the
// computers it controls dial it.
const (
	msgHello     = 1 // client: w, h int32, name, os, version string
	msgWelcome   = 2 // main: name string, pairing key (empty unless pairing), os, version string
	msgMouse     = 3 // x, y u16: position on the screen, 0..65535
	msgButton    = 4 // button u8, down u8
	msgWheel     = 5 // axis u8 (0 vertical, 1 horizontal), delta int16 (120 = one notch)
	msgKey       = 6 // code u16 (Linux evdev code), state u8 (0 up, 1 down, 2 repeat)
	msgEnter     = 7 // x, y u16, like msgMouse: control starts, and so does the video
	msgLeave     = 8
	msgPing      = 9
	msgClipboard = 10 // requested offer id u32, text u32 length + UTF-8 bytes (0 length: unavailable)
	msgBye       = 11 // the sender is closing Finestra
	msgBlocked   = 12 // client: Windows refuses the replayed input; reason string (empty: it takes it again)

	// Copied files, both directions, in this order: start, then for each
	// file or folder an entry followed by its data, then end.
	msgFileStart = 13
	msgFileEntry = 14 // dir u8, path string (relative, with /)
	msgFileData  = 15 // raw bytes of the current file
	msgFileEnd   = 16 // count u16, names string: what goes on the clipboard (none: they cannot be sent)

	msgTakeover = 17 // client: someone uses this computer's own mouse or keyboard
	msgForget   = 20 // the pairing is over

	// Copies are not sent at once: the computer where they were made offers
	// them, and sends them only when they are needed.
	msgFileOffer = 22 // id u32 (0: the offer is withdrawn)
	msgFileWant  = 23 // id u32: send the files of this offer
	msgTextOffer = 24 // id u32 (0: withdraw); no text is sent yet
	msgTextWant  = 25 // id u32: send the text of this offer

	// Video: WebRTC between the client and the viewer page of the main
	// computer. Only its setup goes through here.
	msgVideoWant   = 30 // main: the viewer is ready, send an offer
	msgVideoOffer  = 31 // client: generation u32, then the SDP
	msgVideoAnswer = 32 // main: generation u32, then the SDP
	msgScreen      = 33 // client: its screen changed size: w, h int32
	msgCursor      = 34 // client: shape of the pointer, a CSS cursor name
	msgVideoStats  = 35 // client: how the video is doing, JSON
)

// Mouse buttons.
const (
	btnLeft    = 1
	btnRight   = 2
	btnMiddle  = 3
	btnBack    = 4
	btnForward = 5
)

type wbuf []byte

func (b wbuf) u8(v uint8) wbuf   { return append(b, v) }
func (b wbuf) u16(v uint16) wbuf { return binary.BigEndian.AppendUint16(b, v) }
func (b wbuf) i32(v int32) wbuf  { return binary.BigEndian.AppendUint32(b, uint32(v)) }
func (b wbuf) u32(v uint32) wbuf { return binary.BigEndian.AppendUint32(b, v) }
func (b wbuf) raw(s string) wbuf { return append(b, s...) }
func (b wbuf) str(s string) wbuf {
	if len(s) > 1000 {
		s = s[:1000]
	}
	return append(b.u16(uint16(len(s))), s...)
}
func (b wbuf) bytes(p []byte) wbuf { return append(b.u16(uint16(len(p))), p...) }

var errShort = errors.New("messaggio troncato")

type rbuf struct {
	b   []byte
	err error
}

func (r *rbuf) take(n int) []byte {
	if r.err != nil || len(r.b) < n {
		r.err = errShort
		return make([]byte, n)
	}
	p := r.b[:n]
	r.b = r.b[n:]
	return p
}
func (r *rbuf) u8() uint8     { return r.take(1)[0] }
func (r *rbuf) u16() uint16   { return binary.BigEndian.Uint16(r.take(2)) }
func (r *rbuf) i32() int32    { return int32(binary.BigEndian.Uint32(r.take(4))) }
func (r *rbuf) u32() uint32   { return binary.BigEndian.Uint32(r.take(4)) }
func (r *rbuf) str() string   { return string(r.take(int(r.u16()))) }
func (r *rbuf) bytes() []byte { return append([]byte{}, r.take(int(r.u16()))...) }

func encHello(w, h int, name, os string) []byte {
	return wbuf{msgHello}.i32(int32(w)).i32(int32(h)).str(name).str(os).str(version)
}
func encWelcome(name string, key []byte, os string) []byte {
	return wbuf{msgWelcome}.str(name).bytes(key).str(os).str(version)
}
func encPos(kind byte, x, y uint16) []byte { return wbuf{kind}.u16(x).u16(y) }
func encButton(b uint8, down bool) []byte  { return wbuf{msgButton}.u8(b).u8(b2u8(down)) }
func encWheel(axis uint8, delta int) []byte {
	return wbuf{msgWheel}.u8(axis).u16(uint16(int16(delta)))
}
func encKey(code uint16, state uint8) []byte { return wbuf{msgKey}.u16(code).u8(state) }
