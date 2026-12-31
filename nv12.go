package main

import (
	"runtime"
	"sync"
	"unsafe"
)

// nv12 is an image in the format video encoders take: a plane of brightness,
// then one of color at half the resolution. Colors are BT.709, limited range.
type nv12 struct {
	w, h int
	pix  []byte
}

// maxPixels is the largest image encoded as it is; bigger screens (4K) are
// halved.
const maxPixels = 2560 * 1600

// from converts a BGRA image, spreading the rows over the processors.
func (n *nv12) from(src []byte, stride, w, h int) {
	step := 1
	if w*h > maxPixels {
		step = 2
	}
	n.w, n.h = w/step&^1, h/step&^1
	if size := n.w * n.h * 3 / 2; len(n.pix) != size {
		n.pix = make([]byte, size)
	}
	workers := min(max(runtime.NumCPU()/2, 1), 6)
	var wg sync.WaitGroup
	for i := range workers {
		from, to := n.h/2*i/workers*2, n.h/2*(i+1)/workers*2
		wg.Add(1)
		go func() {
			defer wg.Done()
			if step == 2 {
				n.halfRows(src, stride, from, to)
			} else {
				n.rows(src, stride, from, to)
			}
		}()
	}
	wg.Wait()
}

func luma(r, g, b uint32) byte { return byte((47*r+157*g+16*b+128)>>8 + 16) }

func chroma(r, g, b int32) (byte, byte) {
	return byte((-26*r-86*g+112*b+128)>>8 + 128), byte((112*r-102*g-10*b+128)>>8 + 128)
}

func (n *nv12) rows(src []byte, stride, from, to int) {
	for y := from; y < to; y += 2 {
		a := unsafe.Slice((*uint32)(unsafe.Pointer(&src[y*stride])), n.w)
		b := unsafe.Slice((*uint32)(unsafe.Pointer(&src[(y+1)*stride])), n.w)
		ya, yb := n.pix[y*n.w:][:n.w], n.pix[(y+1)*n.w:][:n.w]
		uv := n.pix[n.w*n.h+y/2*n.w:][:n.w]
		for x := 0; x+1 < n.w; x += 2 {
			p, q, s, t := a[x], a[x+1], b[x], b[x+1]
			ya[x] = luma(p>>16&255, p>>8&255, p&255)
			ya[x+1] = luma(q>>16&255, q>>8&255, q&255)
			yb[x] = luma(s>>16&255, s>>8&255, s&255)
			yb[x+1] = luma(t>>16&255, t>>8&255, t&255)
			// Blue and red summed together, two bytes apart.
			rb := p&0xff00ff + q&0xff00ff + s&0xff00ff + t&0xff00ff
			g := p>>8&255 + q>>8&255 + s>>8&255 + t>>8&255
			uv[x], uv[x+1] = chroma(int32(rb>>18&255), int32(g>>2), int32(rb>>2&255))
		}
	}
}

// halfRows makes each pixel from the average of four.
func (n *nv12) halfRows(src []byte, stride, from, to int) {
	avg := func(x, y int) (r, g, b uint32) {
		o := 2*y*stride + 8*x
		p, q := *(*[2]uint32)(unsafe.Pointer(&src[o])), *(*[2]uint32)(unsafe.Pointer(&src[o+stride]))
		rb := p[0]&0xff00ff + p[1]&0xff00ff + q[0]&0xff00ff + q[1]&0xff00ff
		g = p[0]>>8&255 + p[1]>>8&255 + q[0]>>8&255 + q[1]>>8&255
		return rb >> 18 & 255, g >> 2, rb >> 2 & 255
	}
	for y := from; y < to; y += 2 {
		uv := n.pix[n.w*n.h+y/2*n.w:][:n.w]
		for x := 0; x < n.w; x += 2 {
			var r, g, b uint32
			for i := range 4 {
				px, py := x+i&1, y+i>>1
				r1, g1, b1 := avg(px, py)
				n.pix[py*n.w+px] = luma(r1, g1, b1)
				r, g, b = r+r1, g+g1, b+b1
			}
			uv[x], uv[x+1] = chroma(int32(r>>2), int32(g>>2), int32(b>>2))
		}
	}
}
