package transfer

import (
	"errors"
	"fmt"
	"io/fs"
	"iter"
	"mime"
	"os"
	"path"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"github.com/pablo-botella/jas3tool/s3client"
)

// Tree is a group of objects: the ones of a bucket whose keys begin with a prefix. With
// a prefix that ends in a slash it is what everybody calls a folder.
type Tree struct {
	Client         *s3client.Client
	Bucket, Prefix string
}

func (t Tree) String() string { return "s3://" + t.Bucket + "/" + t.Prefix }

// Into returns what says where each object of a tree goes when the tree is copied or
// moved to be another one. It is an error if the other is inside of this one, or is
// this one: what is copied would have to be copied again, without end. And it is for an
// object whose place is among the ones that are still to be moved, because the one that
// is there would be lost.
func (t Tree) Into(other Tree) (func(key string) (Object, error), error) {
	same := t.Bucket == other.Bucket && sameEndpoint(t.Client, other.Client)
	if same && strings.HasPrefix(other.Prefix, t.Prefix) {
		return nil, fmt.Errorf("%v is inside of %v", other, t)
	}
	return func(key string) (Object, error) {
		name, ok := strings.CutPrefix(key, t.Prefix)
		if !ok {
			return Object{}, fmt.Errorf("%q is not in %v", key, t)
		}
		to := Object{Client: other.Client, Bucket: other.Bucket, Key: other.Prefix + name}
		if same && strings.HasPrefix(to.Key, t.Prefix) {
			return Object{}, fmt.Errorf("its place, %v, is among the ones that are being taken from %v", to, t)
		}
		return to, nil
	}, nil
}

// Folder is a folder of this computer that objects are read into.
type Folder struct {
	Path string

	mu    sync.Mutex
	taken map[string]string
}

// Place returns the file for an object, given its name from the folder on, with
// slashes. Not every name a store admits can be the name of a file: some mean something
// else, some are not allowed, and some that are different there are the same file here.
// Those are errors, because the alternative is to write where nobody expects or over
// something else.
func (f *Folder) Place(name string) (string, error) {
	local, err := filepath.Localize(name)
	if err != nil || runtime.GOOS == "windows" && !windowsName(name) {
		return "", fmt.Errorf("%q cannot be the name of a file here", name)
	}
	file := filepath.Join(f.Path, local)
	if runtime.GOOS != "windows" && runtime.GOOS != "darwin" {
		return file, nil
	}
	f.mu.Lock()
	defer f.mu.Unlock()
	if f.taken == nil {
		f.taken = map[string]string{}
	}
	folded := strings.ToLower(name)
	if other, ok := f.taken[folded]; ok && other != name {
		return "", fmt.Errorf("%q would be the same file as %q here", name, other)
	}
	f.taken[folded] = name
	return file, nil
}

// windowsName tells whether Windows takes a name as it is, beyond what filepath looks
// at: what it does not admit, and the dots and spaces at the end, that it takes away.
func windowsName(name string) bool {
	for element := range strings.SplitSeq(name, "/") {
		if element != strings.TrimRight(element, ". ") || strings.ContainsAny(element, `<>"|?*`) ||
			strings.ContainsFunc(element, func(r rune) bool { return r < ' ' }) {
			return false
		}
	}
	return true
}

// File is a file of a folder that is going to be stored.
type File struct {
	Path     string // where it is
	Name     string // its name from the folder on, with slashes
	Size     int64
	Modified time.Time
}

// ErrNotFollowed is why something in a folder is left out: it leads somewhere else, or
// it has no content of its own.
var ErrNotFollowed = errors.New("it is not a file, nor a folder of its own")

// Files goes over all the files there are under a folder. What cannot be read, or is
// left out, comes with its error, and the rest goes on. A link to a file is a file; one
// to a folder is not followed, and neither are devices and the like.
func Files(root string) iter.Seq2[File, error] {
	return func(yield func(File, error) bool) {
		filepath.WalkDir(root, func(file string, d fs.DirEntry, err error) error {
			f := File{Path: file}
			if rel, rerr := filepath.Rel(root, file); rerr == nil {
				f.Name = filepath.ToSlash(rel)
			}
			switch {
			case err != nil:
			case d.IsDir():
				return nil
			case !utf8.ValidString(f.Name):
				err = errors.New("its name is not valid text")
			default:
				var fi fs.FileInfo
				if d.Type().IsRegular() {
					fi, err = d.Info()
				} else if fi, err = os.Stat(file); err == nil && !fi.Mode().IsRegular() {
					err = ErrNotFollowed
				}
				if err == nil {
					f.Size, f.Modified = fi.Size(), fi.ModTime()
				}
			}
			if !yield(f, err) {
				return filepath.SkipAll
			}
			if d != nil && d.IsDir() {
				return filepath.SkipDir // it could not be read
			}
			return nil
		})
	}
}

