package desk

import (
	"cmp"
	"context"
	"encoding/json"
	"maps"
	"net/http"
	"slices"
	"strconv"
	"strings"
	"sync"
	"time"

	"github.com/pablo-botella/jas3tool/internal/hint"
	"github.com/pablo-botella/jas3tool/internal/text"
	"github.com/pablo-botella/jas3tool/s3client"
)

// view is a place that is open in the page: what there is in it, as far as it has been
// read, in the order and with the filter that the user asked for, and what is marked.
//
// It is here because the table of the page asks only for the rows that fit in the window,
// by their position, and a store lists only from the beginning to the end: somebody has to
// keep what has come. This way nothing has to hold a million rows but this.
type view struct {
	opening
	ctx  context.Context // of all that is done for it, until another one takes its place
	stop context.CancelFunc

	mu      sync.Mutex
	things  []thing
	reading bool
	more    bool // there was too much to read it all
	err     error
	changes int // it goes up when what is shown may not be what it was

	order    []int32 // which of the things are shown, and how
	ordered  int     // how many there were when they were put in order; -1 is that it has to be done
	heaviest int64   // of the ones that are shown

	toWeigh    []string                   // the folders that are left to be weighed
	onScales   map[string]context.Context // and the ones that are being weighed
	weighed    int64                      // how many objects were found in them
	weighError error
	weighCtx   context.Context
	stopWeigh  context.CancelFunc
}

// opening is what the page asks to see.
type opening struct {
	View    string `json:"view"` // the name the page gives to what it has open: see turnOf
	At      place  `json:"at"`   // without a bucket, it is the list of them
	Flat    bool   `json:"flat"`
	Deleted bool   `json:"deleted"`
	// Again is that the page has it open already: what is there goes on being there, and
	// marked, until all has been read again.
	Again bool `json:"again"`
	arrangement
}

// arrangement is which rows are shown, and in which order.
type arrangement struct {
	Text string `json:"text"`
	By   string `json:"by"` // "name", "size" or "modified"
	Down bool   `json:"down"`
}

// thing is a row: an object, a folder or a bucket.
type thing struct {
	name    string // from the place on; the one of a folder ends in a slash
	key     string // what it is compared by
	class   string
	size    int64 // of a folder, -1 until it is weighed
	objects int64 // how many there are in a folder
	time    int64 // when it was modified, in seconds; of a bucket, when it was made
	weighed int64 // when a folder was weighed, in seconds
	folder  bool
	added   bool // a bucket that the user wrote
	deleted bool // it is there only because the bucket keeps versions
	marked  bool
}

func (t *thing) item() item {
	return item{Name: t.name, Size: max(t.size, 0), Deleted: t.deleted}
}

const (
	maxThings  = 1_000_000 // of a view: more than that nobody goes through
	maxViews   = 16        // that are kept at once
	weighers   = 4         // how many folders are weighed at once
	weightBars = 40        // the steps of the bar that tells what a thing weighs next to the others
)

// slot is what a page has open, and what will take its place when it has been read.
type slot struct {
	now, next *view
	turn      int
	used      time.Time
}

func (s *slot) close() {
	for _, v := range []*view{s.now, s.next} {
		if v != nil {
			v.stop()
		}
	}
}

// turnOf tells which page a name is of, and how many things it had opened: "page.7". With
// that, what is asked for in one place is not done in another one, whatever the order in
// which the requests of a page come.
func turnOf(id string) (page string, turn int) {
	page, n, _ := strings.Cut(id, ".")
	turn, _ = strconv.Atoi(n)
	return page, turn
}

// view returns what a page has open. If it does not say its turn, it is whatever that is.
func (d *Desk) view(id string) (*view, error) {
	page, turn := turnOf(id)
	d.mu.Lock()
	defer d.mu.Unlock()
	s := d.views[page]
	if s == nil || turn != 0 && turn != s.turn {
		return nil, badRequest("nothing is open there")
	}
	s.used = time.Now()
	return s.now, nil
}

