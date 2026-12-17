package main

import (
	"errors"
	"fmt"
	"math"
	"slices"
	"strconv"
)

type point struct{ x, y float64 }

func (a point) add(b point) point     { return point{a.x + b.x, a.y + b.y} }
func (a point) sub(b point) point     { return point{a.x - b.x, a.y - b.y} }
func (a point) by(k float64) point    { return point{a.x * k, a.y * k} }
func (a point) cross(b point) float64 { return a.x*b.y - a.y*b.x }
func (a point) dot(b point) float64   { return a.x*b.x + a.y*b.y }
func (a point) size() float64         { return math.Hypot(a.x, a.y) }

// shape is a piece of an icon: what a path encloses, or the line it follows.
type shape struct {
	path  string
	width float64 // of the line; 0 is what it encloses
	hole  bool    // it is taken away from what was there
}

func area(path string) shape                { return shape{path: path} }
func line(width float64, path string) shape { return shape{path: path, width: width} }
func hole(width float64, path string) shape { return shape{path: path, width: width, hole: true} }

func ellipse(cx, cy, rx, ry float64) string {
	return fmt.Sprintf("M%g %ga%g %g 0 1 0 %g 0a%g %g 0 1 0 %g 0z", cx-rx, cy, rx, ry, 2*rx, rx, ry, -2*rx)
}

func dot(cx, cy, r float64) shape              { return area(ellipse(cx, cy, r, r)) }
func ring(width, cx, cy, rx, ry float64) shape { return line(width, ellipse(cx, cy, rx, ry)) }

// outlines are what the shape covers, as polygons. The ones of what is inside go around
// one way, and the ones of holes the other.
func (s shape) outlines() ([][]point, error) {
	parts, err := parse(s.path)
	if err != nil {
		return nil, err
	}
	var out [][]point
	for _, p := range parts {
		if s.width == 0 {
			out = append(out, turned(p.points, true))
			continue
		}
		if !p.closed {
			out = append(out, turned(around(p.points, s.width/2), !s.hole))
			continue
		}
		points := turned(p.points, true)
		out = append(out, turned(beside(points, s.width/2), !s.hole))
		slices.Reverse(points)
		out = append(out, turned(beside(points, s.width/2), s.hole))
	}
	return out, nil
}

// turned makes a polygon go around one way or the other.
func turned(points []point, one bool) []point {
	sum := 0.0
	for i, p := range points {
		sum += p.cross(points[(i+1)%len(points)])
	}
	if (sum > 0) != one {
		points = slices.Clone(points)
		slices.Reverse(points)
	}
	return points
}

// around is what there is at some distance of a line that does not close, with its ends
// rounded.
func around(points []point, r float64) []point {
	// The line there and back is a closed one, with two turns of 180 degrees.
	loop := slices.Clone(points)
	for i := len(points) - 2; i > 0; i-- {
		loop = append(loop, points[i])
	}
	return beside(loop, r)
}

// beside is what there is at some distance of a polygon, at its right as it goes.
func beside(points []point, r float64) []point {
	var out []point
	n := len(points)
	for i, p := range points {
		before := p.sub(points[(i+n-1)%n])
		after := points[(i+1)%n].sub(p)
		before, after = before.by(1/before.size()), after.by(1/after.size())
		from, to := point{before.y, -before.x}, point{after.y, -after.x}
		turn := math.Atan2(before.cross(after), before.dot(after))
		if math.Abs(math.Abs(turn)-math.Pi) < 1e-6 {
			turn = math.Pi // the end of the line: around it, by the outside
		}
		if turn <= 0 { // towards this side: where the two parallels meet
			out = append(out, p.add(from.add(to).by(r/(1+from.dot(to)))))
			continue
		}
		steps := int(math.Ceil(turn / (math.Pi / 10)))
		for s := range steps + 1 {
			sin, cos := math.Sincos(turn * float64(s) / float64(steps))
			out = append(out, p.add(point{from.x*cos - from.y*sin, from.x*sin + from.y*cos}.by(r)))
		}
	}
	return out
}

type part struct {
	points []point
	closed bool
}

// curveSteps is how many pieces a curve is made of.
const curveSteps = 10

