---
mkskill:
  pos: 30
---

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
