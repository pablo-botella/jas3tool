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

## The objects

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

## The transfers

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

### Closing with work left

If something is moving when the window is closed, it says what, and asks:

> Downloads: 1 thing to do. It stops now, and goes on the next time jas3gui opens.

The next time it opens, it offers to go on with it. Downloads go on from the
`.jas3part` file they left next to where they go, and uploads from the parts they left
in the store: only what is missing moves again.

### The logs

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

## Building it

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
