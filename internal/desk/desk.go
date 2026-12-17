// Package desk is what is behind the window of jas3gui: the stores and what there is in
// them, the work that is going on, and what has to be asked to do it.
//
// It has no window. What it shows is a web page, the one [Desk.Handler] serves, and what
// it asks goes through [Dialogs], so all of it can be used, and tested, without one.
package desk

import (
	"context"
	"database/sql"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/url"
	"os"
	"path/filepath"
	"strings"
	"sync"
	"sync/atomic"

	_ "modernc.org/sqlite" // the driver of the database

	"github.com/pablo-botella/jas3tool/internal/lock"
	"github.com/pablo-botella/jas3tool/profiles"
	"github.com/pablo-botella/jas3tool/queue"
	"github.com/pablo-botella/jas3tool/transfer"
)

// Options is what a Desk needs from whoever has the window.
type Options struct {
	// Credentials is the file with the profiles. It need not be there yet.
	Credentials string
	// Folder is where it keeps what outlives it: the work and the settings. It is made
	// if it is not there.
	Folder string
	// Ask is how it asks the user.
	Ask Dialogs
	// Log returns where what is said of the work of a queue goes. nil is nowhere.
	Log func(queue string) io.Writer
	// Show brings the tab of the work to the front, if there is one.
	Show func()
	// UserAgent is what the program says it is.
	UserAgent string
}

// ErrOpen is why a Desk cannot be opened: the same folder is for one at a time.
var ErrOpen = errors.New("jas3gui is already open")

// Desk is the program without its window. It is safe for concurrent use.
type Desk struct {
	opt   Options
	lock  *os.File
	db    *sql.DB
	mover atomic.Pointer[transfer.Mover]

	// The three queues, and in this order all together.
	uploads, downloads, changes *line
	lines                       []*line

	ctx  context.Context
	stop context.CancelCauseFunc
	work sync.WaitGroup
	gate sync.Mutex // of work: nothing begins once it is being waited for

	mu       sync.Mutex
	file     *profiles.File // as it was read the last time
	stamp    string         // what the file was like then
	clients  map[string]client
	keeps    map[string]keeping // which buckets keep versions
	settings Settings
	views    map[string]*slot // what the pages have open, by the name they gave it
	held     *held            // what was copied, or cut
	talks    map[string]*talk // the ones that wait for an answer of the page
}

// Settings are what the user can choose.
type Settings struct {
	Files   int     // how many files, or objects, go at once in each queue
	Streams int     // how many requests with data go at once, among all
	PartMiB int     // how much goes in each one, of what is large
	Limit   float64 // how many MiB a second go at most; 0 is as many as there can be
}

var defaults = Settings{Files: 4, Streams: transfer.DefaultStreams, PartMiB: transfer.DefaultPartSize >> 20}

func (s Settings) mover() (*transfer.Mover, error) {
	return transfer.New(transfer.Options{Streams: s.Streams, PartSize: int64(s.PartMiB) << 20, Limit: int64(s.Limit * (1 << 20))})
}

