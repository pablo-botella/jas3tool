"use strict";

// Where the page is, what there is there, and the stores to go to. The rows are in the
// program: what there is here is how many they are, and which of them are shown.

let here = { profile: "", bucket: "", key: "" }; // with no bucket, it is the list of them
const past = [], future = [];

const none = { folders: 0, objects: 0, size: 0 };
const blank = { changes: 0, all: none, shown: none, marked: none };
let state = blank; // of what is open, as the program tells it
let opened = true; // what is here has come, or a part of it
let fresh = false; // and it is the first time that it is read
let order = { by: "name", down: false };
let seeking = null; // what to put the cursor on when it comes
let stale = false; // it has changed since it was read, and it is too much to read it again

let stores = [];
const buckets = new Map(); // by store: { all, error }
const folded = new Set(); // the stores that are
let keeps = ""; // what the bucket does with the versions: "", "Enabled" or "Suspended"
let keeping = Promise.resolve(""); // the same, when it is known

const amount = (t) => t.folders + t.objects;
const same = (a, b) => a.profile === b.profile && a.bucket === b.bucket && a.key === b.key;
const placeOf = (row) => (here.bucket ? { ...here, key: here.key + row.name } : { profile: here.profile, bucket: row.name, key: "" });
const addressOf = (p) => `s3://${p.profile}@${p.bucket}/${p.key}`;
const storeHere = () => stores.find((s) => s.name === here.profile);

// said tells something: for a while if it is good news, and until it is read if it is not.
function said(text, bad, small) {
  const box = $("#said");
  $("div", box).replaceChildren(text, ...(small ? [el("small", {}, small)] : []));
  set(box, "type", bad ? "danger" : "success");
  box.hidden = !text;
  clearTimeout(said.timer);
  if (!bad) said.timer = setTimeout(() => (box.hidden = true), 5000);
}

// failed tells an error: first what to look at, if it is known, and then what it was.
const failed = (err) => (err.hint ? said(err.hint, true, err.message) : said(err.message, true));

// What is remembered from one time to the next. It is not important enough to fail.
function remember() {
  clearTimeout(remember.timer);
  remember.timer = setTimeout(() => {
    tell("memory", { here, order, folded: [...folded], details: !$("#details").hidden }).catch(() => {});
  }, 300);
}

/* ---- Going places ---- */

// nameIn is what a place, or the folder it is in, is called in the list of one that is over
// it. If it is not over it there is no such name.
function nameIn(to, at) {
  if (to.profile !== at.profile) return "";
  if (!to.bucket) return at.bucket;
  if (to.bucket !== at.bucket || !at.key.startsWith(to.key)) return "";
  const rest = at.key.slice(to.key.length);
  return rest.slice(0, rest.indexOf("/") + 1);
}

// go shows a place. It can have a name to put the cursor on, and if not it goes to where it
// comes from; if it is loud, that is what the user asked for, and has to be told that it is
// not there.
function go(to, opt = {}) {
  const name = opt.name || (opt.loud ? "" : nameIn(to, here));
  if (!opt.back && here.profile && !same(to, here)) {
    past.push({ at: here, name: cursor.row ? cursor.row.name : "" });
    future.length = 0;
  }
  const other = to.profile !== here.profile || to.bucket !== here.bucket;
  here = { profile: to.profile, bucket: to.bucket, key: to.key };
  if (other) askKeeps();
  $("#filter").value = "";
  closeTyped();
  said("");
  remember();
  drawCrumbs();
  drawStores();
  rows.focus({ preventScroll: true });
  return openHere({ seek: name ? { name, loud: opt.loud } : null });
}

// askKeeps finds out whether what is deleted here can be brought back.
function askKeeps() {
  const at = here;
  keeps = "";
  $("#flat").checked = $("#deleted").checked = false;
  $("#deleted-label").hidden = true;
  keeping = at.bucket ? ask("keeps", { profile: at.profile, bucket: at.bucket }).then((v) => v.keeps, () => "") : Promise.resolve("");
  keeping.then((answer) => {
    if (here.profile !== at.profile || here.bucket !== at.bucket) return;
    keeps = answer;
    $("#deleted-label").hidden = !keeps;
    drawCommands();
  });
}

