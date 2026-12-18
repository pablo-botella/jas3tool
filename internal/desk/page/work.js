"use strict";

// What is going on, at the foot of the page: a line for each queue that has something to
// do, or something to tell.
const work = {
  lines: new Map(), // what there is in the page, by queue
  seen: new Map(), // how each batch was the last time
  known: false, // what was going on before the page was opened is not news
  last: 0,
  tabs: false, // the window has a tab with all of it

  // tick asks how things are, more often if there is something going on.
  async tick() {
    clearTimeout(work.timer);
    const my = (work.asked = (work.asked || 0) + 1);
    let busy = false;
    try {
      const { lines } = await ask("activity");
      if (my !== work.asked) return;
      for (const l of lines) busy = work.show(l) || busy;
      work.known = true;
    } catch (err) {
      // The program is closing. If not, the next time will do.
    }
    clearTimeout(work.timer);
    work.timer = setTimeout(work.tick, busy ? 600 : document.hidden ? 4000 : 1500);
  },

  show(l) {
    const going = l.batches.filter((b) => !b.finished), failed = l.batches.filter((b) => b.finished && b.failed > 0);
    for (const b of l.batches) work.news(l, b);
    const how = l.dead ? "dead" : going.length ? "going" : failed.length ? "failed" : "";
    let line = work.lines.get(l.name);
    if (how) {
      if (!line) work.lines.set(l.name, (line = work.line(l.name)));
      work.draw(line, l, how, going, failed);
    } else if (line) {
      line.root.remove();
      work.lines.delete(l.name);
    }
    return going.length > 0;
  },

  // news tells the page that a folder has no longer what it had: at the end of a batch, and
  // now and then before.
  news(l, b) {
    const key = l.name + b.id, is = [b.done, b.failed, b.skipped, b.canceled, b.finished].join(), was = work.seen.get(key);
    if (is === was) return;
    const now = Date.now();
    if (!b.finished && now - work.last < 3000) return;
    work.seen.set(key, is);
    if (!work.known || (!was && !b.finished && b.done + b.failed + b.skipped === 0)) return;
    work.last = now;
    b.touches.forEach(touched);
  },

  // line makes the line of a queue. It is made once, and then only what it says changes: a
  // button that is replaced while it is being pressed does nothing.
  line(queue) {
    const order = (what, batch) => tell("queue/" + what + "?" + new URLSearchParams({ queue, batch: batch || 0 }), {});
    const line = { title: el("span"), note: el("small"), fill: el("i"), numbers: el("span") };
    const doing = (f) => async () => {
      try {
        await f();
      } catch (err) {
        failed(err);
      }
      work.tick();
    };
    line.failed = el("button", { type: "button", onclick: () => work.failures(queue, line.failures) });
    line.resume = square("resume", "Go on", doing(() => order("resume")));
    line.pause = square("pause", "Pause", doing(() => order("pause")));
    line.cancel = square("close", "Give it up", doing(() => order("cancel", line.batch)));
    line.forget = square("close", "Take it off this list", doing(async () => { for (const b of line.failures) await order("forget", b.id); }));
    line.bar = el("div", { class: "bar", role: "progressbar", "aria-valuemin": 0, "aria-valuemax": 100 }, line.fill);
    line.root = el("div", { class: "job" }, sign({ uploads: "upload", downloads: "download" }[queue] || "change"), el("div", { class: "title" }, line.title, line.note), line.bar,
      el("div", { class: "numbers" }, line.failed, line.numbers), el("div", { class: "buttons" }, line.resume, line.pause, line.cancel, line.forget, work.tabs && square("details", "See all that is going on", () => tell("show", {}))));
    $("#work").append(line.root);
    return line;
  },

  draw(line, l, how, going, failed) {
    const b = going.find((b) => b.running) || going[0] || failed[failed.length - 1];
    line.batch = b ? b.id : 0;
    line.failures = [...failed, ...going.filter((b) => b.failed > 0)];
    line.root.classList.toggle("waiting", !!l.waiting || l.paused);
    line.root.classList.toggle("failed", how !== "going");
    put(line.title, l.dead ? "The queue stopped: " + l.dead : visible(b.title));
    line.title.parentNode.title = line.title.textContent;

    const done = b ? b.done + b.skipped + b.failed + b.canceled : 0;
    const part = !b ? 0 : b.size > 0 ? b.moved / b.size : b.jobs ? done / b.jobs : 0;
    const unknown = how === "going" && !l.paused && !l.waiting && b.size === 0 && b.jobs <= 1;
    line.bar.classList.toggle("unknown", unknown);
    line.bar.style.visibility = how === "going" ? "" : "hidden";
    line.fill.style.transform = unknown ? "" : `scaleX(${Math.min(1, part)})`;
    set(line.bar, "aria-valuenow", unknown ? null : Math.round(part * 100));
    const on = (b && b.running) || [], note = on.map((j) => j.note).find(Boolean);
    put(line.note, note || (going.length > 1 ? `and ${going.length - 1} more` : on.length && b.jobs > 1 ? visible(on[0].name) : ""));

    const said = [];
    if (how === "going") {
      if (b.jobs > 1) said.push(`${numbers.format(done)} of ${numbers.format(b.jobs)}`);
      if (l.left) said.push("left from the last time");
      else if (l.paused) said.push("paused");
      else if (l.waiting) said.push(`waiting ${l.until} s: ${l.waiting}`);
      else {
        if (l.rate > 0) said.push(sizeText(l.rate) + "/s");
        if (b.left) said.push(timeLeft(b.left));
      }
    }
    put(line.numbers, said.join(", "));
    line.numbers.title = l.waiting || "";
    const n = line.failures.reduce((sum, b) => sum + b.failed, 0);
    line.failed.hidden = !n;
    put(line.failed, `${numbers.format(n)} failed: see why`);
    line.pause.hidden = how !== "going" || l.paused || !!l.waiting;
    line.resume.hidden = how !== "going" || (!l.paused && !l.waiting);
    set(line.resume, "label", l.waiting ? "Try now" : "Go on");
    line.cancel.hidden = how !== "going";
    line.forget.hidden = how !== "failed";
  },

  // failures tells what failed and why, and what can be done about it.
  async failures(queue, batches) {
    let all;
    try {
      all = (await Promise.all(batches.map((b) => ask("failures", { queue, batch: b.id })))).flat();
    } catch (err) {
      return failed(err);
    }
    const list = el("ul", {}, ...all.map((f) => el("li", {}, visible(f.name), el("span", {}, f.error))));
    const action = await dialog(batches.length === 1 ? visible(batches[0].title) : "What failed", [list],
      [{ label: "Take it off the list", action: "forget" }, { label: "Close", action: "close" }, { label: "Try again", action: "retry", primary: true }]);
    if (action !== "retry" && action !== "forget") return;
    try {
      for (const b of batches) {
        if (action === "retry" || b.finished) await tell("queue/" + action + "?" + new URLSearchParams({ queue, batch: b.id }), {});
      }
    } catch (err) {
      failed(err);
    }
    work.tick();
  },
};

function timeLeft(s) {
  if (s < 60) return s + " s left";
  const m = Math.round(s / 60); // rounded before it is split, or 7,199 s are 1 h 60 min
  if (m < 60) return m + " min left";
  return Math.floor(m / 60) + " h " + (m % 60) + " min left";
}
