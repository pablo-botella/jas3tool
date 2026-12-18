package main

import (
	"bytes"
	"errors"
	"path/filepath"
	"runtime"
	"strings"
	"testing"

	"github.com/pablo-botella/jas3tool/internal/desk"
	"github.com/pablo-botella/quevu/qui"
)

func TestNumbers(t *testing.T) {
	for _, c := range []struct {
		n     int64
		plain string
		files string
	}{
		{0, "0", "0 files"}, {1, "1", "1 file"}, {2, "2", "2 files"}, {999, "999", "999 files"},
		{1000, "1,000", "1,000 files"}, {1234567, "1,234,567", "1,234,567 files"}, {-1234, "-1,234", "-1,234 files"},
	} {
		if got := thousands(c.n); got != c.plain {
			t.Errorf("thousands(%d) = %q, want %q", c.n, got, c.plain)
		}
		if got := count(c.n, "file"); got != c.files {
			t.Errorf("count(%d) = %q, want %q", c.n, got, c.files)
		}
	}
}

func TestTimeLeft(t *testing.T) {
	for s, want := range map[int64]string{
		0: "0 s left", 59: "59 s left", 60: "1 min left", 89: "1 min left", 90: "2 min left",
		3569: "59 min left", 3570: "1 h 0 min left", 3600: "1 h 0 min left", 5400: "1 h 30 min left",
		7199: "2 h 0 min left", 90000: "25 h 0 min left",
	} {
		if got := timeLeft(s); got != want {
			t.Errorf("timeLeft(%d) = %q, want %q", s, got, want)
		}
	}
}

func TestSentence(t *testing.T) {
	for in, want := range map[string]string{
		"it is not there": "It is not there.", "It is.": "It is.", "x": "X.", "": "",
	} {
		if got := sentence(errors.New(in)); got != want {
			t.Errorf("sentence(%q) = %q, want %q", in, got, want)
		}
	}
}

func TestProgress(t *testing.T) {
	const mib = 1 << 20
	for _, c := range []struct {
		b    desk.BatchState
		want string
	}{
		{desk.BatchState{}, "nothing done yet"},
		{desk.BatchState{Jobs: 1, Size: 10 * mib, Moved: 5 * mib}, "5.0 MiB of 10.0 MiB"},
		{
			desk.BatchState{Jobs: 2, Done: 1, Size: 3 * mib, Moved: 2 * mib, Left: 3, Running: []desk.JobState{{Name: "b.zip"}}},
			"1 of 2, 2.0 MiB of 3.0 MiB, 3 s left, now b.zip",
		},
		{
			desk.BatchState{Jobs: 1500, Done: 1200, Failed: 3, Skipped: 7, Running: []desk.JobState{{Name: "a\nb", Note: "again"}}},
			`1,210 of 1,500, 3 failed, now a\nb (again)`, // a name says what is in it, as text.Visible does
		},
	} {
		if got := progress(c.b); got != c.want {
			t.Errorf("progress(%+v) = %q, want %q", c.b, got, c.want)
		}
	}
}

func TestOutcome(t *testing.T) {
	for _, c := range []struct {
		b    desk.BatchState
		want string
	}{
		{desk.BatchState{}, "finished"},
		{desk.BatchState{Done: 2, Moved: 1536}, "finished: 2 done, 1.5 KiB"},
		{desk.BatchState{Done: 1000, Skipped: 1, Canceled: 2, Failed: 3}, "finished: 1,000 done, 1 already there, 2 canceled, 3 failed"},
	} {
		if got := outcome(c.b); got != c.want {
			t.Errorf("outcome(%+v) = %q, want %q", c.b, got, c.want)
		}
	}
}

// labels are what the buttons of a row say.
func labels(s qui.State) string {
	var out []string
	for _, v := range s.Verbs {
		out = append(out, v.Label)
	}
	return strings.Join(out, ",")
}

func TestQueueState(t *testing.T) {
	w := &work{}
	going := []desk.BatchState{{ID: 1, Running: []desk.JobState{{Name: "x"}}}}
	for _, c := range []struct {
		l             desk.LineState
		color         qui.Color
		blink, hollow bool
		text, verbs   string
	}{
		{desk.LineState{Name: "q"}, qui.Gray, false, true, "nothing to do", "Pause,Log"},
		{desk.LineState{Name: "q", Batches: []desk.BatchState{{ID: 1}}}, qui.Blue, false, false, "about to begin", "Pause,Log"},
		{desk.LineState{Name: "q", Batches: going, Rate: 2 << 20}, qui.Blue, true, false, "at work, 2.0 MiB/s", "Pause,Log"},
		{desk.LineState{Name: "q", Waiting: "the store is busy", Until: 7}, qui.Amber, true, false, "waiting 7 s: the store is busy", "Try now,Pause,Log"},
		{desk.LineState{Name: "q", Paused: true}, qui.Amber, false, false, "paused", "Go on,Log"},
		{desk.LineState{Name: "q", Paused: true, Left: true}, qui.Amber, false, false, "paused, with work left from the last time", "Go on,Log"},
		{desk.LineState{Name: "q", Dead: "the disk is full"}, qui.Red, false, false, "stopped: the disk is full", "Log"},
	} {
		s := w.queueState(c.l)
		if s.Color != c.color || s.Blink != c.blink || s.Hollow != c.hollow || s.Text != c.text || labels(s) != c.verbs {
			t.Errorf("queueState(%+v) = %v %t %t %q %q, want %v %t %t %q %q", c.l, s.Color, s.Blink, s.Hollow, s.Text, labels(s),
				c.color, c.blink, c.hollow, c.text, c.verbs)
		}
	}
}