// openView begins to read a place, and waits only for the first rows. Without a store there
// is nothing to read, and what was open is closed.
func (d *Desk) openView(ctx context.Context, o opening) (*viewState, error) {
	page, turn := turnOf(o.View)
	if page == "" {
		return nil, badRequest("it does not say which view")
	}
	if o.At.Profile == "" {
		d.mu.Lock()
		defer d.mu.Unlock()
		if s := d.views[page]; s != nil && s.turn <= turn {
			s.close()
			delete(d.views, page)
		}
		return &viewState{Held: d.holds()}, nil
	}
	v := &view{opening: o, reading: true, ordered: -1, onScales: map[string]context.Context{}}
	v.ctx, v.stop = context.WithCancel(d.ctx)

	d.mu.Lock()
	s := d.views[page]
	if s == nil {
		s = &slot{}
		d.views[page] = s
	}
	if turn < s.turn { // it comes late: the page is not waiting for it any more
		d.mu.Unlock()
		v.stop()
		return &viewState{}, nil
	}
	s.turn, s.used = turn, time.Now()
	if s.next != nil {
		s.next.stop()
		s.next = nil
	}
	var before *view
	if o.Again && s.now != nil && s.now.At == o.At && s.now.Flat == o.Flat && s.now.Deleted == o.Deleted {
		before, s.next = s.now, v
	} else {
		if s.now != nil {
			s.now.stop()
		}
		s.now = v
	}
	if len(d.views) > maxViews { // pages that are not there any more
		oldest := ""
		for id, s := range d.views {
			if oldest == "" || s.used.Before(d.views[oldest].used) {
				oldest = id
			}
		}
		d.views[oldest].close()
		delete(d.views, oldest)
	}
	d.mu.Unlock()

	ready := make(chan struct{})
	first := sync.OnceFunc(func() { close(ready) })
	if !d.spawn(func() {
		defer first()
		if before == nil {
			d.readView(v, first)
			return
		}
		d.readView(v, func() {})
		d.mu.Lock()
		defer d.mu.Unlock()
		if s.next != v { // the page has gone somewhere else
			return
		}
		left := v.take(before)
		s.now, s.next = v, nil
		d.spawn(func() { d.putOnScales(v, left) })
	}) {
		return nil, errClosing
	}
	select {
	case <-ready:
	case <-time.After(2 * time.Second): // it goes on, and the page asks again
	case <-ctx.Done():
		return nil, ctx.Err()
	}
	state, err := d.state(o.View)
	if err != nil { // the page has opened something else, and does not wait for this
		return &viewState{}, nil
	}
	return state, nil
}

// take goes on with what was done in the view that this one takes the place of, and tells
// which folders were left to be weighed. What cannot be read again stays as it was.
func (v *view) take(before *view) (toWeigh []string) {
	before.mu.Lock()
	defer before.mu.Unlock()
	before.stop()
	toWeigh = append(slices.Collect(maps.Keys(before.onScales)), before.toWeigh...)
	v.mu.Lock()
	defer v.mu.Unlock()
	v.arrangement = before.arrangement
	v.changes = before.changes + 1
	if v.err != nil {
		v.things, v.more = slices.Clone(before.things), before.more
		return toWeigh
	}
	known := map[string]*thing{}
	for i := range before.things {
		if t := &before.things[i]; t.marked || t.folder && t.size >= 0 {
			known[t.name] = t
		}
	}
	for i := range v.things {
		t := &v.things[i]
		if old := known[t.name]; old != nil {
			t.marked = old.marked
			if t.folder {
				t.size, t.objects, t.weighed = old.size, old.objects, old.weighed
			}
		}
	}
	return toWeigh
}

// readView reads what there is in a place. It tells when there is something to show.
func (d *Desk) readView(v *view, first func()) {
	add := func(things []thing, last bool) (full bool) {
		v.mu.Lock()
		defer v.mu.Unlock()
		v.things = append(v.things, things...)
		v.changes++
		if len(v.things) >= maxThings {
			v.more = true
		}
		// The end is told with what came last, so that who waits for the first lot and
		// gets the last one sees that there is nothing more to wait for.
		v.reading = v.reading && !last && !v.more
		return v.more
	}
	err := d.readPlace(v.ctx, v.opening, func(things []thing, last bool) bool {
		full := add(things, last)
		first()
		return full
	})
	v.mu.Lock()
	defer v.mu.Unlock()
	if v.reading || err != nil {
		v.reading, v.err = false, err
		v.changes++
	}
}

