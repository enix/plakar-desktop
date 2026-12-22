package tray

import (
	"bytes"
	_ "embed"
	"image"
	"image/color"
	"image/png"
	"math"
	"regexp"
	"sync"

	"github.com/srwiley/oksvg"
	"github.com/srwiley/rasterx"
	"golang.org/x/image/math/fixed"

	"github.com/enix/plakar-desktop/internal/status"
)

//go:embed assets/plakar-logo.svg
var logoSVG []byte

// LogoSVG returns the plakar logo.
func LogoSVG() []byte { return logoSVG }

// iconSize is the rendered size in pixels; the panel scales it down.
const iconSize = 64

// Badge geometry in a 100×100 icon space.
const (
	badgeCX, badgeCY = 75.0, 75.0
	badgeR           = 25.0
	badgeGap         = 6.0 // transparent ring cut around the badge
)

// Badge is the status badge drawn in the corner of the plakar logo.
type Badge int

const (
	BadgeUnknown Badge = iota
	BadgeOK
	BadgeRunning
	BadgeWarning
	BadgeStale
	BadgeFailure
	BadgePaused
)

var badgeColors = map[Badge]color.NRGBA{
	BadgeUnknown: {0x9a, 0x9a, 0xa2, 0xff},
	BadgeOK:      {0x2e, 0x9d, 0x4f, 0xff},
	BadgeRunning: {0x1e, 0x78, 0xd6, 0xff},
	BadgeWarning: {0xe0, 0xa1, 0x00, 0xff},
	BadgeStale:   {0xe8, 0x65, 0x0a, 0xff},
	BadgeFailure: {0xd3, 0x2f, 0x2f, 0xff},
	BadgePaused:  {0x6b, 0x6b, 0x73, 0xff},
}

// BadgeFor maps a status to a badge; a running backup wins over the last result.
func BadgeFor(level status.Level, running bool) Badge {
	if running {
		return BadgeRunning
	}
	switch level {
	case status.OK:
		return BadgeOK
	case status.Warning:
		return BadgeWarning
	case status.Stale:
		return BadgeStale
	case status.Failure:
		return BadgeFailure
	case status.Paused:
		return BadgePaused
	default:
		return BadgeUnknown
	}
}

var (
	iconMu    sync.Mutex
	iconCache = map[Badge][]byte{}
)

// Icon returns the PNG tray icon for a status.
func Icon(level status.Level, running bool) []byte {
	b := BadgeFor(level, running)
	iconMu.Lock()
	defer iconMu.Unlock()
	if png, ok := iconCache[b]; ok {
		return png
	}
	png := renderPNG(b)
	iconCache[b] = png
	return png
}

func renderPNG(b Badge) []byte {
	var buf bytes.Buffer
	_ = png.Encode(&buf, Render(b, iconSize))
	return buf.Bytes()
}

// Render draws the plakar logo with a status badge at the given size.
func Render(b Badge, size int) *image.NRGBA {
	img := image.NewNRGBA(image.Rect(0, 0, size, size))
	scale := float64(size) / 100
	scanner := rasterx.NewScannerGV(size, size, img, img.Bounds())
	dasher := rasterx.NewDasher(size, size, scanner)

	// 1. The logo, scaled to the whole icon.
	if logo, err := oksvg.ReadIconStream(bytes.NewReader(logoForRaster())); err == nil {
		logo.SetTarget(0, 0, float64(size), float64(size))
		logo.Draw(dasher, 1)
	}

	// 2. A faint light outline, so the black disc stays visible on dark panels.
	dasher.Clear()
	dasher.SetStroke(fx(1.5*scale), fx(4), rasterx.RoundCap, nil, rasterx.RoundGap, rasterx.ArcClip, nil, 0)
	rasterx.AddCircle(50*scale, 50*scale, 49.2*scale, dasher)
	dasher.SetColor(color.NRGBA{0xff, 0xff, 0xff, 0x55})
	dasher.Draw()

	// 3. Cut a transparent ring around the badge so it reads on any panel color.
	cut := (badgeR + badgeGap) * scale
	cx, cy := badgeCX*scale, badgeCY*scale
	for y := 0; y < size; y++ {
		for x := 0; x < size; x++ {
			d := math.Hypot(float64(x)+0.5-cx, float64(y)+0.5-cy)
			if cov := clamp01(cut - d + 0.5); cov > 0 {
				p := img.NRGBAAt(x, y)
				p.A = uint8(float64(p.A) * (1 - cov))
				img.SetNRGBA(x, y, p)
			}
		}
	}

	// 4. The badge disc and its mark.
	filler := rasterx.NewFiller(size, size, scanner)
	rasterx.AddCircle(cx, cy, badgeR*scale, filler)
	filler.SetColor(badgeColors[b])
	filler.Draw()
	drawMark(b, dasher, filler, scale)
	return img
}

