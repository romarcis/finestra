package main

import (
	"errors"
	"fmt"
	"os"
	"runtime"
	"strings"
	"sync"
	"time"
	"unsafe"

	"github.com/ebitengine/purego"
)

// H.264 encoding with GStreamer, part of the desktop on Zorin and Ubuntu: the
// graphics card's encoders first, then x264. The libraries are opened while
// running, so Finestra still builds without a C compiler and starts without
// them.

var gst struct {
	once sync.Once
	err  error

	initCheck  func(argc, argv, gerr unsafe.Pointer) int32
	parse      func(desc string, gerr unsafe.Pointer) uintptr
	byName     func(bin uintptr, name string) uintptr
	setState   func(el uintptr, state int32) int32
	getBus     func(el uintptr) uintptr
	popError   func(bus uintptr, types uint32) uintptr
	parseError func(msg uintptr, gerr, debug unsafe.Pointer)
	unref      func(obj uintptr)
	miniUnref  func(obj uintptr)
	setArg     func(obj uintptr, name, value string)
	newBuffer  func(alloc uintptr, size uint64, params uintptr) uintptr
	fill       func(buf uintptr, at uint64, src unsafe.Pointer, size uint64) uint64
	extract    func(buf uintptr, at uint64, dst unsafe.Pointer, size uint64) uint64
	size       func(buf uintptr) uint64
	sendEvent  func(el, event uintptr) int32
	push       func(src, buf uintptr) int32
	pull       func(sink uintptr, timeout uint64) uintptr
	sampleBuf  func(sample uintptr) uintptr
	forceKey   func(running uint64, headers int32, count uint32) uintptr
}

func loadGst() error {
	gst.once.Do(func() {
		gst.err = func() (err error) {
			defer func() { // purego panics when a function is missing
				if r := recover(); r != nil {
					err = fmt.Errorf("GStreamer: %v", r)
				}
			}()
			open := func(name string) uintptr {
				h, e := purego.Dlopen(name, purego.RTLD_NOW|purego.RTLD_GLOBAL)
				if e != nil {
					panic(e)
				}
				return h
			}
			core, app, video := open("libgstreamer-1.0.so.0"), open("libgstapp-1.0.so.0"), open("libgstvideo-1.0.so.0")
			for _, f := range []struct {
				p    any
				lib  uintptr
				name string
			}{
				{&gst.initCheck, core, "gst_init_check"}, {&gst.parse, core, "gst_parse_launch"},
				{&gst.byName, core, "gst_bin_get_by_name"}, {&gst.setState, core, "gst_element_set_state"},
				{&gst.getBus, core, "gst_element_get_bus"}, {&gst.popError, core, "gst_bus_pop_filtered"},
				{&gst.parseError, core, "gst_message_parse_error"}, {&gst.unref, core, "gst_object_unref"},
				{&gst.miniUnref, core, "gst_mini_object_unref"}, {&gst.setArg, core, "gst_util_set_object_arg"},
				{&gst.newBuffer, core, "gst_buffer_new_allocate"}, {&gst.fill, core, "gst_buffer_fill"},
				{&gst.extract, core, "gst_buffer_extract"}, {&gst.size, core, "gst_buffer_get_size"},
				{&gst.sendEvent, core, "gst_element_send_event"}, {&gst.sampleBuf, core, "gst_sample_get_buffer"},
				{&gst.push, app, "gst_app_src_push_buffer"}, {&gst.pull, app, "gst_app_sink_try_pull_sample"},
				{&gst.forceKey, video, "gst_video_event_new_upstream_force_key_unit"},
			} {
				purego.RegisterLibFunc(f.p, f.lib, f.name)
			}
			var e uintptr
			if gst.initCheck(nil, nil, unsafe.Pointer(&e)) == 0 {
				return errors.New("GStreamer: " + gError(e))
			}
			return nil
		}()
	})
	return gst.err
}

// gError is the text of a GError {domain uint32, code int32, message *char}.
func gError(e uintptr) string {
	if e == 0 {
		return "errore sconosciuto"
	}
	// Memory of the C library, which Go's checks do not know about.
	at := e + 8
	return cString(**(**uintptr)(unsafe.Pointer(&at)))
}

func cString(p uintptr) string {
	var b []byte
	for ; p != 0; p++ {
		c := **(**byte)(unsafe.Pointer(&p))
		if c == 0 || len(b) > 500 {
			break
		}
		b = append(b, c)
	}
	return string(b)
}