// readPlace gives what there is in a place, by lots, until it is told that it is enough.
// last says that nothing comes after a lot, and that the reading went well.
func (d *Desk) readPlace(ctx context.Context, o opening, lot func(things []thing, last bool) (enough bool)) error {
	if o.At.Bucket == "" {
		all, err := d.buckets(ctx, o.At.Profile)
		things := make([]thing, len(all))
		for i, b := range all {
			things[i] = thing{name: b.Name, key: sortKey(b.Name), size: -1, time: b.Time, folder: true, added: b.Added}
		}
		lot(things, err == nil)
		return err
	}
	c, err := d.client(o.At.Profile)
	if err != nil {
		return err
	}
	seen := map[string]bool{}
	for token := ""; ; {
		folders, things, next, err := listPlace(ctx, c, o, token)
		if err != nil {
			return err
		}
		for _, f := range folders {
			if name := strings.TrimPrefix(f, o.At.Key); name != "" && !seen[name] {
				seen[name] = true
				things = append(things, thing{name: name, key: sortKey(name), size: -1, folder: true})
			}
		}
		if lot(things, next == "") || next == "" {
			return nil
		}
		token = next
	}
}

// listPlace reads a page of what there is in a folder, or of all there is under it.
func listPlace(ctx context.Context, c *s3client.Client, o opening, token string) (folders []string, things []thing, next string, err error) {
	opt := s3client.ListOptions{Prefix: o.At.Key, Token: token}
	if !o.Flat {
		opt.Delimiter = "/"
	}
	add := func(obj s3client.Object, deleted bool) {
		name := strings.TrimPrefix(obj.Key, o.At.Key)
		if name == "" || strings.HasSuffix(name, "/") {
			return // it only keeps an empty folder
		}
		t := thing{name: name, key: sortKey(name), size: obj.Size, class: obj.StorageClass, deleted: deleted}
		if t.class == "STANDARD" {
			t.class = "" // that is what everybody expects
		}
		if !obj.Modified.IsZero() {
			t.time = obj.Modified.Unix()
		}
		things = append(things, t)
	}
	if !o.Deleted {
		page, err := c.List(ctx, o.At.Bucket, opt)
		if err != nil {
			return nil, nil, "", err
		}
		for _, obj := range page.Objects {
			add(obj, false)
		}
		return page.Prefixes, things, page.Next, nil
	}
	page, err := c.ListVersions(ctx, o.At.Bucket, opt)
	if err != nil {
		return nil, nil, "", err
	}
	for i, v := range page.Versions {
		switch {
		case !v.Latest:
		case !v.Deleted:
			add(v.Object, false)
		default:
			last, err := lastContent(ctx, c, o.At.Bucket, page.Versions[i:], page.Next != "")
			if err != nil {
				return nil, nil, "", err
			}
			if last != nil { // if not, there never was anything, or it was deleted for good
				v.Object.Size = last.Size
				add(v.Object, true)
			}
		}
	}
	return page.Prefixes, things, page.Next, nil
}

/* ---- What is shown ---- */

// arrange puts in order the things that are to be shown, if they are not. While they are
// being read it waits for there to be quite a few new ones. It is called with the lock.
func (v *view) arrange() {
	n := len(v.things)
	if v.ordered == n || v.ordered > 0 && v.reading && n < v.ordered+v.ordered/4+1000 {
		return
	}
	order := make([]int32, 0, n)
	matches := matcher(v.Text)
	v.heaviest = 0
	for i := range v.things {
		if t := &v.things[i]; v.Text == "" || matches(t.name) {
			order = append(order, int32(i))
			v.heaviest = max(v.heaviest, t.size)
		}
	}
	way := 1
	if v.Down {
		way = -1
	}
	slices.SortFunc(order, func(i, j int32) int {
		a, b := &v.things[i], &v.things[j]
		if a.folder != b.folder { // folders go first, always
			if a.folder {
				return -1
			}
			return 1
		}
		by := 0
		switch v.By {
		case "size":
			by = cmp.Compare(max(a.size, 0), max(b.size, 0)) * way
		case "modified":
			by = cmp.Compare(a.time, b.time) * way
		}
		if by == 0 {
			if by = cmp.Or(strings.Compare(a.key, b.key), strings.Compare(a.name, b.name)); v.By == "" || v.By == "name" {
				by *= way
			}
		}
		return by
	})
	v.order, v.ordered = order, n
}

