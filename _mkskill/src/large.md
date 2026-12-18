---
mkskill:
  pos: 60
---

## Large objects

Up to the size of one part, 16 MiB by default, an object goes in one request. Above it,
it goes in parts, several at once: 8 requests with data at a time, among all that is
moving, with `jas3tool -jobs` and the settings of the window to say otherwise. Each part
is read from the file when it is its turn, so a file is never whole in memory, however
large it is.

The protocol takes 10,000 parts at most, each from 5 MiB to 5 GiB. When a file does not
fit in 10,000 parts of the size asked for, the parts grow, to the next whole MiB:

| File | Parts of | Parts |
|---|---|---|
| 1 GiB | 16 MiB | 64 |
| 100 GiB | 16 MiB | 6,400 |
| 156.25 GiB | 16 MiB | 10,000 |
| 1 TiB | 105 MiB | 9,987 |
| 5 TiB | 525 MiB | 9,987 |

How large an object can be is up to the store, not to the protocol: look at what yours
says before moving something of several TiB.

**What is sent is checked.** Every request is signed with the SHA-256 of its body, so the
store refuses a part that arrives damaged. A file that somebody writes to while it is
being sent fails, rather than being stored half old and half new.

**What is received is checked.** Every piece of a download is asked for with the ETag the
object had when it began: if the object is replaced meanwhile, the download fails rather
than mixing the two. When the ETag is the MD5 of the data, which is what most stores give
to an object stored in one request and not encrypted with KMS keys, the file is read
again at the end and compared with it. An object stored in parts has no MD5 of the whole:
there, the size and the ETag are what is known to match.

**Breaks are mended.** A request that fails in a way that may pass is tried again, a
connection that stops moving is given up and opened again, and a part that failed is sent
again, not the whole object.

### Going on after a stop

With `-resume` (always, in the window) what is done is kept when the program stops, and
the next time only what is missing moves:

- **Uploads** leave their parts in the store. The next upload with `-resume` to the same
  object finds them, checks each one against the MD5 of its piece of the file, and sends
  only what is missing or different.
- **Downloads** write to `name.jas3part`, with what is done noted in
  `name.jas3part.json`. The next one goes on if the object still has the same ETag and
  size, and starts again if not. Two downloads of the same file at once are refused.
- **Without `-resume`** a download writes to a file with a random name,
  `name.1a2b3c4d.jas3tmp`, which is deleted if it fails; and an upload that fails gives
  up its parts in the store.

Either way the file takes its own name only when it is whole, and the object exists only
when the store has put it together. Before the first part of a download arrives, its file
is made as large as the object: where the file system reserves that space, as NTFS does,
a disk with no room for it fails at once and not hours later.

### Parts left behind

The store keeps the parts of an upload that was neither finished nor given up, and
charges for them, without showing them among the objects. That is what a program that
dies in the middle leaves, or an upload with `-resume` that is never taken up again:

```sh
jas3tool uploads s3://backup/                  # what was left, and since when
jas3tool uploads -abort -older 7d s3://backup/ # give up what is older than a week
```

### Copies

Within one store, the store copies by itself and the data does not come here: in one
request up to 5 GiB, and above that in parts of 512 MiB. Between two stores, or when the
store says that it does not copy between those two buckets, the data comes through here,
in parts, as in an upload. A move is a copy and then a delete, and the delete only
happens once the copy is known to be there and whole.

### From a pipe

`jas3tool put -` stores what comes from the standard input. Its size is not known, so
the part size cannot grow, and the parts wait in memory until they are sent: 9 parts at
most, 144 MiB with the defaults. 10,000 parts of 16 MiB are 156.25 GiB; for more, say
how large the parts are, with the memory that takes:

```sh
pg_dump big | jas3tool put -part-size 64M - s3://backup/big.sql   # up to 625 GiB, 576 MiB of memory
```

What comes from a pipe cannot be read again, so `-resume` does nothing there.
