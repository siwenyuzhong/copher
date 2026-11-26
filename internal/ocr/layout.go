package ocr

import (
	"math"
	"sort"
	"strconv"
	"strings"
)

// block is one text block as an engine reported it, in image pixels with the
// origin at the top-left.
type block struct {
	MinX, MinY, MaxX, MaxY float64
	Confidence             float64
	Pass                   string // which language ordering read it: "E" or "Z"
	Text                   string
}

// mergePasses folds the two language passes into one reading. Each block appears
// in both passes with the same box; the two strings differ only where the two
// orderings disagreed, and there the script decides: a block holding Chinese
// keeps the Chinese-first reading, everything else keeps the English-first one.
// That is the point of the second pass — "Model ID" survives and so does "模型配置",
// where either ordering alone lost one of them.
func mergePasses(blocks []block) []block {
	var fromZ, fromE []block
	for _, b := range blocks {
		switch b.Pass {
		case "Z":
			fromZ = append(fromZ, b)
		case "E":
			fromE = append(fromE, b)
		}
	}
	if len(fromZ) == 0 {
		return fromE
	}
	if len(fromE) == 0 {
		return fromZ
	}
	used := make([]bool, len(fromE))
	for _, z := range fromZ {
		best, bestD := -1, 0.0
		for i, e := range fromE {
			if used[i] {
				continue
			}
			d := math.Abs(z.MinX-e.MinX) + math.Abs(z.MinY-e.MinY) + math.Abs(z.MaxX-e.MaxX) + math.Abs(z.MaxY-e.MaxY)
			if best < 0 || d < bestD {
				best, bestD = i, d
			}
		}
		if best >= 0 && acceptableMatch(bestD, z) && hasCJK(z.Text) {
			fromE[best] = z
			used[best] = true
		}
	}
	return fromE
}

// acceptableMatch says the two boxes are the same block. Two pixels of slack per
// edge absorbs the drift between passes; a block only one pass found has no
// counterpart, and then the other pass has nothing better to offer for it.
func acceptableMatch(d float64, b block) bool {
	perimeter := (b.MaxX - b.MinX) + (b.MaxY - b.MinY)
	if perimeter < 4 {
		perimeter = 4
	}
	return d < perimeter
}

func hasCJK(s string) bool {
	for _, r := range s {
		if isCJK(r) {
			return true
		}
	}
	return false
}

func (b block) height() float64 { return b.MaxY - b.MinY }

func (b block) midY() float64 { return (b.MinY + b.MaxY) / 2 }

// layout turns blocks into lines of text. A reading is only as good as its line
// breaks: Vision hands back a code line like
//
//	error: cannot find symbol 'X' at line 102
//
// as three observations in three boxes, and joining them in the order the engine
// happened to emit them scatters one sentence over three lines. Grouping by the
// vertical centre — the way a page is read — puts them back together, and two
// blocks belong to the same line when their centres fall inside half the taller
// one's height. Blocks are then ordered left to right inside a line, and lines top
// to bottom, which is also the order a person reads the screenshot in.
func layout(blocks []block) string {
	if len(blocks) == 0 {
		return ""
	}
	lines := groupLines(blocks)
	var out []string
	for _, ln := range lines {
		sort.SliceStable(ln, func(i, j int) bool { return ln[i].MinX < ln[j].MinX })
		var b strings.Builder
		var prev block
		for _, x := range ln {
			t := strings.TrimSpace(x.Text)
			if t == "" {
				continue
			}
			if b.Len() > 0 && prev.Text != "" && needsSpace(prev, x) {
				b.WriteByte(' ')
			}
			b.WriteString(t)
			prev = x
		}
		if s := strings.TrimSpace(b.String()); s != "" {
			out = append(out, s)
		}
	}
	return strings.Join(out, "\n")
}

// groupLines buckets blocks by vertical centre into lines, top to bottom.
func groupLines(blocks []block) [][]block {
	sorted := make([]block, len(blocks))
	copy(sorted, blocks)
	sort.SliceStable(sorted, func(i, j int) bool { return sorted[i].midY() < sorted[j].midY() })

	var lines [][]block
	for _, b := range sorted {
		placed := false
		for i := range lines {
			ref := lines[i][0]
			// Half the taller block: tall enough to absorb a descender's drift,
			// tight enough not to swallow the line above or below.
			tol := math.Max(ref.height(), b.height()) * 0.5
			if tol < 1 {
				tol = 1
			}
			if math.Abs(b.midY()-ref.midY()) <= tol {
				lines[i] = append(lines[i], b)
				placed = true
				break
			}
		}
		if !placed {
			lines = append(lines, []block{b})
		}
	}
	sort.SliceStable(lines, func(i, j int) bool {
		return centerOf(lines[i]) < centerOf(lines[j])
	})
	return lines
}

