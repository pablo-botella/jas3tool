---
mkskill:
  pos: 35
---

## The credentials file

The stores are in a JSON file, each one under the name of its profile. It is the same
file, field by field, as the one of
[mskblob](https://github.com/pablo-botella/mskblob), so one file serves both:

```json
{
  "web": {
    "endpoint": "https://s3.example.com",
    "region": "auto",
    "path_style": true,
    "access_key_env": "WEB_S3_ACCESS",
    "secret_key_env_b64": "WEB_S3_SECRET"
  },
  "backup": {
    "endpoint": "https://storage.example.net",
    "region": "eu-central",
    "access_key_env": "BACKUP_S3_ACCESS",
    "secret_key_env": "BACKUP_S3_SECRET"
  },
  "public": { "endpoint": "https://s3.example.com", "path_style": true }
}
```

| Field | What it is |
|---|---|
| `endpoint` | the address of the store, with its scheme: always written, no provider is assumed |
| `region` | the name the store gives to where it is; it is part of the signature, so it is needed with keys |
| `path_style` | `true`: buckets go in the path, `endpoint/bucket/key`; `false`: in the host, `bucket.endpoint/key`. Which one depends on the store |

Each of the two keys is given in one of four ways, and only one:

| Access key | Secret key | The key is |
|---|---|---|
| `access_key` | `secret_key` | written in the file |
| `access_key_b64` | `secret_key_b64` | written in the file, in base64 |
| `access_key_env` | `secret_key_env` | in the environment variable named |
| `access_key_env_b64` | `secret_key_env_b64` | in the environment variable named, in base64 |

A profile with no keys at all reads only what is public. One key without the other is
an error. No message of these programs shows the value of a key: only the name of the
field, or of the variable it should have come from.

**Which file.** The one `-credentials` says; or the one in `JAS3TOOL_CREDENTIALS`; or
`credentials.json` in the folder `jas3tool` of the configuration of the user:

| System | Default file |
|---|---|
| Windows | `%AppData%\jas3tool\credentials.json` |
| Linux | `~/.config/jas3tool/credentials.json` (or under `$XDG_CONFIG_HOME`) |
| macOS | `~/Library/Application Support/jas3tool/credentials.json` |

**Which profile.** The one in the address; or the one `-profile` says; or the one in
`JAS3TOOL_PROFILE`; or the only one there is, if there is only one.

**Without a file**, `jas3tool` can take one store from the environment:
`JAS3TOOL_S3_ENDPOINT`, `JAS3TOOL_S3_REGION`, `JAS3TOOL_S3_PATH_STYLE`,
`JAS3TOOL_S3_ACCESS_KEY`, `JAS3TOOL_S3_SECRET_KEY` and `JAS3TOOL_S3_SESSION_TOKEN`.
Keys are never taken from the command line, where other programs can see them.

A field the file does not know is an error, and so is a name given twice: a misspelt
key would otherwise read as no key at all.

`jas3tool profiles` lists the profiles and where each key comes from, never the key;
`jas3tool profiles -check` asks each store whether it is there and takes its keys.
The window adds, changes and removes stores in the same file. It writes it whole or not
at all, so whoever reads it meanwhile sees the old one or the new one; the profiles keep
their order, and on Linux and macOS a file it makes can be read only by its owner.