// gstKinds are the encoders to try, best first. New Intel cards encode only
// in "low power" mode with the driver Ubuntu installs, and those of the 11th
// generation only at a fixed quality: holding a bitrate takes a firmware (HuC)
// that Linux does not load for them.
var gstKinds = []struct {
	name, desc string
	hw         bool
	qp         string // property with the quality, for encoders that hold no bitrate
}{
	{"VA", "vah264enc name=enc rate-control=cbr b-frames=0 ref-frames=1 target-usage=7 key-int-max=1024", true, ""},
	{"VA a basso consumo", "vah264lpenc name=enc rate-control=cbr b-frames=0 ref-frames=1 target-usage=7 key-int-max=1024", true, ""},
	{"VA-API a basso consumo", "vaapih264enc name=enc tune=low-power rate-control=cbr max-bframes=0 refs=1 quality-level=7 keyframe-period=1024", true, ""},
	{"VA-API", "vaapih264enc name=enc rate-control=cbr max-bframes=0 refs=1 quality-level=7 keyframe-period=1024", true, ""},
	{"VA-API a basso consumo, qualità fissa", "vaapih264enc name=enc tune=low-power rate-control=cqp max-bframes=0 refs=1 quality-level=7 keyframe-period=1024", true, "init-qp"},
	{"VA-API a qualità fissa", "vaapih264enc name=enc rate-control=cqp max-bframes=0 refs=1 quality-level=7 keyframe-period=1024", true, "init-qp"},
	{"x264", "x264enc name=enc tune=zerolatency speed-preset=ultrafast bframes=0 key-int-max=1024 byte-stream=true", false, ""},
}

// gstFrom is the first kind worth trying: those before it do not work here.
var gstFrom int // video thread only

var openEncoder = func(w, h, bps int) (videoEncoder, error) {
	if err := loadGst(); err != nil {
		return nil, err
	}
	var last error
	for i := gstFrom; i < len(gstKinds); i++ {
		if os.Getenv("FINESTRA_ENCODER") == "software" && gstKinds[i].hw {
			continue
		}
		e, err := openGst(i, w, h, bps)
		if err == nil {
			if err = e.try(w, h); err == nil {
				gstFrom = i
				return e, nil
			}
			e.Close()
		}
		logf("codifica %s non disponibile: %v", gstKinds[i].name, err)
		last = err
	}
	return nil, last
}

func encoderFailed(e videoEncoder) {
	if g, ok := e.(*gstEncoder); ok && g.kind == gstFrom && gstFrom < len(gstKinds)-1 {
		logf("il codificatore %s non funziona: passo al prossimo", e.Name())
		gstFrom++
	}
}

type gstEncoder struct {
	kind                      int
	pipe, src, sink, enc, bus uintptr
	silent                    int
	w, h, bps                 int
	hold                      holdRate
	cost                      time.Duration // of an image, on average
}

func openGst(kind, w, h, bps int) (*gstEncoder, error) {
	return openGstQP(kind, w, h, bps, bestQP)
}

func openGstQP(kind, w, h, bps, qp int) (*gstEncoder, error) {
	rate := fmt.Sprintf("bitrate=%d", bps/1000)
	if p := gstKinds[kind].qp; p != "" {
		rate = fmt.Sprintf("%s=%d", p, qp)
	}
	desc := fmt.Sprintf("appsrc name=src is-live=true do-timestamp=true format=time block=false "+
		"caps=video/x-raw,format=NV12,width=%d,height=%d,framerate=60/1,colorimetry=bt709,interlace-mode=progressive "+
		"! %s %s ! video/x-h264,stream-format=byte-stream,alignment=au,profile=constrained-baseline "+
		"! appsink name=out sync=false max-buffers=16", w, h, gstKinds[kind].desc, rate)
	e := &gstEncoder{kind: kind, w: w, h: h, bps: bps, hold: holdRate{qp: qp}}
	var gerr uintptr
	e.pipe = gst.parse(desc, unsafe.Pointer(&gerr))
	if gerr != 0 {
		err := errors.New(gError(gerr))
		if e.pipe != 0 {
			gst.unref(e.pipe)
		}
		return nil, err
	}
	e.src, e.sink, e.enc = gst.byName(e.pipe, "src"), gst.byName(e.pipe, "out"), gst.byName(e.pipe, "enc")
	e.bus = gst.getBus(e.pipe)
	if gst.setState(e.pipe, 4) == 0 { // GST_STATE_PLAYING, GST_STATE_CHANGE_FAILURE
		err := e.failure()
		if err == nil {
			err = errors.New("non parte")
		}
		e.Close()
		return nil, err
	}
	return e, nil
}

// try encodes a black image: many encoders open well and then fail.
func (e *gstEncoder) try(w, h int) error {
	img := make([]byte, w*h*3/2)
	for i := w * h; i < len(img); i++ {
		img[i] = 128
	}
	if err := e.give(img); err != nil {
		return err
	}
	for range 20 {
		if out := e.take(100 * time.Millisecond); out != nil {
			return nil
		}
		if err := e.failure(); err != nil {
			return err
		}
	}
	return errors.New("non produce immagini")
}

func (e *gstEncoder) failure() error {
	msg := gst.popError(e.bus, 1<<1) // GST_MESSAGE_ERROR
	if msg == 0 {
		return nil
	}
	defer gst.miniUnref(msg)
	var gerr, debug uintptr
	gst.parseError(msg, unsafe.Pointer(&gerr), unsafe.Pointer(&debug))
	text := strings.TrimSpace(gError(gerr))
	if debug != 0 { // the actual reason is here, after the place in the source
		text += " (" + strings.Join(strings.Fields(cString(debug)), " ") + ")"
	}
	return errors.New(text)
}

