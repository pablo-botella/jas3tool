"use strict";

// What the user does, and the beginning.

cursor.arrived = recall;
cursor.expected = () => (!cursor.row && state.reading) || remarking > 0;
cursor.moved = () => {
  if (seeking) sought();
  stretched();
  drawCommands();
  showDetails();
};

// The buttons do what their markup says. The ones of the details, with the row they are of.
document.addEventListener("btn-action", (e) => {
  const b = e.target;
  if (b.dataset.do) run(b.dataset.do, b.closest("#details") ? cursor.row : undefined);
});
document.addEventListener("click", (e) => {
  const b = e.target.closest("button[data-do]");
  if (b) run(b.dataset.do);
});
// With the mouse, a button does not take the keyboard away from the table.
document.addEventListener("mousedown", (e) => {
  if (e.target.closest("closure-btn, .dg-pagination")) e.preventDefault();
});

rows.addEventListener("row-open", () => cursor.row && openRow(cursor.row));
rows.addEventListener("row-menu", () => {
  const b = $$("tr.focused .dg-cell-btn", rows).pop();
  showMenuAt(b, things(cursor.row && cursor.row.marked ? undefined : cursor.row));
});
rows.addEventListener("header-click", (e) => {
  const column = e.detail.column;
  if (column === "mark") return here.bucket && mark({ what: amount(state.marked) && amount(state.marked) === amount(state.all) ? "none" : "all" });
  const by = { shown: "name", size: "size", weight: "size", modified: "modified" }[column];
  if (by) rearrange({ by, down: order.by === by ? !order.down : by !== "name" }); // the largest, and the latest, first
});

/* ---- The mouse ---- */

document.addEventListener("pointerdown", (e) => {
  if (!e.target.closest("#menu")) hideMenu();
}, true);
window.addEventListener("blur", hideMenu);

$("#list").addEventListener("contextmenu", (e) => {
  e.preventDefault();
  if (lastKey === "ContextMenu" || lastKey === "F10") return; // it is done when it is pressed
  const row = e.target.closest("#rows tbody tr");
  if (row) row.click(); // the cursor goes there
  rows.focus({ preventScroll: true });
  const one = row && cursor.row && !cursor.row.marked ? cursor.row : undefined;
  showMenu(e.clientX, e.clientY, things(one));
});
// The menu of the engine has nothing to do here, except where there is text.
document.addEventListener("contextmenu", (e) => {
  if (!e.target.closest("input, #details, #said, dialog")) e.preventDefault();
});
document.addEventListener("mouseup", (e) => {
  if (e.button === 3) run("back");
  else if (e.button === 4) run("forward");
});

// The table goes to another page with each thing that the wheel says, and some of them say
// a lot: it is a page for what a wheel is moved at once, and for the same on a trackpad.
let rolled = 0, heard = 0, turned = 0;
rows.addEventListener("wheel", (e) => {
  if (e.deltaY === 0 || e.ctrlKey) return;
  const now = performance.now(), more = e.deltaY * [1, 33, 100][e.deltaMode];
  if (now - heard > 300 || rolled * more < 0) rolled = 0;
  heard = now;
  rolled = Math.max(-200, Math.min(200, rolled + more));
  if (Math.abs(rolled) >= 90 && !coming.now && now - turned >= 60) {
    rolled = 0;
    turned = now;
    return; // closure-ui turns the page
  }
  e.preventDefault();
  e.stopPropagation();
}, { capture: true, passive: false });

/* ---- The keyboard ---- */

const keys = {
  "alt+arrowleft": "back", "alt+arrowright": "forward", "alt+arrowup": "up", backspace: "up", f5: "refresh", "ctrl+r": "refresh",
  f2: "rename", delete: "delete", "ctrl+c": "copy", "ctrl+x": "cut", "ctrl+v": "paste", "ctrl+a": "mark-all",
  "ctrl+f": "filter", "ctrl+l": "address", f6: "address", "alt+enter": "details", "ctrl+u": "upload-files", "ctrl+shift+n": "new-folder",
};
const anywhere = new Set(["refresh", "filter", "address", "back", "forward", "details"]); // also while something is being written
const keyOf = (e) => keys[(e.ctrlKey || e.metaKey ? "ctrl+" : "") + (e.altKey ? "alt+" : "") + (e.shiftKey ? "shift+" : "") + e.key.toLowerCase()];
coming.free = (e) => keyOf(e) === "up" || anywhere.has(keyOf(e));
const ofRows = new Set(["rename", "delete", "copy", "cut", "paste", "mark-all"]); // only while the keyboard is on the table
const moves = new Set(["ArrowUp", "ArrowDown", "PageUp", "PageDown", "Home", "End"]);

