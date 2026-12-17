package desk

import (
	"cmp"
	"context"
	"errors"
	"fmt"
	"io/fs"
	"os"
	"path/filepath"
	"slices"
	"strings"
	"sync"

	"github.com/pablo-botella/jas3tool/internal/text"
	"github.com/pablo-botella/jas3tool/queue"
	"github.com/pablo-botella/jas3tool/s3client"
	"github.com/pablo-botella/jas3tool/transfer"
)

// request is what the page asks to be done: something with some things of a folder. They
// are said one by one, or as what is chosen in a view.
type request struct {
	At    place  `json:"at"`    // the folder
	Items []item `json:"items"` // the things
	View  string `json:"view"`  // the view, instead of both
	Name  string `json:"name"`  // one thing of it; if there is none, the ones that are marked

	ask Dialogs
}

// item is something that is selected.
type item struct {
	Name    string `json:"name"` // from the folder on; the one of a folder ends in a slash
	Size    int64  `json:"size"`
	Version string `json:"version,omitempty"` // one of the object, and not the last one
	Deleted bool   `json:"deleted,omitempty"` // it is there only because the bucket keeps versions
}

func (i item) folder() bool { return strings.HasSuffix(i.Name, "/") }

// result is what the page gets. Done is false if the user thought better of it, or if
// there is still something to ask.
type result struct {
	Done bool      `json:"done"`
	Name string    `json:"name,omitempty"` // of something new in the folder
	Ask  *question `json:"ask,omitempty"`
}

// actions are what the page can ask for, by name.
var actions = map[string]func(*Desk, context.Context, request) (result, error){
	"upload-files":    (*Desk).uploadFiles,
	"upload-folder":   (*Desk).uploadFolder,
	"new-folder":      (*Desk).newFolder,
	"download":        (*Desk).download,
	"paste":           (*Desk).paste,
	"rename":          (*Desk).rename,
	"delete":          (*Desk).delete,
	"undelete":        (*Desk).undelete,
	"headers":         (*Desk).headers,
	"restore-version": (*Desk).restoreVersion,
	"delete-version":  (*Desk).deleteVersion,
	"unfinished":      (*Desk).unfinished,
	"add-store":       (*Desk).addStore,
	"edit-store":      (*Desk).editStore,
	"remove-store":    (*Desk).removeStore,
	"add-bucket":      (*Desk).addBucket,
	"remove-bucket":   (*Desk).removeBucket,
	"settings":        (*Desk).changeSettings,
}

// setup are the actions that are not about what there is in a store, and so do not need
// one that works.
var setup = map[string]bool{"add-store": true, "edit-store": true, "remove-store": true, "add-bucket": true, "remove-bucket": true, "settings": true}

// act does what the page, or a menu, asks for. It waits for the user to answer, but not
// for the work that comes out of it.
func (d *Desk) act(ctx context.Context, name string, r request) (result, error) {
	do := actions[name]
	if do == nil {
		return result{}, badRequest("there is no such thing to do: %q", name)
	}
	if !setup[name] { // better to know before asking anything
		if err := d.resolve(&r); err != nil {
			return result{}, err
		}
		if _, err := d.client(r.At.Profile); err != nil {
			return result{}, err
		}
	}
	return do(d, ctx, r)
}

// resolve finds out what a request is about.
func (d *Desk) resolve(r *request) error {
	if r.View != "" {
		v, err := d.view(r.View)
		if err != nil {
			return err
		}
		if r.At = v.At; len(r.Items) == 0 {
			if r.Items, err = v.chosen(r.Name); err != nil {
				return err
			}
		}
	}
	for _, i := range r.Items {
		if i.Name == "" {
			return badRequest("something selected has no name")
		}
	}
	return r.At.check()
}

// some checks that there is something to do it with.
func (r request) some() error {
	if len(r.Items) == 0 {
		return badRequest("there is nothing selected")
	}
	return nil
}

// one is for what can be done only with one thing.
func (r request) one() (item, error) {
	if err := r.some(); err != nil {
		return item{}, err
	}
	if len(r.Items) > 1 {
		return item{}, badRequest("it is for one at a time")
	}
	return r.Items[0], nil
}

// what names what is selected.
func (r request) what() string { return whatIs(r.Items) }

func whatIs(items []item) string {
	if len(items) == 1 {
		return items[0].Name
	}
	folders := int64(0)
	for _, i := range items {
		if i.folder() {
			folders++
		}
	}
	switch objects := int64(len(items)) - folders; {
	case folders == 0:
		return text.Count(objects, "object")
	case objects == 0:
		return text.Count(folders, "folder")
	default:
		return text.Count(objects, "object") + " and " + text.Count(folders, "folder")
	}
}

