package main

import (
	"errors"
	"fmt"
	"os"
	"sync/atomic"
	"syscall"
	"time"
	"unsafe"
)

// H.264 encoding with Media Foundation: the graphics card's encoder first,
// the one built into Windows if there is none or it does not work.

var (
	ole32                 = syscall.NewLazyDLL("ole32.dll")
	mfplat                = syscall.NewLazyDLL("mfplat.dll")
	winmm                 = syscall.NewLazyDLL("winmm.dll")
	pCoInitializeEx       = ole32.NewProc("CoInitializeEx")
	pCoUninitialize       = ole32.NewProc("CoUninitialize")
	pCoTaskMemFree        = ole32.NewProc("CoTaskMemFree")
	pMFStartup            = mfplat.NewProc("MFStartup")
	pMFShutdown           = mfplat.NewProc("MFShutdown")
	pMFCreateMediaType    = mfplat.NewProc("MFCreateMediaType")
	pMFCreateSample       = mfplat.NewProc("MFCreateSample")
	pMFCreateMemoryBuffer = mfplat.NewProc("MFCreateMemoryBuffer")
	pMFTEnumEx            = mfplat.NewProc("MFTEnumEx")
	pTimeBeginPeriod      = winmm.NewProc("timeBeginPeriod")
	pTimeEndPeriod        = winmm.NewProc("timeEndPeriod")

	mfMajorType    = guid{0x48eba18e, 0xf8c9, 0x4687, [8]byte{0xbf, 0x11, 0x0a, 0x74, 0xc9, 0xf9, 0x6a, 0x8f}}
	mfSubtype      = guid{0xf7e34c9a, 0x42e8, 0x4714, [8]byte{0xb7, 0x4b, 0xcb, 0x29, 0xd7, 0x2c, 0x35, 0xe5}}
	mfAvgBitrate   = guid{0x20332624, 0xfb0d, 0x4d9e, [8]byte{0xbd, 0x0d, 0xcb, 0xf6, 0x78, 0x6c, 0x10, 0x2e}}
	mfFrameRate    = guid{0xc459a2e8, 0x3d2c, 0x4e44, [8]byte{0xb1, 0x32, 0xfe, 0xe5, 0x15, 0x6c, 0x7b, 0xb0}}
	mfFrameSize    = guid{0x1652c33d, 0xd6b2, 0x4012, [8]byte{0xb8, 0x34, 0x72, 0x03, 0x08, 0x49, 0xa3, 0x7d}}
	mfPixelAspect  = guid{0xc6376a1e, 0x8d0a, 0x4027, [8]byte{0xbe, 0x45, 0x6d, 0x9a, 0x0a, 0xd3, 0x9b, 0xb6}}
	mfInterlace    = guid{0xe2724bb8, 0xe676, 0x4806, [8]byte{0xb4, 0xb2, 0xa8, 0xd6, 0xef, 0xb4, 0x4c, 0xcd}}
	mfProfile      = guid{0xad76a80b, 0x2d5c, 0x4e0b, [8]byte{0xb3, 0x75, 0x64, 0xe5, 0x20, 0x13, 0x70, 0x36}}
	mfYUVMatrix    = guid{0x3e23d450, 0x2c75, 0x4d25, [8]byte{0xa0, 0x0e, 0xb9, 0x16, 0x70, 0xd1, 0x23, 0x27}}
	mfRange        = guid{0xc21b8ee5, 0xb956, 0x4071, [8]byte{0x8d, 0xaf, 0x32, 0x5e, 0xdf, 0x5c, 0xab, 0x11}}
	mfPrimaries    = guid{0xdbfbe4d7, 0x0740, 0x4ee0, [8]byte{0x81, 0x92, 0x85, 0x0a, 0xb0, 0xe2, 0x19, 0x35}}
	mfTransfer     = guid{0x5fb0fce9, 0xbe5c, 0x4935, [8]byte{0xa8, 0x11, 0xec, 0x83, 0x8f, 0x8e, 0xed, 0x93}}
	mfVideo        = guid{0x73646976, 0, 0x10, [8]byte{0x80, 0, 0, 0xaa, 0, 0x38, 0x9b, 0x71}}
	mfH264         = guid{0x34363248, 0, 0x10, [8]byte{0x80, 0, 0, 0xaa, 0, 0x38, 0x9b, 0x71}}
	mfNV12         = guid{0x3231564e, 0, 0x10, [8]byte{0x80, 0, 0, 0xaa, 0, 0x38, 0x9b, 0x71}}
	mftEncoders    = guid{0xf79eac7d, 0xe545, 0x4387, [8]byte{0xbd, 0xee, 0xd6, 0x47, 0xd7, 0xbd, 0xe4, 0x2a}}
	mftAsyncUnlock = guid{0xe5666d6b, 0x3422, 0x4eb6, [8]byte{0xa4, 0x21, 0xda, 0x7d, 0xb1, 0xf8, 0xe2, 0x07}}
	mftName        = guid{0x314ffbae, 0x5b41, 0x4c95, [8]byte{0x9c, 0x19, 0x4e, 0x7d, 0x58, 0x6f, 0xac, 0xe3}}
	mfLowLatency   = guid{0x9c27891a, 0xed7a, 0x40e1, [8]byte{0x88, 0xe8, 0xb2, 0x27, 0x27, 0xa0, 0x24, 0xee}}

	iidTransform  = guid{0xbf94c121, 0x5b05, 0x4e6f, [8]byte{0x80, 0x00, 0xba, 0x59, 0x89, 0x61, 0x41, 0x4d}}
	iidEvents     = guid{0x2cd0bd52, 0xbcd5, 0x4b89, [8]byte{0xb6, 0x2c, 0xea, 0xdc, 0x0c, 0x03, 0x1e, 0x7d}}
	iidCodecAPI   = guid{0x901db4c7, 0x31ce, 0x41a2, [8]byte{0x85, 0xdc, 0x8f, 0xa0, 0xbf, 0x41, 0xb8, 0xda}}
	apiRateMode   = guid{0x1c0608e9, 0x370c, 0x4710, [8]byte{0x8a, 0x58, 0xcb, 0x61, 0x81, 0xc4, 0x24, 0x23}}
	apiBitrate    = guid{0xf7222374, 0x2144, 0x4815, [8]byte{0xb5, 0x50, 0xa3, 0x7f, 0x8e, 0x12, 0xee, 0x52}}
	apiGOP        = guid{0x95f31b26, 0x95a4, 0x41aa, [8]byte{0x93, 0x03, 0x24, 0x6a, 0x7f, 0xc6, 0xee, 0xf1}}
	apiKeyFrame   = guid{0x398c1b98, 0x8353, 0x475a, [8]byte{0x9e, 0xf2, 0x8f, 0x26, 0x5d, 0x26, 0x03, 0x45}}
	apiBPictures  = guid{0x8d390aac, 0xdc5c, 0x4200, [8]byte{0xb5, 0x7f, 0x81, 0x4d, 0x04, 0xba, 0xba, 0xb2}}
	apiLowLatency = mfLowLatency
)

