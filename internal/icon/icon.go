// Package icon draws the SyncDoc cloud icon in code, so the app ships no image files.
package icon

import (
	"image"
	"image/color"
	"math"
)

var (
	Blue   = color.RGBA{0x25, 0x63, 0xeb, 0xff}
	Gray   = color.RGBA{0x8a, 0x91, 0x9c, 0xff}
	Orange = color.RGBA{0xea, 0x8a, 0x0c, 0xff}
	Red    = color.RGBA{0xdc, 0x26, 0x26, 0xff}
	Green  = color.RGBA{0x16, 0xa3, 0x4a, 0xff}
)

type circle struct{ x, y, r float64 }

// cloud shape in a unit square
var cloud = []circle{{0.30, 0.60, 0.20}, {0.52, 0.45, 0.25}, {0.74, 0.60, 0.18}}

func inCloud(x, y float64) bool {
	for _, c := range cloud {
		if (x-c.x)*(x-c.x)+(y-c.y)*(y-c.y) <= c.r*c.r {
			return true
		}
	}
	return x >= 0.30 && x <= 0.74 && y >= 0.55 && y <= 0.78
}

// Draw renders the cloud in color c. With a non-nil badge, a small dot of that
// color is added in the bottom-right corner (status indicator).
func Draw(size int, c color.RGBA, badge *color.RGBA) *image.RGBA {
	img := image.NewRGBA(image.Rect(0, 0, size, size))
	const ss = 4 // supersampling for anti-aliasing
	bx, by, br := 0.80, 0.80, 0.19
	for py := 0; py < size; py++ {
		for px := 0; px < size; px++ {
			var hitC, hitB, ring int
			for sy := 0; sy < ss; sy++ {
				for sx := 0; sx < ss; sx++ {
					x := (float64(px) + (float64(sx)+0.5)/ss) / float64(size)
					y := (float64(py) + (float64(sy)+0.5)/ss) / float64(size)
					d := math.Hypot(x-bx, y-by)
					switch {
					case badge != nil && d <= br:
						hitB++
					case badge != nil && d <= br+0.06:
						ring++ // transparent ring separating badge from cloud
					case inCloud(x, y):
						hitC++
					}
				}
			}
			n := float64(ss * ss)
			a := float64(hitC+hitB) / n
			if a == 0 {
				continue
			}
			col := c
			if hitB > 0 {
				col = *badge
				if hitC > 0 {
					col = mix(c, *badge, float64(hitB)/float64(hitC+hitB))
				}
			}
			img.SetRGBA(px, py, color.RGBA{
				uint8(float64(col.R) * a), uint8(float64(col.G) * a), uint8(float64(col.B) * a), uint8(255 * a),
			})
		}
	}
	return img
}

func mix(a, b color.RGBA, t float64) color.RGBA {
	l := func(x, y uint8) uint8 { return uint8(float64(x)*(1-t) + float64(y)*t) }
	return color.RGBA{l(a.R, b.R), l(a.G, b.G), l(a.B, b.B), 255}
}
