"use strict";

// Made by internal/iconfont: the character of each icon, in icons.ttf.
const signs = {
  "folder": "\uE900",
  "bucket": "\uE901",
  "file": "\uE902",
  "text": "\uE903",
  "picture": "\uE904",
  "sound": "\uE905",
  "film": "\uE906",
  "pack": "\uE907",
  "back": "\uE908",
  "forward": "\uE909",
  "up": "\uE90A",
  "refresh": "\uE90B",
  "upload": "\uE90C",
  "upload-folder": "\uE90D",
  "download": "\uE90E",
  "new-folder": "\uE90F",
  "delete": "\uE910",
  "details": "\uE911",
  "add": "\uE912",
  "more": "\uE913",
  "close": "\uE914",
  "pause": "\uE915",
  "resume": "\uE916",
  "restore": "\uE917",
  "unmarked": "\uE918",
  "marked": "\uE919",
  "cut": "\uE91A",
  "copy": "\uE91B",
  "paste": "\uE91C",
  "link": "\uE91D",
  "weigh": "\uE91E",
  "rename": "\uE91F",
  "headers": "\uE920",
  "search": "\uE921",
  "warning": "\uE922",
  "done": "\uE923",
  "deleted": "\uE924",
  "store": "\uE925",
  "change": "\uE926",
  "panel": "\uE927",
};

// A bar, which can have from 0 to 40 parts of what is the longest one.
const bar = (parts) => String.fromCharCode(0xEA00 + parts);
const longestBar = 40;
