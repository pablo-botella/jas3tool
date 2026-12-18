---
mkskill:
  pos: 25
  in: ai*
---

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