// parse reads the path of an SVG: all its commands, but the curves of second degree.
func parse(path string) ([]part, error) {
	var parts []part
	var at, start, control point
	add := func(p point) {
		last := &parts[len(parts)-1]
		if p.sub(last.points[len(last.points)-1]).size() > 1e-6 {
			last.points = append(last.points, p)
		}
		at = p
	}
	s := scanner{text: path}
	command := byte(0)
	for {
		c, ok := s.command()
		if !ok && s.done() {
			break
		}
		if ok {
			command = c
		} else if command == 'M' { // more points are lines
			command = 'L'
		} else if command == 'm' {
			command = 'l'
		}
		origin := point{}
		if command >= 'a' {
			origin = at
		}
		if command != 'M' && command != 'm' && len(parts) == 0 {
			return nil, errors.New("it does not begin with a move")
		}
		next := func() point { return point{s.number(), s.number()}.add(origin) }
		before := control
		control = point{math.NaN(), 0}
		switch command {
		case 'M', 'm':
			at = next()
			start = at
			parts = append(parts, part{points: []point{at}})
		case 'L', 'l':
			add(next())
		case 'H', 'h':
			add(point{s.number() + origin.x, at.y})
		case 'V', 'v':
			add(point{at.x, s.number() + origin.y})
		case 'C', 'c', 'S', 's':
			a := at
			b := at
			if command == 'C' || command == 'c' {
				b = next()
			} else if !math.IsNaN(before.x) {
				b = at.add(at.sub(before))
			}
			c, d := next(), next()
			for i := 1; i <= curveSteps; i++ {
				t := float64(i) / curveSteps
				u := 1 - t
				add(a.by(u * u * u).add(b.by(3 * u * u * t)).add(c.by(3 * u * t * t)).add(d.by(t * t * t)))
			}
			control = c
		case 'A', 'a':
			rx, ry, tilt := s.number(), s.number(), s.number()
			large, sweep := s.flag(), s.flag()
			for _, p := range arc(at, rx, ry, tilt, large, sweep, next()) {
				add(p)
			}
		case 'Z', 'z':
			last := &parts[len(parts)-1]
			last.closed = true
			if n := len(last.points); n > 1 && last.points[n-1].sub(last.points[0]).size() < 1e-6 {
				last.points = last.points[:n-1]
			}
			at = start
			command = 0
		default:
			return nil, fmt.Errorf("%q is not a command of a path", command)
		}
		if s.err != nil {
			return nil, s.err
		}
	}
	for _, p := range parts {
		if len(p.points) < 2 {
			return nil, errors.New("a part has nothing but a point")
		}
	}
	return parts, nil
}

// arc are the points of an arc of an ellipse, as the SVG recommendation finds them.
func arc(from point, rx, ry, tilt float64, large, sweep bool, to point) []point {
	sin, cos := math.Sincos(tilt * math.Pi / 180)
	half := from.sub(to).by(.5)
	p := point{cos*half.x + sin*half.y, -sin*half.x + cos*half.y}
	if k := p.x*p.x/(rx*rx) + p.y*p.y/(ry*ry); k > 1 { // it is too small to get there
		rx, ry = rx*math.Sqrt(k), ry*math.Sqrt(k)
	}
	k := math.Sqrt(max(0, (rx*rx*ry*ry-rx*rx*p.y*p.y-ry*ry*p.x*p.x)/(rx*rx*p.y*p.y+ry*ry*p.x*p.x)))
	if large == sweep {
		k = -k
	}
	c := point{k * rx * p.y / ry, -k * ry * p.x / rx}
	center := point{cos*c.x - sin*c.y, sin*c.x + cos*c.y}.add(from.add(to).by(.5))
	begin := math.Atan2((p.y-c.y)/ry, (p.x-c.x)/rx)
	end := math.Atan2((-p.y-c.y)/ry, (-p.x-c.x)/rx)
	turn := end - begin
	if sweep && turn < 0 {
		turn += 2 * math.Pi
	} else if !sweep && turn > 0 {
		turn -= 2 * math.Pi
	}
	steps := int(math.Ceil(math.Abs(turn) / (math.Pi / 16)))
	var out []point
	for i := 1; i < steps; i++ {
		s, c := math.Sincos(begin + turn*float64(i)/float64(steps))
		x, y := rx*c, ry*s
		out = append(out, point{cos*x - sin*y, sin*x + cos*y}.add(center))
	}
	return append(out, to)
}

// scanner reads what a path is made of.
type scanner struct {
	text string
	err  error
}

func (s *scanner) space() {
	for s.text != "" && (s.text[0] == ' ' || s.text[0] == ',') {
		s.text = s.text[1:]
	}
}

func (s *scanner) done() bool { s.space(); return s.text == "" }

func (s *scanner) command() (byte, bool) {
	if s.done() || (s.text[0]|0x20) < 'a' || (s.text[0]|0x20) > 'z' {
		return 0, false
	}
	c := s.text[0]
	s.text = s.text[1:]
	return c, true
}

func (s *scanner) number() float64 {
	s.space()
	i, point := 0, false
	for ; i < len(s.text); i++ {
		c := s.text[i]
		if c == '.' && !point {
			point = true
		} else if (c != '-' || i > 0) && (c < '0' || c > '9') {
			break
		}
	}
	n, err := strconv.ParseFloat(s.text[:i], 64)
	if err != nil && s.err == nil {
		s.err = fmt.Errorf("there is no number at %q", s.text)
	}
	s.text = s.text[i:]
	return n
}

func (s *scanner) flag() bool {
	s.space()
	if s.text == "" || (s.text[0] != '0' && s.text[0] != '1') {
		s.err = fmt.Errorf("there is no flag at %q", s.text)
		return false
	}
	one := s.text[0] == '1'
	s.text = s.text[1:]
	return one
}
