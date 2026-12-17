"use strict";

// What the rest of the page uses, and what has to be in the markup before closure-ui makes
// its components out of it.

const $ = (selector, root = document) => root.querySelector(selector);
const $$ = (selector, root = document) => [...root.querySelectorAll(selector)];

// el makes an element. What it is given as text is always text: names come from
// anywhere, and nothing in them can become a part of the page.
function el(tag, props, ...children) {
  const e = document.createElement(tag);
  for (const [name, value] of Object.entries(props || {})) {
    if (name === "class") e.className = value;
    else if (name.startsWith("on")) e.addEventListener(name.slice(2), value);
    else if (value === true) e.setAttribute(name, "");
    else if (value !== false && value != null) e.setAttribute(name, value);
  }
  e.append(...children.filter((c) => c != null && c !== false && c !== ""));
  return e;
}

const sign = (name) => el("i", { class: "sign-of", "aria-hidden": "true" }, signs[name]);

// square is a button with only an icon in it.
function square(icon, label, run) {
  const b = el("closure-btn", { class: "sign", icon: signs[icon], nolabel: true, label });
  b.addEventListener("btn-action", (e) => {
    e.stopPropagation();
    run(b);
  });
  return forAll(b);
}

// forAll tells what a button is to whoever does not see it: for closure-ui it is a link.
function forAll(b) {
  b.setAttribute("role", "button");
  if (b.hasAttribute("nolabel")) b.setAttribute("aria-label", b.getAttribute("label"));
  return b;
}

// put changes what an element says, and leaves it alone if it says it already.
function put(e, text) {
  if (e.textContent !== text) e.textContent = text;
}

// set is the same for an attribute: closure-ui draws a component again for each change.
function set(e, name, value) {
  if (value === false || value == null) {
    if (e.hasAttribute(name)) e.removeAttribute(name);
  } else if (e.getAttribute(name) !== String(value === true ? "" : value)) e.setAttribute(name, value === true ? "" : value);
}

// visible shows what a name has and cannot be seen, or changes the order of the rest.
const short = { "\t": "\\t", "\n": "\\n", "\r": "\\r" };
function visible(s) {
  return s.replace(/[\u0000-\u001f\u007f-\u009f\u2028\u2029\u202a-\u202e\u2066-\u2069\ufffd]/g, (c) => {
    const n = c.charCodeAt(0);
    if (c in short) return short[c];
    return n < 0x100 ? "\\x" + n.toString(16).padStart(2, "0") : "\\u" + n.toString(16).padStart(4, "0");
  });
}

function sizeText(n) {
  if (n < 1024) return n + " B";
  let unit = 0;
  for (n /= 1024; n >= 999.95 && unit < 4; unit++) n /= 1024;
  return n.toFixed(1) + " " + "KMGTP"[unit] + "iB";
}

const numbers = new Intl.NumberFormat("en");

const count = (n, what) => numbers.format(n) + " " + what + (n === 1 ? "" : "s");

// copyText puts a text where it can be pasted from.
async function copyText(text) {
  try {
    await navigator.clipboard.writeText(text);
    return;
  } catch (err) {
    // Not every engine lets a page do it like that.
  }
  const t = el("textarea", { class: "unseen" });
  t.value = text;
  const before = document.activeElement;
  document.body.append(t);
  t.select();
  const ok = document.execCommand("copy");
  t.remove();
  if (before) before.focus();
  if (!ok) throw new Error("It could not be copied: " + text);
}

/* ---- The program ---- */

async function answerOf(response) {
  const v = await response.json();
  if (!response.ok) throw Object.assign(new Error(v.error || response.statusText), { hint: v.hint });
  return v;
}

// ask gets something from the program, and tell gives it something to do.
const ask = async (path, q) => answerOf(await fetch("/api/" + path + (q ? "?" + new URLSearchParams(q) : "")));
const tell = async (path, body) => answerOf(await fetch("/api/" + path, { method: "POST", body: JSON.stringify(body) }));

// What is open here has a name in the program, where the rows are: the one of the page, and
// after it how many things it has opened. The turn goes up each time something else is
// opened, and what was asked for before is of no use any more.
const page = "page-" + Math.random().toString(36).slice(2);
let turn = 0;
let view = page;

/* ---- The table ---- */

const rows = $("#rows");

// The row the cursor is on, and its place in the whole list. Arrived is told of it before
// whatever shows it, and moved when it is there. Expected tells that the table is not yet
// what it is going to be.
const cursor = { row: null, at: 0, arrived() {}, moved() {}, expected: () => false };