// Open opens what there is in a folder, and goes on with the work that was left there the
// last time only if it is told to: until then its queue is paused.
func Open(opt Options) (_ *Desk, err error) {
	d := &Desk{
		opt: opt, settings: defaults, clients: map[string]client{}, keeps: map[string]keeping{},
		views: map[string]*slot{}, talks: map[string]*talk{},
	}
	d.ctx, d.stop = context.WithCancelCause(context.Background())
	defer func() {
		if err != nil {
			d.Close()
		}
	}()
	if err := os.MkdirAll(opt.Folder, 0o700); err != nil {
		return nil, err
	}
	if d.lock, err = os.OpenFile(filepath.Join(opt.Folder, "lock"), os.O_RDWR|os.O_CREATE, 0o600); err != nil {
		return nil, err
	}
	if err := lock.File(d.lock); err != nil {
		return nil, ErrOpen
	}
	path := filepath.Join(opt.Folder, "work.db")
	if d.db, err = database(path); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if _, err := d.db.ExecContext(d.ctx, `CREATE TABLE IF NOT EXISTS settings (name TEXT PRIMARY KEY, value TEXT NOT NULL)`); err != nil {
		return nil, fmt.Errorf("%s: %w", path, err)
	}
	if err := d.recall("settings", &d.settings); err != nil {
		return nil, err
	}
	m, err := d.settings.mover()
	if err != nil { // from a time when something else was right
		d.settings = defaults
		m, _ = d.settings.mover()
	}
	d.mover.Store(m)

	store, err := queue.Open(d.ctx, d.db)
	if err != nil {
		return nil, err
	}
	for _, l := range []struct {
		to    **line
		name  string
		title string
	}{{&d.uploads, "uploads", "Uploads"}, {&d.downloads, "downloads", "Downloads"}, {&d.changes, "changes", "Changes"}} {
		q, err := store.Queue(d.ctx, l.name)
		if err != nil {
			return nil, err
		}
		*l.to = &line{Queue: q, name: l.name, Title: l.title, log: io.Discard, told: map[int64]bool{}, notes: map[int64]string{}}
		if opt.Log != nil {
			(*l.to).log = opt.Log(l.name)
		}
		d.lines = append(d.lines, *l.to)
	}
	files := d.settings.Files
	for _, l := range d.lines {
		if err := l.tidy(d.ctx); err != nil {
			return nil, err
		}
		d.work.Go(func() {
			if err := l.Run(d.ctx, files, func(ctx context.Context, j queue.Job, p queue.Progress) error {
				return d.do(ctx, l, j, p)
			}); d.ctx.Err() == nil {
				l.broken(err)
			}
		})
		d.work.Go(func() { l.watch(d.ctx) })
	}
	return d, nil
}

var errClosing = errors.New("the program is closing")

// spawn does something apart, for which [Desk.Close] waits. It tells whether it began: it
// does not if the desk is being closed.
func (d *Desk) spawn(f func()) bool {
	d.gate.Lock()
	defer d.gate.Unlock()
	if d.ctx.Err() != nil {
		return false
	}
	d.work.Go(f)
	return true
}

// Close stops all work, to go on with it the next time, and waits for that.
func (d *Desk) Close() error {
	d.gate.Lock()
	d.stop(errClosing)
	d.gate.Unlock()
	d.work.Wait()
	var err error
	if d.db != nil {
		err = d.db.Close()
	}
	if d.lock != nil {
		d.lock.Close()
	}
	return err
}

// database opens a database, of which nothing in the path can be taken for anything else.
func database(path string) (*sql.DB, error) {
	path, err := filepath.Abs(path)
	if err != nil {
		return nil, err
	}
	if path = filepath.ToSlash(path); !strings.HasPrefix(path, "/") { // C:/Users
		path = "/" + path
	}
	u := url.URL{Scheme: "file", Path: path, RawQuery: "_pragma=busy_timeout(10000)&_pragma=journal_mode(wal)&_pragma=synchronous(normal)"}
	return sql.Open("sqlite", u.String())
}

// recall reads something that was remembered. What was not stays as it is.
func (d *Desk) recall(name string, v any) error {
	var raw string
	err := d.db.QueryRowContext(d.ctx, `SELECT value FROM settings WHERE name = ?`, name).Scan(&raw)
	if errors.Is(err, sql.ErrNoRows) {
		return nil
	}
	if err == nil {
		err = json.Unmarshal([]byte(raw), v)
	}
	return err
}

// remember keeps something for the next time.
func (d *Desk) remember(name string, v any) error {
	raw, err := json.Marshal(v)
	if err != nil {
		return err
	}
	_, err = d.db.ExecContext(d.ctx, `INSERT INTO settings (name, value) VALUES (?, ?) ON CONFLICT (name) DO UPDATE SET value = excluded.value`, name, string(raw))
	return err
}
