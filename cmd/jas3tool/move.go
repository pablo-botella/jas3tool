package main

import (
	"cmp"
	"context"
	"errors"
	"flag"
	"fmt"
	"io/fs"
	"iter"
	"net/http"
	"os"
	"path/filepath"
	"runtime"
	"strings"
	"sync"
	"time"

	"github.com/pablo-botella/jas3tool/internal/text"
	"github.com/pablo-botella/jas3tool/s3client"
	"github.com/pablo-botella/jas3tool/transfer"
)

// The commands that do something with each object.
const (
	opGet = "get"
	opPut = "put"
	opCp  = "cp"
	opMv  = "mv"
	opRm  = "rm"

	opUndelete = "undelete"
)

// errNothing is for a folder that has nothing in it, which in a store is the same as
// one that is not there.
func errNothing(d address) error { return fmt.Errorf("there is nothing in %v", d) }

// wholeBucket keeps a whole bucket from being lost by leaving out half of an address.
func (a *app) wholeBucket(d address) error {
	if d.key == "" && !a.opt.force {
		return usagef("that is everything in the bucket %s: if that is what you want, say it with -force", d.bucket)
	}
	return nil
}

func isFolder(path string) bool {
	fi, err := os.Stat(path)
	return err == nil && fi.IsDir()
}