// names lists some names, and not more than can be read at a glance.
func names(all []string) string {
	const most = 8
	some := all[:min(len(all), most)]
	out := strings.Join(some, "\n")
	if more := len(all) - len(some); more > 0 {
		out += fmt.Sprintf("\nand %d more", more)
	}
	return out
}

// askThere asks what to do with what is already where something goes. It tells what the
// user chose, or that it was nothing.
func (r request) askThere(accept, where string, there []string, unsure bool) (string, bool) {
	if len(there) == 0 && !unsure {
		return thereReplace, true
	}
	choices := []string{"Replace it", "Leave it if it has the same size, and replace it if not", "Leave it as it is"}
	said := "This is already in " + where + ":\n\n" + names(there)
	if unsure {
		said = "Some of it may already be in " + where + "."
	}
	choice := choices[1]
	if !r.ask.Form("Already there", accept, note(said), input("What is already there", &choice, choices...)) {
		return "", false
	}
	return [...]string{thereReplace, thereSame, thereLeave}[slices.Index(choices, choice)], true
}

// maxLooked is how many objects are looked for, one by one, to warn that they are there.
const maxLooked = 1000

// areThere tells which of some objects are in a bucket. unsure is that it is not known.
func (d *Desk) areThere(ctx context.Context, in place, keys []string) (there []string, unsure bool) {
	c, err := d.client(in.Profile)
	if err != nil || len(keys) > maxLooked {
		return nil, true
	}
	ctx, cancel := context.WithCancel(ctx)
	defer cancel()
	found := make([]bool, len(keys))
	var mu sync.Mutex
	var wg sync.WaitGroup
	slots := make(chan bool, 16)
	for i, key := range keys {
		slots <- true
		wg.Go(func() {
			defer func() { <-slots }()
			if strings.HasSuffix(key, "/") { // a folder is there if there is something in it
				page, err := c.List(ctx, in.Bucket, s3client.ListOptions{Prefix: key, Max: 1})
				if err == nil {
					found[i] = len(page.Objects) > 0
					return
				}
			} else if _, err := c.Head(ctx, in.Bucket, key); err == nil {
				found[i] = true
				return
			} else if errors.Is(err, fs.ErrNotExist) {
				return
			}
			mu.Lock()
			defer mu.Unlock()
			unsure = true
			cancel()
		})
	}
	wg.Wait()
	for i, key := range keys {
		if found[i] {
			there = append(there, base(key))
		}
	}
	return there, unsure
}

// twice finds two things that would be the same one.
func twice(names []string) error {
	seen := map[string]bool{}
	for _, name := range names {
		if seen[name] {
			return badRequest("there are two that would be called %s", text.Visible(name))
		}
		seen[name] = true
	}
	return nil
}

/* ---- From this computer, and to it ---- */

func (d *Desk) uploadFiles(ctx context.Context, r request) (result, error) {
	files := r.ask.Files("Upload files to " + r.At.String())
	if len(files) == 0 {
		return result{}, nil
	}
	return d.upload(ctx, r, files)
}

func (d *Desk) uploadFolder(ctx context.Context, r request) (result, error) {
	folder := r.ask.Folder("Upload a folder to " + r.At.String())
	if folder == "" {
		return result{}, nil
	}
	return d.upload(ctx, r, []string{folder})
}

// upload stores files, and folders with all they have, in a folder of a store.
func (d *Desk) upload(ctx context.Context, r request, paths []string) (result, error) {
	at := r.At
	var jobs []queue.Job
	keys := make([]string, len(paths))
	tasks := make([]task, len(paths))
	sizes := make([]int64, len(paths))
	for i, path := range paths {
		fi, err := os.Stat(path)
		if err != nil {
			return result{}, err
		}
		name := filepath.Base(filepath.Clean(path))
		if name == string(filepath.Separator) || name == "." { // a whole disk
			name = cmp.Or(strings.Trim(filepath.VolumeName(path), `\/:`), "files")
		}
		if fi.IsDir() {
			name += "/"
		} else {
			sizes[i] = fi.Size()
		}
		to := at.with(at.Key + name)
		keys[i], tasks[i] = to.Key, task{File: path, To: &to}
	}
	if err := twice(keys); err != nil {
		return result{}, err
	}
	there, unsure := d.areThere(ctx, at, keys)
	do, ok := r.askThere("Upload", at.String(), there, unsure)
	if !ok {
		return result{}, nil
	}
	items := make([]item, len(paths))
	for i, t := range tasks {
		t.There = do
		kind := kindStore
		items[i].Name = base(keys[i])
		if items[i].folder() {
			kind = kindStoreFolder
		}
		jobs = append(jobs, newJob(kind, items[i].Name, sizes[i], t))
	}
	title := fmt.Sprintf("Upload %s to %v", whatFiles(items), at)
	return result{Done: true}, d.uploads.ask(ctx, title, []place{at}, jobs)
}