const (
	mftSync         = 0x01
	mftHardware     = 0x04
	mftSort         = 0x40
	needMoreInput   = hresult(0xC00D6D72)
	streamChange    = hresult(0xC00D6D61)
	noEvents        = hresult(0xC00D3E80)
	eventNeedInput  = 601
	eventHaveOutput = 602
)

// videoThread prepares the calling thread for capture and encoding.
func videoThread() func() {
	pCoInitializeEx.Call(0, 0)
	r, _, _ := pMFStartup.Call(0x00020070, 0)
	if err := hresult(r).err("MFStartup"); err != nil {
		logf("%v", err) // opening the encoder will fail and say so
	}
	pTimeBeginPeriod.Call(1)
	return func() {
		pTimeEndPeriod.Call(1)
		pMFShutdown.Call()
		pCoUninitialize.Call()
	}
}

// hardwareBad: the graphics card's encoder failed, do not try it again.
var hardwareBad atomic.Bool

func encoderFailed(e videoEncoder) {
	if e.Hardware() {
		logf("il codificatore %s non funziona: passo a quello di Windows", e.Name())
		hardwareBad.Store(true)
	}
}

var openEncoder = func(w, h, bps int) (videoEncoder, error) {
	if !hardwareBad.Load() && os.Getenv("FINESTRA_ENCODER") != "software" {
		e, err := openMFT(mftHardware|mftSort, w, h, bps)
		if err == nil {
			return e, nil
		}
		logf("codifica con la scheda grafica non disponibile: %v", err)
	}
	return openMFT(mftSync|mftSort, w, h, bps)
}

