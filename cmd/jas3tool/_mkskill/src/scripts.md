---
mkskill:
  pos: 40
---

## In scripts

`-names` writes only the addresses of the objects, one on each line, and `-from` reads
more arguments from a file, or from the standard input with `-`. Between the two, any
program can choose:

```sh
jas3tool ls -r -names s3://logs/ | grep 2024 | jas3tool rm -from -
jas3tool ls -r -names s3://logs/ | findstr 2024 | jas3tool rm -from -     # Windows
```

What `ls -json` writes is fine for `-from` too, and so is a file of names that somebody
wrote by hand. `put -from` reads names of files.

With `-json` the results can be read by anything that reads JSON:

```sh
jas3tool ls -r -json s3://photos/ | jq -r 'select(.size > 100000000) | .address'
jas3tool get -json -r s3://photos/2026/ pictures | jq -c 'select(.state == "failed")'
```

**Patterns.** `-include` and `-exclude` take patterns of names, from the folder that was
given on:

| Pattern | Matches |
|---|---|
| `*.jpg` | files of that name, or folders, wherever they are |
| `tmp/` | folders of that name, wherever they are |
| `docs/*.md` | from that folder on, because it has a slash: not `docs/old/x.md` |
| `docs/**.md` | `**` goes through the slashes: `docs/old/x.md` too |

`?` is any character but a slash. The case of the letters counts. A folder that matches
takes all it has with it. In most shells patterns need quotes, so that the shell does
not expand them first.

**Before doing anything**, `-dry-run` says what would be done: what `rm -r` would delete,
what `get -skip-existing` would leave alone.

**The environment** can stand for the flags that do not change from one call to the
next:

| Variable | Stands for |
|---|---|
| `JAS3TOOL_CREDENTIALS` | `-credentials`: the credentials file |
| `JAS3TOOL_PROFILE` | `-profile`: the profile, where an address does not say one |
| `JAS3TOOL_S3_ENDPOINT`, `_REGION`, `_PATH_STYLE`, `_ACCESS_KEY`, `_SECRET_KEY`, `_SESSION_TOKEN` | a store, without a credentials file |

### Its documentation, for agents

The program carries this documentation inside, and writes it where an agent finds it:

```sh
jas3tool -generate-claude-skill -global   # the skill of Claude Code, in ~/.claude/skills/
jas3tool -generate-agent-docs             # AGENTS.md, here
```
