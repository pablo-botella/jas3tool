---
mkskill:
  pos: 20
---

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