type mftEncoder struct {
	mft, events, api *comObj
	name             string
	hw, async        bool
	ownSamples       bool // the encoder allocates its output
	outSize          uint32
	wantInput        int
	silent           int // frames given since the last output
}

func (e *mftEncoder) Name() string   { return e.name }
func (e *mftEncoder) Hardware() bool { return e.hw }

func (e *mftEncoder) Close() {
	if e.mft != nil {
		e.mft.call(23, 0x10000001, 0) // end streaming
	}
	e.api.release()
	e.events.release()
	e.mft.release()
	*e = mftEncoder{name: e.name, hw: e.hw}
}

// openMFT opens the first encoder of the kind asked for that takes the
// format.
func openMFT(flags uintptr, w, h, bps int) (videoEncoder, error) {
	out := [2]guid{mfVideo, mfH264}
	var list **comObj
	var count uint32
	r, _, _ := pMFTEnumEx.Call(uintptr(unsafe.Pointer(&mftEncoders)), flags, 0, uintptr(unsafe.Pointer(&out)),
		uintptr(unsafe.Pointer(&list)), uintptr(unsafe.Pointer(&count)))
	if err := hresult(r).err("MFTEnumEx"); err != nil {
		return nil, err
	}
	if list == nil || count == 0 {
		return nil, errors.New("nessun codificatore H.264")
	}
	acts := unsafe.Slice(list, count)
	defer func() {
		for _, a := range acts {
			a.release()
		}
		pCoTaskMemFree.Call(uintptr(unsafe.Pointer(list)))
	}()
	var last error
	for _, a := range acts {
		e := &mftEncoder{hw: flags&mftHardware != 0, name: a.getString(&mftName)}
		if err := e.open(a, w, h, bps); err != nil {
			last = fmt.Errorf("%s: %w", e.name, err)
			e.Close()
			continue
		}
		return e, nil
	}
	return nil, last
}

