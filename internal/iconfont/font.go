package main

import (
	"bytes"
	"encoding/binary"
	"math"
	"slices"
	"unicode/utf16"
)

// glyph is a character of the font. The first one has no code.
type glyph struct {
	code     rune
	advance  int
	contours [][]point
}

// table is one of a TrueType font.
type table struct {
	tag  string
	data []byte
}

// buffer writes numbers as fonts have them.
type buffer struct{ bytes.Buffer }

func (b *buffer) put(values ...any) {
	for _, v := range values {
		switch v := v.(type) {
		case int: // most of what there is in a font
			binary.Write(b, binary.BigEndian, uint16(int16(v)))
		case string:
			b.WriteString(v)
		default:
			binary.Write(b, binary.BigEndian, v)
		}
	}
}

// write makes a TrueType font with the glyphs, which go in the order of their codes.
func write(name string, glyphs []glyph) []byte {
	var glyf, loca, hmtx buffer
	box := newBounds()
	mostPoints, mostContours, widest, most := 0, 0, 0, 0
	for _, g := range glyphs {
		loca.put(uint32(glyf.Len()))
		data, b, points := outline(g.contours)
		glyf.Write(data)
		left := 0
		if points > 0 {
			left = b.x0
			box.join(b)
			most = max(most, b.x1)
		}
		hmtx.put(g.advance, left)
		mostPoints, mostContours = max(mostPoints, points), max(mostContours, len(g.contours))
		widest = max(widest, g.advance)
	}
	loca.put(uint32(glyf.Len()))

	var head, hhea, maxp, post buffer
	head.put(uint32(0x00010000), uint32(0x00010000), uint32(0), uint32(0x5F0F3CF5), 0x000B, em,
		int64(0), int64(0), box.x0, box.y0, box.x1, box.y1, 0, 8, 2, 1, 0)
	hhea.put(uint32(0x00010000), em-descent, -descent, 0, widest, box.x0, 0, most, 1, 0, 0, 0, 0, 0, 0, 0, len(glyphs))
	maxp.put(uint32(0x00010000), len(glyphs), mostPoints, mostContours, 0, 0, 2, 0, 0, 0, 0, 0, 0, 0, 0)
	post.put(uint32(0x00030000), uint32(0), -100, 50, uint32(0), uint32(0), uint32(0), uint32(0), uint32(0))

	first, last := int(glyphs[1].code), int(glyphs[len(glyphs)-1].code)
	var os2 buffer
	os2.put(4, em, 400, 5, 0, 650, 600, 0, 75, 650, 600, 0, 350, 50, 250, 0, // and the panose
		[10]byte{}, uint32(0), uint32(1<<28), uint32(0), uint32(0), "jas3", 0x40, uint16(first), uint16(last),
		em-descent, -descent, 0, em-descent, descent, uint32(1), uint32(0), 500, 700, 0, 32, 0)

	tables := []table{
		{"OS/2", os2.Bytes()}, {"cmap", characters(glyphs)}, {"glyf", glyf.Bytes()}, {"head", head.Bytes()}, {"hhea", hhea.Bytes()},
		{"hmtx", hmtx.Bytes()}, {"loca", loca.Bytes()}, {"maxp", maxp.Bytes()}, {"name", names(name)}, {"post", post.Bytes()},
	}
	return file(tables)
}

// file puts the tables together.
func file(tables []table) []byte {
	var out, body buffer
	n := len(tables)
	power := int(math.Log2(float64(n)))
	out.put(uint32(0x00010000), n, 16<<power, power, 16*n-16<<power)
	offset := 12 + 16*n
	headAt := 0
	for _, t := range tables {
		if t.tag == "head" {
			headAt = offset + body.Len()
		}
		out.put(t.tag, sum(t.data), uint32(offset+body.Len()), uint32(len(t.data)))
		body.Write(t.data)
		for body.Len()%4 != 0 {
			body.WriteByte(0)
		}
	}
	all := append(out.Bytes(), body.Bytes()...)
	binary.BigEndian.PutUint32(all[headAt+8:], 0xB1B0AFBA-sum(all))
	return all
}

func sum(data []byte) uint32 {
	total := uint32(0)
	for i := 0; i < len(data); i += 4 {
		word := [4]byte{}
		copy(word[:], data[i:])
		total += binary.BigEndian.Uint32(word[:])
	}
	return total
}

