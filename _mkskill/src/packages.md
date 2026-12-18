---
mkskill:
  pos: 70
---

## The packages

The programs are made of packages that can be used on their own. Each one has its
documentation in `go doc`.

| Package | What it is |
|---|---|
| `s3client` | the S3 protocol, over the standard library alone: a method for each operation |
| `transfer` | whole objects: files to a store and back, and from one place to another, in parts, in parallel, going on after a stop |
| `profiles` | the credentials file: read it, find a profile, change it, write it back |
| `s3test` | an S3 store in memory, for tests, which can misbehave on purpose |
| `queue` | long lists of work kept in SQLite, that outlive the program |

### s3client

```go
c, err := s3client.New(s3client.Config{
	Endpoint:  "https://s3.example.com", // always named: no provider is assumed
	Region:    "auto",
	PathStyle: true,                      // endpoint/bucket/key; false is bucket.endpoint/key
	AccessKey: access,                    // both keys empty: unsigned, for what is public
	SecretKey: secret,
})
for o, err := range c.Objects(ctx, "photos", s3client.ListOptions{Prefix: "2026/"}) {
	if err != nil {
		return err
	}
	fmt.Println(o.Key, o.Size)
}
link, err := c.Link("photos", "2026/beach.jpg", time.Hour, s3client.LinkOptions{})
```

Each method is one operation: `Buckets`, `List`, `Pages` and `Objects`, `Head`, `Get`,
`Put`, `Copy`, `Delete` and `DeleteMany`; the versions, with `Versions`,
`DeleteVersion` and `Versioning`; the parts, with `Create`, `UploadPart`, `CopyPart`,
`Complete`, `Abort`, `Parts` and `Uploads`; and the links, with `Link` and `URL`. Around
each one is what every caller would otherwise write: the signature (AWS Signature
Version 4), another try when a failure may pass, giving up on a connection that stopped
moving, and an `*s3client.Error` that says what the store said.

### transfer

```go
m, err := transfer.New(transfer.Options{}) // 8 requests at once, parts of 16 MiB
to := transfer.Object{Client: c, Bucket: "photos", Key: "2026/beach.jpg"}
res, err := m.Upload(ctx, "beach.jpg", to, transfer.UploadOptions{Resume: true})
res, err = m.Download(ctx, to, "copy.jpg", transfer.DownloadOptions{Resume: true})
res, err = m.Copy(ctx, to, transfer.Object{Client: other, Bucket: "archive", Key: "beach.jpg"}, transfer.CopyOptions{})
```

A `Mover` shares its requests, its parts and its limit of speed among all that it moves
at once, from as many goroutines as wanted. `UploadFrom` and `DownloadTo` take a reader
and a writer; `Move` deletes the original only once the copy is known to be there; and
`Filter`, `Files` and `Tree` are the pieces the commands use to walk folders. See
"Large objects" for what it does with what is large.

### profiles

```go
path, err := profiles.DefaultPath()
f, err := profiles.Load(path)
p, err := f.Find("web")
cfg, err := p.Config() // an s3client.Config, with the keys from wherever the file says
c, err := s3client.New(cfg)
```

`Set`, `Remove` and `Save` change the file and write it back whole. No error of the
package shows the value of a key.

### s3test

```go
srv := s3test.New("photos")
defer srv.Close()
srv.Set("photos", "a.txt", []byte("hello"), nil)
c, err := s3client.New(s3client.Config{
	Endpoint: srv.URL, Region: srv.Region, PathStyle: true,
	AccessKey: srv.AccessKey, SecretKey: srv.SecretKey,
})
```

It is to a store what `net/http/httptest` is to a web server, and as strict as stores
are: it checks the signature of every request against what was really received, the
hash of every body, the size of the parts and the clock. Its fields take abilities away
(`NoCopyAcross`, `NoBatchDelete`, `NoURLEncoding`), make it keep versions or answer in
small pages, and `Misbehave` makes requests fail, hang or go slowly, the way stores and
networks do. It shares no code with `s3client`, so that a mistake in one is not repeated
in the other.

### queue

```go
db, err := sql.Open("sqlite", "work.db?_pragma=journal_mode(wal)&_pragma=busy_timeout(5000)")
store, err := queue.Open(ctx, db)
q, err := store.Queue(ctx, "uploads")
go q.Run(ctx, 4, func(ctx context.Context, job queue.Job, progress queue.Progress) error {
	return upload(ctx, job.Data, progress)
})
id, err := q.New(ctx, queue.Batch{Title: "my photos"}, slices.Values(jobs))
```

Jobs come in batches, which is what a person asks for at once. A queue can be paused, a
batch cancelled, and what failed tried again. A failure that is about everything, like
having no network, does not cost each job anything: see `queue.Hold`. If the program
ends, or dies, what was not finished is done the next time. The driver is the caller's
choice: the package imports none.
