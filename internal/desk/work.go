package desk

import (
	"context"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"io/fs"
	"maps"
	"net"
	"net/http"
	"net/url"
	"os"
	"strings"
	"time"

	"github.com/pablo-botella/jas3tool/internal/text"
	"github.com/pablo-botella/jas3tool/queue"
	"github.com/pablo-botella/jas3tool/s3client"
	"github.com/pablo-botella/jas3tool/transfer"
)

// The kinds of jobs there are. They are written in the database, so a name that was used
// cannot mean something else.
const (
	kindStoreFolder  = "store folder"
	kindStore        = "store"
	kindReadFolder   = "read folder"
	kindRead         = "read"
	kindMakeFolder   = "make folder" // of this computer
	kindCopyFolder   = "copy folder"
	kindCopy         = "copy"
	kindMoveFolder   = "move folder"
	kindMove         = "move"
	kindDelete       = "delete"
	kindDeleteFolder = "delete folder"
	kindBring        = "bring back"
	kindBringFolder  = "bring back folder"
	kindSay          = "say" // of itself: its headers
	kindSayFolder    = "say folder"
	kindWrong        = "wrong" // something that could not even begin
)

// finders are the kinds of jobs that do nothing but to add others.
var finders = map[string]bool{kindStoreFolder: true, kindReadFolder: true, kindCopyFolder: true, kindMoveFolder: true, kindSayFolder: true}

// task is what a job has to know.
type task struct {
	From *place `json:"from,omitempty"`
	To   *place `json:"to,omitempty"`
	File string `json:"file,omitempty"` // of this computer, or a folder
	// There is what to do if there is something already where it goes.
	There string `json:"there,omitempty"`
	// Listed is how a listing showed the object.
	Listed *s3client.Object `json:"listed,omitempty"`
	// Names are the objects to delete, or to bring back, in the bucket of From; Versions
	// is which ones of them, one for each name, and All is that all of them.
	Names    []string `json:"names,omitempty"`
	Versions []string `json:"versions,omitempty"`
	All      bool     `json:"all,omitempty"`
	// Headers are what objects will say of themselves. Without Whole, what is empty in it
	// stays as it was.
	Headers *s3client.Headers `json:"headers,omitempty"`
	Whole   bool              `json:"whole,omitempty"`
	// Why is what went wrong, when it was known before.
	Why string `json:"why,omitempty"`
}

// What to do with what is already there.
const (
	thereReplace = ""
	thereSame    = "same"  // leave it if it has the same size
	thereLeave   = "leave" // leave it whatever it is
)

// newJob makes a job. The name is the one of what it does, from the folder of the batch,
// and there can be only one of each in a batch.
func newJob(kind, name string, size int64, t task) queue.Job {
	data, err := json.Marshal(t)
	if err != nil {
		panic(err) // there is nothing in a task that cannot be written
	}
	if finders[kind] || kind == kindDelete || kind == kindDeleteFolder || kind == kindBring || kind == kindBringFolder {
		name = "\x00" + kind + "\x00" + name // it is not the thing itself
	}
	return queue.Job{Kind: kind, Key: name, Size: size, Data: data}
}

// jobName is what to call a job.
func jobName(j queue.Job) string {
	_, name, ok := strings.Cut(strings.TrimPrefix(j.Key, "\x00"), "\x00")
	switch {
	case !ok:
		return j.Key
	case finders[j.Kind]:
		return "Looking for what there is in " + name
	}
	return name
}

// work is a job that is being done.
type work struct {
	task
	d        *Desk
	l        *line
	ctx      context.Context
	job      queue.Job
	progress queue.Progress

	// What to say when it is done, if there is something to say.
	word, what string
}

var doers = map[string]func(*work) error{
	kindStoreFolder:  (*work).storeFolder,
	kindStore:        (*work).store,
	kindReadFolder:   (*work).readFolder,
	kindRead:         (*work).read,
	kindMakeFolder:   func(w *work) error { return os.MkdirAll(w.File, 0o777) },
	kindCopyFolder:   func(w *work) error { return w.copyFolder(kindCopy) },
	kindCopy:         func(w *work) error { return w.copy((*transfer.Mover).Copy, "copied") },
	kindMoveFolder:   func(w *work) error { return w.copyFolder(kindMove) },
	kindMove:         func(w *work) error { return w.copy((*transfer.Mover).Move, "moved") },
	kindDelete:       (*work).delete,
	kindDeleteFolder: (*work).deleteFolder,
	kindBring:        (*work).bring,
	kindBringFolder:  (*work).bringFolder,
	kindSay:          (*work).say,
	kindSayFolder:    (*work).sayFolder,
	kindWrong:        func(w *work) error { return errors.New(w.Why) },
}

