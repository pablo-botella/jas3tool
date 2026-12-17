// Command iconfont draws the icons of the window as a font, so that they can go wherever
// there is text: in a cell of a table, in a button, in a menu. They take its size and its
// color.
//
// It writes icons.ttf, and icons.js with the character of each one. To run it again after
// changing a drawing:
//
//	go generate ./internal/desk
package main

import (
	"fmt"
	"os"
	"path/filepath"
	"strings"
)

func main() {
	if len(os.Args) != 2 {
		fmt.Fprintln(os.Stderr, "usage: iconfont folder")
		os.Exit(2)
	}
	font, script, err := build()
	if err == nil {
		err = os.WriteFile(filepath.Join(os.Args[1], "icons.ttf"), font, 0o666)
	}
	if err == nil {
		err = os.WriteFile(filepath.Join(os.Args[1], "icons.js"), script, 0o666)
	}
	if err != nil {
		fmt.Fprintln(os.Stderr, "error:", err)
		os.Exit(1)
	}
}

const (
	em        = 1024 // units of the font in what an icon is tall
	grid      = 16   // units of a drawing in the same
	descent   = 128  // how much of an icon goes under the line the text is on
	firstIcon = 0xE900
	firstBar  = 0xEA00
	bars      = 40 // the steps between nothing and a whole bar
	barWidth  = 5 * em
)

// build makes the font and the script that tells which character each icon is.
func build() (font, script []byte, err error) {
	glyphs := []glyph{{advance: em}} // the first one is for what the font does not have
	var js strings.Builder
	js.WriteString("\"use strict\";\n\n// Made by internal/iconfont: the character of each icon, in icons.ttf.\nconst signs = {\n")
	for i, d := range drawings {
		g := glyph{code: rune(firstIcon + i), advance: em}
		for _, s := range d.shapes {
			outlines, err := s.outlines()
			if err != nil {
				return nil, nil, fmt.Errorf("%s: %w", d.name, err)
			}
			for _, o := range outlines {
				g.contours = append(g.contours, scaled(o))
			}
		}
		glyphs = append(glyphs, g)
		fmt.Fprintf(&js, "  %q: \"\\u%04X\",\n", d.name, g.code)
	}
	fmt.Fprintf(&js, "};\n\n// A bar, which can have from 0 to %d parts of what is the longest one.\nconst bar = (parts) => String.fromCharCode(0x%X + parts);\nconst longestBar = %d;\n", bars, firstBar, bars)
	for i := range bars + 1 {
		g := glyph{code: rune(firstBar + i), advance: barWidth}
		if i > 0 {
			w := float64(barWidth) * float64(i) / bars
			g.contours = [][]point{{{0, 110}, {0, 590}, {w, 590}, {w, 110}}}
		}
		glyphs = append(glyphs, g)
	}
	return write("jas3tool icons", glyphs), []byte(js.String()), nil
}

// scaled takes an outline from a drawing, where down is more, to the font, where it is
// less.
func scaled(outline []point) []point {
	out := make([]point, len(outline))
	for i, p := range outline {
		out[i] = point{p.x * em / grid, em - descent - p.y*em/grid}
	}
	return out
}
