package tray

import (
	"bytes"
	"image"
	"image/color"
	"image/png"
	"math"
	"sync"

	"github.com/enix/plakar-desktop/internal/status"
)

var levelColors = map[status.Level]color.NRGBA{
	status.Unknown: {0x9e, 0x9e, 0x9e, 0xff},
	status.OK:      {0x2e, 0x9d, 0x4f, 0xff},
	status.Paused:  {0x75, 0x75, 0x75, 0xff},
	status.Warning: {0xf2, 0xb2, 0x05, 0xff},
	status.Stale:   {0xef, 0x6c, 0x00, 0xff},
	status.Failure: {0xd3, 0x2f, 0x2f, 0xff},
}

type iconKey struct {
	level   status.Level
	running bool
}

var (
	iconMu    sync.Mutex
	iconCache = map[iconKey][]byte{}
)

// Icon returns a PNG tray icon for a status: a disc in the status color, with a white
// ring when a backup is running and two bars when paused.
func Icon(level status.Level, running bool) []byte {
	k := iconKey{level, running}
	iconMu.Lock()
	defer iconMu.Unlock()
	if b, ok := iconCache[k]; ok {
		return b
	}
	b := render(levelColors[level], running, level == status.Paused)
	iconCache[k] = b
	return b
}

func render(c color.NRGBA, running, paused bool) []byte {
	const size = 64
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	center := float64(size) / 2
	outer := center - 2
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			dx, dy := float64(x)+0.5-center, float64(y)+0.5-center
			d := math.Hypot(dx, dy)
			a := coverage(outer - d)
			if a <= 0 {
				continue
			}
			px := c
			if running {
				// white ring between radius 14 and 20
				if ring := math.Min(coverage(20-d), coverage(d-14)); ring > 0 {
					px = blend(px, color.NRGBA{0xff, 0xff, 0xff, 0xff}, ring)
				}
			}
			if paused && math.Abs(dy) < 13 && (math.Abs(dx-7) < 3.5 || math.Abs(dx+7) < 3.5) {
				px = color.NRGBA{0xff, 0xff, 0xff, 0xff}
			}
			px.A = uint8(float64(px.A) * a)
			img.SetNRGBA(x, y, px)
		}
	}
	var buf bytes.Buffer
	_ = png.Encode(&buf, img)
	return buf.Bytes()
}

func coverage(v float64) float64 {
	return math.Max(0, math.Min(1, v+0.5))
}

func blend(a, b color.NRGBA, t float64) color.NRGBA {
	mix := func(x, y uint8) uint8 { return uint8(float64(x)*(1-t) + float64(y)*t) }
	return color.NRGBA{mix(a.R, b.R), mix(a.G, b.G), mix(a.B, b.B), 0xff}
}