// While its rows are on their way, the table believes that it is on the first one. So what
// the user does in the meantime has to wait for them: if not, an arrow that comes in the
// middle takes the cursor to the top of the list. Free tells the keys that are not about
// any row, and do not have to wait for one.
const coming = { now: false, again: false, times: 0, later: [], free: () => false };

function came() {
  if (!coming.now) return;
  coming.now = false;
  if (coming.again) redraw();
  else goOn();
}

// goOn does what was waiting. A click on a row is only for that row.
function goOn() {
  while (coming.later.length && !coming.now && !cursor.expected()) {
    const { e, on } = coming.later.shift();
    if (e.type === "keydown") (document.activeElement || rows).dispatchEvent(new KeyboardEvent(e.type, e));
    else {
      const at = document.elementFromPoint(e.clientX, e.clientY);
      if (at && rowAt(at) === on) at.dispatchEvent(new MouseEvent(e.type, e));
    }
  }
}

const rowAt = (e) => {
  const row = e.closest("#rows tbody tr");
  return row && row.cells[2] ? row.cells[2].textContent : "";
};

const fetched = window.fetch;
window.fetch = (url, opt) => {
  const r = fetched(url, opt);
  if (url !== "/api/rows") return r;
  const my = turn;
  coming.now = true;
  coming.times++;
  // Rows of what was open before are not shown: the table asks again in a moment, and then
  // it supersedes this. If it goes well the table says which row it is on, and if not it
  // says nothing.
  return r.then((r) => {
    if (my !== turn) return new Promise(() => {});
    if (!r.ok) setTimeout(came);
    return r;
  }, (err) => {
    setTimeout(came);
    throw err;
  });
};

// The last thing that was pressed, if it was a key: there are some that the engine tells in
// two ways.
let lastKey = "";
window.addEventListener("keydown", (e) => (lastKey = e.key), true);
window.addEventListener("pointerdown", () => (lastKey = ""), true);

for (const type of ["keydown", "click", "dblclick"]) {
  window.addEventListener(type, (e) => {
    const key = type === "keydown";
    if (!e.isTrusted || !rows.contains(key ? document.activeElement : e.target)) return;
    if (!coming.now && !cursor.expected()) return;
    if (key && !coming.later.length && coming.free(e)) return;
    e.preventDefault();
    e.stopImmediatePropagation();
    coming.later.push({ e, on: key ? "" : rowAt(e.target) });
  }, true);
}

// redraw asks for the rows again, to stay where the cursor is or to go somewhere else: to
// a name, to the first one that begins with something, or to a position.
function redraw(to) {
  if (coming.now && !to) {
    coming.again = true; // it can be a page that the user asked for
    return;
  }
  coming.again = false;
  rows.refresh({ goto: JSON.stringify(to || { name: cursor.row ? cursor.row.name : "", near: cursor.at }) });
}

// This is the first one to hear of it, because it was here before.
rows.addEventListener("row-select", (e) => {
  if (e.target !== rows) return;
  cursor.row = e.detail.row || null;
  cursor.at = Math.max(0, e.detail.index);
  if (cursor.row) cursor.arrived(cursor.row);
  cursor.moved();
  came();
});

/* ---- The markup ---- */

$("query-param[name=view]", rows).setAttribute("value", page); // whatever it has open

// The table makes its own heads out of the columns, in the same order.
const columns = $$("grid-col", rows).map((c) => c.getAttribute("name"));
const headOf = (column) => $$("th", rows)[columns.indexOf(column)];

// Where the table says why there is nothing in it. It keeps it, and copies what it has.
const nothing = $("on-no-results", rows);

// The icons are characters, so that they go wherever a text goes. Here they have names.
for (const e of $$("[data-icon]")) e.setAttribute("icon", signs[e.dataset.icon]);
$$("closure-btn[data-do]").forEach(forAll);

const kinds = {
  folder: ["Folder", "var(--primary)"],
  bucket: ["Bucket", "var(--primary)"],
  file: ["Object"],
  text: ["Text"],
  picture: ["Picture"],
  sound: ["Sound"],
  film: ["Film"],
  pack: ["Archive"],
  deleted: ["Deleted", "var(--red)"],
  cut: ["To be moved", "var(--warning)"],
};
$("#kinds").append(...Object.entries(kinds).map(([value, [label, color]]) => el("map-item", { value, label, color: color || "var(--text-muted)", icon: signs[value] })));

// What each thing weighs, next to the heaviest one there is.
$("#weights").append(...Array.from({ length: longestBar + 1 }, (_, n) =>
  el("map-item", { value: n, icon: n ? bar(n) : "\u00a0", label: n ? `${Math.round((100 * n) / longestBar)}% of what the heaviest one weighs` : " ", color: "var(--weight)" })));
