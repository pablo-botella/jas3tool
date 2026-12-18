---
mkskill:
  pos: 10
---

# jas3tool

Just Another S3 Tool: a command line tool and a desktop program for S3-compatible
stores, and the Go packages they are made of. **Work in progress.**

- **`jas3tool`, the command**: `ls`, `stat`, `du`, `cat`, `get`, `put`, `cp`, `mv`, `rm`,
  `undelete`, `url`, `uploads` and `profiles`. It writes text for people, or one JSON
  object per line for other programs.
- **`jas3gui`, the window**: the objects in a list to browse, and the work that moves them
  in queues that outlive the program, each one with its log. Windows and Linux.
- **The packages**: `s3client` speaks the S3 protocol over the standard library alone;
  `transfer` moves whole objects, in parts, in parallel, and goes on where it was;
  `profiles` reads and writes the credentials file; `s3test` is an S3 store in memory,
  for tests; `queue` keeps long lists of work in SQLite.

Any store that speaks the protocol will do. No provider is assumed: the address of the
store is always written down, and nothing else is needed from it.

```sh
go install github.com/pablo-botella/jas3tool/cmd/jas3tool@latest   # the command
go install github.com/pablo-botella/jas3tool/cmd/jas3gui@latest    # the window, with cgo: see "The window"
go get github.com/pablo-botella/jas3tool                           # the packages
```

What it is good at:

- **Large objects.** What is large goes in parts, several at once, read from the file
  as they go and never whole in memory. A file of 100 GiB is 6,400 parts of 16 MiB.
  A connection that breaks goes on where it was, and with `-resume` so does a program
  that was stopped: only what is missing is sent again.
- **Many objects.** `jas3tool` writes a listing page by page as it comes, so a folder of
  a million objects starts at once; the window shows the first rows while it reads the
  rest, and keeps its work in SQLite, not in memory.
- **Scripts.** With `-json`, every line is an object with a `type`. Exit codes say how it
  went. What `ls -names` writes is what the other commands read with `-from`.
- **Nothing half done.** A file takes its name when it is whole, as an object does in
  the store. A move deletes the original only once the copy is known to be there.
- **Keys stay where they are.** The credentials file can say in which variable of the
  environment each key is; no key is ever written on the command line, nor shown, nor
  logged.
