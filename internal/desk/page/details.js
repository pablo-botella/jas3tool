"use strict";

// What there is to know of the row the cursor is on, at the right of the table. It is a row
// viewer, which shows the fields of the row: what is asked for here is added to them.

const known = new Map(); // what was asked for, by what it is about

const stampOf = (row) => JSON.stringify([here.profile, here.bucket, here.key, row.name, row.modified, row.bytes, !!row.deleted]);

// recall gives a row what is known of it, so that it is the same one when it comes again.
function recall(row) {
  const more = known.get(stampOf(row));
  if (more) Object.assign(row, more);
}

// showPanel shows the details, or hides them.
function showPanel(yes) {
  $("#details").hidden = !yes;
  set($("#tools [data-do=details]"), "aria-pressed", String(yes));
  if (here.profile) remember();
  showDetails();
}

// showDetails is for when the cursor goes to another row. It waits a little before asking,
// because with the arrows it goes through many.
function showDetails() {
  clearTimeout(showDetails.timer);
  const row = cursor.row;
  if ($("#details").hidden) return;
  $("#no-details").hidden = !!row;
  $("#links").hidden = !!(storeHere() || {}).public; // without keys there is nothing to sign with
  showPreview(row);
  if (!row || row.folder) return;
  const more = known.get(stampOf(row));
  if (!more) showDetails.timer = setTimeout(() => askDetails(row), 180);
  else if (!row.told && rows.selectedRow === row) rows.updateRow(more); // they came while the cursor was on another one
}

async function askDetails(row) {
  const stamp = stampOf(row), at = placeOf(row);
  const versions = async () => ((await keeping) ? ask("versions", at).catch(() => ({})) : {}); // not everybody can see them
  let fine = true;
  const [object, others] = await Promise.all([
    row.deleted ? {} : ask("details", at).then((d) => {
      if (!d.gone) return d;
      fine = false; // it can come back
      return { wrong: "It is not there any more. Refresh the list to see what there is now." };
    }, (err) => {
      fine = false;
      return { wrong: err.hint || err.message, why: err.hint ? err.message : "" };
    }),
    versions(),
  ]);
  const all = { wrong: "", why: "", told: true, ...object, ...others };
  if (fine) {
    if (known.size > 500) known.delete(known.keys().next().value);
    known.set(stamp, all);
  }
  // The table adds it to the row it is on, which may not be that one any more.
  const now = rows.selectedRow;
  if (now && (now === row || stampOf(now) === stamp)) rows.updateRow(all);
}

rows.addEventListener("row-update", (e) => {
  if (e.target !== rows) return;
  showPreview(e.detail.row);
  drawCommands(); // there is more to copy now
});

// showPreview shows a picture as it is, and the beginning of a text.
async function showPreview(row) {
  const box = $("#preview"), stamp = row && row.preview ? stampOf(row) : "";
  if (showPreview.of === stamp) return;
  showPreview.of = stamp;
  box.replaceChildren();
  if (!stamp) return;
  const q = new URLSearchParams(placeOf(row));
  if (row.preview === "picture") {
    const img = el("img", { src: "/api/content?as=picture&" + q, alt: "" });
    img.onerror = () => img.remove();
    box.append(img);
    return;
  }
  try {
    const r = await fetch("/api/content?" + q), text = await r.text();
    if (r.ok && showPreview.of === stamp) box.append(el("pre", {}, text), row.part ? el("p", {}, "It goes on: this is only the beginning.") : "");
  } catch (err) {
    // There is everything else to see.
  }
}

async function copied(text, what) {
  try {
    await copyText(text);
    said(what);
  } catch (err) {
    failed(err);
  }
}

// copyLink copies an address that lets anybody read an object for some time.
async function copyLink(row) {
  const how = $("#how-long");
  try {
    const { url } = await ask("link", { ...placeOf(row), seconds: how.value });
    await copyText(url);
    said(`The link is copied. It works ${how.selectedOptions[0].textContent} for whoever has it.`);
  } catch (err) {
    failed(err);
  }
}

// What can be done with a version is done with that one, and not with what is marked.
for (const [event, what] of [["version-get", "download"], ["version-restore", "restore-version"], ["version-delete", "delete-version"]]) {
  $("#versions").addEventListener(event, (e) => {
    const v = e.detail.row, row = cursor.row;
    if (row) act(what, { view: "", at: here, items: [{ name: row.name, size: v.bytes, version: v.id, deleted: v.deleted }] });
  });
}