// do does a job, and says in the log how it went.
func (d *Desk) do(ctx context.Context, l *line, j queue.Job, p queue.Progress) error {
	w := &work{d: d, l: l, ctx: ctx, job: j, progress: p}
	if err := json.Unmarshal(j.Data, &w.task); err != nil {
		return err
	}
	do := doers[j.Kind]
	if do == nil {
		return fmt.Errorf("this version does not know how to do this: %s", j.Kind)
	}
	defer l.note(j.ID, "")
	start := time.Now()
	err := do(w)
	name := jobName(j)
	switch {
	case err == nil:
		if w.what != "" {
			l.say(green, w.word, w.what+"  "+time.Since(start).Round(time.Millisecond).String())
		}
	case ctx.Err() != nil:
		if context.Cause(ctx) == queue.ErrCanceled {
			l.say(gray, "canceled", name)
		}
	case errors.Is(err, queue.ErrSkipped):
		l.say(gray, "skipped", name+": "+err.Error())
	case everywhere(err):
		l.say(yellow, "waiting", name+": "+err.Error())
		return queue.Hold(err)
	default:
		l.say(red, "failed", name+": "+err.Error())
	}
	return err
}

// everywhere tells whether something that went wrong is not about what was being done, so
// anything else would go wrong too: the network, the store, the keys, the disk.
func everywhere(err error) bool {
	var answer *s3client.Error
	if errors.As(err, &answer) {
		switch answer.Code {
		case "InvalidAccessKeyId", "SignatureDoesNotMatch", "ExpiredToken", "InvalidToken", "TokenRefreshRequired", "RequestTimeTooSkewed":
			return true
		}
		return answer.Status >= 500 && answer.Status != http.StatusNotImplemented || answer.Status == http.StatusTooManyRequests
	}
	var request *url.Error
	var op *net.OpError
	var name *net.DNSError
	return errors.As(err, &request) || errors.As(err, &op) || errors.As(err, &name) ||
		errors.Is(err, s3client.ErrStalled) || errors.Is(err, io.ErrUnexpectedEOF) || diskFull(err)
}

// skipped is the reason why there is nothing to do.
type skipped string

func (s skipped) Error() string      { return string(s) }
func (skipped) Is(target error) bool { return target == queue.ErrSkipped }

// thereAlready tells whether to leave something as it is, given the size of what is
// there.
func (t *task) thereAlready(have, size int64) error {
	switch {
	case t.There == thereLeave:
		return skipped("it is already there")
	case t.There == thereSame && have == size:
		return skipped("it is already there, with the same size")
	}
	return nil
}

// inStore is thereAlready for what goes to a store.
func (w *work) inStore(to transfer.Object, size int64) error {
	if w.There == thereReplace {
		return nil
	}
	info, err := to.Client.Head(w.ctx, to.Bucket, to.Key)
	if errors.Is(err, fs.ErrNotExist) {
		return nil
	}
	if err != nil {
		return err
	}
	return w.thereAlready(info.Size, size)
}

// add adds the jobs a finder finds, telling how many there are, and what to say if there
// are none.
func (w *work) add(where string, jobs func(yield func(queue.Job) bool)) error {
	n := int64(0)
	err := w.l.Add(w.ctx, w.job.Batch, func(yield func(queue.Job) bool) {
		jobs(func(j queue.Job) bool {
			if n++; n%100 == 0 {
				w.l.note(w.job.ID, text.Count(n, "found"))
			}
			return w.ctx.Err() == nil && yield(j)
		})
	})
	if err == nil {
		err = w.ctx.Err()
	}
	if err == nil && n == 0 {
		w.l.say(yellow, "nothing", "there is nothing in "+where)
	}
	return err
}

/* ---- From this computer, and to it ---- */

