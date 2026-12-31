package main

import (
	"fmt"
	"syscall"
	"unsafe"
)

// Just enough COM to use the Windows screen capture and video encoders
// without a C compiler. Methods are called by their place in the interface's
// table, as in the Windows SDK headers.

type guid struct {
	a    uint32
	b, c uint16
	d    [8]byte
}

type comObj struct{ vtbl *[64]uintptr }

type hresult uint32

func (h hresult) Error() string { return fmt.Sprintf("errore Windows %#08x", uint32(h)) }
func (h hresult) failed() bool  { return int32(h) < 0 }

// err is nil unless the call failed.
func (h hresult) err(what string) error {
	if h.failed() {
		return fmt.Errorf("%s: %w", what, h)
	}
	return nil
}

// call runs method i. Pointers converted in the arguments stay valid for the
// call thanks to the directive.
//
//go:uintptrescapes
func (o *comObj) call(i int, args ...uintptr) hresult {
	r, _, _ := syscall.SyscallN(o.vtbl[i], append([]uintptr{uintptr(unsafe.Pointer(o))}, args...)...)
	return hresult(r)
}

func (o *comObj) release() {
	if o != nil {
		o.call(2)
	}
}

func (o *comObj) query(id *guid) (*comObj, hresult) {
	var out *comObj
	hr := o.call(0, uintptr(unsafe.Pointer(id)), uintptr(unsafe.Pointer(&out)))
	return out, hr
}

// IMFAttributes, also the start of media types, samples and activation
// objects.
func (o *comObj) setU32(key *guid, v uint32) hresult {
	return o.call(21, uintptr(unsafe.Pointer(key)), uintptr(v))
}

func (o *comObj) setU64(key *guid, hi, lo uint32) hresult {
	return o.call(22, uintptr(unsafe.Pointer(key)), uintptr(uint64(hi)<<32|uint64(lo)))
}

func (o *comObj) setGUID(key, v *guid) hresult {
	return o.call(24, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(v)))
}

func (o *comObj) getString(key *guid) string {
	var buf [256]uint16
	if o.call(12, uintptr(unsafe.Pointer(key)), uintptr(unsafe.Pointer(&buf[0])), uintptr(len(buf)), 0).failed() {
		return ""
	}
	return syscall.UTF16ToString(buf[:])
}
