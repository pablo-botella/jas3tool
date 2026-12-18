---
mkskill:
  pos: 30
---

## Stores, profiles and addresses

A **store** is anything that speaks the S3 protocol, wherever it is. A **profile** is a
store and who is asking: an endpoint, a region, and a pair of keys, or none for what is
public. Profiles have names, and live in the credentials file.

A **bucket** is not in the profile: it goes in the address of each object, so one
profile serves all the buckets its keys can see.

```
s3://bucket/key              an object, in the store of the profile in use
s3://profile@bucket/key      an object, in the store of that profile
s3://bucket/photos/2026/     a folder: an address that ends in a slash
s3://bucket                  the whole bucket
```

The key is all there is after the first slash, taken as it is: spaces, accents, `%`
and `*` are just characters, and nothing has to be encoded. With the profile in the
address one command can use several stores at once:

```sh
jas3tool cp -r s3://web@site/ s3://backup@archive/site/
```

**There are no folders** in a store, only names with slashes. There is nothing to
create, and a folder with nothing in it is not there. The window shows them as folders
all the same, and makes a new one with an empty object whose name ends in a slash, the
way most tools do.

**Versions.** A bucket can be told, in the store, to keep versions. From then on nothing
is lost in it: an object that is replaced leaves the one there was as an old version, and
one that is deleted only gets a mark that says so. That is also how a bucket seems empty
and is not: what takes up space, and is paid for, are all the versions. Both programs can
list them, read them, bring back what was deleted and make an old version the last one
again; deleting a version is the only thing that cannot be undone.
