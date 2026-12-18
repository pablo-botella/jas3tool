---
mkskill:
  pos: 40
---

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