// whatFiles is whatIs for what is in this computer.
func whatFiles(items []item) string { return strings.Replace(whatIs(items), " object", " file", 1) }

func (d *Desk) download(ctx context.Context, r request) (result, error) {
	if len(r.Items) != 1 || r.Items[0].Version == "" {
		r.Items = alive(r.Items)
	}
	if err := r.some(); err != nil {
		return result{}, err
	}
	dir := r.ask.Folder("Download " + r.what() + " to")
	if dir == "" {
		return result{}, nil
	}
	into := &transfer.Folder{Path: dir}
	var jobs []queue.Job
	var there []string
	paths := make([]string, len(r.Items))
	for i, it := range r.Items {
		path, err := into.Place(strings.TrimSuffix(it.Name, "/"))
		if err != nil {
			return result{}, err
		}
		paths[i] = path
		if fi, err := os.Stat(path); err == nil && (!it.folder() || !fi.IsDir() || !isEmpty(path)) {
			there = append(there, filepath.Base(path))
		}
	}
	do, ok := r.askThere("Download", dir, there, false)
	if !ok {
		return result{}, nil
	}
	for i, it := range r.Items {
		from := r.At.with(r.At.Key + it.Name)
		from.Version = it.Version
		kind := kindRead
		if it.folder() {
			kind = kindReadFolder
		}
		jobs = append(jobs, newJob(kind, it.Name, it.Size, task{From: &from, File: paths[i], There: do}))
	}
	return result{Done: true}, d.downloads.ask(ctx, fmt.Sprintf("Download %s of %v to %s", r.what(), r.At, dir), nil, jobs)
}

func isEmpty(dir string) bool {
	f, err := os.Open(dir)
	if err != nil {
		return false
	}
	defer f.Close()
	names, _ := f.Readdirnames(1)
	return len(names) == 0
}

/* ---- In the stores ---- */

func (d *Desk) newFolder(ctx context.Context, r request) (result, error) {
	name := ""
	said := "In a store folders are only a part of the names. This makes an empty object that keeps the folder there while there is nothing in it."
	for {
		if !r.ask.Form("New folder", "Make it", note(said), input("Name", &name)) {
			return result{}, nil
		}
		name = strings.Trim(strings.TrimSpace(name), "/")
		if name != "" {
			break
		}
		said = "It has to have a name."
	}
	c, err := d.client(r.At.Profile)
	if err != nil {
		return result{}, err
	}
	name += "/"
	_, err = c.Put(ctx, r.At.Bucket, r.At.Key+name, strings.NewReader(""), 0, s3client.PutOptions{})
	if err != nil {
		return result{}, err
	}
	first, _, _ := strings.Cut(name, "/")
	return result{Done: true, Name: first + "/"}, nil
}

// copyName is the name of a copy that stays in the same folder: "report (copy).pdf".
func copyName(name string, n int) string {
	slash := ""
	if strings.HasSuffix(name, "/") {
		name, slash = strings.TrimSuffix(name, "/"), "/"
	}
	mark := " (copy)"
	if n > 1 {
		mark = fmt.Sprintf(" (copy %d)", n)
	}
	ext := ""
	if slash == "" {
		if i := strings.LastIndexByte(name, '.'); i > 0 {
			name, ext = name[:i], name[i:]
		}
	}
	return name + mark + ext + slash
}

