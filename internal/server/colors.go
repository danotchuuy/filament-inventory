package server

import "encoding/hex"

var palette = []struct {
	name    string
	r, g, b int
}{
	{"White", 255, 255, 255}, {"Black", 0, 0, 0}, {"Gray", 128, 128, 128}, {"Silver", 195, 195, 195},
	{"Red", 220, 30, 30}, {"Orange", 255, 140, 0}, {"Yellow", 250, 220, 30}, {"Green", 40, 160, 60},
	{"Dark Green", 20, 90, 50}, {"Lime", 160, 220, 40}, {"Teal", 0, 140, 140}, {"Cyan", 0, 190, 230},
	{"Blue", 30, 90, 220}, {"Navy", 20, 30, 100}, {"Purple", 120, 50, 170}, {"Magenta", 220, 40, 160},
	{"Pink", 250, 150, 190}, {"Brown", 120, 75, 40}, {"Beige", 225, 205, 165}, {"Gold", 212, 175, 55},
	{"Tan", 185, 155, 110},
}

// ColorName gives a rough name for an RRGGBBAA colour. The tag carries no
// colour name, so this is only a starting point the user can overwrite.
func ColorName(rgba string) string {
	b, err := hex.DecodeString(rgba)
	if err != nil || len(b) != 4 {
		return ""
	}
	if b[3] < 0x80 {
		return "Clear"
	}
	// Greys first, by how light they are: against the palette a dark grey
	// lands nearer a dark green or navy than it does plain grey.
	if hi, lo := max(b[0], b[1], b[2]), min(b[0], b[1], b[2]); hi-lo <= 28 {
		switch l := (int(b[0]) + int(b[1]) + int(b[2])) / 3; {
		case l < 36:
			return "Black"
		case l < 96:
			return "Dark Gray"
		case l < 168:
			return "Gray"
		case l < 226:
			return "Silver"
		}
		return "White"
	}
	best, bestD := "", 1<<30
	for _, p := range palette {
		dr, dg, db := int(b[0])-p.r, int(b[1])-p.g, int(b[2])-p.b
		if d := 2*dr*dr + 4*dg*dg + 3*db*db; d < bestD {
			best, bestD = p.name, d
		}
	}
	return best
}
