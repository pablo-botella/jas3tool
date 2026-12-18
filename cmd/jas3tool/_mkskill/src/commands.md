---
mkskill:
  pos: 20
---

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