// paste copies, or moves, what is held to the folder of the request.
func (d *Desk) paste(ctx context.Context, r request) (result, error) {
	d.mu.Lock()
	h := d.held
	d.mu.Unlock()
	if h == nil {
		return result{}, badRequest("there is nothing to paste")
	}
	if !r.At.folder() {
		return result{}, badRequest("%v is not a folder", r.At)
	}
	word, kind, folders := "Copy", kindCopy, kindCopyFolder
	if h.cut {
		word, kind, folders = "Move", kindMove, kindMoveFolder
	}
	keys := make([]string, len(h.items))
	tasks := make([]task, len(h.items))
	for i, it := range h.items {
		from := h.at.with(h.at.Key + it.Name)
		from.Version = it.Version
		to := r.At.with(r.At.Key + base(it.Name))
		if from == to {
			if h.cut {
				return result{}, badRequest("it is already there")
			}
			for n := 1; ; n++ {
				to.Key = r.At.Key + copyName(base(it.Name), n)
				there, unsure := d.areThere(ctx, r.At, []string{to.Key})
				if len(there) == 0 || unsure {
					break
				}
			}
		}
		if it.folder() {
			if err := d.canGo(from, to); err != nil {
				return result{}, err
			}
		}
		keys[i], tasks[i] = to.Key, task{From: &from, To: &to}
	}
	if err := twice(keys); err != nil {
		return result{}, err
	}
	there, unsure := d.areThere(ctx, r.At, keys)
	do, ok := r.askThere(word, r.At.String(), there, unsure)
	if !ok {
		return result{}, nil
	}
	var jobs []queue.Job
	for i, it := range h.items {
		tasks[i].There = do
		k := kind
		if it.folder() {
			k = folders
		}
		jobs = append(jobs, newJob(k, base(keys[i]), it.Size, tasks[i]))
	}
	touches := []place{r.At}
	if h.cut {
		touches = append(touches, h.at)
	}
	if err := d.changes.ask(ctx, fmt.Sprintf("%s %s of %v to %v", word, whatIs(h.items), h.at, r.At), touches, jobs); err != nil {
		return result{}, err
	}
	d.mu.Lock()
	defer d.mu.Unlock()
	if h.cut && d.held == h { // it is not where it was any more
		d.held = nil
	}
	return result{Done: true}, nil
}

// canGo tells why a folder cannot be copied to another, if it cannot: because one is in
// the other.
func (d *Desk) canGo(from, to place) error {
	a, err := d.tree(from)
	if err != nil {
		return err
	}
	b, err := d.tree(to)
	if err != nil {
		return err
	}
	_, err = a.Into(b)
	if err != nil {
		return wrongRequest(err.Error())
	}
	return nil
}

func (d *Desk) rename(ctx context.Context, r request) (result, error) {
	it, err := r.one()
	if err != nil {
		return result{}, err
	}
	old := strings.TrimSuffix(it.Name, "/")
	name := old
	for said := ""; ; {
		fields := []Field{input("New name of "+base(old), &name)}
		if it.folder() {
			fields = append(fields, note("A store does not rename: it copies what is in the folder and deletes the original, object by object."))
		}
		if said != "" {
			fields = append([]Field{note(said)}, fields...)
		}
		if !r.ask.Form("Rename", "Rename", fields...) {
			return result{}, nil
		}
		name = strings.Trim(strings.TrimSpace(name), "/")
		if name != "" {
			break
		}
		said = "It has to have a name."
	}
	if name == old {
		return result{}, nil
	}
	from := r.At.with(r.At.Key + it.Name)
	to := r.At.with(r.At.Key + name)
	kind := kindMove
	if it.folder() {
		to.Key += "/"
		kind = kindMoveFolder
		if err := d.canGo(from, to); err != nil {
			return result{}, err
		}
	}
	there, unsure := d.areThere(ctx, r.At, []string{to.Key})
	do, ok := r.askThere("Rename", r.At.String(), there, unsure)
	if !ok {
		return result{}, nil
	}
	job := newJob(kind, name+it.Name[len(old):], it.Size, task{From: &from, To: &to, There: do})
	return result{Done: true}, d.changes.ask(ctx, fmt.Sprintf("Rename %v to %s", from, name), []place{r.At}, []queue.Job{job})
}