function travel(from, to) {
  const step = from.pop();
  if (!step) return;
  to.push({ at: here, name: cursor.row ? cursor.row.name : "" });
  go(step.at, { back: true, name: step.name });
}

function up() {
  if (here.key) go({ ...here, key: here.key.slice(0, here.key.lastIndexOf("/", here.key.length - 2) + 1) });
  else if (here.bucket) go({ profile: here.profile, bucket: "", key: "" });
}

function openRow(row) {
  if (row.bucket || row.folder) go(placeOf(row));
  else showPanel(true);
}

function drawCrumbs() {
  const root = $("#crumbs");
  root.replaceChildren();
  if (!here.profile) return;
  const at = (name, to, props) => root.append(el("button", { type: "button", title: visible(name), onclick: () => go(to), ...props }, el("span", {}, visible(name) || " ")));
  at(here.profile, { profile: here.profile, bucket: "", key: "" }, { class: "store" });
  if (!here.bucket) return;
  at(here.bucket, { ...here, key: "" });
  let key = "";
  for (const name of here.key.split("/").slice(0, -1)) {
    key += name + "/";
    root.append(el("i", {}, "/"));
    at(name, { ...here, key });
  }
  root.scrollLeft = root.scrollWidth;
}

// An address can be written too: the same one the command line takes.
function typeAddress() {
  const t = $("#typed");
  t.value = here.bucket ? addressOf(here) : "s3://" + (here.profile ? here.profile + "@" : "");
  $("#crumbs").hidden = true;
  t.hidden = false;
  t.focus();
  t.select();
}

function closeTyped() {
  $("#typed").hidden = true;
  $("#crumbs").hidden = false;
}

function goTyped(text) {
  const rest = /^\s*(?:s3:\/\/)?(.*?)\s*$/i.exec(text)[1], slash = rest.indexOf("/");
  const home = slash < 0 ? rest : rest.slice(0, slash), key = slash < 0 ? "" : rest.slice(slash + 1);
  const at = home.lastIndexOf("@"), profile = at < 0 ? here.profile : home.slice(0, at);
  if (!stores.some((s) => s.name === profile)) return said(profile ? `There is no store called ${visible(profile)}.` : "Which store? An address is like s3://store@bucket/folder/", true);
  const cut = key.lastIndexOf("/") + 1;
  go({ profile, bucket: home.slice(at + 1), key: key.slice(0, cut) }, { name: key.slice(cut), loud: true });
}

/* ---- What there is here ---- */

// openHere has the program read what there is here. Again is to go on with what there is,
// and what is marked, until it has been read once more. Seek is what to put the cursor on;
// if it does not say, it goes on looking for what it was looking for.
async function openHere({ again, seek } = {}) {
  clearTimeout(look.timer);
  stale = false;
  if (seek !== undefined) seeking = seek;
  if (!opened) again = false; // there is nothing to go on with
  if (again) fresh = false;
  else {
    // Nothing of what is in the table is here any more, so nothing can be done with it.
    view = page + "." + ++turn;
    fresh = true;
    opened = false;
    cursor.row = null;
    cursor.at = 0;
    state = { ...blank, reading: !!here.profile };
    drawState();
  }
  const my = turn, call = ++openHere.calls;
  let s, done;
  openHere.now = new Promise((r) => (done = r));
  openHere.busy++;
  try {
    s = await tell("open", { view, at: here, flat: $("#flat").checked, deleted: $("#deleted").checked, again: !!again, text: $("#filter").value.trim(), ...order });
  } catch (err) {
    s = { ...blank, error: err.message, hint: err.hint };
  } finally {
    openHere.busy--;
    done();
  }
  if (my !== turn || call !== openHere.calls) return; // what was asked for later says how it is
  openHere.applied = call;
  const before = state;
  opened = true;
  state = s;
  drawState();
  tellErrors(before);
  fit();
  if (seeking || !again) redraw({ name: seeking ? seeking.name : "", near: cursor.at });
  else redraw();
  lookLater();
}
// What is being opened, which what is told of the rows waits for: if the program had lost
// them, it has them again then.
openHere.now = Promise.resolve();
openHere.busy = 0;
openHere.calls = 0; // asked for in all
openHere.applied = 0; // the last of them that is in the table