// find returns the position of a thing among the ones that are shown, or -1. It is called
// with the lock.
func (v *view) find(name string) int {
	return slices.IndexFunc(v.order, func(i int32) bool { return v.things[i].name == name })
}

// row is a thing as the table of the page shows it.
type row struct {
	Name     string `json:"name"`  // the one it has
	Shown    string `json:"shown"` // the same one, for people
	Kind     string `json:"kind"`  // which icon it has
	Size     string `json:"size"`
	Weight   int    `json:"weight"` // from 0 to weightBars
	Modified string `json:"modified"`
	Class    string `json:"class,omitempty"`
	Bytes    int64  `json:"bytes"`
	Objects  int64  `json:"objects,omitempty"` // in a folder that was weighed
	Weighed  string `json:"weighed,omitempty"` // when it was
	Folder   bool   `json:"folder,omitempty"`
	Bucket   bool   `json:"bucket,omitempty"`
	Added    bool   `json:"added,omitempty"`
	Deleted  bool   `json:"deleted,omitempty"`
	Marked   bool   `json:"marked,omitempty"`
	Unmarked bool   `json:"unmarked,omitempty"` // it can be marked, and it is not
}

// when writes a moment for people.
func when(seconds int64) string {
	if seconds == 0 {
		return ""
	}
	return time.Unix(seconds, 0).Format("2006-01-02 15:04")
}

func (v *view) row(t *thing, cut map[string]bool) row {
	r := row{
		Name: t.name, Shown: text.Visible(t.name), Kind: kindOf(t.name), Class: t.class, Modified: when(t.time),
		Folder: t.folder, Added: t.added, Deleted: t.deleted, Marked: t.marked, Unmarked: !t.marked,
		Objects: t.objects, Weighed: when(t.weighed),
	}
	if t.size >= 0 {
		r.Size, r.Bytes = text.Size(t.size), t.size
	}
	if t.size > 0 && v.heaviest > 0 {
		r.Weight = max(1, int(float64(t.size)/float64(v.heaviest)*weightBars+.5))
	}
	switch {
	case cut[t.name]:
		r.Kind = "cut"
	case t.deleted:
		r.Kind = "deleted"
	case v.At.Bucket == "":
		r.Kind, r.Bucket, r.Unmarked = "bucket", true, false // they are not marked: they go one by one
	case t.folder:
		r.Kind = "folder"
	}
	return r
}

// landing is where the page wants to be when it asks for rows.
type landing struct {
	Name   string `json:"name"`   // on this one
	Begins string `json:"begins"` // or on the first one, from Near on, whose name begins like this
	Near   int    `json:"near"`   // or, if it is not there, in this position
}

// rows answers to the table of the page, with what it asks in a form: from which row and
// how many, or with which one in sight.
func (d *Desk) rows(r *http.Request) (any, error) {
	if err := r.ParseForm(); err != nil {
		return nil, badRequest("it cannot be understood: %v", err)
	}
	type result struct {
		Total  int  `json:"total"`
		Offset int  `json:"offset"`
		Select *int `json:"select_index,omitempty"`
	}
	out := struct {
		Data   []row  `json:"data"`
		Result result `json:"result"`
	}{Data: []row{}}
	offset, _ := strconv.Atoi(r.Form.Get("offset"))
	limit, _ := strconv.Atoi(r.Form.Get("limit"))
	v, err := d.view(r.Form.Get("view"))
	if err != nil || limit <= 0 {
		return out, nil // the table asks before there is anything
	}
	cut := d.cutFrom(v.At)
	v.mu.Lock()
	defer v.mu.Unlock()
	v.arrange()
	total := len(v.order)
	if raw := r.Form.Get("goto"); raw != "" && total > 0 {
		var to landing
		if err := json.Unmarshal([]byte(raw), &to); err != nil {
			return nil, badRequest("it cannot be understood where to go: %v", err)
		}
		at := -1
		if to.Begins != "" {
			at = v.begins(to.Begins, to.Near)
		} else if to.Name != "" {
			at = v.find(to.Name)
		}
		if at < 0 {
			at = min(max(to.Near, 0), total-1)
		}
		offset = at / limit * limit
		at -= offset
		out.Result.Select = &at
	}
	if offset >= total { // what there was there is gone
		offset = max(0, (total-1)/limit*limit)
	}
	out.Result.Total, out.Result.Offset = total, offset
	for _, i := range v.order[offset:min(offset+limit, total)] {
		out.Data = append(out.Data, v.row(&v.things[i], cut))
	}
	return out, nil
}

