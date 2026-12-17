package transfer

import (
	"fmt"
	"regexp"
	"strings"
)

// Filter chooses some names among the ones of a folder, or of a [Tree], by patterns:
//
//	*.jpg        files, or folders, of that name wherever they are
//	tmp/         the folders of that name, wherever they are
//	docs/*.md    from the folder on, because it has a slash: not docs/old/x.md
//	docs/**.md   ** goes through slashes: docs/old/x.md too
//
// A folder that matches takes all it has with it. The case of the letters counts.
type Filter struct {
	include, exclude []pattern
}

type pattern struct {
	re       *regexp.Regexp
	anywhere bool // it is for any element, not for the name from the folder on
	folder   bool // it is only for folders
}

// NewFilter returns a filter that takes what matches one of include, or all if there
// are none, except what matches one of exclude.
func NewFilter(include, exclude []string) (*Filter, error) {
	f := new(Filter)
	for _, set := range []struct {
		from []string
		to   *[]pattern
	}{{include, &f.include}, {exclude, &f.exclude}} {
		for _, s := range set.from {
			p, err := compile(s)
			if err != nil {
				return nil, err
			}
			*set.to = append(*set.to, p)
		}
	}
	return f, nil
}

func compile(s string) (pattern, error) {
	var p pattern
	body, folder := strings.CutSuffix(s, "/")
	p.folder = folder
	p.anywhere = !strings.Contains(body, "/")
	body = strings.TrimPrefix(body, "/")
	if body == "" {
		return p, fmt.Errorf("the pattern %q matches nothing", s)
	}
	var re strings.Builder
	for body != "" {
		switch {
		case strings.HasPrefix(body, "**"):
			re.WriteString(".*")
			body = body[2:]
			continue
		case body[0] == '*':
			re.WriteString("[^/]*")
		case body[0] == '?':
			re.WriteString("[^/]")
		default:
			n := strings.IndexAny(body, "*?")
			if n < 0 {
				n = len(body)
			}
			re.WriteString(regexp.QuoteMeta(body[:n]))
			body = body[n:]
			continue
		}
		body = body[1:]
	}
	var err error
	p.re, err = regexp.Compile(`(?s)^(?:` + re.String() + `)$`)
	return p, err
}

// Match tells whether the filter takes a name, which is written from the folder on and
// with slashes. A nil filter takes them all.
func (f *Filter) Match(name string) bool {
	if f == nil {
		return true
	}
	return (len(f.include) == 0 || matches(f.include, name)) && !matches(f.exclude, name)
}

func matches(patterns []pattern, name string) bool {
	for _, p := range patterns {
		// The name is tried, and each of the folders it is in.
		for start, i := 0, 0; i <= len(name); i++ {
			if i < len(name) && name[i] != '/' {
				continue
			}
			if i < len(name) || !p.folder {
				if p.anywhere && p.re.MatchString(name[start:i]) || !p.anywhere && p.re.MatchString(name[:i]) {
					return true
				}
			}
			start = i + 1
		}
	}
	return false
}