// take is for what the program says of what is open. Mine is how many of the changes were
// asked for here, and are in the table already.
function take(s, mine = 0) {
  if (s.changes < state.changes) return; // it was said before what is known now
  const before = state, changed = s.changes > before.changes + mine;
  state = s;
  drawState();
  tellErrors(before);
  // While it is read for the first time, who has not moved goes on at the top.
  if (fit() || changed) redraw(seeking ? { name: seeking.name, near: cursor.at } : fresh && !cursor.at ? { near: 0 } : undefined);
  fresh = fresh && s.reading;
  lookLater();
  goOn(); // there may be nothing to wait for any more
}

// look asks how things are while they change by themselves.
async function look() {
  const my = turn;
  let s;
  try {
    s = await ask("view", { view });
  } catch (err) {
    if (my === turn) openHere({ again: true }); // the program does not have it any more
    return;
  }
  if (my === turn) take(s);
}

function lookLater() {
  clearTimeout(look.timer);
  if (state.reading || state.weighing) look.timer = setTimeout(look, 300);
}

function tellErrors(before) {
  if (state.error && state.error !== before.error && here.bucket && amount(state.all)) failed({ message: state.error, hint: state.hint });
  else if (state.weighError && state.weighError !== before.weighError) said(state.weighError, true);
}

// sought is for when the cursor is somewhere, and it may be where it had to go.
function sought() {
  const { name, loud } = seeking, got = cursor.row ? cursor.row.name : "";
  if (got === name) {
    seeking = null;
    if (loud && name.endsWith("/")) openRow(cursor.row); // a folder, written without its slash
  } else if (state.reading || openHere.applied !== openHere.calls) {
    return; // it can be on its way
  } else if (loud && !name.endsWith("/")) {
    seeking = { name: name + "/", loud };
    setTimeout(() => redraw({ name: name + "/", near: cursor.at }));
  } else {
    seeking = null;
    if (loud) said(`There is no ${visible(name.slice(0, -1))} here.`, true);
  }
}

// touched is for when something has changed in a place.
function touched(place) {
  known.clear();
  if (place.profile !== here.profile || place.bucket !== here.bucket) return;
  const key = place.key || "";
  if (!here.key.startsWith(key) && !key.startsWith(here.key)) return;
  if (amount(state.all) > 20000) {
    stale = true;
    drawState();
  } else openHere({ again: true });
}

function rearrange(to) {
  Object.assign(order, to);
  remember();
  arrange();
}

// arrange shows what there is as it is asked: what goes with the filter, in an order.
async function arrange() {
  const my = turn;
  try {
    const s = await tell("arrange", { view, text: $("#filter").value.trim(), ...order });
    if (my === turn) take(s);
  } catch (err) {
    if (my === turn && here.profile) failed(err);
  }
}

// The sizes that there are in the style too, of a row and of the foot of the table.
const ROW = 28, FOOT = 34;

// fit has the table ask for the rows that can be seen, and tells whether they are not as
// many as before. The foot is there only if there are more.
function fit() {
  const room = $("#list").clientHeight - $(".dg-thead-wrap", rows).offsetHeight;
  const all = Math.max(1, Math.floor(room / ROW)), alone = amount(state.shown) <= all;
  const n = String(alone ? all : Math.max(1, Math.floor((room - FOOT) / ROW)));
  $(".dg-pagination", rows).hidden = alone;
  if (room <= 0 || rows.getAttribute("page-size") === n) return false;
  rows.setAttribute("page-size", n);
  return true;
}

/* ---- What is said of it ---- */