// begins looks for a name from a position on, and then from the beginning. It is called
// with the lock.
func (v *view) begins(text string, near int) int {
	text = fold(text)
	n := len(v.order)
	for i := range n {
		at := (max(near, 0) + i) % n
		if strings.HasPrefix(fold(v.things[v.order[at]].name), text) {
			return at
		}
	}
	return -1
}

// tally is how much there is of something.
type tally struct {
	Folders int   `json:"folders"`
	Objects int   `json:"objects"`
	Deleted int   `json:"deleted,omitempty"` // of the objects
	Size    int64 `json:"size"`
	// Partly is that there are folders, and it is not known what they weigh.
	Partly bool `json:"partly,omitempty"`
}

func (t *tally) add(x *thing) {
	if x.folder {
		t.Folders++
		t.Partly = t.Partly || x.size < 0
	} else {
		t.Objects++
		if x.deleted {
			t.Deleted++
		}
	}
	t.Size += max(x.size, 0)
}

// viewState is how a view is.
type viewState struct {
	At      place  `json:"at"`
	Flat    bool   `json:"flat"`
	Deleted bool   `json:"deleted"`
	Changes int    `json:"changes"`
	Reading bool   `json:"reading,omitempty"`
	More    bool   `json:"more,omitempty"`
	Error   string `json:"error,omitempty"`
	Hint    string `json:"hint,omitempty"`
	All     tally  `json:"all"`
	Shown   tally  `json:"shown"`
	Marked  tally  `json:"marked"`
	// Weighing is how many folders are left to be weighed, and Weighed how many objects
	// were found in them so far.
	Weighing   int    `json:"weighing,omitempty"`
	Weighed    int64  `json:"weighed,omitempty"`
	WeighError string `json:"weighError,omitempty"`
	Held       *hold  `json:"held,omitempty"`
}

// state tells how what a page has open is.
func (d *Desk) state(id string) (*viewState, error) {
	v, err := d.view(id)
	if err != nil {
		return nil, err
	}
	page, _ := turnOf(id)
	d.mu.Lock()
	again := d.views[page] != nil && d.views[page].next != nil // it is being read again
	held := d.holds()
	d.mu.Unlock()
	v.mu.Lock()
	defer v.mu.Unlock()
	v.arrange()
	s := &viewState{
		At: v.At, Flat: v.Flat, Deleted: v.Deleted, Changes: v.changes, Reading: v.reading || again, More: v.more,
		Weighing: len(v.toWeigh) + len(v.onScales), Weighed: v.weighed, Held: held,
	}
	if v.err != nil {
		s.Error, s.Hint = v.err.Error(), hint.Of(v.err)
	}
	if v.weighError != nil {
		s.WeighError = sentence(v.weighError)
	}
	for i := range v.things {
		t := &v.things[i]
		s.All.add(t)
		if t.marked {
			s.Marked.add(t)
		}
	}
	if v.Text == "" {
		s.Shown = s.All
	} else {
		for _, i := range v.order {
			s.Shown.add(&v.things[i])
		}
	}
	return s, nil
}

// rearrange changes which rows are shown, or their order.
func (d *Desk) rearrange(id string, a arrangement) (*viewState, error) {
	v, err := d.view(id)
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	if v.arrangement != a {
		v.arrangement, v.ordered = a, -1
		v.changes++
	}
	v.mu.Unlock()
	return d.state(id)
}

/* ---- What is marked ---- */

