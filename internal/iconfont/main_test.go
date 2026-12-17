package main

import (
	"bytes"
	"encoding/binary"
	"os"
	"path/filepath"
	"testing"
)

// The font that goes in the program has to be the one that the drawings make.
func TestFresh(t *testing.T) {
	font, script, err := build()
	if err != nil {
		t.Fatal(err)
	}
	for name, want := range map[string][]byte{"icons.ttf": font, "icons.js": script} {
		got, err := os.ReadFile(filepath.Join("..", "desk", "page", name))
		if err != nil {
			t.Fatal(err)
		}
		if !bytes.Equal(bytes.ReplaceAll(got, []byte("\r\n"), []byte("\n")), want) && !bytes.Equal(got, want) {
			t.Errorf("%s is not what the drawings make: go generate ./internal/desk", name)
		}
	}
}

func TestFont(t *testing.T) {
	font, _, err := build()
	if err != nil {
		t.Fatal(err)
	}
	if got := sum(font); got != 0xB1B0AFBA {
		t.Errorf("the sum of the font is %X", got)
	}
	tables := int(binary.BigEndian.Uint16(font[4:]))
	end := 12 + 16*tables
	for i := range tables {
		entry := font[12+16*i:]
		offset, size := int(binary.BigEndian.Uint32(entry[8:])), int(binary.BigEndian.Uint32(entry[12:]))
		if offset != end {
			t.Errorf("%s is at %d, want %d", entry[:4], offset, end)
		}
		end = offset + (size+3)&^3
	}
	if end != len(font) {
		t.Errorf("the tables end at %d of %d", end, len(font))
	}
}

func TestParse(t *testing.T) {
	for path, want := range map[string][]point{
		"M1 2l3-1":              {{1, 2}, {4, 1}},
		"M1.5.5h2V3z":           {{1.5, .5}, {3.5, .5}, {3.5, 3}},
		"m1 1 1 1 1 0":          {{1, 1}, {2, 2}, {3, 2}},
		"M0 0L1,0 1,1 0,1 0,0z": {{0, 0}, {1, 0}, {1, 1}, {0, 1}},
	} {
		parts, err := parse(path)
		if err != nil || len(parts) != 1 {
			t.Errorf("%s: %v, %v", path, parts, err)
			continue
		}
		got := parts[0].points
		if len(got) != len(want) {
			t.Errorf("%s is %v, want %v", path, got, want)
			continue
		}
		for i := range got {
			if got[i].sub(want[i]).size() > 1e-9 {
				t.Errorf("%s is %v, want %v", path, got, want)
				break
			}
		}
	}
	for _, path := range []string{"", "L1 1", "M1", "M1 1", "M0 0q1 1 2 2", "M0 0a1 1 0 2 1 1 1"} {
		if parts, err := parse(path); err == nil && len(parts) > 0 {
			t.Errorf("%q is %v", path, parts)
		}
	}
}

// What is at some distance of a line covers what it has to, and nothing else.
func TestAround(t *testing.T) {
	area := func(points []point) float64 {
		total := 0.0
		for i, p := range points {
			total += p.cross(points[(i+1)%len(points)]) / 2
		}
		return total
	}
	got := area(turned(around([]point{{0, 0}, {10, 0}}, 1), true))
	if got < 20+3.05 || got > 20+3.15 { // a rectangle and two halves of a circle
		t.Errorf("a straight line covers %g", got)
	}
	square := []point{{0, 0}, {10, 0}, {10, 10}, {0, 10}}
	if got := area(beside(square, 1)); got < 140+3.05 || got > 140+3.15 {
		t.Errorf("around a square there are %g", got)
	}
	if got := area(beside([]point{{0, 10}, {10, 10}, {10, 0}, {0, 0}}, 1)); got > -63.99 || got < -64.01 {
		t.Errorf("inside a square there are %g", got)
	}
}