window.addEventListener("keydown", (e) => {
  if ($("#menu") || $("dialog[open]")) return;
  const done = () => {
    e.preventDefault();
    e.stopPropagation();
  };
  const at = document.activeElement || document.body, inTable = at === document.body || rows.contains(at);
  const name = keyOf(e);
  if (at.matches("input:not([type=checkbox]), select, textarea") && !anywhere.has(name)) return;
  if (name && (inTable || !ofRows.has(name)) && (name !== "copy" || !String(getSelection()))) { // a piece of text is copied as such
    done();
    run(name, undefined, true);
    return;
  }
  if (e.key === "ContextMenu" || (e.shiftKey && e.key === "F10")) {
    done();
    const row = $("tr.focused", rows);
    const one = cursor.row && !cursor.row.marked ? cursor.row : undefined;
    return row && cursor.row ? showMenuAt(row.cells[columns.indexOf("shown")], things(one)) : run("menu");
  }
  if (!inTable) return;
  if (at === document.body) rows.focus({ preventScroll: true }); // it is what there is to move in
  if (e.ctrlKey || e.altKey || e.metaKey) return;
  if (moves.has(e.key)) {
    if (e.shiftKey) dropAnchor();
    else anchor = null;
    if (e.key === "Home" || e.key === "End") {
      done();
      redraw({ near: e.key === "Home" ? 0 : amount(state.shown) - 1 });
    }
  } else if (e.key === "Escape") {
    done();
    mark.before.then(() => {
      if (amount(state.marked)) run("mark-none");
      else if ($("#filter").value) run("no-filter");
    });
  } else if (e.key.length === 1 && (typed || e.key !== " ")) {
    done();
    type(e.key);
  }
}, true);

// type goes to the first row that begins with what has been typed lately.
let typed = "";
function type(letter) {
  clearTimeout(type.timer);
  type.timer = setTimeout(() => (typed = ""), 1000);
  typed += letter.toLowerCase();
  const again = [...typed].every((c) => c === typed[0]); // the same letter again is the next one
  anchor = null;
  if (cursor.row) redraw({ begins: again ? typed[0] : typed, name: cursor.row.name, near: cursor.at + (again ? 1 : 0) });
}

$("#filter").addEventListener("input", () => {
  clearTimeout(arrange.timer);
  arrange.timer = setTimeout(arrange, 120);
});
$("#filter").addEventListener("keydown", (e) => {
  if (e.key !== "Enter" && e.key !== "ArrowDown" && e.key !== "Escape") return;
  e.preventDefault();
  e.stopPropagation(); // once it is there, the table would take the key as its own
  if (e.key === "Escape") run("no-filter");
  else rows.focus();
});
$("#address").addEventListener("click", (e) => {
  if (!e.target.closest("button") && $("#typed").hidden) typeAddress();
});
$("#typed").addEventListener("keydown", (e) => {
  if (e.key !== "Enter" && e.key !== "Escape") return;
  e.preventDefault();
  e.stopPropagation();
  const text = e.target.value;
  closeTyped();
  rows.focus();
  if (e.key === "Enter") goTyped(text);
});
$("#typed").addEventListener("blur", closeTyped);
for (const box of [$("#flat"), $("#deleted")]) {
  box.addEventListener("change", () => {
    if (!lastKey) rows.focus({ preventScroll: true }); // the mouse does not take the keyboard away
    openHere();
  });
}

/* ---- The beginning ---- */

// Where it is narrow the stores would cover the list: closure-ui folds them when the page is
// opened, but not if it becomes so later.
const narrow = matchMedia("(max-width: 880px)");
narrow.addEventListener("change", () => (narrow.matches ? $("#frame").collapse() : $("#frame").expand()));

let wide = 0;
new ResizeObserver(() => {
  const now = $("#list").clientWidth, other = fit() || now !== wide; // the columns have the width they were drawn with
  wide = now;
  clearTimeout(fit.timer);
  if (other && opened) fit.timer = setTimeout(redraw, 60);
}).observe($("#list"));

(async () => {
  const { page: before, tabs } = await ask("memory").catch(() => ({ page: {} }));
  work.tabs = !!tabs;
  Object.assign(order, before.order);
  for (const name of before.folded || []) folded.add(name);
  showPanel(before.details === undefined ? innerWidth >= 980 : before.details);
  work.tick();
  const loading = loadStores();
  // The first answer says which stores there are; the buckets can take longer.
  while (!stores.length) {
    if (await Promise.race([loading.then(() => true), new Promise((ok) => setTimeout(ok, 30))])) break;
  }
  const at = before.here;
  if (at && stores.some((s) => s.name === at.profile)) return go(at);
  if (stores.length !== 1) return drawState() || redraw();
  await loading;
  const only = buckets.get(stores[0].name).all;
  go({ profile: stores[0].name, bucket: only.length === 1 ? only[0].name : "", key: "" });
})();