// lookAt is how much of something is enough to know what it is.
const lookAt = 64 << 10

// TypeOf returns the type of some content, by the first of the names whose extension
// says something, and by how it begins: text that is UTF-8 says so, because otherwise
// browsers take it for something older.
func TypeOf(head []byte, names ...string) string {
	kind := ""
	for _, name := range names {
		ext := strings.ToLower(path.Ext(strings.ReplaceAll(name, `\`, "/")))
		if kind = types[ext]; kind == "" {
			// What the system knows, without what it adds by itself.
			kind, _, _ = strings.Cut(mime.TypeByExtension(ext), ";")
		}
		if kind != "" {
			break
		}
	}
	if kind == "" {
		return "application/octet-stream"
	}
	if strings.HasPrefix(kind, "text/") && isUTF8(head) {
		kind += "; charset=utf-8"
	}
	return kind
}

// isUTF8 tells whether the beginning of something is UTF-8. It may end in the middle of
// a character.
func isUTF8(head []byte) bool {
	if len(head) == lookAt {
		for i := 1; i < utf8.UTFMax && i <= len(head); i++ {
			if b := head[len(head)-i]; utf8.RuneStart(b) {
				if !utf8.FullRune(head[len(head)-i:]) {
					head = head[:len(head)-i]
				}
				break
			}
		}
	}
	return utf8.Valid(head)
}

// types are the ones that matter to whoever reads objects with a browser, and the usual
// ones. The same file gets the same type on every computer: what the system says
// depends on the programs it has.
var types = map[string]string{
	".html": "text/html", ".htm": "text/html", ".xhtml": "application/xhtml+xml",
	".css": "text/css", ".js": "text/javascript", ".mjs": "text/javascript",
	".json": "application/json", ".map": "application/json", ".jsonl": "application/jsonl",
	".webmanifest": "application/manifest+json", ".wasm": "application/wasm",
	".xml": "text/xml", ".txt": "text/plain", ".log": "text/plain", ".ini": "text/plain",
	".md": "text/markdown", ".csv": "text/csv", ".tsv": "text/tab-separated-values",
	".ics": "text/calendar", ".vcf": "text/vcard", ".vtt": "text/vtt",
	".yaml": "application/yaml", ".yml": "application/yaml", ".toml": "application/toml",

	".png": "image/png", ".jpg": "image/jpeg", ".jpeg": "image/jpeg", ".gif": "image/gif",
	".webp": "image/webp", ".avif": "image/avif", ".svg": "image/svg+xml", ".ico": "image/x-icon",
	".bmp": "image/bmp", ".tif": "image/tiff", ".tiff": "image/tiff", ".heic": "image/heic",

	".mp4": "video/mp4", ".m4v": "video/mp4", ".webm": "video/webm", ".mov": "video/quicktime",
	".mkv": "video/matroska", ".avi": "video/x-msvideo", ".mpg": "video/mpeg", ".mpeg": "video/mpeg",
	".ts": "video/mp2t", ".m3u8": "application/vnd.apple.mpegurl", ".mpd": "application/dash+xml",
	".mp3": "audio/mpeg", ".m4a": "audio/mp4", ".aac": "audio/aac", ".ogg": "audio/ogg",
	".opus": "audio/ogg", ".wav": "audio/wav", ".flac": "audio/flac", ".mid": "audio/midi",

	".woff": "font/woff", ".woff2": "font/woff2", ".ttf": "font/ttf", ".otf": "font/otf",
	".eot": "application/vnd.ms-fontobject",

	".pdf": "application/pdf", ".rtf": "application/rtf", ".epub": "application/epub+zip",
	".doc": "application/msword", ".xls": "application/vnd.ms-excel", ".ppt": "application/vnd.ms-powerpoint",
	".docx": "application/vnd.openxmlformats-officedocument.wordprocessingml.document",
	".xlsx": "application/vnd.openxmlformats-officedocument.spreadsheetml.sheet",
	".pptx": "application/vnd.openxmlformats-officedocument.presentationml.presentation",
	".odt":  "application/vnd.oasis.opendocument.text", ".ods": "application/vnd.oasis.opendocument.spreadsheet",

	".zip": "application/zip", ".gz": "application/gzip", ".tgz": "application/gzip", ".tar": "application/x-tar",
	".7z": "application/x-7z-compressed", ".rar": "application/vnd.rar", ".bz2": "application/x-bzip2",
	".xz": "application/x-xz", ".zst": "application/zstd", ".jar": "application/java-archive",
	".apk": "application/vnd.android.package-archive", ".iso": "application/x-iso9660-image",
	".exe": "application/vnd.microsoft.portable-executable", ".dll": "application/vnd.microsoft.portable-executable",
	".msi": "application/x-msi", ".bin": "application/octet-stream", ".dat": "application/octet-stream",
	".sql": "application/sql", ".db": "application/octet-stream", ".bak": "application/octet-stream",
}
