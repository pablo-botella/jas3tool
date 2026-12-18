---
name: jas3tool
description: "Just Another S3 Tool: a command line tool and a desktop program for S3-compatible stores, and the Go packages they are made of. Use when working with the jas3tool command (ls, stat, du, cat, get, put, cp, mv, rm, undelete, url, uploads, profiles; text or JSON lines), with jas3gui, or with the Go packages under github.com/pablo-botella/jas3tool: s3client (the S3 protocol over the standard library), transfer (whole objects, in parts, in parallel, resumable), profiles (the credentials file) and s3test (an S3 store in memory for tests)."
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

## Rules for agents

- **Addresses** are `s3://bucket/key`, or `s3://profile@bucket/key` for another store; one
  that ends in a slash is a folder. Keys are taken as they are: nothing is encoded.
- **Read results with `-json`**: one object per line, each with a `type`. Go by the exit
  code: 0 all went well, 1 something failed, 2 it was asked for wrongly, 130 interrupted.
- **Look before acting in bulk**: run `rm -r`, `mv -r` and `cp -r` first with `-dry-run`.
  `rm` does not ask.
- **Keys never travel**: not on a command line, not in a file of a repository, not in a log.
  A profile names the environment variables that hold them (`access_key_env`,
  `secret_key_env`, or their `_b64` forms). `jas3tool profiles` shows where each key comes
  from, never the key.
- **Versions**: where a bucket keeps them, `rm` only marks objects as deleted and they go
  on taking up space; `undelete` brings them back. `rm -versions` and `rm -version` cannot
  be undone.
- **Large files**: `put` and `get` with `-resume` go on after a stop. What a stopped upload
  leaves in the store is listed by `jas3tool uploads`, and given up with `-abort`.
- **In Go**: `s3client` for single operations, `transfer` for whole objects, `profiles`
  for the credentials file. Tests use `s3test`, a store in memory, never a real one; the
  tests against a real store run only when `JAS3TOOL_TEST_PROFILE` and
  `JAS3TOOL_TEST_BUCKET` say where.
- **Building**: `cmd/jas3tool` and the packages take no cgo; `cmd/jas3gui` does, and on
  Linux the GTK 3 headers. `go vet ./...` and `go test ./...` from the root.

## Stores, profiles and addresses

A **store** is anything that speaks the S3 protocol, wherever it is. A **profile** is a
store and who is asking: an endpoint, a region, and a pair of keys, or none for what is
public. Profiles have names, and live in the credentials file.

A **bucket** is not in the profile: it goes in the address of each object, so one
profile serves all the buckets its keys can see.

```
s3://bucket/key              an object, in the store of the profile in use
s3://profile@bucket/key      an object, in the store of that profile
s3://bucket/photos/2026/     a folder: an address that ends in a slash
s3://bucket                  the whole bucket
```

The key is all there is after the first slash, taken as it is: spaces, accents, `%`
and `*` are just characters, and nothing has to be encoded. With the profile in the
address one command can use several stores at once:

```sh
jas3tool cp -r s3://web@site/ s3://backup@archive/site/
```

**There are no folders** in a store, only names with slashes. There is nothing to
create, and a folder with nothing in it is not there. The window shows them as folders
all the same, and makes a new one with an empty object whose name ends in a slash, the
way most tools do.

**Versions.** A bucket can be told, in the store, to keep versions. From then on nothing
is lost in it: an object that is replaced leaves the one there was as an old version, and
one that is deleted only gets a mark that says so. That is also how a bucket seems empty
and is not: what takes up space, and is paid for, are all the versions. Both programs can
list them, read them, bring back what was deleted and make an old version the last one
again; deleting a version is the only thing that cannot be undone.

## The credentials file

