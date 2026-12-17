"use strict";

// What can be done, by the buttons, the keys, the menus of the page and the ones of the
// window; and with what: closure-ui has the cursor of the table, and the marks are ours.

// subject is what something is to be done with: a row, if it is told which one, or what is
// marked or, if there is nothing, the row the cursor is on.
function subject(one) {
  const m = state.marked, marked = amount(m);
  if (!one && marked) return { name: "", count: marked, folders: m.folders, deleted: m.deleted || 0, what: numbers.format(marked) + " marked" };
  const row = one || cursor.row;
  if (!row) return { name: "", count: 0, folders: 0, deleted: 0, what: "" };
  return { name: row.name, row, count: 1, folders: row.folder ? 1 : 0, deleted: row.deleted ? 1 : 0, what: row.shown };
}

const inBucket = () => !!here.bucket;
const some = (s) => inBucket() && s.count > 0;
const alive = (s) => inBucket() && s.count > s.deleted;
const single = (s) => alive(s) && s.count === 1;
const chosen = (s) => ({ view, name: s.name });

// Marked is for the ones that are done with what is marked.
const commands = {
  back: { can: () => past.length > 0, run: () => travel(past, future) },
  forward: { can: () => future.length > 0, run: () => travel(future, past) },
  up: { can: inBucket, run: up },
  refresh: { run: refresh },
  open: { label: "Open", icon: "folder", keys: "Enter", can: (s) => !!s.row, run: (s) => openRow(s.row) },
  "upload-files": { label: "Upload files…", icon: "upload", keys: "Ctrl+U", can: inBucket, run: () => act("upload-files", { view }) },
  "upload-folder": { label: "Upload a folder…", icon: "upload-folder", can: inBucket, run: () => act("upload-folder", { view }) },
  "new-folder": { label: "New folder…", icon: "new-folder", keys: "Ctrl+Shift+N", can: inBucket, run: async () => {
    const res = await act("new-folder", { view });
    if (res.done) openHere({ again: true, seek: { name: res.name } });
  } },
  download: { label: "Download…", icon: "download", marked: true, can: alive, run: (s) => act("download", chosen(s)) },
  copy: { label: "Copy", icon: "copy", keys: "Ctrl+C", marked: true, can: alive, run: (s) => pick("copy", s) },
  cut: { label: "Cut", icon: "cut", keys: "Ctrl+X", marked: true, can: alive, run: (s) => pick("cut", s) },
  "forget-held": { can: () => !!state.held, run: (s) => pick("none", s) },
  paste: { label: "Paste", icon: "paste", keys: "Ctrl+V", can: () => inBucket() && !!state.held, run: async () => {
    await act("paste", { view });
    look(); // what was cut is not held any more
  } },
  rename: { label: "Rename…", icon: "rename", keys: "F2", marked: true, can: single, run: (s) => act("rename", chosen(s)) },
  headers: { label: "Headers…", icon: "headers", marked: true, can: alive, run: (s) => act("headers", chosen(s)) },
  undelete: { label: "Bring back", icon: "restore", marked: true, can: (s) => some(s) && (s.deleted > 0 || (s.folders > 0 && $("#deleted").checked)), run: (s) => act("undelete", chosen(s)) },
  delete: { label: "Delete…", icon: "delete", keys: "Del", marked: true, can: some, run: (s) => act("delete", chosen(s)) },
  "copy-address": { label: "Copy address", icon: "link", can: (s) => !!s.row, run: (s) => copied(addressOf(placeOf(s.row)), "The address is copied.") },
  "copy-url": { can: (s) => !!s.row && !!s.row.url, run: (s) => copied(s.row.url, "The URL is copied.") },
  "copy-link": { can: (s) => !!s.row, run: (s) => copyLink(s.row) },
  unfinished: { label: "Unfinished uploads…", icon: "upload", can: inBucket, run: () => act("unfinished", { view }) },
  weigh: { label: "Add up what is in it", icon: "weigh", marked: true, can: (s) => s.folders > 0, run: (s) => weigh({ name: s.name }) },
  "weigh-all": { label: "Add up every folder", icon: "weigh", can: () => state.all.folders > 0, run: () => weigh({ name: "" }) },
  "weigh-stop": { can: () => !!state.weighing, run: () => weigh({ stop: true }) },
  "mark-all": { label: "Mark all", icon: "marked", keys: "Ctrl+A", can: () => inBucket() && amount(state.shown) > 0, run: () => mark({ what: "all" }) },
  "mark-none": { label: "Mark none", icon: "unmarked", keys: "Esc", can: () => amount(state.marked) > 0, run: () => mark({ what: "none" }) },
  "mark-rest": { label: "Mark the others", icon: "change", can: () => inBucket() && amount(state.shown) > 0, run: () => mark({ what: "invert" }) },
  filter: { run: () => { $("#filter").focus(); $("#filter").select(); } },
  "no-filter": { run: () => { $("#filter").value = ""; rows.focus(); arrange(); } },
  address: { run: typeAddress },
  details: { run: () => showPanel($("#details").hidden) },
  flat: { label: "Include subfolders", can: inBucket, run: () => { $("#flat").checked = !$("#flat").checked; openHere(); } },
  deleted: { label: "Show deleted", can: () => inBucket() && !!keeps, run: () => { $("#deleted").checked = !$("#deleted").checked; openHere(); } },
  "add-store": { run: () => setUp("add-store", {}) },
  "edit-store": { can: () => !!here.profile, run: () => setUp("edit-store", { profile: here.profile }) },
  "remove-store": { can: () => !!here.profile, run: () => setUp("remove-store", { profile: here.profile }) },
  "add-bucket": { can: () => !!here.profile, run: () => setUp("add-bucket", { profile: here.profile }) },
  settings: { run: () => act("settings", { view: "" }) },
  menu: { run: () => showMenuAt($("#tools [data-do=menu]"), things()) },
  hush: { run: () => said("") },
};

