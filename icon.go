package main

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
)

// iconPNG draws the icon: a window with four panes on a rounded square.
func iconPNG(size int, paused bool) []byte {
	const over = 4 // samples per pixel side
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	inside := func(x, y, x0, y0, x1, y1, r float64) bool {
		dx := math.Max(math.Max(x0+r-x, x-(x1-r)), 0)
		dy := math.Max(math.Max(y0+r-y, y-(y1-r)), 0)
		return x >= x0 && x <= x1 && y >= y0 && y <= y1 && dx*dx+dy*dy <= r*r
	}
	for py := range size {
		for px := range size {
			var r, g, b, a float64
			for i := range over * over {
				x := (float64(px) + (float64(i%over)+.5)/over) / float64(size)
				y := (float64(py) + (float64(i/over)+.5)/over) / float64(size)
				if !inside(x, y, .03, .03, .97, .97, .22) {
					continue
				}
				a++
				pane := inside(x, y, .22, .22, .78, .78, .07) &&
					!(math.Abs(x-.5) < .035 || math.Abs(y-.5) < .035)
				switch {
				case pane:
					r, g, b = r+255, g+255, b+255
				case paused:
					r, g, b = r+150, g+150, b+150
				default: // teal to blue
					t := (x + y) / 2
					r, g, b = r+13+t*20, g+148-t*50, b+136+t*100
				}
			}
			if a > 0 {
				img.SetNRGBA(px, py, color.NRGBA{uint8(r / a), uint8(g / a), uint8(b / a), uint8(a * 255 / (over * over))})
			}
		}
	}
	var out bytes.Buffer
	png.Encode(&out, img)
	return out.Bytes()
}

// trayTip tells what Finestra is doing, next to its icon by the clock.
func trayTip(s status) string {
	online := 0
	target := ""
	for _, p := range s.Peers {
		if p.Online {
			online++
		}
		if p.ID == s.Target {
			target = p.Name
		}
	}
	switch s.State {
	case "controlling":
		return "Finestra · Stai usando " + target
	case "controlled":
		return "Finestra · Questo PC è controllato"
	case "paused":
		return "Finestra · In pausa"
	case "error":
		return "Finestra · " + s.Error
	}
	if online > 0 {
		return "Finestra · PC collegati: " + itoa(online)
	}
	return "Finestra"
}