// marking is what the page asks to be marked, or not.
type marking struct {
	View string `json:"view"`
	// What is "flip", for Name; "range", for all between From and Name; or "all", "none"
	// and "invert", for the ones that are shown.
	What string `json:"what"`
	Name string `json:"name"`
	From string `json:"from"`
	// Was is the name that the range ended in before: what is not in it any more is not
	// marked either.
	Was string `json:"was"`
}

func (d *Desk) mark(m marking) (*viewState, error) {
	v, err := d.view(m.View)
	if err != nil {
		return nil, err
	}
	if v.At.Bucket == "" {
		return nil, badRequest("buckets go one by one")
	}
	if err := v.mark(m); err != nil {
		return nil, err
	}
	return d.state(m.View)
}

func (v *view) mark(m marking) error {
	v.mu.Lock()
	defer v.mu.Unlock()
	v.arrange()
	v.changes++
	switch m.What {
	case "flip", "range":
		to := v.find(m.Name)
		if to < 0 {
			return badRequest("%s is not there any more", text.Visible(m.Name))
		}
		from := v.find(m.From)
		if m.What == "flip" || from < 0 {
			t := &v.things[v.order[to]]
			t.marked = !t.marked
			return nil
		}
		if was := v.find(m.Was); was >= 0 {
			for _, i := range v.order[min(from, was) : max(from, was)+1] {
				v.things[i].marked = false
			}
		}
		for _, i := range v.order[min(from, to) : max(from, to)+1] {
			v.things[i].marked = true
		}
	case "all", "invert":
		for _, i := range v.order {
			v.things[i].marked = m.What == "all" || !v.things[i].marked
		}
	case "none":
		for i := range v.things {
			v.things[i].marked = false
		}
	default:
		return badRequest("there is no such way to mark: %q", m.What)
	}
	return nil
}

// chosen are the things that something is to be done with: one of them, if it is named,
// or the ones that are marked, in the order they are shown and then the ones that are not.
func (v *view) chosen(name string) ([]item, error) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if name != "" {
		for i := range v.things {
			if v.things[i].name == name {
				return []item{v.things[i].item()}, nil
			}
		}
		return nil, badRequest("%s is not there any more", text.Visible(name))
	}
	v.arrange()
	var out []item
	shown := make(map[int32]bool, len(v.order))
	for _, i := range v.order {
		shown[i] = true
		if v.things[i].marked {
			out = append(out, v.things[i].item())
		}
	}
	for i := range v.things {
		if v.things[i].marked && !shown[int32(i)] {
			out = append(out, v.things[i].item())
		}
	}
	return out, nil
}

/* ---- What is held, to leave it somewhere else ---- */

// held is what was copied, or cut.
type held struct {
	at    place
	items []item
	cut   bool
}

// hold is what the page knows of it.
type hold struct {
	What string `json:"what"`
	Cut  bool   `json:"cut"`
}

// holds tells the page what is held. It is called with the lock.
func (d *Desk) holds() *hold {
	if d.held == nil {
		return nil
	}
	return &hold{text.Visible(whatIs(d.held.items)), d.held.cut}
}

// cutFrom are the names of what was cut in a place.
func (d *Desk) cutFrom(at place) map[string]bool {
	d.mu.Lock()
	defer d.mu.Unlock()
	if d.held == nil || !d.held.cut || d.held.at != at {
		return nil
	}
	out := make(map[string]bool, len(d.held.items))
	for _, i := range d.held.items {
		out[i.Name] = true
	}
	return out
}

// picking is what the page asks to be held.
type picking struct {
	request
	How string `json:"how"` // "copy", "cut" or, to forget what there was, "none"
}

// pick holds what is chosen.
func (d *Desk) pick(p picking) (*viewState, error) {
	var h *held
	switch p.How {
	case "copy", "cut":
		r := p.request
		if err := d.resolve(&r); err != nil {
			return nil, err
		}
		if err := r.some(); err != nil {
			return nil, err
		}
		h = &held{at: r.At, items: alive(r.Items), cut: p.How == "cut"}
		if len(h.items) == 0 {
			return nil, badRequest("what is deleted has to be brought back first")
		}
	case "none":
	default:
		return nil, badRequest("there is no such way to pick: %q", p.How)
	}
	d.mu.Lock()
	d.held = h
	d.mu.Unlock()
	return d.state(p.View)
}

