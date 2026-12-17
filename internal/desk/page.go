package desk

import (
	"context"
	"embed"
	"encoding/json"
	"net/http"
	"path"
	"strconv"
)

//go:generate go run ../iconfont page

//go:embed page
var files embed.FS

// The types of the files of the page. The system has its own idea of them, and not always
// the right one.
var types = map[string]string{
	".html": "text/html; charset=utf-8",
	".css":  "text/css; charset=utf-8",
	".js":   "text/javascript; charset=utf-8",
	".svg":  "image/svg+xml",
	".ttf":  "font/ttf",
	"":      "text/plain; charset=utf-8",
}

// told reads what a request tells, for a function that needs it.
func told[T, R any](f func(context.Context, T) (R, error)) func(*http.Request) (any, error) {
	return func(r *http.Request) (any, error) {
		var v T
		if err := json.NewDecoder(r.Body).Decode(&v); err != nil {
			return nil, badRequest("it cannot be understood: %v", err)
		}
		return f(r.Context(), v)
	}
}

// Handler serves the page that shows the stores, and all it asks for.
func (d *Desk) Handler() http.Handler {
	mux := http.NewServeMux()
	mux.HandleFunc("GET /{file...}", func(w http.ResponseWriter, r *http.Request) {
		name := r.PathValue("file")
		if name == "" {
			name = "index.html"
		}
		data, err := files.ReadFile("page/" + name)
		if err != nil {
			http.NotFound(w, r)
			return
		}
		h := w.Header()
		h.Set("Content-Type", types[path.Ext(name)])
		h.Set("X-Content-Type-Options", "nosniff")
		// Nothing of a store can become a part of the program, whatever it is called.
		h.Set("Content-Security-Policy", "default-src 'none'; script-src 'self'; style-src 'self' 'unsafe-inline'; font-src 'self'; img-src 'self' data:; connect-src 'self'; base-uri 'none'; form-action 'none'")
		w.Write(data)
	})
	get := func(path string, f func(*http.Request) (any, error)) {
		mux.HandleFunc("GET /api/"+path, func(w http.ResponseWriter, r *http.Request) {
			v, err := f(r)
			answer(w, v, err)
		})
	}
	// What the page remembers from one time to the next is kept here, with the rest: the
	// engine has a place for that, but not every one of them for an address like this one.
	get("memory", func(*http.Request) (any, error) {
		out := struct {
			Page json.RawMessage `json:"page"`
			Tabs bool            `json:"tabs"` // the work has a tab of its own, to go to
		}{json.RawMessage("{}"), d.opt.Show != nil}
		return out, d.recall("page", &out.Page)
	})
	get("stores", func(r *http.Request) (any, error) {
		all, err := d.stores()
		return struct {
			File   string  `json:"file"`
			Stores []store `json:"stores"`
		}{d.opt.Credentials, all}, err
	})
	get("buckets", func(r *http.Request) (any, error) {
		all, err := d.buckets(r.Context(), r.URL.Query().Get("profile"))
		out := struct {
			Buckets []bucket `json:"buckets"`
			Error   string   `json:"error,omitempty"` // there can be some and an error
		}{Buckets: all}
		if err != nil {
			out.Error = sentence(err)
		}
		return out, nil
	})
	get("view", func(r *http.Request) (any, error) { return d.state(r.URL.Query().Get("view")) })
	get("details", d.details)
	get("versions", d.versions)
	get("keeps", d.keepsThem)
	get("link", d.link)
	get("activity", func(*http.Request) (any, error) { return d.Activity(), nil })
	get("failures", func(r *http.Request) (any, error) {
		batch, _ := strconv.ParseInt(r.URL.Query().Get("batch"), 10, 64)
		return d.Failures(r.Context(), r.URL.Query().Get("queue"), batch)
	})
	mux.HandleFunc("GET /api/content", d.content)

	post := func(path string, f func(*http.Request) (any, error)) {
		mux.HandleFunc("POST /api/"+path, func(w http.ResponseWriter, r *http.Request) {
			v, err := f(r)
			answer(w, v, err)
		})
	}
	post("memory", told(func(_ context.Context, page json.RawMessage) (any, error) {
		return result{Done: true}, d.remember("page", page)
	}))
	post("open", told(d.openView))
	post("arrange", told(func(_ context.Context, r struct {
		View string `json:"view"`
		arrangement
	}) (any, error) {
		return d.rearrange(r.View, r.arrangement)
	}))
	post("mark", told(func(_ context.Context, m marking) (any, error) { return d.mark(m) }))
	post("pick", told(func(_ context.Context, p picking) (any, error) { return d.pick(p) }))
	post("weigh", told(func(_ context.Context, r struct {
		View string `json:"view"`
		Name string `json:"name"` // one folder; if there is none, the ones that are marked, or all
		Stop bool   `json:"stop"`
	}) (any, error) {
		return d.weigh(r.View, r.Name, r.Stop)
	}))
	post("rows", d.rows)
	post("do/{what}", func(r *http.Request) (any, error) {
		return told(func(ctx context.Context, req request) (any, error) { return d.begin(ctx, r.PathValue("what"), req) })(r)
	})
	post("reply", told(func(ctx context.Context, r reply) (any, error) { return d.reply(ctx, r) }))
	post("queue/{what}", func(r *http.Request) (any, error) {
		q := r.URL.Query()
		batch, _ := strconv.ParseInt(q.Get("batch"), 10, 64)
		return result{Done: true}, d.Order(r.Context(), q.Get("queue"), r.PathValue("what"), batch)
	})
	post("show", func(*http.Request) (any, error) {
		if d.opt.Show != nil {
			d.opt.Show()
		}
		return result{Done: true}, nil
	})
	return mux
}