// run does something by its name. Who presses a key that is of no use there does not have to
// be told, and the others do.
function run(name, one, pressed) {
  const c = commands[name];
  if (!c) return;
  const now = () => {
    const s = subject(one);
    if (!c.can || c.can(s)) c.run(s);
    else if (!pressed) said(here.bucket ? "Choose first what it is for." : "Go into a bucket first.", true);
  };
  if (c.marked && marking) mark.before.then(now); // what is being marked counts too
  else now();
}

function drawCommands() {
  const s = subject(), shown = subject(cursor.row);
  for (const b of $$("[data-do]")) {
    const c = commands[b.dataset.do];
    if (c.can) set(b, "disabled", !c.can(b.closest("#details") ? shown : s));
  }
  $("#undelete").hidden = !commands.undelete.can(s);
  $("#tools [data-do=download]").title = s.count ? "Download " + s.what : "Download";
  $("#tools [data-do=delete]").title = (s.count ? "Delete " + s.what : "Delete") + " (Del)";
}

// act has the program do something. It asks what it has to know on the way, here or in a
// dialog of the window, and that can take as long as the user wants.
async function act(what, request) {
  try {
    let res = await tell("do/" + what, request);
    while (res.ask) res = await tell("reply", { talk: res.ask.talk, ...(await question(res.ask)) });
    work.tick();
    return res;
  } catch (err) {
    failed(err);
    return { done: false };
  }
}

async function refresh() {
  known.clear();
  if (here.profile) {
    loadBuckets(here.profile);
    openHere({ again: true });
  } else loadStores();
}

async function pick(how, s) {
  const my = turn;
  try {
    const now = await tell("pick", { view, name: s.name, how });
    if (my !== turn) return;
    take(now);
    redraw(); // what is cut looks like it
  } catch (err) {
    if (my === turn) failed(err);
  }
}

async function weigh(how) {
  const my = turn;
  try {
    const now = await tell("weigh", { view, ...how });
    if (my === turn) take(now);
  } catch (err) {
    if (my === turn) failed(err);
  }
}

/* ---- The marks ---- */

let marking = 0; // how many times, that the program has not answered yet
let remarking = 0; // and of them, the ones that the table does not show

