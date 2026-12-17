package main

// topics are what is worth explaining and belongs to no command in particular.
var topics = []struct{ name, about, text string }{
	{"addresses", "how to say where something is", `
An object is named s3://bucket/key. The key is all there is after the first slash, taken
as it is: spaces, accents, % and * are just characters, and nothing has to be encoded.

With s3://profile@bucket/key it is asked to the store of that profile, whichever is the
one of everything else, so a command can use several stores at once:

  jas3tool cp s3://web@site/logo.png s3://backup@archive/logo.png

An address that ends in a slash, or that has no key, is a folder. In a store there are
no folders, only names with slashes: there is nothing to create, and one with nothing in
it is not there.
`},
	{"credentials", "where the stores and their keys are written down", `
The stores are in a JSON file, each one with a name, its profile:

  {
    "web": {
      "endpoint": "https://s3.example.com",
      "region": "auto",
      "path_style": true,
      "access_key_env": "WEB_S3_ACCESS",
      "secret_key_env": "WEB_S3_SECRET"
    }
  }

endpoint is the address of the store, region the name it gives to where it is, and
path_style says that buckets go in the path, endpoint/bucket/key, and not in the name,
bucket.endpoint/key. Which one it is depends on the store.

Each of the two keys is given in one of four ways: access_key is the key itself,
access_key_b64 is the key in base64, access_key_env is the name of the environment
variable that has it, and access_key_env_b64 is that of one that has it in base64. The
same goes for secret_key. With no keys at all, only what is public can be read.

The file is the one -credentials says, or the variable JAS3TOOL_CREDENTIALS, or
credentials.json in the folder jas3tool of the configuration of the user. The profile is
the one of the address, or the one -profile says, or the variable JAS3TOOL_PROFILE, or
the only one there is.

Without a file, a store can be in the environment: JAS3TOOL_S3_ENDPOINT, _REGION,
_PATH_STYLE, _ACCESS_KEY, _SECRET_KEY and _SESSION_TOKEN. Keys are never given in the
command line, where other programs can see them.
`},
	{"json", "what is written with -json", `
Each line is a JSON object, and its "type" says what it is:

  bucket, folder, object     what ls finds; with stat an object has all its details
  version                    what ls -versions finds: "latest" is what there is now, and
                             "deleted" is not an object, but the mark that it was deleted
  usage                      what du counts
  upload                     what uploads finds
  profile                    what profiles finds
  link                       what url makes
  result                     how it went with one object, in get, put, cp, mv, rm and
                             undelete
  total                      how it all went, the last line of those
  program                    what the command version says

A result has in "state" one of done, skipped, failed, which comes with its "error", or
planned, with -dry-run. Sizes are in bytes and dates in UTC. A field that has nothing to
say is not there, and there can be more than these in the future.

What stops the program, and is not about one object, is said in the standard error. It
ends with 0 when all went well, 1 when something failed, 2 when it was not asked for
correctly and 130 when it was interrupted.
`},
	{"versions", "the buckets that keep what is replaced or deleted", `
A bucket can be told to keep versions. From then on nothing is lost in it: an object
that is replaced leaves the one there was as an old version, and one that is deleted
only gets a mark that says so. It is also how a bucket seems empty and is not: what
takes up space, and is charged for, are all the versions.

  jas3tool ls -versions -r s3://docs/        all there is, and the id of each
  jas3tool du -versions -h s3://docs/        how much all of it is
  jas3tool cat -version <id> s3://docs/a     read an old one; also get, stat, cp and url

  jas3tool undelete -r s3://docs/            bring back what was deleted
  jas3tool cp -version <id> s3://docs/a s3://docs/a
                                             make an old one the last one again

  jas3tool rm -version <id> s3://docs/a      delete one of them
  jas3tool rm -versions -r s3://docs/old/    delete all of them

These two are the only ones that cannot be undone. Whether a bucket keeps versions is
decided in the store, not here.
`},
	{"patterns", "what -include and -exclude take", `
  *.jpg        the files of that name, or the folders, wherever they are
  tmp/         the folders of that name, wherever they are
  docs/*.md    from the folder on, because it has a slash: not docs/old/x.md
  docs/**.md   ** goes through the slashes: docs/old/x.md too

A ? is any character but a slash. A folder that matches takes all it has with it. The
case of the letters counts. They are about the name from the folder that was given on,
and not about the whole key. In most shells they need quotes.
`},
}