func (d *Desk) delete(ctx context.Context, r request) (result, error) {
	if err := r.some(); err != nil {
		return result{}, err
	}
	gone := 0 // the ones that were deleted before
	all := make([]string, len(r.Items))
	for i, it := range r.Items {
		if it.Version != "" {
			return result{}, badRequest("that is a version")
		}
		all[i] = it.Name
		if it.Deleted {
			gone++
		}
	}
	fields := []Field{note("Delete this of " + r.At.String() + "?\n\n" + names(all))}
	what := []string{"Only what there is now: it can be brought back", "All the versions there are: it cannot be brought back"}
	choice := what[0]
	switch d.keepsVersions(ctx, r.At) {
	case s3client.VersionsNever:
		fields = append(fields, note("It cannot be brought back."))
	default:
		if gone == len(r.Items) {
			choice = what[1]
			fields = append(fields, note("It is already deleted. This deletes the versions that are left, and it cannot be brought back."))
			break
		}
		fields = append(fields, note("This bucket keeps versions: what is deleted goes on taking up space until its versions are deleted too."),
			input("Delete", &choice, what...))
	}
	if !r.ask.Form("Delete", "Delete", fields...) {
		return result{}, nil
	}
	every := choice == what[1]
	home := r.At
	var jobs []queue.Job
	var keys []string
	send := func() {
		if len(keys) > 0 {
			jobs = append(jobs, newJob(kindDelete, whatDeleted(r.At.Key, keys), 0, task{From: &home, Names: keys, All: every}))
			keys = nil
		}
	}
	for _, it := range r.Items {
		if it.folder() {
			from := r.At.with(r.At.Key + it.Name)
			jobs = append(jobs, newJob(kindDeleteFolder, it.Name, 0, task{From: &from, All: every}))
			continue
		}
		if keys = append(keys, r.At.Key+it.Name); len(keys) == s3client.MaxDelete {
			send()
		}
	}
	send()
	title := fmt.Sprintf("Delete %s of %v", r.what(), r.At)
	if every {
		title += ", all the versions"
	}
	return result{Done: true}, d.changes.ask(ctx, title, []place{r.At}, jobs)
}

// whatDeleted names some keys of a folder.
func whatDeleted(prefix string, keys []string) string {
	first := strings.TrimPrefix(keys[0], prefix)
	if len(keys) == 1 {
		return first
	}
	return fmt.Sprintf("%s and %d more", first, len(keys)-1)
}

func (d *Desk) undelete(ctx context.Context, r request) (result, error) {
	if err := r.some(); err != nil {
		return result{}, err
	}
	home := r.At
	var jobs []queue.Job
	var keys []string
	for _, it := range r.Items {
		if it.folder() {
			from := r.At.with(r.At.Key + it.Name)
			jobs = append(jobs, newJob(kindBringFolder, it.Name, 0, task{From: &from}))
		} else if it.Deleted {
			keys = append(keys, r.At.Key+it.Name)
		}
	}
	if len(keys) > 0 {
		jobs = append(jobs, newJob(kindBring, whatDeleted(r.At.Key, keys), 0, task{From: &home, Names: keys}))
	}
	if len(jobs) == 0 {
		return result{}, badRequest("nothing of that is deleted")
	}
	return result{Done: true}, d.changes.ask(ctx, fmt.Sprintf("Bring back %s of %v", r.what(), r.At), []place{r.At}, jobs)
}

func (d *Desk) restoreVersion(ctx context.Context, r request) (result, error) {
	it, err := r.one()
	if err != nil || it.Version == "" {
		return result{}, cmp.Or(err, badRequest("it does not say which version"))
	}
	to := r.At.with(r.At.Key + it.Name)
	from := to
	from.Version = it.Version
	job := newJob(kindCopy, it.Name, it.Size, task{From: &from, To: &to})
	return result{Done: true}, d.changes.ask(ctx, fmt.Sprintf("Make version %s of %v the last one", it.Version, to), []place{r.At}, []queue.Job{job})
}

func (d *Desk) deleteVersion(ctx context.Context, r request) (result, error) {
	it, err := r.one()
	if err != nil || it.Version == "" {
		return result{}, cmp.Or(err, badRequest("it does not say which version"))
	}
	from := r.At.with(r.At.Key + it.Name)
	said := fmt.Sprintf("Delete version %s of %v?\n\nIt cannot be brought back.", it.Version, from)
	if it.Deleted {
		said = fmt.Sprintf("%v is marked as deleted. Without the mark there will be again what there was before.", from)
	}
	if !r.ask.Form("Delete a version", "Delete", note(said)) {
		return result{}, nil
	}
	home := r.At
	job := newJob(kindDelete, it.Name+" "+it.Version, 0, task{From: &home, Names: []string{from.Key}, Versions: []string{it.Version}})
	return result{Done: true}, d.changes.ask(ctx, fmt.Sprintf("Delete version %s of %v", it.Version, from), []place{r.At}, []queue.Job{job})
}

/* ---- What objects say of themselves ---- */

