---
mkskill:
  pos: 30
---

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
