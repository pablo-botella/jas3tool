---
mkskill:
  pos: 10
---

# jas3gui, the window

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