// alive are the things that are not deleted.
func alive(items []item) []item {
	return slices.DeleteFunc(slices.Clone(items), func(i item) bool { return i.Deleted })
}

/* ---- What folders weigh ---- */

// weigh adds up what there is in some folders of a view, which is not written anywhere:
// in one, if it is named, or in the ones that are marked or, if there are none, in all of
// them.
func (d *Desk) weigh(id, name string, stop bool) (*viewState, error) {
	v, err := d.view(id)
	if err != nil {
		return nil, err
	}
	v.mu.Lock()
	var names []string
	if stop {
		v.toWeigh = nil
		if v.stopWeigh != nil {
			v.stopWeigh()
		}
	} else {
		marked := slices.ContainsFunc(v.things, func(t thing) bool { return t.marked && t.folder })
		for i := range v.things {
			if t := &v.things[i]; t.folder && (t.name == name || name == "" && (t.marked || !marked)) {
				names = append(names, t.name)
			}
		}
	}
	v.mu.Unlock()
	d.putOnScales(v, names)
	return d.state(id)
}

// putOnScales has some folders of a view weighed, after the ones that were waiting.
func (d *Desk) putOnScales(v *view, names []string) {
	v.mu.Lock()
	defer v.mu.Unlock()
	if len(names) == 0 {
		return
	}
	if len(v.toWeigh)+len(v.onScales) == 0 {
		v.weighed, v.weighError = 0, nil
	}
	if v.weighCtx == nil || v.weighCtx.Err() != nil {
		v.weighCtx, v.stopWeigh = context.WithCancel(v.ctx)
	}
	for _, name := range names {
		if on := v.onScales[name]; (on == nil || on.Err() != nil) && !slices.Contains(v.toWeigh, name) {
			v.toWeigh = append(v.toWeigh, name)
		}
	}
	v.changes++
	d.weighMore(v)
}

// weighMore puts on the scales all the folders that fit at once. It is called with the
// lock.
func (d *Desk) weighMore(v *view) {
	for len(v.onScales) < weighers && len(v.toWeigh) > 0 && v.weighCtx.Err() == nil {
		name := v.toWeigh[0]
		v.toWeigh = v.toWeigh[1:]
		v.onScales[name] = v.weighCtx
		d.weighOne(v, name, v.weighCtx)
	}
	if len(v.onScales) == 0 {
		v.stopWeigh()
	}
}

func (d *Desk) weighOne(v *view, name string, ctx context.Context) {
	d.spawn(func() {
		size, objects, err := d.weighFolder(ctx, v, name)
		v.mu.Lock()
		defer v.mu.Unlock()
		if v.onScales[name] == ctx { // if not, it was stopped and it is being weighed again
			delete(v.onScales, name)
		}
		v.changes++
		if err == nil {
			if i := slices.IndexFunc(v.things, func(t thing) bool { return t.name == name }); i >= 0 {
				t := &v.things[i]
				t.size, t.objects, t.weighed = size, objects, time.Now().Unix()
				v.ordered = -1
			}
		} else if ctx.Err() == nil {
			v.weighError = err
		}
		d.weighMore(v)
	})
}

func (d *Desk) weighFolder(ctx context.Context, v *view, name string) (size, objects int64, err error) {
	c, err := d.client(v.At.Profile)
	if err != nil {
		return 0, 0, err
	}
	bucket, prefix := v.At.Bucket, v.At.Key+name
	if bucket == "" {
		bucket, prefix = name, ""
	}
	for token := ""; ; {
		page, err := c.List(ctx, bucket, s3client.ListOptions{Prefix: prefix, Token: token})
		if err != nil {
			return 0, 0, err
		}
		some := int64(0)
		for _, o := range page.Objects {
			if !strings.HasSuffix(o.Key, "/") {
				some++
			}
			size += o.Size
		}
		objects += some
		v.mu.Lock()
		v.weighed += some
		v.mu.Unlock()
		if token = page.Next; token == "" {
			return size, objects, nil
		}
	}
}
