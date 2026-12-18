---
mkskill:
  pos: 80
---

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