// bounds is a rectangle.
type bounds struct{ x0, y0, x1, y1 int }

func newBounds() bounds { return bounds{math.MaxInt16, math.MaxInt16, math.MinInt16, math.MinInt16} }

func (b *bounds) join(a bounds) {
	b.x0, b.y0, b.x1, b.y1 = min(b.x0, a.x0), min(b.y0, a.y0), max(b.x1, a.x1), max(b.y1, a.y1)
}

// outline is what the font has of a glyph.
func outline(contours [][]point) (data []byte, box bounds, points int) {
	if len(contours) == 0 {
		return nil, box, 0
	}
	const (
		onCurve = 1 << iota
		shortX
		shortY
		_
		sameX // or, if it is short, that it goes to more
		sameY
		overlaps
	)
	box = newBounds()
	var ends, flags, xs, ys buffer
	at := [2]int{}
	for _, c := range contours {
		whole := make([][2]int, 0, len(c))
		for _, p := range c {
			r := [2]int{int(math.Round(p.x)), int(math.Round(p.y))}
			if len(whole) == 0 || whole[len(whole)-1] != r {
				whole = append(whole, r)
			}
		}
		for len(whole) > 1 && whole[0] == whole[len(whole)-1] {
			whole = whole[:len(whole)-1]
		}
		for _, p := range whole {
			flag := onCurve
			if points == 0 && len(contours) > 1 {
				flag |= overlaps
			}
			for i, axis := range []struct {
				out         *buffer
				short, same int
			}{{&xs, shortX, sameX}, {&ys, shortY, sameY}} {
				switch d := p[i] - at[i]; {
				case d == 0:
					flag |= axis.same
				case d > -256 && d < 256:
					flag |= axis.short
					if d > 0 {
						flag |= axis.same
					}
					axis.out.WriteByte(byte(max(d, -d)))
				default:
					axis.out.put(d)
				}
			}
			flags.WriteByte(byte(flag))
			at = p
			box.join(bounds{p[0], p[1], p[0], p[1]})
			points++
		}
		ends.put(points - 1)
	}
	var out buffer
	out.put(len(contours), box.x0, box.y0, box.x1, box.y1, ends.Bytes(), 0, flags.Bytes(), xs.Bytes(), ys.Bytes())
	if out.Len()%2 != 0 {
		out.WriteByte(0)
	}
	return out.Bytes(), box, points
}

// characters is the table of which glyph each character is.
func characters(glyphs []glyph) []byte {
	type run struct{ first, last, glyph int }
	var runs []run
	for i, g := range glyphs[1:] {
		if n := len(runs); n > 0 && runs[n-1].last+1 == int(g.code) {
			runs[n-1].last++
		} else {
			runs = append(runs, run{int(g.code), int(g.code), i + 1})
		}
	}
	runs = append(runs, run{0xFFFF, 0xFFFF, 0})
	n := len(runs)
	power := int(math.Log2(float64(n)))
	var out buffer
	out.put(0, 1, 3, 1, uint32(12), 4, 16+8*n, 0, 2*n, 2<<power, power, 2*n-2<<power)
	for _, r := range runs {
		out.put(uint16(r.last))
	}
	out.put(0)
	for _, r := range runs {
		out.put(uint16(r.first))
	}
	for _, r := range runs {
		out.put(uint16(r.glyph - r.first))
	}
	for range runs {
		out.put(0)
	}
	return out.Bytes()
}

// names is the table of what the font is called.
func names(name string) []byte {
	entries := []struct {
		id   int
		text string
	}{{1, name}, {2, "Regular"}, {3, name}, {4, name}, {5, "Version 1.0"}, {6, string(slices.DeleteFunc([]rune(name), func(r rune) bool { return r == ' ' }))}}
	var out, text buffer
	out.put(0, len(entries), 6+12*len(entries))
	for _, e := range entries {
		at := text.Len()
		for _, u := range utf16.Encode([]rune(e.text)) {
			text.put(u)
		}
		out.put(3, 1, 0x409, e.id, text.Len()-at, at)
	}
	out.Write(text.Bytes())
	return out.Bytes()
}