function drawState() {
  const s = state, filter = $("#filter").value.trim();
  $("#reading").hidden = !s.reading;
  for (const name of ["shown", "size", "modified"]) {
    const by = name === "shown" ? "name" : name;
    set(headOf(name), "aria-sort", order.by !== by ? null : order.down ? "descending" : "ascending");
  }
  put(headOf("modified"), here.bucket || !here.profile ? "Modified" : "Created");
  const marked = amount(s.marked), all = marked > 0 && marked === amount(s.all);
  put(headOf("mark"), here.bucket && amount(s.all) ? signs[all ? "marked" : "unmarked"] : "");
  headOf("mark").title = all ? "Mark none (Esc)" : "Mark all (Ctrl+A)";

  let total = "";
  const t = s.shown;
  if (here.bucket) {
    total = [t.folders && count(t.folders, "folder"), (t.objects || !t.folders) && count(t.objects, "object"), t.size && sizeText(t.size) + (t.partly ? " plus folders" : "")].filter(Boolean).join(", ");
    if (filter) total += `, out of ${numbers.format(amount(s.all))}`;
    if (s.reading) total = amount(s.all) ? total + " so far" : "Looking…";
    else if (s.more) total += ". There are more, too many for one list: go into a folder";
    else if (stale) total += ". It has changed since: F5 reads it again";
    else if (s.error && !amount(s.all)) total = "";
  } else if (here.profile) total = s.reading ? "Looking…" : count(t.folders, "bucket");
  put($("#total"), total);
  put($("#marked"), marked ? `${numbers.format(marked)} marked` + (s.marked.size ? ", " + sizeText(s.marked.size) + (s.marked.partly ? " plus folders" : "") : "") : "");

  $("#weighing").hidden = !s.weighing;
  if (s.weighing) put($("#weighing span"), `Adding up: ${count(s.weighed || 0, "object")} so far, ${count(s.weighing, here.bucket ? "folder" : "bucket")} to go`);
  $("#held").hidden = !s.held;
  if (s.held) put($("#held span"), `${s.held.what} to ${s.held.cut ? "move" : "copy"}`);
  explain(filter);
  drawCommands();
}

// explain leaves in the table what it has to say if there is nothing in it.
function explain(filter) {
  const s = state;
  const tell = (...parts) => nothing.replaceChildren(el("div", { class: "why" }, ...parts)); // see .why in the style
  const say = (title, text, [what, label], small) => tell(
    el("h2", {}, title), el("p", {}, text), el("button", { type: "button", class: "main", "data-do": what }, label), small ? el("small", {}, small) : "");
  if (!here.profile) {
    if (!stores.length) say("Add your first store", "A store is the address of an S3-compatible service and the keys to ask it with. It goes in a credentials file, the same one the command line uses.", ["add-store", "Add a store"]);
    else tell(el("h2", {}, "Choose a bucket"), el("p", {}, "They are on the left, under the name of their store."));
  } else if (s.reading) nothing.replaceChildren();
  else if (filter && amount(s.all)) say("Nothing has that in its name", "The filter is looked for anywhere in the name. In it, * is anything, and ? any character.", ["no-filter", "Show everything"]);
  else if (!here.bucket) {
    if (s.error) say("The buckets cannot be listed", "There are keys that can use a bucket and not list them all. Add the ones you know by their names.", ["add-bucket", "Add a bucket"], s.hint ? s.hint + " " + s.error : s.error);
    else say("No buckets to show", (storeHere() || {}).public ? "Without keys the buckets cannot be listed. Add the ones you know by their names." : "Either there are none, or these keys cannot see them. Add the ones you know by their names.", ["add-bucket", "Add a bucket"]);
  } else if (s.error) say("This cannot be listed", s.hint || s.error, ["refresh", "Try again"], s.hint && s.error);
  else if (here.key) say("There is nothing in here", "A folder is only a part of the names of what is in it: with nothing in it, it is not there the next time.", ["upload-files", "Upload files"]);
  else say("This bucket is empty", keeps && !$("#deleted").checked ? "What was deleted can still be there: look at it with Show deleted." : "Whatever you upload goes here.", ["upload-files", "Upload files"]);
}

/* ---- The stores ---- */

async function loadStores() {
  try {
    stores = (await ask("stores")).stores;
  } catch (err) {
    stores = [];
    failed(err);
  }
  drawStores();
  await Promise.all(stores.map((s) => loadBuckets(s.name)));
}

async function loadBuckets(profile) {
  let v;
  try {
    v = await ask("buckets", { profile });
  } catch (err) {
    v = { buckets: [], error: err.message };
  }
  buckets.set(profile, { all: v.buckets, error: v.error });
  drawStores();
}

// The places of the items of the panel, which can only have a name each.
const places = [];

