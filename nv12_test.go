package main

import "testing"

func solid(w, h int, b, g, r byte) []byte {
	p := make([]byte, w*h*4)
	for i := 0; i < len(p); i += 4 {
		p[i], p[i+1], p[i+2], p[i+3] = b, g, r, 255
	}
	return p
}

func TestColors(t *testing.T) {
	for _, c := range []struct{ r, g, b, y, u, v byte }{
		{0, 0, 0, 16, 128, 128}, {255, 255, 255, 235, 128, 128},
		{255, 0, 0, 63, 102, 240}, {0, 255, 0, 173, 42, 26}, {0, 0, 255, 32, 240, 118},
	} {
		for _, size := range [][2]int{{1366, 767}, {3840, 2160}} { // as it is, and halved
			var n nv12
			w, h := size[0], size[1]
			n.from(solid(w, h, c.b, c.g, c.r), w*4, w, h)
			near := func(a, b byte) bool { return a-b <= 2 || b-a <= 2 }
			if last := len(n.pix) - 1; !near(n.pix[n.w*n.h-1], c.y) || !near(n.pix[last-1], c.u) || !near(n.pix[last], c.v) {
				t.Errorf("%v %dx%d: y %d u %d v %d", c, n.w, n.h, n.pix[n.w*n.h-1], n.pix[last-1], n.pix[last])
			}
		}
	}
}

func BenchmarkNV12(b *testing.B) {
	src := solid(1920, 1080, 10, 200, 30)
	var n nv12
	for b.Loop() {
		n.from(src, 1920*4, 1920, 1080)
	}
}