The stores are in a JSON file, each one under the name of its profile. It is the same
file, field by field, as the one of
[mskblob](https://github.com/pablo-botella/mskblob), so one file serves both:

```json
{
  "web": {
    "endpoint": "https://s3.example.com",
    "region": "auto",
    "path_style": true,
    "access_key_env": "WEB_S3_ACCESS",
    "secret_key_env_b64": "WEB_S3_SECRET"
  },
  "backup": {
    "endpoint": "https://storage.example.net",
    "region": "eu-central",
    "access_key_env": "BACKUP_S3_ACCESS",
    "secret_key_env": "BACKUP_S3_SECRET"
  },
  "public": { "endpoint": "https://s3.example.com", "path_style": true }
}
```

| Field | What it is |
|---|---|
| `endpoint` | the address of the store, with its scheme: always written, no provider is assumed |
| `region` | the name the store gives to where it is; it is part of the signature, so it is needed with keys |
| `path_style` | `true`: buckets go in the path, `endpoint/bucket/key`; `false`: in the host, `bucket.endpoint/key`. Which one depends on the store |

Each of the two keys is given in one of four ways, and only one:

| Access key | Secret key | The key is |
|---|---|---|
| `access_key` | `secret_key` | written in the file |
| `access_key_b64` | `secret_key_b64` | written in the file, in base64 |
| `access_key_env` | `secret_key_env` | in the environment variable named |
| `access_key_env_b64` | `secret_key_env_b64` | in the environment variable named, in base64 |

A profile with no keys at all reads only what is public. One key without the other is
an error. No message of these programs shows the value of a key: only the name of the
field, or of the variable it should have come from.

**Which file.** The one `-credentials` says; or the one in `JAS3TOOL_CREDENTIALS`; or
`credentials.json` in the folder `jas3tool` of the configuration of the user:

| System | Default file |
|---|---|
| Windows | `%AppData%\jas3tool\credentials.json` |
| Linux | `~/.config/jas3tool/credentials.json` (or under `$XDG_CONFIG_HOME`) |
| macOS | `~/Library/Application Support/jas3tool/credentials.json` |

**Which profile.** The one in the address; or the one `-profile` says; or the one in
`JAS3TOOL_PROFILE`; or the only one there is, if there is only one.

**Without a file**, `jas3tool` can take one store from the environment:
`JAS3TOOL_S3_ENDPOINT`, `JAS3TOOL_S3_REGION`, `JAS3TOOL_S3_PATH_STYLE`,
`JAS3TOOL_S3_ACCESS_KEY`, `JAS3TOOL_S3_SECRET_KEY` and `JAS3TOOL_S3_SESSION_TOKEN`.
Keys are never taken from the command line, where other programs can see them.

A field the file does not know is an error, and so is a name given twice: a misspelt
key would otherwise read as no key at all.

`jas3tool profiles` lists the profiles and where each key comes from, never the key;
`jas3tool profiles -check` asks each store whether it is there and takes its keys.
The window adds, changes and removes stores in the same file. It writes it whole or not
at all, so whoever reads it meanwhile sees the old one or the new one; the profiles keep
their order, and on Linux and macOS a file it makes can be read only by its owner.

## jas3tool, the command

`jas3tool` lists, reads, stores, copies, moves and deletes objects of S3-compatible
stores, from a terminal or from a script. What it writes is text for people, or one JSON
object per line for other programs.

```sh
go install github.com/pablo-botella/jas3tool/cmd/jas3tool@latest
```

It needs no cgo and nothing installed: one file, for any system Go builds for.

The first steps, once the credentials file has a store in it:

```sh
jas3tool profiles -check          # is each store there, and does it take its keys?
jas3tool ls                       # the buckets the keys can see
jas3tool ls -h s3://photos/       # what there is in one, with sizes for people
jas3tool help                     # all the commands
jas3tool help get                 # all about one of them
```

`jas3tool help` also explains addresses, the credentials file, what is written with
`-json`, versions and patterns: `jas3tool help addresses`, `help credentials`,
`help json`, `help versions` and `help patterns`.

### The commands

| Command | What it does |
|---|---|
| `ls` | list buckets, folders and objects; `-r` for all there is under a folder |
| `stat` | say all that is known of some objects: size, dates, type, ETag, metadata |
| `du` | say how much there is under some addresses; `-depth` for each folder |
| `cat` | write the content of some objects to the output; `-bytes` for a piece |
| `get` | read objects into files |
| `put` | store files as objects; `-` stores what comes from the input |
| `cp` | copy objects, in a store or from one store to another |
| `mv` | move objects, or give them another name |
| `rm` | delete objects |
| `undelete` | bring back what was deleted, where the bucket keeps versions |
| `url` | make links that work without keys, for a while |
| `uploads` | list the uploads left half way, or give them up |
| `profiles` | list the profiles of the credentials file; `-check` asks each store |
| `version` | say which version this is |
| `help` | say how something is used |

Flags can go anywhere, before or after the addresses. What comes after `--` is taken as
it is, for a name that begins with a dash.

#### Looking

```sh
jas3tool ls s3://photos/2026/              # what is in that folder
jas3tool ls -r -h s3://photos/2026/        # all there is under it
jas3tool ls -versions s3://docs/report.pdf # its versions, and the marks of deletion
jas3tool stat s3://photos/2026/beach.jpg
jas3tool du -h -depth 1 s3://photos/
jas3tool cat s3://docs/notes.txt
jas3tool cat -bytes -100 s3://logs/today.log   # its last hundred bytes
```

`du` adds up what it finds, as it finds it:

```
$ jas3tool du -h -depth 1 s3://photos/
     448.8 MiB         80  s3://photos/
     101.7 MiB         24  s3://photos/2024/
      93.1 MiB         24  s3://photos/2025/
      95.0 MiB         24  s3://photos/2026/
     158.9 MiB          2  s3://photos/raw/
     134.5 KiB          6  s3://photos/selected/
```

#### Moving

```sh
jas3tool get s3://docs/report.pdf                    # to report.pdf, here
jas3tool get -r s3://photos/2026/ pictures           # what is in 2026, into pictures
jas3tool put report.pdf s3://docs/                   # as s3://docs/report.pdf
jas3tool put -r pictures s3://photos/2026/           # what is in pictures, into 2026
jas3tool cp -r s3://web@site/ s3://backup@archive/site/   # from one store to another
jas3tool mv -r s3://photos/new/ s3://photos/2026/
```

Each object that moves is one line, and the total comes at the end:

```
$ jas3tool get -r s3://photos/selected/ pictures
s3://photos/selected/header.png -> pictures/header.png
s3://photos/selected/cover.png -> pictures/cover.png
s3://photos/selected/README.md -> pictures/README.md
...
6 done, 134.5 KiB at 7.2 MiB/s, in 0s
```

What they share:

| Flag | What for |
|---|---|
| `-r` | a folder, with all there is under it |
| `-include`, `-exclude` | with `-r`, only or except what matches a pattern; they can be repeated |
| `-skip-existing` | leave alone what is already there with the same size |
| `-dry-run` | say what would be done, and do nothing |
| `-jobs 8` | how many requests with data go at once |
| `-limit 2M` | how much goes each second, at most, all together |
| `-part-size 64M` | the size of the parts of what is large; see [Large objects](https://github.com/pablo-botella/jas3tool#large-objects) |
| `-resume` | `get` and `put`: leave what is done when interrupted, and go on from there the next time |

`put`, `cp` and `mv` can also set what an object says of itself: `-type`, `-cache-control`,
`-disposition`, `-encoding`, `-language`, `-expires-header` and `-meta name=value`. An
object can be copied onto itself to change only that:

```sh
jas3tool cp -cache-control max-age=60 s3://web/app.js s3://web/app.js
```

#### Deleting

```sh
jas3tool rm s3://docs/a.pdf s3://docs/b.pdf
jas3tool rm -dry-run -r s3://photos/old/     # look first
jas3tool rm -r s3://photos/old/
jas3tool rm -r -include "*.tmp" s3://photos/
```

`rm` does not ask. An object that is not there is an error, unless with `-force`, and a
whole bucket takes `-force` too. Where the bucket keeps versions, what is deleted can be
brought back:

```sh
jas3tool undelete -r s3://photos/old/
jas3tool cp -version 3HL4kqtJ s3://docs/a.pdf s3://docs/a.pdf   # an old version, the last one again
```

and it goes on taking up space until its versions are deleted too, which cannot be
undone: `jas3tool rm -versions -r s3://photos/old/`.

#### Sharing

```sh
jas3tool url -expires 2h s3://photos/selected/cover.png
jas3tool url -expires 7d -save-as "report 2026.pdf" s3://docs/r.pdf
jas3tool url -put -expires 1h s3://inbox/upload.zip     # a link to store, with PUT
jas3tool url -public s3://open-data/prices.csv          # the plain address, for what is public
```

A link is made here, without asking the store, and cannot be taken back before it
expires. It works with a browser or with any program:

```
https://s3.example.com/photos/selected/cover.png?X-Amz-Algorithm=AWS4-HMAC-SHA256&X-Amz-Credential=...&X-Amz-Date=20261218T004415Z&X-Amz-Expires=7200&X-Amz-SignedHeaders=host&X-Amz-Signature=...
```

### What it writes

What a command finds or does goes to the standard output; the total, the line that says
how things go while they go, and the errors go to the standard error. So a pipe gets
only the results, and a terminal sees everything.

In a terminal, while things move, the last line says how they go and is replaced as it
changes:

```
1204 of 3000  2.1 GiB of 5.3 GiB  48.2 MiB/s  1m8s left
```

It is not there with `-q`, which says only what fails, nor with `-json`, nor when the
standard error is not a terminal. `-v` says every request that is made, as it is
answered.

#### JSON lines

With `-json` each line is one JSON object, and its `type` says what it is:

```
$ jas3tool ls -json s3://photos/selected/
{"type":"object","address":"s3://photos/selected/README.md","bucket":"photos","key":"selected/README.md","size":119,"modified":"2026-10-13T19:14:00Z","etag":"e75bac828d86d0e878a4e9dc7379b7d6","storage_class":"STANDARD"}
...
$ jas3tool get -json -r s3://photos/selected/ pictures
{"type":"result","op":"get","state":"done","from":"s3://photos/selected/cover.png","to":"pictures/cover.png","size":26691,"etag":"07fc547da61799c1a42d6f87edeaa51e","checked":true}
...
{"type":"total","op":"get","done":6,"skipped":0,"failed":0,"size":137687,"seconds":0.018}
```

| `type` | Written by |
|---|---|
| `bucket`, `folder`, `object` | `ls`; with `stat`, an object has all its details |
| `version` | `ls -versions`: `latest` is what there is now, and `deleted` the mark of a deletion |
| `usage` | `du` |
| `upload` | `uploads` |
| `profile` | `profiles` |
| `link` | `url` |
| `result` | `get`, `put`, `cp`, `mv`, `rm`, `undelete`: one for each object |
| `total` | the same commands, at the end |
| `program` | `version` |

A `result` has a `state`: `done`, `skipped`, `failed` with its `error`, or `planned` with
`-dry-run`. Sizes are in bytes and dates in UTC. A field with nothing to say is not
there, and there can be more fields in the future: read the ones you need and let the
others be.

#### How it ended

| Exit code | Means |
|---|---|
| 0 | all went well |
| 1 | something failed: the lines with `"state":"failed"` say what, or the standard error |
| 2 | it was not asked for correctly: a flag, an address, a command |
| 130 | it was interrupted |

A failure of one object does not stop the others; a failure that is about everything,
such as keys the store does not take, a bucket that is not there or a clock that is
wrong, stops at once rather than failing a thousand times.

### In scripts

`-names` writes only the addresses of the objects, one on each line, and `-from` reads
more arguments from a file, or from the standard input with `-`. Between the two, any
program can choose:

```sh
jas3tool ls -r -names s3://logs/ | grep 2024 | jas3tool rm -from -
jas3tool ls -r -names s3://logs/ | findstr 2024 | jas3tool rm -from -     # Windows
```

What `ls -json` writes is fine for `-from` too, and so is a file of names that somebody
wrote by hand. `put -from` reads names of files.

With `-json` the results can be read by anything that reads JSON:

```sh
jas3tool ls -r -json s3://photos/ | jq -r 'select(.size > 100000000) | .address'
jas3tool get -json -r s3://photos/2026/ pictures | jq -c 'select(.state == "failed")'
```

**Patterns.** `-include` and `-exclude` take patterns of names, from the folder that was
given on:

| Pattern | Matches |
|---|---|
| `*.jpg` | files of that name, or folders, wherever they are |
| `tmp/` | folders of that name, wherever they are |
| `docs/*.md` | from that folder on, because it has a slash: not `docs/old/x.md` |
| `docs/**.md` | `**` goes through the slashes: `docs/old/x.md` too |

`?` is any character but a slash. The case of the letters counts. A folder that matches
takes all it has with it. In most shells patterns need quotes, so that the shell does
not expand them first.

**Before doing anything**, `-dry-run` says what would be done: what `rm -r` would delete,
what `get -skip-existing` would leave alone.

**The environment** can stand for the flags that do not change from one call to the
next:

| Variable | Stands for |
|---|---|
| `JAS3TOOL_CREDENTIALS` | `-credentials`: the credentials file |
| `JAS3TOOL_PROFILE` | `-profile`: the profile, where an address does not say one |
| `JAS3TOOL_S3_ENDPOINT`, `_REGION`, `_PATH_STYLE`, `_ACCESS_KEY`, `_SECRET_KEY`, `_SESSION_TOKEN` | a store, without a credentials file |

#### Its documentation, for agents

The program carries this documentation inside, and writes it where an agent finds it:

```sh
jas3tool -generate-claude-skill -global   # the skill of Claude Code, in ~/.claude/skills/
jas3tool -generate-agent-docs             # AGENTS.md, here
```

## jas3gui, the window

`jas3gui` shows what there is in S3-compatible stores, in a window, and follows the work
that moves it. It reads the same credentials file as `jas3tool`.

Its tabs:

- **Objects**: the stores on the left, with their buckets; in the middle the list of a
  bucket or a folder, to move around with the mouse or the keyboard; on the right the
  details of what is under the cursor, with a preview of pictures and text.
- **Transfers**: what is being moved, a line for each thing that was asked for at once,
  with how much is done, how fast and how long is left.
- **Uploads**, **Downloads** and **Changes**: the log of each queue, what was done and
  what failed, kept from one day to the next.

```sh
go install github.com/pablo-botella/jas3tool/cmd/jas3gui@latest
```

It is built with cgo: see "Building it" for what each system needs. Then:

```sh
jas3gui                         # the credentials file of jas3tool, and its own folder for the rest
jas3gui -credentials other.json -state ./state
jas3gui -version
```

| Option | What it says |
|---|---|
| `-credentials file` | the credentials file; also `JAS3TOOL_CREDENTIALS`. By default the one of `jas3tool` |
| `-state folder` | where the work, the settings and the logs are kept; also `JAS3TOOL_STATE` |
| `-devtools` | let the developer tools of the page open with F12, to see inside it |
| `-version` | say which version this is |

The window is made with [quevu](https://github.com/pablo-botella/quevu): its menus, its
tabs and the logs. The forms and the pickers of files and folders are those of
[quevu-dlg](https://github.com/pablo-botella/quevu-dlg), and the list of objects is a
page in the web engine of the system, through
[quevu-webview](https://github.com/pablo-botella/quevu-webview), made with the components
of [closure-ui](https://github.com/pablo-botella/closure-ui). There is no web server: the
page is answered inside the program, and nothing listens on the network.

### The objects

A store is added with **Store > Add a store**, or with the button that an empty window
shows: a name, the endpoint, the region, whether buckets go in the path or in the host,
and the two keys, each written in the file, in base64 or in an environment variable. It
can be tried before it is saved. It goes into the credentials file, where `jas3tool`
finds it too.

Buckets that the keys cannot list, which happens with keys that are only for some of
them, are added by their names with **Store > Add a bucket**.

Then it is a list like that of any file manager:

- **Open** a folder or a bucket with Enter or a double click; an object opens its details.
- **Mark** with the mouse, with Shift and the arrows, or with Ctrl+A; what is marked is
  what the commands act on, and the line below says how much it is.
- **Copy, cut and paste** with Ctrl+C, Ctrl+X and Ctrl+V: between folders, buckets and
  stores. What is pasted onto something that is already there asks first whether to
  replace it, to leave it if it has the same size, or to leave it as it is.
- **Upload** files or a folder from the computer, and **download** what is marked into a
  folder of it, with the pickers of the system.
- **Rename** with F2, **delete** with Del, **make a folder** with Ctrl+Shift+N.
- **Filter** with Ctrl+F: what has that in its name, with `*` and `?` if wanted.
- **Include subfolders** shows all there is under the folder at once, without folders.
- **Show deleted**, where the bucket keeps versions, shows what was deleted, which can be
  brought back with **Object > Bring back**.
- **Headers** shows and changes what an object says of itself: its type, how long it can
  be kept, how browsers save it, its metadata.
- **Copy the address** gives `s3://profile@bucket/key`, for `jas3tool`; **Copy a link**
  gives one that works without keys for a while.
- **Add up what is in it** says how much the folders take, what there is in them now; the
  old versions are not counted, which `jas3tool du -versions` does. **Unfinished
  uploads** shows the parts that a stopped upload left in the store, which are paid for,
  to give them up.

The keys, which **Help > Keys** also lists:

| Key | In the list |
|---|---|
| Enter | open |
| Backspace, Alt+Up | go up |
| Alt+Left, Alt+Right | back, and forward again |
| F5, Ctrl+R | read again |
| Ctrl+L, F6 | type an address |
| Ctrl+F | filter what is shown |
| Alt+Enter | show or hide the details |
| Ctrl+U | upload files |
| Ctrl+Shift+N | make a folder |
| Ctrl+C, Ctrl+X, Ctrl+V | copy, cut and paste what is marked |
| F2 | rename |
| Del | delete |
| Ctrl+A | mark all |
| Esc | mark none, or take the filter away |
| Shift and the arrows | mark from where the cursor was |
| The menu key | what can be done with what is marked |
| Letters | go to what begins with them |

A folder of many thousands of objects shows its first rows as soon as they come, while
the rest is read; the page holds only the rows that fit in the window, and the program
the rest. The page follows the light or dark theme of the system.

### The transfers

What moves goes into one of three queues: **Uploads**, **Downloads**, and **Changes**,
which are the copies, moves, deletions and the rest that happen inside the stores. The
queues are kept in SQLite, in `work.db` in the folder of the state, so a list of a
hundred thousand things outlives the program, and the program does not have to hold it.

The **Transfers** tab has each queue, with how it goes: at work and how fast, paused,
waiting, or with nothing to do; each can be paused and set going again, and the
Transfers menu does it with all of them. Under it, what was asked for at once is one
line, which can be cancelled while it goes:

```
photos of the trip    12 of 240, 1.2 GiB of 18.6 GiB, 7 min left, now IMG_0412.CR3
```

When it ends it says how it went: in green if all went well, in red if something
failed, with **See why** and **Try again**.

A failure that is about everything, such as having no network, a store that is down,
keys that it does not take or a disk that is full, does not count against each thing:
the queue waits, some seconds the first time and up to some minutes if it goes on, then
tries one thing alone, and when that goes well all goes on. **Try now** does not wait.

**Settings** says how much goes at once:

| Setting | By default | Range |
|---|---|---|
| Files at once, in each queue | 4 | 1 to 64 |
| Requests at once, among all | 8 | 1 to 256 |
| Size of the parts, in MiB | 16 | 5 to 5,120 |
| Limit, in MiB a second | 0, as fast as it can go | |

What is being moved when the settings change ends as it began.

#### Closing with work left

If something is moving when the window is closed, it says what, and asks:

> Downloads: 1 thing to do. It stops now, and goes on the next time jas3gui opens.

The next time it opens, it offers to go on with it. Downloads go on from the
`.jas3part` file they left next to where they go, and uploads from the parts they left
in the store: only what is missing moves again.

#### The logs

Each queue has a tab with its log: what was asked for, what was done, what failed and
why. It is kept in SQLite too, in a file a month, `logs/jas3gui-2026-12.db` in the folder
of the state, with a table for each queue. Scrolling up past what is on the screen reads
older lines; **History** reads the months before. Old months can be moved away or
deleted while the program is closed.

**Help > Where things are** says where the credentials file, the state and the logs are
on that computer. By default the state is in:

| System | Folder |
|---|---|
| Windows | `%LocalAppData%\jas3tool` |
| Linux | `$XDG_STATE_HOME/jas3tool`, which is `~/.local/state/jas3tool` when it is not set |

It is not a cache: what is there is work to be done, and is not to be lost.

### Building it

The window takes cgo, and so a C compiler:

| System | To build | To run |
|---|---|---|
| Windows | gcc from MinGW-w64, 64-bit (with MSYS2, the `ucrt64` or `mingw64` toolchain) | WebView2, which comes with Windows 11 and can be installed on Windows 10 |
| Linux | gcc, `pkg-config` and the headers of GTK 3: `libgtk-3-dev` on Debian and Ubuntu, `gtk3-devel` on Fedora | GTK 3 and WebKitGTK 4.1: `libwebkit2gtk-4.1-0` on Debian and Ubuntu |

On Windows, `-ldflags "-H windowsgui"` keeps a console window from opening with it:

```sh
CGO_ENABLED=1 go build -ldflags "-H windowsgui" ./cmd/jas3gui
```

Without cgo, or with the tag `quevu_nogui`, it builds anywhere and says that there is no
window, which is also what it says on a Linux with no display or no GTK:

```
jas3gui: there is no window here. It needs a build with cgo and a desktop to open it on:
on Linux, GTK 3 and a display. jas3tool does the same from a terminal.
```

Without a web engine the window opens all the same, with the transfers and their logs,
and says that there is no page for the objects.

On macOS the forms and pickers it asks with are not written yet, so it cannot be used
there yet. `jas3tool` can.

## Large objects

Up to the size of one part, 16 MiB by default, an object goes in one request. Above it,
it goes in parts, several at once: 8 requests with data at a time, among all that is
moving, with `jas3tool -jobs` and the settings of the window to say otherwise. Each part
is read from the file when it is its turn, so a file is never whole in memory, however
large it is.

The protocol takes 10,000 parts at most, each from 5 MiB to 5 GiB. When a file does not
fit in 10,000 parts of the size asked for, the parts grow, to the next whole MiB:

| File | Parts of | Parts |
|---|---|---|
| 1 GiB | 16 MiB | 64 |
| 100 GiB | 16 MiB | 6,400 |
| 156.25 GiB | 16 MiB | 10,000 |
| 1 TiB | 105 MiB | 9,987 |
| 5 TiB | 525 MiB | 9,987 |

How large an object can be is up to the store, not to the protocol: look at what yours
says before moving something of several TiB.

**What is sent is checked.** Every request is signed with the SHA-256 of its body, so the
store refuses a part that arrives damaged. A file that somebody writes to while it is
being sent fails, rather than being stored half old and half new.

**What is received is checked.** Every piece of a download is asked for with the ETag the
object had when it began: if the object is replaced meanwhile, the download fails rather
than mixing the two. When the ETag is the MD5 of the data, which is what most stores give
to an object stored in one request and not encrypted with KMS keys, the file is read
again at the end and compared with it. An object stored in parts has no MD5 of the whole:
there, the size and the ETag are what is known to match.

**Breaks are mended.** A request that fails in a way that may pass is tried again, a
connection that stops moving is given up and opened again, and a part that failed is sent
again, not the whole object.

### Going on after a stop

With `-resume` (always, in the window) what is done is kept when the program stops, and
the next time only what is missing moves:

- **Uploads** leave their parts in the store. The next upload with `-resume` to the same
  object finds them, checks each one against the MD5 of its piece of the file, and sends
  only what is missing or different.
- **Downloads** write to `name.jas3part`, with what is done noted in
  `name.jas3part.json`. The next one goes on if the object still has the same ETag and
  size, and starts again if not. Two downloads of the same file at once are refused.
- **Without `-resume`** a download writes to a file with a random name,
  `name.1a2b3c4d.jas3tmp`, which is deleted if it fails; and an upload that fails gives
  up its parts in the store.

Either way the file takes its own name only when it is whole, and the object exists only
when the store has put it together. Before the first part of a download arrives, its file
is made as large as the object: where the file system reserves that space, as NTFS does,
a disk with no room for it fails at once and not hours later.

### Parts left behind

The store keeps the parts of an upload that was neither finished nor given up, and
charges for them, without showing them among the objects. That is what a program that
dies in the middle leaves, or an upload with `-resume` that is never taken up again:

```sh
jas3tool uploads s3://backup/                  # what was left, and since when
jas3tool uploads -abort -older 7d s3://backup/ # give up what is older than a week
```

### Copies

Within one store, the store copies by itself and the data does not come here: in one
request up to 5 GiB, and above that in parts of 512 MiB. Between two stores, or when the
store says that it does not copy between those two buckets, the data comes through here,
in parts, as in an upload. A move is a copy and then a delete, and the delete only
happens once the copy is known to be there and whole.

### From a pipe

`jas3tool put -` stores what comes from the standard input. Its size is not known, so
the part size cannot grow, and the parts wait in memory until they are sent: 9 parts at
most, 144 MiB with the defaults. 10,000 parts of 16 MiB are 156.25 GiB; for more, say
how large the parts are, with the memory that takes:

```sh
pg_dump big | jas3tool put -part-size 64M - s3://backup/big.sql   # up to 625 GiB, 576 MiB of memory
```

What comes from a pipe cannot be read again, so `-resume` does nothing there.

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

## Building and testing

```sh
go vet ./...
go test ./...
go test -race ./...     # with cgo
```

`jas3tool` and the packages take nothing but Go: they build without cgo for any system
Go builds for. The window takes cgo, and on Linux the headers of GTK 3; see "Building
it" above. A build without cgo, or with the tag `quevu_nogui`, builds everything, the
window included, which then says that there is none. The window keeps its work in
SQLite through `modernc.org/sqlite`, which is pure Go and builds where it does: not on
AIX nor Plan 9.

Some tests need what is not always at hand, and are skipped without it:

- **A real store.** The tests in `internal/live` and the ones that use it run against a
  store when three variables say which, and each works under a prefix of its own that
  is deleted at the end:

  ```sh
  JAS3TOOL_CREDENTIALS=credentials.json JAS3TOOL_TEST_PROFILE=test JAS3TOOL_TEST_BUCKET=scratch go test ./...
  ```

  Without them they are skipped, and the store in memory of `s3test` stands in.

- **A browser.** The tests of the page of the window drive a Chrome, Edge or Chromium
  that they find on the computer, headless, through all it can do: the keys, the menus,
  the forms, the transfers. Without one they are skipped.

The documentation is made with [mkskill](https://github.com/pablo-botella/mkskill) from
`_mkskill/src` and the folders of the commands: `mkskill build` writes the README, the
AGENTS.md, the skill of Claude Code, and the copies the programs carry inside.

## License

MIT. See [LICENSE](LICENSE).

The page of the window is made with the components of
[closure-ui](https://github.com/pablo-botella/closure-ui), MIT license, which travel
inside it; the window, its forms and its web view, with the packages of
[quevu](https://github.com/pablo-botella/quevu). Its icons are drawn by the program
itself, in `internal/iconfont`.