func (e *mftEncoder) open(act *comObj, w, h, bps int) error {
	if err := act.call(33, uintptr(unsafe.Pointer(&iidTransform)), uintptr(unsafe.Pointer(&e.mft))).err("attivazione"); err != nil {
		return err
	}
	var attrs *comObj
	if !e.mft.call(8, uintptr(unsafe.Pointer(&attrs))).failed() && attrs != nil {
		if e.hw { // hardware encoders are asynchronous
			attrs.setU32(&mftAsyncUnlock, 1)
		}
		attrs.setU32(&mfLowLatency, 1)
		attrs.release()
	}
	if e.hw {
		ev, hr := e.mft.query(&iidEvents)
		if !hr.failed() {
			e.events, e.async = ev, true
		}
	}
	fps := uint32(30)
	if e.hw {
		fps = 60
	}
	if api, hr := e.mft.query(&iidCodecAPI); !hr.failed() {
		e.api = api
		// Not every encoder takes every option: what it refuses keeps its
		// default.
		e.set(&apiRateMode, 0) // constant bitrate
		e.set(&apiBitrate, uint32(bps))
		e.set(&apiGOP, fps*60) // whole images only when asked
		e.set(&apiBPictures, 0)
		e.setBool(&apiLowLatency, true)
	}
	mediaType := func(subtype *guid) (*comObj, error) {
		var t *comObj
		r, _, _ := pMFCreateMediaType.Call(uintptr(unsafe.Pointer(&t)))
		if err := hresult(r).err("MFCreateMediaType"); err != nil {
			return nil, err
		}
		t.setGUID(&mfMajorType, &mfVideo)
		t.setGUID(&mfSubtype, subtype)
		t.setU64(&mfFrameSize, uint32(w), uint32(h))
		t.setU64(&mfFrameRate, fps, 1)
		t.setU64(&mfPixelAspect, 1, 1)
		t.setU32(&mfInterlace, 2) // progressive
		t.setU32(&mfYUVMatrix, 1) // BT.709, 16-235
		t.setU32(&mfPrimaries, 2)
		t.setU32(&mfTransfer, 5)
		t.setU32(&mfRange, 2)
		return t, nil
	}
	out, err := mediaType(&mfH264)
	if err != nil {
		return err
	}
	defer out.release()
	out.setU32(&mfAvgBitrate, uint32(bps))
	out.setU32(&mfProfile, 66) // baseline
	if err := e.mft.call(16, 0, uintptr(unsafe.Pointer(out)), 0).err("formato H.264"); err != nil {
		return err
	}
	in, err := mediaType(&mfNV12)
	if err != nil {
		return err
	}
	defer in.release()
	if err := e.mft.call(15, 0, uintptr(unsafe.Pointer(in)), 0).err("formato NV12"); err != nil {
		return err
	}
	var info struct{ flags, size, align uint32 }
	if err := e.mft.call(7, 0, uintptr(unsafe.Pointer(&info))).err("GetOutputStreamInfo"); err != nil {
		return err
	}
	e.ownSamples = info.flags&0x300 != 0
	e.outSize = max(info.size, uint32(w*h*3/2))
	e.mft.call(23, 0x10000000, 0) // begin streaming
	return e.mft.call(23, 0x10000003, 0).err("avvio")
}

// variant is VARIANT on 64-bit Windows.
type variant struct {
	vt  uint16
	_   [3]uint16
	val uint64
	_   uint64
}

func (e *mftEncoder) set(key *guid, v uint32) {
	if e.api != nil {
		x := variant{vt: 19, val: uint64(v)}
		e.api.call(9, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&x)))
	}
}

func (e *mftEncoder) setBool(key *guid, on bool) {
	x := variant{vt: 11}
	if on {
		x.val = 0xFFFF
	}
	e.api.call(9, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&x)))
}

func (e *mftEncoder) SetBitrate(bps int) { e.set(&apiBitrate, uint32(bps)) }

// newSample makes a sample with a buffer of size bytes.
func newSample(size uint32) (sample, buf *comObj, err error) {
	r, _, _ := pMFCreateMemoryBuffer.Call(uintptr(size), uintptr(unsafe.Pointer(&buf)))
	if err := hresult(r).err("MFCreateMemoryBuffer"); err != nil {
		return nil, nil, err
	}
	r, _, _ = pMFCreateSample.Call(uintptr(unsafe.Pointer(&sample)))
	if err := hresult(r).err("MFCreateSample"); err != nil {
		buf.release()
		return nil, nil, err
	}
	sample.call(42, uintptr(unsafe.Pointer(buf)))
	return sample, buf, nil
}

func (e *mftEncoder) Encode(pix []byte, at time.Duration, key bool) ([][]byte, error) {
	sample, buf, err := newSample(uint32(len(pix)))
	if err != nil {
		return nil, err
	}
	defer sample.release()
	defer buf.release()
	var p unsafe.Pointer
	if err := buf.call(3, uintptr(unsafe.Pointer(&p)), 0, 0).err("Lock"); err != nil {
		return nil, err
	}
	copy(unsafe.Slice((*byte)(p), len(pix)), pix)
	buf.call(4)
	buf.call(6, uintptr(len(pix)))
	sample.call(36, uintptr(at.Nanoseconds()/100))
	sample.call(38, uintptr(10_000_000/60))
	if key {
		e.set(&apiKeyFrame, 1)
	}
	var out [][]byte
	if e.async {
		out, err = e.encodeAsync(sample)
	} else {
		if err := e.mft.call(24, 0, uintptr(unsafe.Pointer(sample)), 0).err("ProcessInput"); err != nil {
			return nil, err
		}
		for {
			au, more, err := e.output()
			if err != nil {
				return out, err
			}
			if !more {
				break
			}
			out = append(out, au)
		}
	}
	if len(out) > 0 {
		e.silent = 0
	} else if e.silent++; err == nil && e.silent > 20 {
		err = errors.New("il codificatore non produce immagini")
	}
	return out, err
}