// mark has some rows marked, or not; mine tells that they look like it already. Each one
// waits for the one before, because it counts on what that one did.
function mark(how, mine) {
  const my = turn, times = coming.times;
  marking++;
  if (!mine) remarking++;
  mark.before = mark.before.then(() => openHere.now).then(async () => {
    try {
      if (my !== turn) return;
      const now = await tell("mark", { view, ...how });
      if (my !== turn) return;
      take(now, mine ? 1 : 0);
      if (mine && coming.times !== times) redraw(); // they may have come before it was done
    } catch (err) {
      if (my === turn) failed(err);
    } finally {
      marking--;
      if (!mine) remarking--;
      goOn();
    }
  });
}
mark.before = Promise.resolve();

// flip marks the row the cursor is on, or takes its mark off.
function flip() {
  const row = cursor.row;
  if (!row || !here.bucket) return;
  rows.updateRow({ marked: !row.marked, unmarked: !!row.marked });
  mark({ what: "flip", name: row.name }, true);
}

// With shift, what there is from the anchor to the cursor is marked. The anchor is where
// the cursor was when it began.
let anchor = null; // { from, was, going }

function dropAnchor() {
  if (!anchor) anchor = { from: cursor.row ? cursor.row.name : "", was: "" };
  anchor.going = true;
}

// stretched is for when the cursor has moved.
function stretched() {
  if (!anchor || !anchor.going || !cursor.row) return;
  anchor.going = false;
  if (!here.bucket || anchor.was === cursor.row.name) return;
  mark({ what: "range", from: anchor.from, name: cursor.row.name, was: anchor.was });
  anchor.was = cursor.row.name;
}

const anchorAt = (row) => (anchor = row ? { from: row.name, was: "" } : null);

let clicked = {}; // the keys of the last click, that the events of the table do not tell
rows.addEventListener("click", (e) => {
  clicked = { shift: e.shiftKey, ctrl: e.ctrlKey || e.metaKey };
  if (clicked.shift) dropAnchor(); // before the cursor moves
  else anchor = null;
}, true);
rows.addEventListener("click", (e) => {
  if (!e.target.closest("tbody tr") || !cursor.row) return;
  if (clicked.shift) return stretched();
  if (clicked.ctrl) flip();
  anchorAt(cursor.row);
});
rows.addEventListener("row-mark", () => {
  if (clicked.shift) return stretched();
  flip();
  anchorAt(cursor.row);
});
rows.addEventListener("row-mark-next", () => {
  flip();
  anchor = null;
  rows.dispatchEvent(new KeyboardEvent("keydown", { key: "ArrowDown", bubbles: true }));
});

/* ---- Menus ---- */

// things are what can be done with a row, or with what is marked, and with the place.
function things(one) {
  const s = subject(one);
  const of = (...names) => names.map((name) => ({ ...commands[name], disabled: !!commands[name].can && !commands[name].can(s), run: () => run(name, one) }));
  if (!here.bucket) {
    if (s.row) return [...bucketThings(here.profile, s.row.name, s.row.added), null, ...of("weigh")];
    return here.profile ? storeThings(here.profile) : [];
  }
  const check = (name, on) => ({ ...of(name)[0], checked: on });
  const deleted = $("#deleted").checked;
  return [
    ...(s.count ? [...of("open", "download"), null, ...of("cut", "copy", "paste"), null, ...of("rename", "headers", "copy-address"), ...(s.folders ? of("weigh") : []), null, ...(s.deleted || deleted ? of("undelete") : []), ...of("delete"), null]
      : [...of("upload-files", "upload-folder", "new-folder", "paste"), null]),
    ...of("mark-all", "mark-none", "mark-rest"), null,
    check("flat", $("#flat").checked), ...(keeps ? [check("deleted", deleted)] : []),
    ...(state.all.folders && !amount(state.marked) ? of("weigh-all") : []), ...of("unfinished"),
  ];
}