func endsInSlash(path string) bool {
	return strings.HasSuffix(path, "/") || runtime.GOOS == "windows" && strings.HasSuffix(path, `\`)
}

// known looks for what a store has in a place, to leave it alone.
func (a *app) known(ctx context.Context, d address) (func(key string, size int64) bool, error) {
	if !a.opt.skipExisting {
		return nil, nil
	}
	c, err := a.client(d.profile)
	if err != nil {
		return nil, err
	}
	sizes := map[string]int64{}
	for o, err := range c.Objects(ctx, d.bucket, s3client.ListOptions{Prefix: d.key}) {
		if err != nil {
			return nil, err
		}
		sizes[o.Key] = o.Size
	}
	return func(key string, size int64) bool {
		have, ok := sizes[key]
		return ok && have == size
	}, nil
}

// hasSize tells whether there is an object of that size.
func hasSize(ctx context.Context, o transfer.Object, size int64) (bool, error) {
	info, err := o.Client.HeadVersion(ctx, o.Bucket, o.Key, o.Version)
	if errors.Is(err, fs.ErrNotExist) {
		return false, nil
	}
	return err == nil && info.Size == size, err
}

var cmdCat = &command{
	name: "cat", args: "address...", about: "write the content of some objects to the output",
	flags: func(o *options, fs *flag.FlagSet) {
		o.store(fs)
		o.list(fs)
		o.oneVersion(fs)
		fs.Var(&o.piece, "bytes", "only a `piece`: 0-99 is the first hundred bytes, 100- all but them,\nand -100 the last hundred")
	},
	run: func(a *app, args []string) error {
		if len(args) == 0 {
			return usagef("there is no address")
		}
		for _, arg := range args {
			_, o, err := a.one(arg)
			if err != nil {
				return err
			}
			if err := a.cat(o); err != nil {
				return err
			}
		}
		return nil
	},
}

func (a *app) cat(o transfer.Object) error {
	_, err := a.mover.DownloadTo(a.ctx, o, a.out, transfer.DownloadOptions{Offset: a.opt.piece.offset, Length: a.opt.piece.length})
	return err
}

// Write sends something to the output as it is.
func (p *printer) Write(data []byte) (int, error) {
	p.mu.Lock()
	defer p.mu.Unlock()
	n, err := p.out.Write(data)
	return n, p.check(err)
}

var cmdGet = &command{
	name: opGet, args: "address... [file or folder]", about: "read objects into files",
	more: `
  jas3tool get s3://docs/report.pdf               to report.pdf, here
  jas3tool get s3://docs/report.pdf last.pdf      to last.pdf
  jas3tool get s3://docs/a.pdf s3://docs/b.pdf .  both, here
  jas3tool get -r s3://photos/2026/ pictures      what is in 2026, into pictures
  jas3tool get s3://docs/notes.txt -              to the output, like cat

A file takes its name when it is whole, and the folders it takes are made. Where the
object has an MD5, what was received is checked against it.`,
	place: func(last string) bool { return !isAddress(last) },
	flags: func(o *options, fs *flag.FlagSet) {
		o.store(fs)
		o.output(fs)
		o.many(fs)
		o.transfers(fs)
		o.resumes(fs)
		o.oneVersion(fs)
	},
	run: func(a *app, args []string) error {
		to := ""
		if n := len(args); n > 0 && !isAddress(args[n-1]) {
			to, args = args[n-1], args[:n-1]
		}
		switch {
		case len(args) == 0:
			return usagef("there is no address")
		case a.opt.recursive && len(args) > 1:
			return usagef("with -r there can be only one address")
		case a.opt.recursive:
			return a.getFolder(args[0], to)
		case to == "-":
			for _, arg := range args {
				_, o, err := a.one(arg)
				if err != nil {
					return err
				}
				if err := a.cat(o); err != nil {
					return err
				}
			}
			return nil
		}
		into := &transfer.Folder{Path: "."}
		if len(args) > 1 || endsInSlash(to) || to != "" && isFolder(to) {
			into.Path, to = filepath.FromSlash(cmp.Or(to, ".")), ""
		}
		var jobs []job
		written := map[string]address{}
		for _, arg := range args {
			d, o, err := a.one(arg)
			if err != nil {
				return err
			}
			if strings.HasSuffix(d.key, "/") {
				return usagef("%v is a folder: it takes -r", d)
			}
			path := to
			if path == "" {
				path, err = into.Place(base(d.key))
			}
			if twice, ok := written[path]; ok && err == nil {
				err = fmt.Errorf("it would be written over %v, in %s", twice, path)
			} else if err == nil {
				written[path] = d
			}
			jobs = append(jobs, a.getJob(d, o, path, -1, nil, err))
		}
		return a.batch(opGet, each(jobs))
	},
}

// each gives some jobs one by one.
func each(jobs []job) func(context.Context) iter.Seq[job] {
	return func(context.Context) iter.Seq[job] {
		return func(yield func(job) bool) {
			for _, j := range jobs {
				if !yield(j) {
					return
				}
			}
		}
	}
}

func (a *app) getJob(d address, o transfer.Object, path string, size int64, listed *s3client.Object, err error) job {
	j := job{from: d.String(), version: d.version, to: path, size: size, err: err}
	if a.opt.skipExisting {
		j.there = func(ctx context.Context) (bool, error) {
			fi, err := os.Stat(path)
			if err != nil || !fi.Mode().IsRegular() {
				return false, nil // what is wrong will be said when it is written
			}
			if size >= 0 {
				return fi.Size() == size, nil
			}
			return hasSize(ctx, o, fi.Size())
		}
	}
	j.do = func(ctx context.Context, progress func(done, total int64)) (transfer.Result, error) {
		return a.mover.Download(ctx, o, path, transfer.DownloadOptions{Progress: progress, Listed: listed, Resume: a.opt.resume})
	}
	return j
}

func (a *app) getFolder(from, to string) error {
	d, err := place(from)
	if err != nil {
		return err
	}
	if to == "-" {
		return usagef("a folder cannot go to the output")
	}
	d = d.folder()
	if to == "" { // the same name, here
		to = cmp.Or(base(strings.TrimSuffix(d.key, "/")), d.bucket)
		if to, err = (&transfer.Folder{Path: "."}).Place(to); err != nil {
			return err
		}
	}
	into := &transfer.Folder{Path: filepath.FromSlash(to)}
	return a.overTree(opGet, d, func(ctx context.Context, yield func(job) bool) func(s3client.Object) bool {
		return func(listed s3client.Object) bool {
			at := d.with(listed.Key)
			name := strings.TrimPrefix(listed.Key, d.key)
			// Some programs make folders, as objects with nothing in them.
			if name == "" && listed.Size == 0 {
				return true
			}
			if strings.HasSuffix(name, "/") {
				path, err := into.Place(strings.TrimSuffix(name, "/"))
				if err == nil && listed.Size > 0 {
					err = errors.New("it has the name of a folder, and something in it")
				}
				return yield(job{from: at.String(), to: path, err: err, do: func(context.Context, func(int64, int64)) (transfer.Result, error) {
					return transfer.Result{}, os.MkdirAll(path, 0o777)
				}})
			}
			o, err := a.object(at)
			path := ""
			if err == nil {
				path, err = into.Place(name)
			}
			return yield(a.getJob(at, o, path, listed.Size, &listed, err))
		}
	})
}

// overTree makes a job of each object of a folder that the patterns take.
func (a *app) overTree(op string, d address, prepare func(context.Context, func(job) bool) func(s3client.Object) bool) error {
	c, err := a.client(d.profile)
	if err != nil {
		return err
	}
	var wrong error
	found := false
	err = a.batch(op, func(ctx context.Context) iter.Seq[job] {
		return func(yield func(job) bool) {
			one := prepare(ctx, yield)
			if one == nil {
				return
			}
			for o, err := range c.Objects(ctx, d.bucket, s3client.ListOptions{Prefix: d.key}) {
				if err != nil {
					wrong = err
					return
				}
				found = true
				if a.match.Match(strings.TrimPrefix(o.Key, d.key)) && !one(o) {
					return
				}
			}
		}
	})
	// What went wrong with the listing matters more than what it made go wrong.
	if wrong != nil && a.ctx.Err() == nil {
		return wrong
	}
	if err == nil && !found {
		err = errNothing(d)
	}
	return err
}

var cmdPut = &command{
	name: opPut, args: "file... address", about: "store files as objects",
	more: `
  jas3tool put report.pdf s3://docs/              as report.pdf
  jas3tool put report.pdf s3://docs/last.pdf      as last.pdf
  jas3tool put *.jpg s3://photos/2026/            several, into the folder
  jas3tool put -r pictures s3://photos/2026/      what is in pictures, into 2026
  type x.sql | jas3tool put - s3://docs/x.sql     what comes from the input

An address that ends in a slash is a folder, and one that does not is an object. There
is nothing to create: in a store, folders are only names. Without -type, the type of
each object comes from its name.`,
	place: func(string) bool { return true },
	files: true,
	flags: func(o *options, fs *flag.FlagSet) {
		o.store(fs)
		o.output(fs)
		o.many(fs)
		o.transfers(fs)
		o.resumes(fs)
		o.headers(fs)
		fs.Lookup("from").Usage = "read more names of files from a `file`, one on each line; - is the\nstandard input"
	},
	run: func(a *app, args []string) error {
		if len(args) < 2 {
			return usagef("it takes what to store and where")
		}
		d, err := place(args[len(args)-1])
		if err != nil {
			return err
		}
		files := args[:len(args)-1]
		if a.opt.recursive {
			if len(files) > 1 {
				return usagef("with -r there can be only one folder")
			}
			return a.putFolder(files[0], d.folder())
		}
		if files, err = wildcards(files); err != nil {
			return err
		}
		inside := d.key == "" || strings.HasSuffix(d.key, "/")
		if len(files) > 1 && !inside {
			return usagef("to store several files the address has to end in a slash: %v/", d)
		}
		var jobs []job
		written := map[string]string{}
		for _, file := range files {
			if file == "-" && inside {
				return usagef("what comes from the input has no name: the address has to have it")
			}
			at := d
			if inside {
				at = d.with(d.key + filepath.Base(file))
			}
			size := int64(-1)
			if file != "-" {
				fi, err := os.Stat(file)
				if err != nil {
					return err
				}
				if fi.IsDir() {
					return usagef("%s is a folder: it takes -r", file)
				}
				size = fi.Size()
			}
			if twice, ok := written[at.key]; ok {
				return usagef("%s and %s would be the same object, %v", twice, file, at)
			}
			written[at.key] = file
			o, err := a.object(at)
			if err != nil {
				return err
			}
			j := a.putJob(file, at, o, size)
			if a.opt.skipExisting && size >= 0 {
				j.there = func(ctx context.Context) (bool, error) { return hasSize(ctx, o, size) }
			}
			jobs = append(jobs, j)
		}
		return a.batch(opPut, each(jobs))
	},
}

// wildcards does what not every shell does: to turn *.jpg into the files it is.
func wildcards(files []string) ([]string, error) {
	var out []string
	for _, file := range files {
		if _, err := os.Lstat(file); err == nil || !strings.ContainsAny(file, "*?") {
			out = append(out, file)
			continue
		}
		found, err := filepath.Glob(file)
		if err != nil {
			return nil, usagef("%s: %v", file, err)
		}
		n := len(out)
		for _, f := range found {
			if !isFolder(f) {
				out = append(out, f)
			}
		}
		if len(out) == n {
			return nil, fmt.Errorf("there are no files like %s", file)
		}
	}
	return out, nil
}

func (a *app) putJob(file string, at address, o transfer.Object, size int64) job {
	opt := transfer.UploadOptions{Headers: a.opt.set.over(s3client.Headers{}), Resume: a.opt.resume}
	return job{from: file, to: at.String(), size: size, do: func(ctx context.Context, progress func(done, total int64)) (transfer.Result, error) {
		opt.Progress = progress
		if file == "-" {
			return a.mover.UploadFrom(ctx, a.in, o, opt)
		}
		return a.mover.Upload(ctx, file, o, opt)
	}}
}

func (a *app) putFolder(dir string, d address) error {
	if !isFolder(dir) {
		if _, err := os.Stat(dir); err != nil {
			return err
		}
		return usagef("%s is not a folder: -r is for folders", dir)
	}
	if _, err := a.client(d.profile); err != nil {
		return err
	}
	var wrong error
	found := false
	err := a.batch(opPut, func(ctx context.Context) iter.Seq[job] {
		return func(yield func(job) bool) {
			known, err := a.known(ctx, d)
			if err != nil {
				wrong = err
				return
			}
			for f, err := range transfer.Files(dir) {
				found = true
				if !a.match.Match(f.Name) {
					continue
				}
				if errors.Is(err, transfer.ErrNotFollowed) {
					a.out.note("jas3tool: %s is left out: %v", f.Path, err)
					continue
				}
				at := d.with(d.key + f.Name)
				o, oerr := a.object(at)
				j := a.putJob(f.Path, at, o, f.Size)
				j.err = errors.Join(err, oerr)
				if known != nil && err == nil {
					j.there = func(context.Context) (bool, error) { return known(at.key, f.Size), nil }
				}
				if !yield(j) {
					return
				}
			}
		}
	})
	if wrong != nil && a.ctx.Err() == nil {
		return wrong
	}
	if err == nil && !found {
		err = fmt.Errorf("there are no files in %s", dir)
	}
	return err
}

var cmdCp = &command{
	name: opCp, args: "address... address", about: "copy objects, in a store or from one to another",
	more: `
  jas3tool cp s3://docs/a.pdf s3://docs/b.pdf
  jas3tool cp s3://docs/a.pdf s3://docs/old/             into the folder
  jas3tool cp -r s3://photos/ s3://other@backup/photos/  to the store of another profile
  jas3tool cp -cache-control max-age=60 s3://web/x.js s3://web/x.js
  jas3tool cp -version 3HL4kqtJ s3://docs/a.pdf s3://docs/a.pdf

The store makes the copy if it can, and if not the data goes through here. A copy says
of itself what the original did, changed by the flags that are for that: with them, an
object can be copied onto itself. It can too if what is copied is one of its versions,
which makes it the last one again.`,
	place: func(string) bool { return true },
	flags: func(o *options, fs *flag.FlagSet) {
		o.store(fs)
		o.output(fs)
		o.many(fs)
		o.transfers(fs)
		o.headers(fs)
		o.oneVersion(fs)
	},
	run: func(a *app, args []string) error { return a.copies(opCp, args, a.mover.Copy) },
}

var cmdMv = &command{
	name: opMv, args: "address... address", about: "move objects, or give them another name",
	more: `
  jas3tool mv s3://docs/a.pdf s3://docs/b.pdf
  jas3tool mv s3://docs/a.pdf s3://docs/b.pdf s3://docs/old/
  jas3tool mv -r s3://photos/new/ s3://photos/2026/

Stores do not move: they copy, and then the original is deleted, once the copy is known
to be there. What fails is left where it was.`,
	place: func(string) bool { return true },
	flags: func(o *options, fs *flag.FlagSet) {
		o.store(fs)
		o.output(fs)
		o.many(fs)
		o.transfers(fs)
		o.headers(fs)
		fs.BoolVar(&o.force, "force", false, "also a whole bucket, with -r")
	},
	run: func(a *app, args []string) error { return a.copies(opMv, args, a.mover.Move) },
}

type copier func(ctx context.Context, from, to transfer.Object, opt transfer.CopyOptions) (transfer.Result, error)

func (a *app) copies(op string, args []string, do copier) error {
	if len(args) < 2 {
		return usagef("it takes what to take and where")
	}
	for _, arg := range args {
		if !isAddress(arg) {
			return usagef("%q is not the address of an object: files are for put and get", arg)
		}
	}
	d, err := place(args[len(args)-1])
	if err != nil {
		return err
	}
	from := args[:len(args)-1]
	if a.opt.recursive {
		if len(from) > 1 {
			return usagef("with -r there can be only one folder to take")
		}
		return a.copyFolder(op, from[0], d.folder(), do)
	}
	inside := d.key == "" || strings.HasSuffix(d.key, "/")
	if len(from) > 1 && !inside {
		return usagef("to take several objects the last address has to end in a slash: %v/", d)
	}
	var jobs []job
	written := map[string]address{}
	for _, arg := range from {
		s, o, err := a.one(arg)
		if err != nil {
			return err
		}
		if strings.HasSuffix(s.key, "/") {
			return usagef("%v is a folder: it takes -r", s)
		}
		at := d
		if inside {
			at = d.with(d.key + base(s.key))
		}
		if twice, ok := written[at.key]; ok {
			return usagef("%v and %v would be the same object, %v", twice, s, at)
		}
		written[at.key] = s
		to, err := a.object(at)
		if err != nil {
			return err
		}
		j := a.copyJob(s, at, o, to, nil, do)
		if a.opt.skipExisting {
			j.there = func(ctx context.Context) (bool, error) {
				info, err := o.Client.HeadVersion(ctx, o.Bucket, o.Key, o.Version)
				if err != nil {
					return false, err
				}
				return hasSize(ctx, to, info.Size)
			}
		}
		jobs = append(jobs, j)
	}
	return a.batch(op, each(jobs))
}

func (a *app) copyJob(s, at address, from, to transfer.Object, listed *s3client.Object, do copier) job {
	j := job{from: s.String(), version: s.version, to: at.String(), size: -1}
	if listed != nil {
		j.size = listed.Size
	}
	j.do = func(ctx context.Context, progress func(done, total int64)) (transfer.Result, error) {
		opt := transfer.CopyOptions{Progress: progress, Listed: listed}
		if a.opt.set.any() {
			info, err := from.Client.HeadVersion(ctx, from.Bucket, from.Key, from.Version)
			if err != nil {
				return transfer.Result{}, err
			}
			h := a.opt.set.over(info.Headers)
			opt.Headers = &h
		}
		return do(ctx, from, to, opt)
	}
	return j
}

func (a *app) copyFolder(op, from string, d address, do copier) error {
	s, err := place(from)
	if err != nil {
		return err
	}
	s = s.folder()
	if op == opMv {
		if err := a.wholeBucket(s); err != nil {
			return err
		}
	}
	source, err := a.tree(s)
	if err != nil {
		return err
	}
	dest, err := a.tree(d)
	if err != nil {
		return err
	}
	place, err := source.Into(dest)
	if err != nil {
		return usageError{err.Error()}
	}
	var wrong error
	err = a.overTree(op, s, func(ctx context.Context, yield func(job) bool) func(s3client.Object) bool {
		known, err := a.known(ctx, d)
		if err != nil {
			wrong = err
			return nil
		}
		return func(listed s3client.Object) bool {
			to, err := place(listed.Key)
			o := transfer.Object{Client: source.Client, Bucket: s.bucket, Key: listed.Key}
			if err == nil && to.Key == "" { // the folder itself, that some programs make as an object, into a bucket
				if listed.Size > 0 {
					err = errors.New("it would have no name there")
				} else if op == opMv {
					return yield(job{from: s.with(listed.Key).String(), do: func(ctx context.Context, _ func(int64, int64)) (transfer.Result, error) {
						return transfer.Result{}, o.Client.Delete(ctx, o.Bucket, o.Key)
					}})
				} else {
					return true
				}
			}
			j := a.copyJob(s.with(listed.Key), d.with(to.Key), o, to, &listed, do)
			if j.err = err; err != nil {
				j.to = ""
			} else if known != nil {
				j.there = func(context.Context) (bool, error) { return known(to.Key, listed.Size), nil }
			}
			return yield(j)
		}
	})
	if wrong != nil && a.ctx.Err() == nil {
		return wrong
	}
	return err
}

var cmdRm = &command{
	name: opRm, args: "address...", about: "delete objects",
	more: `
  jas3tool rm s3://docs/a.pdf s3://docs/b.pdf
  jas3tool rm -r s3://photos/old/
  jas3tool rm -r -include *.tmp s3://photos/
  jas3tool ls -names s3://logs/ | findstr 2024 | jas3tool rm -from -

It does not ask. An object that is not there is an error, unless it is with -force. A
whole bucket takes -force too. Look before with -dry-run.

Where the bucket keeps versions, what is deleted can be brought back, and goes on taking
up space, until it is deleted with -versions: see jas3tool help versions.`,
	flags: func(o *options, fs *flag.FlagSet) {
		o.store(fs)
		o.output(fs)
		o.many(fs)
		o.oneVersion(fs)
		fs.BoolVar(&o.versions, "versions", false, "all the versions there are: they cannot be brought back")
		fs.BoolVar(&o.force, "force", false, "do not look whether the objects are there, which is faster, and\nallow a whole bucket with -r")
	},
	run: func(a *app, args []string) error {
		places, err := a.places(args)
		if err != nil {
			return err
		}
		for _, d := range places {
			if a.opt.recursive {
				if err := a.wholeBucket(d); err != nil {
					return err
				}
			}
			if a.opt.versions && d.version != "" {
				return usagef("%s is already a version: -versions is for all the ones of an object", d.name())
			}
		}
		return a.remove(places)
	},
}

// places reads the addresses of what a command is going to act on: objects or, with -r,
// folders.
func (a *app) places(args []string) ([]address, error) {
	if len(args) == 0 {
		return nil, usagef("there is no address")
	}
	out := make([]address, len(args))
	for i, arg := range args {
		var d address
		var err error
		if a.opt.recursive {
			if d, err = place(arg); err == nil {
				_, err = a.client(d.profile)
			}
			d = d.folder()
		} else if d, _, err = a.one(arg); d.bucket != "" && d.key == "" {
			err = usagef("%v is a bucket: for all there is in it, it takes -r", d)
		}
		if err != nil {
			return nil, err
		}
		out[i] = d
	}
	return out, nil
}

// doomed is an object that is going to be deleted.
type doomed struct {
	at   address
	size int64 // -1 if it is not known
	mark bool  // it is not an object, but the mark of having been deleted
}

// remove deletes objects, many in each request.
func (a *app) remove(places []address) error {
	t := &tally{start: time.Now()}
	stop := t.watch(a.out)
	defer stop()
	var mu sync.Mutex
	failed := false
	fail := func(d address, err error) {
		mu.Lock()
		failed = true
		mu.Unlock()
		t.failed.Add(1)
		a.report(result{Op: opRm, Address: d.String(), Version: d.version, State: stateFailed, Error: err.Error()})
	}

	// Some requests at once, each with the objects of one bucket, or with versions.
	ctx, cancel := context.WithCancelCause(a.ctx)
	defer cancel(nil)
	var wg sync.WaitGroup
	slots := make(chan bool, 4)
	send := func(batch []doomed) {
		if len(batch) == 0 || ctx.Err() != nil {
			return
		}
		slots <- true
		wg.Go(func() {
			defer func() { <-slots }()
			var bad func(int) error
			if a.opt.dryRun {
				bad = func(int) error { return nil }
			} else {
				c, err := a.client(batch[0].at.profile)
				if err == nil {
					bad, err = deleteBatch(ctx, c, batch)
				}
				if err != nil {
					cancel(err)
					return
				}
			}
			for i, o := range batch {
				if err := bad(i); err != nil {
					fail(o.at, err)
					continue
				}
				t.done.Add(1)
				r := result{Op: opRm, Address: o.at.String(), Version: o.at.version, State: stateDone}
				if a.opt.dryRun {
					r.State = statePlanned
				}
				if o.size >= 0 {
					t.moved.Add(o.size)
					r.Size = &o.size
				}
				if err := a.report(r); err != nil {
					cancel(err)
					return
				}
			}
		})
	}

	var err error
	if a.opt.recursive {
		for _, d := range places {
			if err = a.removeFolder(ctx, d, t, send); err != nil {
				break
			}
		}
	} else {
		err = a.removeNamed(ctx, places, t, send, fail)
	}
	wg.Wait()
	stop()
	if err == nil || ctx.Err() != nil {
		err = context.Cause(ctx)
	}
	if err != nil {
		return err
	}
	if err := a.removed(t); err != nil {
		return err
	}
	if t.done.Load() > 0 {
		a.stillThere(places)
	}
	if failed {
		return errReported
	}
	return nil
}

// deleteBatch deletes what is in a bucket. What it returns tells why one of them could
// not be, by its place.
func deleteBatch(ctx context.Context, c *s3client.Client, batch []doomed) (func(int) error, error) {
	bucket := batch[0].at.bucket
	if batch[0].at.version != "" {
		versions := make([]s3client.Version, len(batch))
		for i, o := range batch {
			versions[i].Key, versions[i].ID = o.at.key, o.at.version
		}
		bad, err := c.DeleteVersions(ctx, bucket, versions)
		return func(i int) error { return bad[i] }, err
	}
	keys := make([]string, len(batch))
	for i, o := range batch {
		keys[i] = o.at.key
	}
	bad, err := c.DeleteMany(ctx, bucket, keys)
	return func(i int) error { return bad[keys[i]] }, err
}

// stillThere warns of what few expect: that a bucket that keeps versions goes on having
// what was deleted.
func (a *app) stillThere(places []address) {
	if a.opt.json || a.opt.quiet || a.opt.dryRun || a.opt.versions || a.opt.force {
		return
	}
	asked := map[string]bool{}
	for _, d := range places {
		home := d.with("")
		if d.version != "" || asked[home.String()] {
			continue
		}
		asked[home.String()] = true
		c, err := a.client(d.profile)
		if err != nil {
			return
		}
		// If it cannot be known it is not important enough to say so.
		if state, err := c.Versioning(a.ctx, d.bucket); err == nil && state == s3client.VersionsEnabled {
			a.out.note("%v keeps versions: what was deleted can be brought back, and takes up the same space. See jas3tool help versions", home)
		}
	}
}

// removeVersions deletes all the versions of an object or of what there is in a folder,
// and the marks of having been deleted.
func (a *app) removeVersions(ctx context.Context, d address, t *tally, send func([]doomed)) error {
	c, err := a.client(d.profile)
	if err != nil {
		return err
	}
	found := false
	for page, err := range c.VersionPages(ctx, d.bucket, s3client.ListOptions{Prefix: d.key}) {
		if err != nil {
			return err
		}
		var batch []doomed
		for _, v := range page.Versions {
			if !a.opt.recursive && v.Key != d.key {
				page.Next = "" // the ones of the key come first
				break
			}
			found = true
			if a.opt.recursive && !a.match.Match(strings.TrimPrefix(v.Key, d.key)) {
				continue
			}
			at := d.with(v.Key)
			at.version = v.ID
			batch = append(batch, doomed{at: at, size: v.Size, mark: v.Deleted})
		}
		t.found.Add(int64(len(batch)))
		send(batch)
	}
	if !found && !a.opt.force {
		return errNothing(d)
	}
	return nil
}

func (a *app) removeFolder(ctx context.Context, d address, t *tally, send func([]doomed)) error {
	if a.opt.versions {
		return a.removeVersions(ctx, d, t, send)
	}
	c, err := a.client(d.profile)
	if err != nil {
		return err
	}
	found := false
	for page, err := range c.Pages(ctx, d.bucket, s3client.ListOptions{Prefix: d.key}) {
		if err != nil {
			return err
		}
		var batch []doomed
		for _, o := range page.Objects {
			found = true
			if a.match.Match(strings.TrimPrefix(o.Key, d.key)) {
				batch = append(batch, doomed{at: d.with(o.Key), size: o.Size})
			}
		}
		t.found.Add(int64(len(batch)))
		send(batch)
	}
	if !found {
		return errNothing(d)
	}
	return nil
}

func (a *app) removeNamed(ctx context.Context, places []address, t *tally, send func([]doomed), fail func(address, error)) error {
	if a.opt.versions {
		for _, d := range places {
			if err := a.removeVersions(ctx, d, t, send); err != nil {
				if ctx.Err() != nil {
					return err
				}
				fail(d, err)
			}
		}
		return nil
	}
	t.found.Add(int64(len(places)))
	// Looked for first, unless they are not to be, because stores say that they have
	// deleted what never was there, and a misspelt name would go unnoticed.
	sizes := make([]int64, len(places))
	if !a.opt.force {
		var wg sync.WaitGroup
		slots := make(chan bool, 16)
		for i, d := range places {
			slots <- true
			wg.Go(func() {
				defer func() { <-slots }()
				sizes[i] = -2
				size, err := a.sizeOf(ctx, d)
				if err == nil {
					sizes[i] = size
				} else if ctx.Err() == nil {
					fail(d, err)
				}
			})
		}
		wg.Wait()
	} else {
		for i := range sizes {
			sizes[i] = -1
		}
	}
	type home struct {
		profile, bucket string
		versions        bool
	}
	batches := map[home][]doomed{}
	for i, d := range places {
		if sizes[i] == -2 {
			continue
		}
		h := home{d.profile, d.bucket, d.version != ""}
		batches[h] = append(batches[h], doomed{at: d, size: sizes[i]})
		if len(batches[h]) == s3client.MaxDelete {
			send(batches[h])
			batches[h] = nil
		}
	}
	for _, batch := range batches {
		send(batch)
	}
	return nil
}

// sizeOf says how large an object is, or one of its versions, if it is there.
func (a *app) sizeOf(ctx context.Context, d address) (int64, error) {
	c, err := a.client(d.profile)
	if err != nil {
		return 0, err
	}
	if d.version == "" {
		info, err := c.Head(ctx, d.bucket, d.key)
		if err != nil {
			return 0, err
		}
		return info.Size, nil
	}
	// It could be the mark of having been deleted, which is not an object to be asked
	// about: it is only in the list.
	for v, err := range c.Versions(ctx, d.bucket, s3client.ListOptions{Prefix: d.key}) {
		if err != nil {
			return 0, err
		}
		if v.Key != d.key { // the ones of the key come first
			break
		}
		if v.ID == d.version {
			return v.Size, nil
		}
	}
	return 0, errors.New("there is no such version")
}

// removed says how many were deleted, and how much they were.
func (a *app) removed(t *tally) error {
	if a.opt.json {
		return a.summary(opRm, t)
	}
	if n := t.done.Load() + t.failed.Load(); a.opt.quiet || n <= 1 && !a.opt.recursive {
		return nil
	}
	line := fmt.Sprintf("%d deleted", t.done.Load())
	if a.opt.dryRun {
		line = fmt.Sprintf("%d to delete", t.done.Load())
	}
	if size := t.moved.Load(); size > 0 {
		line += ", " + text.Size(size)
	}
	if n := t.failed.Load(); n > 0 {
		line += fmt.Sprintf(", %d failed", n)
	}
	a.out.note("%s, in %v", line, brief(time.Since(t.start)))
	return nil
}

var cmdUndelete = &command{
	name: opUndelete, args: "address...", about: "bring back what was deleted, where the bucket keeps versions",
	more: `
  jas3tool undelete s3://docs/a.pdf
  jas3tool undelete -r s3://photos/2026/

Where the bucket keeps versions, what is deleted is only marked as such. This takes the
marks away, and what there is again is the last version there was. What was not deleted
is left as it is. To go back to an older version see jas3tool help versions.`,
	flags: func(o *options, fs *flag.FlagSet) {
		o.store(fs)
		o.output(fs)
		o.many(fs)
	},
	run: func(a *app, args []string) error {
		places, err := a.places(args)
		if err != nil {
			return err
		}
		t := &tally{start: time.Now()}
		failed := false
		for _, d := range places {
			if d.version != "" {
				return usagef("%s is a version, and what is brought back is an object", d.name())
			}
			switch n, err := a.undelete(d, t); {
			case a.ctx.Err() != nil:
				return context.Cause(a.ctx)
			case err == nil && n > 0:
				continue
			case err == nil:
				err = errors.New("nothing was deleted there that can be brought back")
				fallthrough
			default:
				failed = true
				t.failed.Add(1)
				if err := a.report(result{Op: opUndelete, Address: d.String(), State: stateFailed, Error: err.Error()}); err != nil {
					return err
				}
			}
		}
		if err := a.summary(opUndelete, t); err != nil {
			return err
		}
		if failed || t.failed.Load() > 0 {
			return errReported
		}
		return nil
	},
}

// undelete brings back an object, or what there was in a folder, and returns how many
// there were to bring back.
func (a *app) undelete(d address, t *tally) (found int, err error) {
	tree, err := a.tree(d)
	if err != nil {
		return 0, err
	}
	var marks []s3client.Version
	var lost []transfer.Lost
	flush := func() error {
		bad := map[int]error{}
		if !a.opt.dryRun {
			if bad, err = tree.Client.DeleteVersions(a.ctx, tree.Bucket, marks); err != nil {
				return err
			}
		}
		i := 0
		for _, o := range lost {
			r := result{Op: opUndelete, Address: d.with(o.Key).String(), Version: o.ID, State: stateDone, Size: &o.Size}
			if a.opt.dryRun {
				r.State = statePlanned
			}
			for range o.Marks {
				if err := bad[i]; err != nil {
					r.State, r.Error = stateFailed, err.Error()
				}
				i++
			}
			if r.State == stateFailed {
				t.failed.Add(1)
			} else {
				t.done.Add(1)
			}
			if err := a.report(r); err != nil {
				return err
			}
		}
		marks, lost = nil, nil
		return nil
	}
	for o, err := range tree.Deleted(a.ctx) {
		if err != nil {
			return found, err
		}
		if !a.opt.recursive && o.Key != d.key {
			break
		}
		if a.opt.recursive && !a.match.Match(strings.TrimPrefix(o.Key, d.key)) {
			continue
		}
		found++
		marks, lost = append(marks, o.Marks...), append(lost, o)
		if len(marks) >= s3client.MaxDelete {
			if err := flush(); err != nil {
				return found, err
			}
		}
	}
	if len(lost) == 0 {
		return found, nil
	}
	return found, flush()
}

var cmdURL = &command{
	name: "url", args: "address...", about: "make links that work without keys for a while",
	more: `
Whoever has the link can read the object until it expires, with a browser or with any
other program, and there is no way to take it back before. It is made here: the store is
not asked, nor is it known whether the object is there.`,
	flags: func(o *options, fs *flag.FlagSet) {
		o.store(fs)
		o.output(fs)
		o.list(fs)
		o.oneVersion(fs)
		o.expires = age(time.Hour)
		fs.Var(&o.expires, "expires", "how long it lasts: a `duration` up to 7d")
		fs.StringVar(&o.save, "save-as", "", "make browsers save it, with that `name`")
		fs.StringVar(&o.set.ContentType, "type", "", "the content `type` it will come with, or has to be stored with")
		fs.BoolVar(&o.put, "put", false, "a link to store the object, with PUT, and not to read it")
		fs.BoolVar(&o.public, "public", false, "the plain address, with no signature, for an object anybody can read")
	},
	run: func(a *app, args []string) error {
		if len(args) == 0 {
			return usagef("there is no address")
		}
		for _, arg := range args {
			d, o, err := a.one(arg)
			if err != nil {
				return err
			}
			var link string
			var until *time.Time
			if a.opt.public {
				link, err = o.Client.URL(o.Bucket, o.Key)
			} else {
				opt := s3client.LinkOptions{Filename: a.opt.save, ContentType: a.opt.set.ContentType, Version: o.Version}
				if a.opt.put {
					opt.Method = http.MethodPut
				}
				lasts := time.Duration(a.opt.expires)
				link, err = o.Client.Link(o.Bucket, o.Key, lasts, opt)
				until = utc(time.Now().Add(lasts).Truncate(time.Second))
			}
			if err != nil {
				return err
			}
			if a.opt.json {
				err = a.out.record(struct {
					Type    string     `json:"type"`
					Address string     `json:"address"`
					URL     string     `json:"url"`
					Expires *time.Time `json:"expires,omitempty"`
				}{"link", d.String(), link, until})
			} else {
				err = a.out.text("%s\n", link)
			}
			if err != nil {
				return err
			}
		}
		return nil
	},
}
