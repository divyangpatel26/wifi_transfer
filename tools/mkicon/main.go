// mkicon draws the app icon (two arrows on a rounded tile) and writes the
// PNG and multi-size ICO files used by the exe, installer and web page.
//
//	go run ./tools/mkicon
package main

import (
	"bytes"
	"encoding/binary"
	"fmt"
	"image"
	"image/color"
	"image/png"
	"math"
	"os"
)

func inRoundRect(x, y, x0, y0, x1, y1, r float64) bool {
	if x < x0 || x > x1 || y < y0 || y > y1 {
		return false
	}
	cx := math.Max(x0+r, math.Min(x, x1-r))
	cy := math.Max(y0+r, math.Min(y, y1-r))
	return (x-cx)*(x-cx)+(y-cy)*(y-cy) <= r*r
}

func inTri(px, py, ax, ay, bx, by, cx, cy float64) bool {
	s := func(x1, y1, x2, y2, x3, y3 float64) float64 { return (x1-x3)*(y2-y3) - (x2-x3)*(y1-y3) }
	d1, d2, d3 := s(px, py, ax, ay, bx, by), s(px, py, bx, by, cx, cy), s(px, py, cx, cy, ax, ay)
	neg := d1 < 0 || d2 < 0 || d3 < 0
	pos := d1 > 0 || d2 > 0 || d3 > 0
	return !(neg && pos)
}

// arrow in unit coordinates (0..1); up=true points up.
func inArrow(x, y, cx float64, up bool) bool {
	if !up {
		y = 1 - y
	}
	const top, headH, headW, shaftW, bottom = 0.22, 0.20, 0.13, 0.045, 0.76
	if inTri(x, y, cx, top, cx-headW, top+headH, cx+headW, top+headH) {
		return true
	}
	return inRoundRect(x, y, cx-shaftW, top+headH-0.01, cx+shaftW, bottom, shaftW)
}

func render(size int) *image.NRGBA { return renderInset(size, 0) }

// renderInset draws the tile inside a margin (a fraction of the canvas), as
// macOS icons use (about 10% on each side).
func renderInset(size int, inset float64) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	const ss = 4
	top := [3]float64{20, 184, 166} // teal-500
	bot := [3]float64{15, 118, 110} // teal-700
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var bgA, fgA float64
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := ((float64(px)+(float64(sx)+0.5)/ss)/float64(size) - inset) / (1 - 2*inset)
					y := ((float64(py)+(float64(sy)+0.5)/ss)/float64(size) - inset) / (1 - 2*inset)
					if inRoundRect(x, y, 0.02, 0.02, 0.98, 0.98, 0.22) {
						bgA++
						if inArrow(x, y, 0.36, true) || inArrow(x, y, 0.64, false) {
							fgA++
						}
					}
				}
			}
			n := float64(ss * ss)
			if bgA == 0 {
				continue
			}
			t := math.Max(0, math.Min(1, (float64(py)/float64(size)-inset)/(1-2*inset)))
			f := fgA / bgA
			var c [3]float64
			for i := range c {
				g := top[i]*(1-t) + bot[i]*t
				c[i] = g*(1-f) + 255*f
			}
			img.SetNRGBA(px, py, color.NRGBA{uint8(c[0]), uint8(c[1]), uint8(c[2]), uint8(255 * bgA / n)})
		}
	}
	return img
}

func encodePNG(img image.Image) []byte {
	var b bytes.Buffer
	png.Encode(&b, img)
	return b.Bytes()
}

func main() {
	os.MkdirAll("assets", 0o755)
	os.WriteFile("assets/icon.png", encodePNG(render(256)), 0o644)
	os.WriteFile("web/icon.png", encodePNG(render(128)), 0o644)
	// macOS app icon set (converted to AppIcon.icns with iconutil)
	os.MkdirAll("assets/AppIcon.iconset", 0o755)
	for _, s := range []int{16, 32, 128, 256, 512} {
		os.WriteFile(fmt.Sprintf("assets/AppIcon.iconset/icon_%dx%d.png", s, s), encodePNG(renderInset(s, 0.1)), 0o644)
		os.WriteFile(fmt.Sprintf("assets/AppIcon.iconset/icon_%dx%d@2x.png", s, s), encodePNG(renderInset(s*2, 0.1)), 0o644)
	}

	// webOS TV app icons
	os.MkdirAll("tv/app", 0o755)
	os.WriteFile("tv/app/icon.png", encodePNG(render(80)), 0o644)
	os.WriteFile("tv/app/largeIcon.png", encodePNG(render(130)), 0o644)

	sizes := []int{16, 20, 24, 32, 40, 48, 64, 128, 256}
	var pngs [][]byte
	for _, s := range sizes {
		pngs = append(pngs, encodePNG(render(s)))
	}
	var ico bytes.Buffer
	binary.Write(&ico, binary.LittleEndian, [3]uint16{0, 1, uint16(len(sizes))})
	offset := 6 + 16*len(sizes)
	for i, s := range sizes {
		d := uint8(s)
		if s >= 256 {
			d = 0
		}
		ico.Write([]byte{d, d, 0, 0})
		binary.Write(&ico, binary.LittleEndian, [2]uint16{1, 32})
		binary.Write(&ico, binary.LittleEndian, [2]uint32{uint32(len(pngs[i])), uint32(offset)})
		offset += len(pngs[i])
	}
	for _, p := range pngs {
		ico.Write(p)
	}
	os.WriteFile("assets/icon.ico", ico.Bytes(), 0o644)
}