func (w *work) storeFolder() error {
	if fi, err := os.Stat(w.File); err != nil {
		return err
	} else if !fi.IsDir() {
		return fmt.Errorf("%s is not a folder", w.File)
	}
	return w.add(w.File, func(yield func(queue.Job) bool) {
		for f, err := range transfer.Files(w.File) {
			to := w.To.with(w.To.Key + f.Name)
			kind, t := kindStore, task{File: f.Path, To: &to, There: w.There}
			if errors.Is(err, transfer.ErrNotFollowed) {
				w.l.say(gray, "left out", f.Path+": "+err.Error())
				continue
			}
			if err != nil {
				kind, t.Why = kindWrong, err.Error()
			}
			if !yield(newJob(kind, inside(w.job, f.Name), f.Size, t)) {
				return
			}
		}
	})
}

// inside is the name of something a finder found, from the folder of the batch.
func inside(finder queue.Job, name string) string {
	i := strings.LastIndexByte(finder.Key, 0)
	return finder.Key[i+1:] + name
}

func (w *work) store() error {
	to, err := w.d.object(*w.To)
	if err != nil {
		return err
	}
	fi, err := os.Stat(w.File)
	if err != nil {
		return err
	}
	if err := w.inStore(to, fi.Size()); err != nil {
		return err
	}
	res, err := w.d.mover.Load().Upload(w.ctx, w.File, to, transfer.UploadOptions{Progress: w.progress, Resume: true})
	w.word, w.what = "uploaded", fmt.Sprintf("%v  %s", w.To, text.Size(res.Size))
	return err
}

func (w *work) readFolder() error {
	from, err := w.d.tree(*w.From)
	if err != nil {
		return err
	}
	into := &transfer.Folder{Path: w.File}
	var wrong error
	err = w.add(w.From.String(), func(yield func(queue.Job) bool) {
		for o, err := range from.Client.Objects(w.ctx, from.Bucket, s3client.ListOptions{Prefix: from.Prefix}) {
			if err != nil {
				wrong = err
				return
			}
			name := strings.TrimPrefix(o.Key, from.Prefix)
			if name == "" && o.Size == 0 { // some programs make folders, as objects with nothing in them
				continue
			}
			at := w.From.with(o.Key)
			kind, t := kindRead, task{From: &at, Listed: &o, There: w.There}
			if strings.HasSuffix(name, "/") && o.Size == 0 {
				kind, t = kindMakeFolder, task{}
			}
			if t.File, err = into.Place(strings.TrimSuffix(name, "/")); err != nil {
				kind, t = kindWrong, task{Why: err.Error()}
			}
			if !yield(newJob(kind, inside(w.job, name), o.Size, t)) {
				return
			}
		}
	})
	return errors.Join(wrong, err)
}

func (w *work) read() error {
	from, err := w.d.object(*w.From)
	if err != nil {
		return err
	}
	if fi, err := os.Stat(w.File); err == nil && fi.Mode().IsRegular() {
		if err := w.thereAlready(fi.Size(), w.job.Size); err != nil {
			return err
		}
	}
	res, err := w.d.mover.Load().Download(w.ctx, from, w.File, transfer.DownloadOptions{Progress: w.progress, Listed: w.Listed, Resume: true})
	w.word, w.what = "read", fmt.Sprintf("%s  %s", w.File, text.Size(res.Size))
	return err
}

/* ---- In the stores ---- */

func (w *work) copyFolder(kind string) error {
	from, err := w.d.tree(*w.From)
	if err != nil {
		return err
	}
	to, err := w.d.tree(*w.To)
	if err != nil {
		return err
	}
	into, err := from.Into(to)
	if err != nil {
		return err
	}
	var wrong error
	err = w.add(w.From.String(), func(yield func(queue.Job) bool) {
		for o, err := range from.Client.Objects(w.ctx, from.Bucket, s3client.ListOptions{Prefix: from.Prefix}) {
			if err != nil {
				wrong = err
				return
			}
			name := strings.TrimPrefix(o.Key, from.Prefix)
			at := w.From.with(o.Key)
			kind, t := kind, task{From: &at, Listed: &o, There: w.There}
			if place, err := into(o.Key); err != nil {
				kind, t = kindWrong, task{Why: err.Error()}
			} else {
				there := w.To.with(place.Key)
				t.To = &there
			}
			if !yield(newJob(kind, inside(w.job, name), o.Size, t)) {
				return
			}
		}
	})
	return errors.Join(wrong, err)
}