function drawStores() {
  const focused = document.activeElement && document.activeElement.dataset.place;
  places.length = 0;
  const item = (at, icon, text, menu) => {
    const on = here.profile === at.profile && here.bucket === at.bucket;
    const e = el("dash-nav-item", { name: places.push(at) - 1, tabindex: 0, role: "link", selected: on, "aria-current": on ? "page" : null, "data-place": at.profile + "/" + at.bucket, title: text }, sign(icon), el("span", {}, text));
    e.addEventListener("contextmenu", (e) => {
      e.preventDefault();
      showMenu(e.clientX, e.clientY, menu());
    });
    return e;
  };
  $("#stores").replaceChildren(...stores.map((s) => {
    const b = buckets.get(s.name), at = { profile: s.name, bucket: "", key: "" };
    const group = el("dash-nav-group", { label: visible(s.name), collapsed: folded.has(s.name), title: s.endpoint, class: same(here, at) ? "here" : "" },
      square("more", "What to do with " + visible(s.name), (b) => showMenuAt(b, storeThings(s.name))));
    group.addEventListener("click", (e) => {
      if (e.target !== group) return;
      e.stopPropagation(); // closure-ui would only fold it
      if (e.clientX - group.getBoundingClientRect().left > 24) {
        folded.delete(s.name);
        return go(at);
      }
      if (!folded.delete(s.name)) folded.add(s.name);
      remember();
      drawStores();
    });
    group.addEventListener("contextmenu", (e) => {
      if (e.target !== group) return;
      e.preventDefault();
      showMenu(e.clientX, e.clientY, storeThings(s.name));
    });
    if (s.error) group.append(el("p", { class: "bad" }, s.error));
    else if (!b) group.append(el("p", {}, "Looking…"));
    else {
      for (const x of b.all) group.append(item({ profile: s.name, bucket: x.name, key: "" }, "bucket", visible(x.name), () => bucketThings(s.name, x.name, x.added)));
      if (b.error) group.append(el("p", { class: b.all.length ? "" : "bad" }, "The buckets cannot be listed. " + b.error));
      else if (!b.all.length) group.append(el("p", {}, s.public ? "Without keys the buckets cannot be listed: add the ones you know." : "There are no buckets."));
    }
    return group;
  }));
  if (focused) {
    const again = $$("#stores [data-place]").find((e) => e.dataset.place === focused);
    if (again) again.focus();
  }
}

$("#frame").addEventListener("dash-nav", (e) => {
  e.preventDefault(); // what is chosen is what is shown, however it was asked for
  go(places[e.detail.name]);
  if (narrow.matches) $("#frame").collapse(); // there it covers the list
});

const storeThings = (profile) => [
  { label: "Open", run: () => go({ profile, bucket: "", key: "" }) },
  { label: "Add a bucket by its name…", run: () => setUp("add-bucket", { profile }) },
  null,
  { label: "Edit…", run: () => setUp("edit-store", { profile }) },
  { label: "Remove…", run: () => setUp("remove-store", { profile }) },
];

const bucketThings = (profile, bucket, added) => [
  { label: "Open", run: () => go({ profile, bucket, key: "" }) },
  { label: "Copy address", run: () => copied(addressOf({ profile, bucket, key: "" }), "The address is copied.") },
  { label: "Unfinished uploads…", run: () => act("unfinished", { view: "", at: { profile, bucket, key: "" } }) },
  ...(added ? [null, { label: "Take it off this list", run: () => setUp("remove-bucket", { profile, bucket }) }] : []),
];

// setUp does something with the stores, and not with what they have.
async function setUp(what, at) {
  const nowhere = { profile: "", bucket: "", key: "" };
  const res = await act(what, { view: "", at: { ...nowhere, ...at } });
  if (!res.done) return;
  if (what === "edit-store") buckets.delete(at.profile);
  await loadStores();
  if (what === "add-store") go({ ...nowhere, profile: res.name });
  else if (what === "add-bucket") go({ profile: at.profile, bucket: res.name, key: "" });
  else if (here.profile !== at.profile) return;
  else if (what === "remove-store") go(nowhere);
  else if (what === "edit-store") go({ ...nowhere, profile: res.name });
  else if (here.bucket === at.bucket) go({ ...nowhere, profile: at.profile });
  else if (!here.bucket) openHere({ again: true });
}
