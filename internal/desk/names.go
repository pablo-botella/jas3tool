package desk

import (
	"path"
	"strings"
	"unicode"
	"unicode/utf8"
)

// letters has, from U+00C0 to U+017F, the letter that there is under each one.
var letters = []rune("aaaaaaaceeeeiiiidnooooo×ouuuuytsaaaaaaaceeeeiiiidnooooo÷ouuuuyty" +
	"aaaaaaccccccccddddeeeeeeeeeegggggggghhhhiiiiiiiiiiiijjkkklllllll" +
	"lllnnnnnnnnnoooooooorrrrrrssssssssttttttuuuuuuuuuuuuwwyyyzzzzzzs")

// fold leaves a text without capitals and accents, for which nobody looks a name up.
func fold(s string) string {
	for i := range len(s) {
		if c := s[i]; c >= 0x80 || 'A' <= c && c <= 'Z' {
			return strings.Map(foldRune, s)
		}
	}
	return s
}

func foldRune(r rune) rune {
	switch {
	case r < 0x80:
		if 'A' <= r && r <= 'Z' {
			r += 'a' - 'A'
		}
		return r
	case r >= 0xC0 && int(r) < 0xC0+len(letters):
		return letters[r-0xC0]
	case r >= 0x300 && r < 0x370: // an accent by itself
		return -1
	default:
		return unicode.ToLower(r)
	}
}

// sortKey is what a name is compared by, as a string of bytes: without capitals and
// accents, and with the numbers by what they are worth, so that "photo 9" goes before
// "photo 10".
func sortKey(name string) string {
	name = fold(name)
	if !strings.ContainsAny(name, "0123456789") {
		return name
	}
	var sb strings.Builder
	sb.Grow(len(name) + 8)
	for i := 0; i < len(name); {
		if name[i] < '0' || name[i] > '9' {
			sb.WriteByte(name[i])
			i++
			continue
		}
		end := i
		for end < len(name) && name[end] >= '0' && name[end] <= '9' {
			end++
		}
		number := strings.TrimLeft(name[i:end], "0")
		sb.Write([]byte{'0', byte(len(number) >> 8), byte(len(number))}) // the longer, the larger
		sb.WriteString(number)
		i = end
	}
	return sb.String()
}

// matcher tells which names are looked for: the ones that have a text somewhere or, if
// there are wildcards in it, the ones that are like that from the beginning to the end.
func matcher(text string) func(name string) bool {
	text = fold(strings.TrimSpace(text))
	if !strings.ContainsAny(text, "*?") {
		return func(name string) bool { return strings.Contains(fold(name), text) }
	}
	return func(name string) bool { return glob(text, fold(strings.TrimSuffix(name, "/"))) }
}

// glob tells whether a text is like a pattern, where * is anything and ? any character.
func glob(pattern, s string) bool {
	star, from := -1, 0 // where the last * is, and what it takes up to
	p, i := 0, 0
	for i < len(s) {
		if p < len(pattern) && pattern[p] == '*' {
			star, from = p, i
			p++
			continue
		}
		_, size := utf8.DecodeRuneInString(s[i:])
		if p < len(pattern) {
			if pattern[p] == '?' {
				p, i = p+1, i+size
				continue
			}
			if strings.HasPrefix(pattern[p:], s[i:i+size]) {
				p, i = p+size, i+size
				continue
			}
		}
		if star < 0 {
			return false
		}
		_, size = utf8.DecodeRuneInString(s[from:]) // the last * takes one more
		from += size
		p, i = star+1, from
	}
	return strings.Trim(pattern[p:], "*") == ""
}

// The kinds of objects that have an icon of their own, by the end of their names.
var kinds = map[string]string{}

func init() {
	for kind, ends := range map[string]string{
		"picture": "jpg jpeg png gif webp avif svg bmp ico tif tiff heic raw",
		"sound":   "mp3 wav flac ogg m4a aac opus",
		"film":    "mp4 mkv mov avi webm m4v mpg mpeg",
		"pack":    "zip gz tgz bz2 xz zst 7z rar tar jar iso blob",
		"text":    "txt md json xml csv log yaml yml toml ini conf htm html css js ts go c h py rs sh bat ps1 sql prg doc docx odt pdf rtf",
	} {
		for end := range strings.FieldsSeq(ends) {
			kinds["."+end] = kind
		}
	}
}

// kindOf is the kind of an object by its name, which is all that is known of it in a list.
func kindOf(name string) string {
	if kind, ok := kinds[strings.ToLower(path.Ext(name))]; ok {
		return kind
	}
	return "file"
}
