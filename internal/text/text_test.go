package text

import "testing"

func TestSize(t *testing.T) {
	for n, want := range map[int64]string{0: "0 B", 1023: "1023 B", 1024: "1.0 KiB", 1536: "1.5 KiB", 1 << 20: "1.0 MiB", 1<<20 - 1: "1.0 MiB", 5 << 40: "5.0 TiB"} {
		if got := Size(n); got != want {
			t.Errorf("%d: %s, want %s", n, got, want)
		}
	}
}

func TestVisible(t *testing.T) {
	for in, want := range map[string]string{
		"photos/playa ñ 日本.jpg": "photos/playa ñ 日本.jpg",
		"a\nb\tc\rd":            `a\nb\tc\rd`,
		"\x1b[31mred":           `\x1b[31mred`,
		"bad \xff byte":         `bad \xff byte`,
		"evil\u202egpj.exe":     `evil\u202egpj.exe`,
		"two\u2028lines":        `two\u2028lines`,
	} {
		if got := Visible(in); got != want {
			t.Errorf("%q: %s, want %s", in, got, want)
		}
	}
}

func TestCount(t *testing.T) {
	for n, want := range map[int64]string{0: "0 files", 1: "1 file", 2: "2 files", 999: "999 files", 1000: "1,000 files", 1234567: "1,234,567 files", -1234: "-1,234 files", -123: "-123 files"} {
		if got := Count(n, "file"); got != want {
			t.Errorf("%d: %s, want %s", n, got, want)
		}
	}
}