func (d *Desk) headers(ctx context.Context, r request) (result, error) {
	r.Items = alive(r.Items)
	if err := r.some(); err != nil {
		return result{}, err
	}
	var h s3client.Headers
	whole := len(r.Items) == 1 && !r.Items[0].folder()
	said := "What is left empty stays as it is. In the metadata, a name with nothing after it is taken out."
	if whole {
		o, err := d.object(r.At.with(r.At.Key + r.Items[0].Name))
		if err != nil {
			return result{}, err
		}
		info, err := o.Client.Head(ctx, o.Bucket, o.Key)
		if err != nil {
			return result{}, err
		}
		h, said = info.Headers, r.Items[0].Name
	}
	meta := writeMetadata(h.Metadata)
	var fields []Field
	for _, f := range headerFields(&h) {
		fields = append(fields, input(f.name, f.value))
	}
	fields = append(fields, memo("Metadata, name: value", &meta, 4), note("The store makes a copy of the object onto itself, with this in it."))
	for {
		if !r.ask.Form("Headers of "+r.what(), "Change", append([]Field{note(said)}, fields...)...) {
			return result{}, nil
		}
		for _, f := range headerFields(&h) {
			*f.value = strings.TrimSpace(*f.value)
		}
		var err error
		if h.Metadata, err = readMetadata(meta); err == nil {
			break
		}
		said = sentence(err)
	}
	if !whole && h.Metadata == nil && !slices.ContainsFunc(headerFields(&h), func(f headerField) bool { return *f.value != "" }) {
		return result{}, nil // nothing is to be changed
	}
	var jobs []queue.Job
	for _, it := range r.Items {
		from := r.At.with(r.At.Key + it.Name)
		kind := kindSay
		if it.folder() {
			kind = kindSayFolder
		}
		jobs = append(jobs, newJob(kind, it.Name, it.Size, task{From: &from, Headers: &h, Whole: whole}))
	}
	return result{Done: true}, d.changes.ask(ctx, fmt.Sprintf("Change the headers of %s of %v", r.what(), r.At), []place{r.At}, jobs)
}

func writeMetadata(meta map[string]string) string {
	var lines []string
	for name, value := range meta {
		lines = append(lines, name+": "+value)
	}
	slices.Sort(lines)
	return strings.Join(lines, "\n")
}

func readMetadata(s string) (map[string]string, error) {
	var out map[string]string
	for line := range strings.Lines(s) {
		line = strings.TrimSpace(line)
		if line == "" {
			continue
		}
		name, value, _ := strings.Cut(line, ":")
		if name = strings.ToLower(strings.TrimSpace(name)); name == "" || strings.ContainsFunc(name, func(r rune) bool {
			return (r < 'a' || r > 'z') && (r < '0' || r > '9') && r != '-' && r != '_' && r != '.'
		}) {
			return nil, fmt.Errorf("%q cannot be the name of a piece of metadata: it is made of letters, digits and hyphens", name)
		}
		if out == nil {
			out = map[string]string{}
		}
		out[name] = strings.TrimSpace(value)
	}
	return out, nil
}

/* ---- What was left half way ---- */

// maxUnfinished is how many unfinished uploads are listed.
const maxUnfinished = 1000

func (d *Desk) unfinished(ctx context.Context, r request) (result, error) {
	c, err := d.client(r.At.Profile)
	if err != nil {
		return result{}, err
	}
	var all []s3client.Upload
	for u, err := range c.Uploads(ctx, r.At.Bucket, r.At.Key) {
		if err != nil {
			return result{}, err
		}
		if all = append(all, u); len(all) == maxUnfinished {
			break
		}
	}
	if len(all) == 0 {
		r.ask.Form("Unfinished uploads", "", note("There are none in "+r.At.String()+"."))
		return result{}, nil
	}
	var lines strings.Builder
	for _, u := range all {
		fmt.Fprintf(&lines, "%s  %s\n", u.Started.Local().Format("2006-01-02 15:04"), text.Visible(u.Key))
	}
	if !r.ask.Form("Unfinished uploads", "Delete them",
		note("What is large goes in parts. These uploads were begun, by this program or by another, and never ended. Their parts take up space although there is no object to see. If one of them is still going on, deleting it makes it fail."),
		toRead(text.Count(int64(len(all)), "upload"), lines.String(), 10)) {
		return result{}, nil
	}
	for _, u := range all {
		if err := c.Abort(ctx, r.At.Bucket, u.Key, u.ID); err != nil {
			return result{}, err
		}
	}
	d.changes.say(green, "deleted", fmt.Sprintf("%s of %v", text.Count(int64(len(all)), "unfinished upload"), r.At))
	return result{Done: true}, nil
}
