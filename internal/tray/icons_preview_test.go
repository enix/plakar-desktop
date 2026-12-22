package tray

import (
	"image"
	"image/color"
	"image/png"
	"os"
	"testing"

	xdraw "golang.org/x/image/draw"
)

// TestIconPreview writes a contact sheet of all tray icons (64 px, then 22 and 16 px on a
// dark and a light panel, magnified 2×) to $ICON_PREVIEW. Run it with `make icon-preview`.
func TestIconPreview(t *testing.T) {
	out := os.Getenv("ICON_PREVIEW")
	if out == "" {
		t.Skip()
	}
	badges := []Badge{BadgeOK, BadgeRunning, BadgeWarning, BadgeStale, BadgeFailure, BadgePaused, BadgeUnknown}
	cell := 110
	sheet := image.NewNRGBA(image.Rect(0, 0, cell*len(badges), 64+20+2*44))
	bgs := []color.NRGBA{{0xf4, 0xf4, 0xf5, 255}, {0x1d, 0x1d, 0x21, 255}, {0xf1, 0xf1, 0xf3, 255}}
	xdraw.Draw(sheet, image.Rect(0, 0, sheet.Bounds().Dx(), 84), image.NewUniform(bgs[0]), image.Point{}, xdraw.Src)
	xdraw.Draw(sheet, image.Rect(0, 84, sheet.Bounds().Dx(), 128), image.NewUniform(bgs[1]), image.Point{}, xdraw.Src)
	xdraw.Draw(sheet, image.Rect(0, 128, sheet.Bounds().Dx(), 172), image.NewUniform(bgs[2]), image.Point{}, xdraw.Src)
	for i, b := range badges {
		src := Render(b, 64)
		x := i * cell
		xdraw.Draw(sheet, image.Rect(x+23, 10, x+87, 74), src, image.Point{}, xdraw.Over)
		for _, y := range []int{95, 139} {
			xdraw.CatmullRom.Scale(sheet, image.Rect(x+25, y, x+47, y+22), src, src.Bounds(), xdraw.Over, nil)
			xdraw.CatmullRom.Scale(sheet, image.Rect(x+60, y+3, x+76, y+19), src, src.Bounds(), xdraw.Over, nil)
		}
	}
	f, err := os.Create(out)
	if err != nil {
		t.Fatal(err)
	}
	defer f.Close()
	big := image.NewNRGBA(image.Rect(0, 0, sheet.Bounds().Dx()*2, sheet.Bounds().Dy()*2))
	xdraw.NearestNeighbor.Scale(big, big.Bounds(), sheet, sheet.Bounds(), xdraw.Src, nil)
	_ = png.Encode(f, big)
}