// encodeAsync gives a frame to a hardware encoder and waits a little for the
// result; if it is late it comes back with the next frame.
func (e *mftEncoder) encodeAsync(sample *comObj) (out [][]byte, err error) {
	given := false
	for end := time.Now().Add(500 * time.Millisecond); ; {
		var ev *comObj
		hr := e.events.call(3, 1, uintptr(unsafe.Pointer(&ev))) // do not wait
		if hr == noEvents {
			if !given && e.wantInput > 0 {
				if err := e.mft.call(24, 0, uintptr(unsafe.Pointer(sample)), 0).err("ProcessInput"); err != nil {
					return out, err
				}
				e.wantInput--
				given = true
				end = time.Now().Add(40 * time.Millisecond)
				continue
			}
			if given && len(out) > 0 {
				return out, nil
			}
			if time.Now().After(end) {
				if !given {
					return out, errors.New("il codificatore non accetta immagini")
				}
				return out, nil
			}
			time.Sleep(500 * time.Microsecond)
			continue
		}
		if err := hr.err("GetEvent"); err != nil {
			return out, err
		}
		var kind uint32
		ev.call(33, uintptr(unsafe.Pointer(&kind)))
		ev.release()
		switch kind {
		case eventNeedInput:
			e.wantInput++
		case eventHaveOutput:
			au, ok, err := e.output()
			if err != nil {
				return out, err
			}
			if ok {
				out = append(out, au)
			}
		}
	}
}

// output takes one encoded frame; ok is false when there is none.
func (e *mftEncoder) output() (au []byte, ok bool, err error) {
	for range 3 {
		var data struct {
			stream uint32
			sample *comObj
			status uint32
			events *comObj
		}
		if !e.ownSamples {
			s, b, err := newSample(e.outSize)
			if err != nil {
				return nil, false, err
			}
			b.release() // the sample holds it
			data.sample = s
		}
		var status uint32
		hr := e.mft.call(25, 0, 1, uintptr(unsafe.Pointer(&data)), uintptr(unsafe.Pointer(&status)))
		data.events.release()
		if hr == streamChange {
			data.sample.release()
			var t *comObj
			if err := e.mft.call(14, 0, 0, uintptr(unsafe.Pointer(&t))).err("GetOutputAvailableType"); err != nil {
				return nil, false, err
			}
			err := e.mft.call(16, 0, uintptr(unsafe.Pointer(t)), 0).err("cambio di formato")
			t.release()
			if err != nil {
				return nil, false, err
			}
			if e.async {
				// The image is announced again; asking before that is an
				// error (E_UNEXPECTED, seen with Intel Quick Sync).
				return nil, false, nil
			}
			continue
		}
		if hr == needMoreInput {
			data.sample.release()
			return nil, false, nil
		}
		if err := hr.err("ProcessOutput"); err != nil {
			data.sample.release()
			return nil, false, err
		}
		au, err := sampleBytes(data.sample)
		data.sample.release()
		return au, err == nil && len(au) > 0, err
	}
	return nil, false, errors.New("il codificatore cambia formato di continuo")
}

func sampleBytes(s *comObj) ([]byte, error) {
	if s == nil {
		return nil, errors.New("campione vuoto")
	}
	var buf *comObj
	if err := s.call(41, uintptr(unsafe.Pointer(&buf))).err("ConvertToContiguousBuffer"); err != nil {
		return nil, err
	}
	defer buf.release()
	var p unsafe.Pointer
	var n uint32
	if err := buf.call(3, uintptr(unsafe.Pointer(&p)), 0, uintptr(unsafe.Pointer(&n))).err("Lock"); err != nil {
		return nil, err
	}
	b := append([]byte{}, unsafe.Slice((*byte)(p), n)...)
	buf.call(4)
	return b, nil
}