// drawMark draws the white symbol of a badge. Mark coordinates are given in a 100×100
// badge space mapped onto the badge's bounding box.
func drawMark(b Badge, d *rasterx.Dasher, f *rasterx.Filler, scale float64) {
	white := color.NRGBA{0xff, 0xff, 0xff, 0xff}
	m := func(x, y float64) (float64, float64) {
		return (badgeCX - badgeR + x*badgeR/50) * scale, (badgeCY - badgeR + y*badgeR/50) * scale
	}
	stroke := func(width float64, pts ...[2]float64) {
		d.Clear()
		d.SetStroke(fx(width*badgeR/50*scale), fx(4), rasterx.RoundCap, nil, rasterx.RoundGap, rasterx.Round, nil, 0)
		x, y := m(pts[0][0], pts[0][1])
		d.Start(rasterx.ToFixedP(x, y))
		for _, p := range pts[1:] {
			x, y := m(p[0], p[1])
			d.Line(rasterx.ToFixedP(x, y))
		}
		d.Stop(false)
		d.SetColor(white)
		d.Draw()
	}
	dot := func(x, y, r float64) {
		f.Clear()
		px, py := m(x, y)
		rasterx.AddCircle(px, py, r*badgeR/50*scale, f)
		f.SetColor(white)
		f.Draw()
	}
	arc := func(cx, cy, r, from, to float64) [][2]float64 {
		var pts [][2]float64
		for i := 0; i <= 16; i++ {
			a := (from + (to-from)*float64(i)/16) * math.Pi / 180
			pts = append(pts, [2]float64{cx + r*math.Cos(a), cy + r*math.Sin(a)})
		}
		return pts
	}

	switch b {
	case BadgeOK:
		stroke(13, [2]float64{28, 52}, [2]float64{44, 68}, [2]float64{72, 34})
	case BadgeRunning:
		stroke(11, arc(50, 50, 24, 200, 340)...)
		stroke(11, arc(50, 50, 24, 20, 160)...)
		stroke(9, [2]float64{60, 26}, [2]float64{74, 30}, [2]float64{72, 44})
		stroke(9, [2]float64{40, 74}, [2]float64{26, 70}, [2]float64{28, 56})
	case BadgeWarning:
		stroke(13, [2]float64{50, 24}, [2]float64{50, 56})
		dot(50, 76, 8)
	case BadgeStale:
		stroke(10, arc(50, 50, 27, 0, 360)...)
		stroke(10, [2]float64{50, 34}, [2]float64{50, 51}, [2]float64{61, 58})
	case BadgeFailure:
		stroke(13, [2]float64{32, 32}, [2]float64{68, 68})
		stroke(13, [2]float64{68, 32}, [2]float64{32, 68})
	case BadgePaused:
		stroke(14, [2]float64{37, 31}, [2]float64{37, 69})
		stroke(14, [2]float64{63, 31}, [2]float64{63, 69})
	default:
		dot(28, 50, 8)
		dot(50, 50, 8)
		dot(72, 50, 8)
	}
}

// roundRectRe matches the logo's background: a square with fully rounded corners
// (rx = half its size), which oksvg draws as a square since it ignores rx.
var roundRectRe = regexp.MustCompile(`<rect[^>]*\brx="([0-9.]+)"[^>]*/>`)

// logoForRaster returns the logo SVG with its rounded-square background replaced by the
// equivalent circle.
func logoForRaster() []byte {
	return roundRectRe.ReplaceAllFunc(logoSVG, func(m []byte) []byte {
		r := roundRectRe.FindSubmatch(m)[1]
		fill := "black"
		if f := regexp.MustCompile(`fill="([^"]+)"`).FindSubmatch(m); f != nil {
			fill = string(f[1])
		}
		return []byte(`<circle fill="` + fill + `" cx="` + string(r) + `" cy="` + string(r) + `" r="` + string(r) + `"/>`)
	})
}

func fx(v float64) fixed.Int26_6 { return fixed.Int26_6(v * 64) }

func clamp01(v float64) float64 { return math.Max(0, math.Min(1, v)) }