func (e *gstEncoder) give(pix []byte) error {
	buf := gst.newBuffer(0, uint64(len(pix)), 0)
	if buf == 0 {
		return errors.New("memoria esaurita")
	}
	gst.fill(buf, 0, unsafe.Pointer(&pix[0]), uint64(len(pix)))
	runtime.KeepAlive(pix)
	if r := gst.push(e.src, buf); r != 0 { // takes the buffer
		if err := e.failure(); err != nil {
			return err
		}
		return fmt.Errorf("immagine rifiutata (%d)", r)
	}
	return nil
}

func (e *gstEncoder) take(wait time.Duration) []byte {
	s := gst.pull(e.sink, uint64(wait))
	if s == 0 {
		return nil
	}
	defer gst.miniUnref(s)
	buf := gst.sampleBuf(s)
	n := gst.size(buf)
	if n == 0 {
		return nil
	}
	b := make([]byte, n)
	gst.extract(buf, 0, unsafe.Pointer(&b[0]), n)
	return b
}

func (e *gstEncoder) Encode(pix []byte, _ time.Duration, key bool) ([][]byte, error) {
	if key {
		gst.sendEvent(e.sink, gst.forceKey(^uint64(0), 1, 0)) // at once, with SPS and PPS
	}
	t := time.Now()
	if e.hold.next != 0 {
		if err := e.reopen(e.hold.next); err != nil {
			return nil, err
		}
	}
	if err := e.give(pix); err != nil {
		return nil, err
	}
	var out [][]byte
	wait := 60 * time.Millisecond
	for {
		b := e.take(wait)
		if b == nil {
			break
		}
		out, wait = append(out, b), 0
	}
	if out != nil {
		e.silent = 0
		if gstKinds[e.kind].qp != "" {
			n := 0
			for _, b := range out {
				n += len(b)
			}
			e.hold.sent(n, e.bps, t)
		}
		e.cost += (time.Since(t) - e.cost) / 16
		return out, nil
	}
	if err := e.failure(); err != nil {
		return nil, err
	}
	if e.silent++; e.silent > 20 {
		return nil, errors.New("il codificatore non produce immagini")
	}
	return nil, nil
}

// reopen changes the quality, which cannot be done while encoding: it costs a
// whole image.
func (e *gstEncoder) reopen(qp int) error {
	n, err := openGstQP(e.kind, e.w, e.h, e.bps, qp)
	if err != nil {
		return err
	}
	logf("video: qualità %d (da %d) per stare in %.1f Mbit/s", qp, e.hold.qp, float64(e.bps)/1e6)
	n.cost = e.cost
	e.Close()
	*e = *n
	return nil
}

// holdRate keeps an encoder of fixed quality within the bitrate.
type holdRate struct {
	qp, next int // in use; wanted, 0 = the same
	from     time.Time
	bytes    int
	calm     int // seconds well below the bitrate
}

// Quantizers: the lower, the finer.
const (
	bestQP  = 24
	worstQP = 44
)

// sent counts an encoded image, and once a second decides.
func (r *holdRate) sent(n, bps int, now time.Time) {
	if r.from.IsZero() {
		r.from = now // the first image, whole, does not count
		return
	}
	r.bytes += n
	d := now.Sub(r.from)
	// Not waiting for the second to end when it is already spent.
	if over := float64(r.bytes*8) / float64(bps); d < time.Second && over < 1.3 {
		return
	} else if over > 1.3*max(d.Seconds(), 1) {
		if r.qp < worstQP { // 6 steps halve the bitrate
			r.next = min(r.qp+4, worstQP)
			if over > 2.6 {
				r.next = min(r.qp+8, worstQP)
			}
		}
		r.calm = 0
	} else if over < 0.4*d.Seconds() {
		if r.calm++; r.calm >= 8 && r.qp > bestQP {
			r.next, r.calm = max(r.qp-4, bestQP), 0
		}
	} else {
		r.calm = 0
	}
	r.from, r.bytes = now, 0
}

func (e *gstEncoder) SetBitrate(bps int) {
	e.bps = bps
	if gstKinds[e.kind].qp == "" {
		gst.setArg(e.enc, "bitrate", fmt.Sprint(bps/1000))
	}
}

func (e *gstEncoder) Name() string { return gstKinds[e.kind].name }

// Fast tells that 60 images a second leave the processor room for the rest.
func (e *gstEncoder) Fast() bool { return e.cost > 0 && e.cost < 8*time.Millisecond }

func (e *gstEncoder) Hardware() bool { return gstKinds[e.kind].hw }

func (e *gstEncoder) Close() {
	gst.setState(e.pipe, 1) // GST_STATE_NULL
	for _, o := range []uintptr{e.src, e.sink, e.enc, e.bus, e.pipe} {
		if o != 0 {
			gst.unref(o)
		}
	}
}

func videoThread() func() { return func() {} }
