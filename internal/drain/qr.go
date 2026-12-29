package drain

import (
	"fmt"
	"strings"

	"rsc.io/qr"
)

// code draws a text as a QR code: an SVG path with one square for each dark module, in a
// square of size by size. The page adds the light margin around it.
func code(text string) (path string, size int) {
	c, err := qr.Encode(text, qr.M)
	if err != nil {
		return "", 0
	}
	var b strings.Builder
	for y := range c.Size {
		for x := range c.Size {
			if c.Black(x, y) {
				fmt.Fprintf(&b, "M%d %dh1v1h-1z", x, y)
			}
		}
	}
	return b.String(), c.Size
}