// showMenu shows what can be done, at a point. Each thing has a label and what it runs;
// where there is nothing there is a line.
function showMenu(x, y, things) {
  hideMenu();
  if (!things.length) return;
  const icons = things.some((t) => t && (t.icon || t.checked !== undefined));
  const menu = el("div", { id: "menu", role: "menu" }, ...things.map((t) => {
    if (!t) return el("hr");
    const check = t.checked !== undefined;
    const item = el("closure-btn-item", { role: check ? "menuitemcheckbox" : "menuitem", "aria-checked": check ? String(t.checked) : null, disabled: !!t.disabled, icon: icons ? (check ? t.checked && signs.done : signs[t.icon]) || "\u2003" : null }, t.label, t.keys && el("kbd", {}, t.keys));
    item.addEventListener("btn-action", (e) => {
      e.stopPropagation();
      hideMenu();
      t.run();
    });
    return item;
  }));
  const before = document.activeElement || document.body;
  menu.back = before === document.body || rows.contains(before) ? rows : before; // the buttons of a row come and go
  menu.addEventListener("contextmenu", (e) => e.preventDefault());
  menu.addEventListener("pointermove", (e) => {
    const item = e.target.closest("closure-btn-item:not([disabled])");
    if (item && item !== document.activeElement) item.focus({ preventScroll: true });
  });
  menu.addEventListener("keydown", (e) => {
    const all = $$("closure-btn-item:not([disabled])", menu), i = all.indexOf(document.activeElement);
    const to = { ArrowDown: i + 1, ArrowUp: i - 1 + all.length, Home: 0, End: all.length - 1 }[e.key];
    if (to !== undefined) all[to % all.length].focus();
    else if ((e.key === "Enter" || e.key === " ") && i >= 0) all[i].shadowRoot.querySelector("a").click();
    else if (e.key === "Escape" || e.key === "Tab") hideMenu();
    else {
      const next = all.slice(i + 1).concat(all).find((x) => x.textContent.toLowerCase().startsWith(e.key.toLowerCase()));
      if (next) next.focus();
    }
    e.preventDefault();
    e.stopPropagation();
  });
  document.body.append(menu);
  const box = menu.getBoundingClientRect();
  menu.style.left = Math.max(4, Math.min(x, innerWidth - box.width - 4)) + "px";
  menu.style.top = Math.max(4, Math.min(y, innerHeight - box.height - 4)) + "px";
  const first = $("closure-btn-item:not([disabled])", menu);
  if (first) first.focus();
}

// showMenuAt shows it under a button.
function showMenuAt(b, things) {
  const box = b.getBoundingClientRect();
  showMenu(box.left, box.bottom + 2, things);
}

function hideMenu() {
  const menu = $("#menu");
  if (!menu) return;
  const back = menu.contains(document.activeElement) ? menu.back : null;
  menu.remove();
  if (back && back.isConnected) back.focus({ preventScroll: true });
}

/* ---- Questions ---- */

// dialog shows something in a box over the page, and gives the name of the button that
// closes it. There is only one box, so each one waits for its turn. Danger is for what
// cannot be undone.
function dialog(title, body, buttons, danger) {
  const show = () => new Promise((ok) => {
    const box = $("#ask");
    hideMenu();
    box.classList.toggle("danger", !!danger);
    box.open({ title, buttons });
    $(".lb-body", box).replaceChildren(...body);
    const main = $$(".lb-footer button", box).pop(), choice = $("input:checked", box);
    (choice || main).focus();
    box.onkeydown = (e) => {
      if (e.key !== "Enter" || e.target.closest("button")) return;
      e.preventDefault();
      main.click();
    };
    box.addEventListener("lb-close", (e) => ok(e.detail.action), { once: true });
  });
  return (dialog.before = (dialog.before || Promise.resolve()).then(show));
}

const lines = (text) => text.split("\n").map(visible).join("\n");

// question asks what the program has to know to go on.
async function question(q) {
  const body = q.said.map((s) => (s.name ? el("section", {}, el("h3", {}, s.name), el("pre", {}, lines(s.text))) : el("p", {}, lines(s.text))));
  if (q.choices) {
    body.push(el("fieldset", {}, el("legend", {}, q.about), ...q.choices.map((c) => {
      const input = el("input", { type: "radio", name: "choice", checked: c === q.choice });
      input.value = c;
      return el("label", {}, input, c);
    })));
  }
  const buttons = q.accept ? [{ label: "Cancel", action: "cancel" }, { label: q.accept, action: "yes", primary: true }] : [{ label: "Close", action: "close", primary: true }];
  const yes = (await dialog(q.title, body, buttons, /^(Delete|Remove)/.test(q.accept || ""))) === "yes";
  const choice = $("#ask input:checked");
  return { yes, choice: choice ? choice.value : "" };
}