func (w *work) copy(how func(*transfer.Mover, context.Context, transfer.Object, transfer.Object, transfer.CopyOptions) (transfer.Result, error), word string) error {
	from, err := w.d.object(*w.From)
	if err != nil {
		return err
	}
	to, err := w.d.object(*w.To)
	if err != nil {
		return err
	}
	if err := w.inStore(to, w.job.Size); err != nil {
		return err
	}
	_, err = how(w.d.mover.Load(), w.ctx, from, to, transfer.CopyOptions{Progress: w.progress, Listed: w.Listed})
	w.word, w.what = word, fmt.Sprintf("%v to %v", w.From, w.To)
	return err
}

// failedSome says what could not be done among many, with one of the reasons.
func failedSome(n, of int, what, name string, why error) error {
	if of == 1 {
		return why
	}
	return fmt.Errorf("%d of %d could not be %s: %s: %w", n, of, what, name, why)
}

func (w *work) delete() error {
	c, err := w.d.client(w.From.Profile)
	if err != nil {
		return err
	}
	switch {
	case len(w.Versions) > 0:
		versions := make([]s3client.Version, len(w.Names))
		for i, name := range w.Names {
			versions[i].Key, versions[i].ID = name, w.Versions[i]
		}
		return w.deleteVersions(c, versions)
	case w.All:
		for _, name := range w.Names {
			if err := w.deleteAll(c, s3client.ListOptions{Prefix: name}, func(key string) bool { return key == name }); err != nil {
				return err
			}
		}
		return nil
	}
	return w.deleteKeys(c, w.Names)
}

// deleteKeys deletes some objects, and says each one.
func (w *work) deleteKeys(c *s3client.Client, keys []string) error {
	failed, err := c.DeleteMany(w.ctx, w.From.Bucket, keys)
	if err != nil {
		return err
	}
	for _, key := range keys {
		if why := failed[key]; why != nil {
			w.l.say(red, "failed", w.From.with(key).String()+": "+why.Error())
			err = failedSome(len(failed), len(keys), "deleted", key, why)
		} else {
			w.l.say(green, "deleted", w.From.with(key).String())
		}
	}
	return err
}

func (w *work) deleteVersions(c *s3client.Client, versions []s3client.Version) error {
	if len(versions) == 0 {
		return nil
	}
	failed, err := c.DeleteVersions(w.ctx, w.From.Bucket, versions)
	if err != nil {
		return err
	}
	for i, v := range versions {
		name := w.From.with(v.Key).String() + "  version " + v.ID
		if why := failed[i]; why != nil {
			w.l.say(red, "failed", name+": "+why.Error())
			err = failedSome(len(failed), len(versions), "deleted", v.Key, why)
		} else {
			w.l.say(green, "deleted", name)
		}
	}
	return err
}

// deleteAll deletes every version of the objects of a listing that are wanted.
func (w *work) deleteAll(c *s3client.Client, opt s3client.ListOptions, wanted func(key string) bool) error {
	n := int64(0)
	for page, err := range c.VersionPages(w.ctx, w.From.Bucket, opt) {
		if err != nil {
			return err
		}
		var some []s3client.Version
		for _, v := range page.Versions {
			if wanted(v.Key) {
				some = append(some, v)
			}
		}
		if err := w.deleteVersions(c, some); err != nil {
			return err
		}
		n += int64(len(some))
		w.l.note(w.job.ID, text.Count(n, "version")+" deleted")
	}
	return nil
}

func (w *work) deleteFolder() error {
	if w.From.Key == "" || !w.From.folder() {
		return fmt.Errorf("%v is not a folder", w.From) // a whole bucket is not deleted like this
	}
	from, err := w.d.tree(*w.From)
	if err != nil {
		return err
	}
	if w.All {
		return w.deleteAll(from.Client, s3client.ListOptions{Prefix: from.Prefix}, func(string) bool { return true })
	}
	n := int64(0)
	for page, err := range from.Client.Pages(w.ctx, from.Bucket, s3client.ListOptions{Prefix: from.Prefix}) {
		if err != nil {
			return err
		}
		keys := make([]string, len(page.Objects))
		for i, o := range page.Objects {
			keys[i] = o.Key
		}
		if len(keys) == 0 {
			continue
		}
		if err := w.deleteKeys(from.Client, keys); err != nil {
			return err
		}
		n += int64(len(keys))
		w.l.note(w.job.ID, text.Count(n, "object")+" deleted")
	}
	return nil
}

