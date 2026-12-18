---
mkskill:
  pos: 10
---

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