func centerOf(ln []block) float64 {
	if len(ln) == 0 {
		return 0
	}
	return ln[0].midY()
}

// needsSpace decides whether two adjacent blocks of one line were separated by a
// gap. Vision's boxes hug the glyphs, so the pixel gap between them is the only
// evidence of a space: without this, "Total: 1234.00 USD" comes back as
// "Total:1234.00USD".
//
// The yardstick is a character, not the box height: a monospace glyph is about
// 0.6 em wide, and a space is about half of that. Measuring against height let a
// 17 px line accept a 3 px gap as a space and refuse a 5 px one, which is how one
// line came back with its words welded together in some places and split in
// others.
func needsSpace(a, b block) bool {
	gap := b.MinX - a.MaxX
	if isCJK(lastRune(a.Text)) && isCJK(firstRune(b.Text)) {
		// CJK is written without a space between characters.
		return false
	}
	if gap <= 0 {
		// Boxes that overlap are nearly the same word split by Vision — except
		// when the overlap is a punctuation box running into the next word, as
		// in "'X'" + "at". Two boxes only share a glyph when they belong to one
		// observation, which this is not, so a word boundary is the safer read
		// and, unlike a missing space, it never lands inside a word.
		return true
	}
	width := math.Max(a.MaxX-a.MinX, b.MaxX-b.MinX)
	chars := math.Max(float64(len([]rune(strings.TrimSpace(a.Text)))), float64(len([]rune(strings.TrimSpace(b.Text)))))
	if chars < 1 {
		chars = 1
	}
	// Conservative on purpose: a missing space welds two words, which the model
	// still reads; an invented one lands inside a word and reads as a typo.
	space := width / chars * 0.5
	if space < 1.5 {
		space = 1.5
	}
	return gap >= space
}

func lastRune(s string) rune {
	r := []rune(strings.TrimSpace(s))
	if len(r) == 0 {
		return 0
	}
	return r[len(r)-1]
}

func firstRune(s string) rune {
	r := []rune(strings.TrimSpace(s))
	if len(r) == 0 {
		return 0
	}
	return r[0]
}

// isCJK reports whether r is written without spaces next to its neighbours.
func isCJK(r rune) bool {
	return (r >= 0x2E80 && r <= 0x9FFF) || (r >= 0xF900 && r <= 0xFAFF) || (r >= 0xFF00 && r <= 0xFFEF)
}

// parseBlocks reads what visionHelper prints. A line that does not carry the
// coordinates is treated as text on its own line rather than dropped: an engine
// that answered in plain text is still an answer.
func parseBlocks(out string) ([]block, bool) {
	var blocks []block
	sawHeader := false
	for _, line := range strings.Split(out, "\n") {
		if strings.TrimSpace(line) == "" {
			continue
		}
		fields := strings.SplitN(line, "\t", 3)
		if len(fields) != 3 {
			blocks = append(blocks, block{Text: line})
			continue
		}
		coords := strings.Fields(fields[0])
		if len(coords) != 5 {
			blocks = append(blocks, block{Text: line})
			continue
		}
		pass := coords[0]
		if pass != "E" && pass != "Z" {
			blocks = append(blocks, block{Text: line})
			continue
		}
		var v [4]float64
		ok := true
		for i, c := range coords[1:] {
			f, err := strconv.ParseFloat(c, 64)
			if err != nil {
				ok = false
				break
			}
			v[i] = f
		}
		if !ok {
			blocks = append(blocks, block{Text: line})
			continue
		}
		conf, _ := strconv.ParseFloat(fields[1], 64)
		blocks = append(blocks, block{MinX: v[0], MinY: v[1], MaxX: v[2], MaxY: v[3], Confidence: conf, Pass: pass, Text: fields[2]})
		sawHeader = true
	}
	return blocks, sawHeader
}

// readVision turns the helper's stdout into text laid out the way the picture is.
func readVision(out string) string {
	blocks, located := parseBlocks(out)
	if !located {
		return strings.TrimSpace(out)
	}
	return layout(mergePasses(blocks))
}