func (w *work) bring() error {
	for _, name := range w.Names {
		if err := w.bringBack(w.From.with(name), func(key string) bool { return key == name }); err != nil {
			return err
		}
	}
	return nil
}

func (w *work) bringFolder() error {
	return w.bringBack(*w.From, func(string) bool { return true })
}

// bringBack undoes what was deleted in a bucket that keeps versions.
func (w *work) bringBack(in place, wanted func(key string) bool) error {
	tree, err := w.d.tree(in)
	if err != nil {
		return err
	}
	var marks []s3client.Version
	n := int64(0)
	send := func() error {
		if len(marks) == 0 {
			return nil
		}
		failed, err := tree.Client.DeleteVersions(w.ctx, in.Bucket, marks)
		if err != nil {
			return err
		}
		for i, v := range marks {
			if why := failed[i]; why != nil {
				w.l.say(red, "failed", in.with(v.Key).String()+": "+why.Error())
				err = failedSome(len(failed), len(marks), "brought back", v.Key, why)
			} else {
				w.l.say(green, "back", in.with(v.Key).String())
			}
		}
		n += int64(len(marks))
		marks = marks[:0]
		w.l.note(w.job.ID, text.Count(n, "object")+" brought back")
		return err
	}
	for lost, err := range tree.Deleted(w.ctx) {
		if err != nil {
			return err
		}
		if !wanted(lost.Key) {
			continue
		}
		if marks = append(marks, lost.Marks...); len(marks) >= s3client.MaxDelete {
			if err := send(); err != nil {
				return err
			}
		}
	}
	return send()
}

// say changes what an object says of itself, which is to copy it onto itself.
func (w *work) say() error {
	o, err := w.d.object(*w.From)
	if err != nil {
		return err
	}
	h := *w.Headers
	if !w.Whole {
		info, err := o.Client.Head(w.ctx, o.Bucket, o.Key)
		if err != nil {
			return err
		}
		h = over(info.Headers, h)
	}
	_, err = w.d.mover.Load().Copy(w.ctx, o, o, transfer.CopyOptions{Progress: w.progress, Headers: &h})
	w.word, w.what = "changed", w.From.String()
	return err
}

// over returns what an object said of itself with what is new in it. What is empty in the
// new is not new, and a piece of metadata that is empty is taken out.
func over(old, new s3client.Headers) s3client.Headers {
	for _, f := range []struct {
		to   *string
		from string
	}{
		{&old.ContentType, new.ContentType}, {&old.CacheControl, new.CacheControl}, {&old.ContentDisposition, new.ContentDisposition},
		{&old.ContentEncoding, new.ContentEncoding}, {&old.ContentLanguage, new.ContentLanguage}, {&old.Expires, new.Expires},
	} {
		if f.from != "" {
			*f.to = f.from
		}
	}
	meta := maps.Clone(old.Metadata)
	for name, v := range new.Metadata {
		if meta == nil {
			meta = map[string]string{}
		}
		if meta[name] = v; v == "" {
			delete(meta, name)
		}
	}
	old.Metadata = meta
	return old
}

func (w *work) sayFolder() error {
	from, err := w.d.tree(*w.From)
	if err != nil {
		return err
	}
	var wrong error
	err = w.add(w.From.String(), func(yield func(queue.Job) bool) {
		for o, err := range from.Client.Objects(w.ctx, from.Bucket, s3client.ListOptions{Prefix: from.Prefix}) {
			if err != nil {
				wrong = err
				return
			}
			at := w.From.with(o.Key)
			if !yield(newJob(kindSay, inside(w.job, strings.TrimPrefix(o.Key, from.Prefix)), o.Size, task{From: &at, Headers: w.Headers, Whole: w.Whole})) {
				return
			}
		}
	})
	return errors.Join(wrong, err)
}