func TestBatchState(t *testing.T) {
	w := &work{}
	l := desk.LineState{Name: "q"}
	paused := desk.LineState{Name: "q", Paused: true}
	running := []desk.JobState{{Name: "x"}}
	for _, c := range []struct {
		l             desk.LineState
		b             desk.BatchState
		color         qui.Color
		blink, hollow bool
		text, verbs   string
	}{
		{l, desk.BatchState{Finished: true, Done: 2}, qui.Green, false, false, "finished: 2 done", "Remove"},
		{l, desk.BatchState{Finished: true, Done: 1, Canceled: 1}, qui.Gray, false, false, "finished: 1 done, 1 canceled", "Try again,Remove"},
		{l, desk.BatchState{Finished: true, Failed: 1}, qui.Red, false, false, "finished: 1 failed", "See why,Try again,Remove"},
		{l, desk.BatchState{Jobs: 1}, qui.Gray, false, true, "waiting its turn: nothing done yet", "Cancel"},
		{paused, desk.BatchState{Jobs: 1, Running: running}, qui.Gray, false, true, "paused: now x", "Cancel"},
		{l, desk.BatchState{Jobs: 1, Running: running}, qui.Blue, true, false, "now x", "Cancel"},
		{l, desk.BatchState{Jobs: 3, Failed: 1, Running: running}, qui.Red, true, false, "1 of 3, 1 failed, now x", "See why,Cancel"},
	} {
		s := w.batchState(c.l, c.b)
		if s.Color != c.color || s.Blink != c.blink || s.Hollow != c.hollow || s.Text != c.text || labels(s) != c.verbs {
			t.Errorf("batchState(%+v) = %v %t %t %q %q, want %v %t %t %q %q", c.b, s.Color, s.Blink, s.Hollow, s.Text, labels(s),
				c.color, c.blink, c.hollow, c.text, c.verbs)
		}
	}
}

func TestDescribe(t *testing.T) {
	a := qui.State{Color: qui.Blue, Text: "at work", Verbs: []qui.Verb{{Label: "Pause"}}}
	b := a
	b.Verbs = []qui.Verb{{Label: "Pause", Disabled: true}}
	if describe(a) == describe(b) {
		t.Errorf("a button that is disabled is not told apart: %s", describe(a))
	}
	if describe(a) != describe(qui.State{Color: qui.Blue, Text: "at work", Verbs: []qui.Verb{{Label: "Pause", Do: func() {}}}}) {
		t.Error("what a button does changes what is shown")
	}
}

func TestParse(t *testing.T) {
	t.Setenv(envCredentials, "")
	t.Setenv(envState, "")
	dir := t.TempDir()
	o, err := parse([]string{"-credentials", filepath.Join(dir, "c.json"), "-state", dir, "-devtools"}, &bytes.Buffer{})
	if err != nil || o.credentials != filepath.Join(dir, "c.json") || o.state != dir || !o.devTools {
		t.Errorf("with options: %+v %v", o, err)
	}

	t.Setenv(envCredentials, filepath.Join(dir, "env.json"))
	t.Setenv(envState, filepath.Join(dir, "env"))
	if o, err = parse(nil, &bytes.Buffer{}); err != nil || o.credentials != filepath.Join(dir, "env.json") || o.state != filepath.Join(dir, "env") {
		t.Errorf("from the environment: %+v %v", o, err)
	}
	if o, err = parse([]string{"-state", dir}, &bytes.Buffer{}); err != nil || o.state != dir {
		t.Errorf("an option goes before the environment: %+v %v", o, err)
	}

	var said bytes.Buffer
	if _, err = parse([]string{"something"}, &said); err == nil || !strings.Contains(said.String(), "Usage: jas3gui") {
		t.Errorf("an argument: %v\n%s", err, said.String())
	}
}

func TestRunWithoutWindow(t *testing.T) {
	var out, errs bytes.Buffer
	if code := run([]string{"-version"}, &out, &errs); code != exitOK || out.String() != "jas3gui "+version()+"\n" {
		t.Errorf("-version: %d %q %q", code, out.String(), errs.String())
	}
	out.Reset()
	errs.Reset()
	if code := run([]string{"-h"}, &out, &errs); code != exitOK || !strings.Contains(errs.String(), "-credentials file") {
		t.Errorf("-h: %d %q", code, errs.String())
	}
	errs.Reset()
	if code := run([]string{"-no-such-thing"}, &out, &errs); code != exitUsage {
		t.Errorf("a wrong option: %d %q", code, errs.String())
	}
}

func TestStateFolder(t *testing.T) {
	dir := t.TempDir()
	switch runtime.GOOS {
	case "windows":
		t.Setenv("LocalAppData", dir)
	case "darwin", "ios":
		t.Skip("it is the folder of the configuration of the system")
	default:
		t.Setenv("XDG_STATE_HOME", dir)
	}
	if got, err := stateFolder(); err != nil || got != filepath.Join(dir, "jas3tool") {
		t.Errorf("stateFolder() = %q %v, want it in %s", got, err, dir)
	}
	if runtime.GOOS != "windows" {
		t.Setenv("XDG_STATE_HOME", "relative/is/not/taken")
		t.Setenv("HOME", dir)
		if got, err := stateFolder(); err != nil || got != filepath.Join(dir, ".local", "state", "jas3tool") {
			t.Errorf("without a good XDG_STATE_HOME: %q %v", got, err)
		}
	}
}
