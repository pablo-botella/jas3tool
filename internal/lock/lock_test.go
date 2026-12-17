package lock

import (
	"errors"
	"os"
	"path/filepath"
	"runtime"
	"testing"
)

func TestFile(t *testing.T) {
	path := filepath.Join(t.TempDir(), "x")
	open := func() *os.File {
		f, err := os.OpenFile(path, os.O_CREATE|os.O_RDWR, 0o600)
		if err != nil {
			t.Fatal(err)
		}
		t.Cleanup(func() { f.Close() })
		return f
	}
	one, two := open(), open()
	if err := File(one); err != nil {
		t.Fatal(err)
	}
	if err := File(two); !errors.Is(err, ErrTaken) && runtime.GOOS != "plan9" {
		t.Errorf("the second one: %v", err)
	}
	// Whoever has no lock can still read and write.
	if _, err := two.WriteString("hello"); err != nil {
		t.Error(err)
	}
	one.Close()
	if err := File(two); err != nil {
		t.Errorf("when it was free: %v", err)
	}
}
