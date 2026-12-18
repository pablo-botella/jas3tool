# jas3tool, the command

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

## The commands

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

### Looking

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

### Moving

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

### Deleting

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

### Sharing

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

## What it writes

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

### JSON lines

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

### How it ended

| Exit code | Means |
|---|---|
| 0 | all went well |
| 1 | something failed: the lines with `"state":"failed"` say what, or the standard error |
| 2 | it was not asked for correctly: a flag, an address, a command |
| 130 | it was interrupted |

A failure of one object does not stop the others; a failure that is about everything,
such as keys the store does not take, a bucket that is not there or a clock that is
wrong, stops at once rather than failing a thousand times.

## In scripts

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

### Its documentation, for agents

The program carries this documentation inside, and writes it where an agent finds it:

```sh
jas3tool -generate-claude-skill -global   # the skill of Claude Code, in ~/.claude/skills/
jas3tool -generate-agent-docs             # AGENTS.md, here
```
