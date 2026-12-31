// Drives the mod through what the real app's check cannot: programs that
// answer later, time, clicks and keys.
import assert from "node:assert/strict";
import { app, cx, find, texts } from "./fake.js";
import { copyFileSync } from "node:fs";

copyFileSync(new URL("./states.js", import.meta.url), new URL("./mod/states.js", import.meta.url));
const { board, settings } = await import("./mod/states.js");
const { default: Mobius } = await import("./mod/main.js");
const { relative, isWebAddress } = await import("./mod/model.js");

let now = Date.now(); // close to the times in states.js
Date.now = () => now;
const settle = () => new Promise(resolve => setImmediate(resolve));
const answer = (data, code = 0) => async () => ({ code, stdout: JSON.stringify(data) + "\n", stderr: "" });
const good = () => answer({ board: board(), settings: settings() });

function start(options = {}) {
  Object.assign(app, { window: { visible: true }, props: null, checking: false, exec: good(), execs: [], timers: [], notified: 0, opened: [], closed: [], commands: [], focused: 0, panes: [], tab: "t", runs: [], zoom: 1, storageFails: false }, options);
  const view = new Mobius();
  view.init(null, cx);
  return view;
}
const draw = view => view.render(cx);
const text = view => texts(draw(view)).join("\n");
const call = (view, id, name, event = {}) => {
  const el = find(draw(view), id);
  assert.ok(el, `no element ${id}`);
  el.calls.find(([n]) => n === name)[1](event, cx);
};
const has = (view, ...wants) => { const got = text(view); for (const want of wants) assert.ok(got.includes(want), `no ${JSON.stringify(want)} in:\n${got}`); };
const lacks = (view, ...wants) => { const got = text(view); for (const want of wants) assert.ok(!got.includes(want), `${JSON.stringify(want)} in:\n${got}`); };
const resize = (view, width) => call(view, "mobius", "on_size_change", { width, height: 800 });
const poll = async () => { for (const t of app.timers) if (t.every) t.run(cx); await settle(); };

const tests = {
  async "loads, and draws again only for a change"() {
    const view = start();
    has(view, "Loading board…");
    await settle();
    assert.deepEqual(app.execs, [["/opt/mobius", "board", "--json"]]);
    has(view, "github-issues", "Next run: ", "ok · 3 found · $0.01", "Cards vanish", "11 P0", "1 ungraded", "Untitled", "None", "Inner loop not built yet");
    assert.equal(text(view).split("Inner loop not built yet").length, 2, "said once");
    lacks(view, "Loading", "Close");
    const drawn = app.notified;
    await poll();
    assert.equal(app.notified, drawn, "nothing changed");
    now += 60000;
    await poll();
    assert.equal(app.notified, drawn + 1, "a relative time changed");
    app.exec = answer({ board: { ...board(), columns: [] }, settings: settings() });
    draw(view);
    await poll();
    has(view, "Nothing found yet.");
  },

  async "never overlaps, and pauses while the window is hidden"() {
    let finish;
    const view = start({ exec: () => new Promise(resolve => { finish = resolve; }) });
    await poll();
    await poll();
    assert.equal(app.execs.length, 1);
    finish(await good()());
    await settle();
    app.window = { visible: false };
    await poll();
    draw(view);
    assert.equal(app.execs.length, 1);
    app.window = { visible: true };
    draw(view);
    assert.equal(app.execs.length, 2, "loads when the window returns");
  },

  async "explains every failure and recovers"() {
    const failures = [
      [answer({ error: { kind: "unreachable", message: "x" } }, 1), "Daemon unreachable", "mobius service install"],
      [answer({ error: { kind: "auth", message: "x" } }, 1), "API token", "daemon.api_token"],
      [answer({ error: { kind: "config", message: "line 3" } }, 1), "line 3", "mobius.toml"],
      [answer({ error: { kind: "other", message: "strange" } }, 1), "strange"],
      [async () => { throw new Error("no such file"); }, "Could not run /opt/mobius", "Install mobius again", "no such file"],
      [async () => ({ code: 2, stdout: "Usage:", stderr: "" }), "unexpected answer", "Install mobius again"],
      [async () => ({ code: 0, stdout: "null", stderr: "" }), "unexpected answer"],
    ];
    const view = start({ exec: failures[0][0] });
    await settle();
    for (const [exec, ...wants] of failures) {
      app.exec = exec;
      await poll();
      has(view, ...wants);
      lacks(view, "last board");
      const drawn = app.notified;
      await poll();
      assert.equal(app.notified, drawn, "the same failure is not drawn again");
    }
    app.exec = good();
    await poll();
    has(view, "Cards vanish");
    lacks(view, "unexpected answer");
    app.exec = failures[0][0];
    await poll();
    has(view, "Daemon unreachable", "Showing the last board; it may be out of date.", "Cards vanish");
    app.exec = good();
    await poll();
    lacks(view, "Daemon unreachable");
  },

  async "runs an ingester by its original name"() {
    const view = start();
    await settle();
    let finish;
    const list = app.exec;
    app.exec = args => args.includes("--run") ? new Promise(resolve => { finish = resolve; }) : list(args);
    call(view, "run-github-issues", "on_click");
    has(view, "Starting…");
    call(view, "run-github-issues", "on_click");
    assert.deepEqual(app.execs.slice(1), [["/opt/mobius", "board", "--json", "--run", "github-issues"]]);
    finish({ code: 0, stdout: '{"ok":true}', stderr: "" });
    await settle();
    has(view, "Run requested for github-issues.");
    lacks(view, "Starting…");
    assert.equal(app.execs.length, 3, "loads after a run");
    app.timers.find(t => t.ms === 5000).run(cx);
    lacks(view, "Run requested");

    call(view, "run-busy\u202e", "on_click");
    assert.equal(app.execs.at(-1).at(-1), "busy\u202e");
    finish({ code: 1, stdout: '{"error":{"kind":"other","message":"hourly run limit"}}', stderr: "" });
    await settle();
    has(view, "Could not start busy: hourly run limit");
    for (const [id, disabled] of [["github-issues", false], ["busy\u202e", true], ["off", true], ["bad", false]]) {
      const button = find(draw(view), `run-${id}`);
      assert.equal(button.calls.find(([n]) => n === "disabled")[1], disabled, id);
    }
  },

  async "opens details, and Escape closes them before the overlay"() {
    const view = start({ props: { overlay: "o1" } });
    assert.equal(app.focused, 1);
    await settle();
    const escape = () => call(view, "mobius", "on_key_down", { key: "escape" });
    call(view, "card-a", "on_click");
    has(view, "Card details", "Data loss", "Line one\n\n  indented\nline", "Open source ↗");
    call(view, "open-source", "on_click");
    assert.deepEqual(app.opened, ["https://example.com/12"]);
    escape();
    lacks(view, "Card details");
    assert.deepEqual(app.closed, []);
    escape();
    assert.deepEqual(app.closed, ["o1"]);
    call(view, "close", "on_click");
    assert.deepEqual(app.closed, ["o1", "o1"]);

    call(view, "card-b", "on_click");
    assert.equal(find(draw(view), "open-source"), null, "javascript: is not offered");
    call(view, "details-close", "on_click");
    call(view, "card-a", "on_click");
    app.exec = answer({ board: { ...board(), columns: [] }, settings: settings() });
    await poll();
    lacks(view, "Card details");
  },

  async "works as a tab, without a close button"() {
    const view = start();
    await settle();
    assert.equal(app.focused, 0);
    assert.equal(find(draw(view), "close"), null);
    call(view, "mobius", "on_key_down", { key: "escape" });
    assert.deepEqual(app.closed, []);
    app.commands[0]("focus");
    await settle();
    assert.equal(app.focused, 1);
  },

  async "a narrow board is one list by grade"() {
    const view = start();
    resize(view, 639);
    has(view, "Loading board…");
    lacks(view, "Outer");
    await settle();
    const got = texts(draw(view));
    const from = got.indexOf("P0"), order = ["P0", "11", "Cards vanish", "acme/app#12", "8 min ago", "P1", "P2", "P3", "UNGRADED", "1", "Untitled"];
    let i = from;
    for (const want of order) { i = got.indexOf(want, i); assert.ok(i >= 0, `${want} out of order in:\n${got.join("\n")}`); }
    has(view, "Next: in 4 min", "ok · 3 found · $0.01", "Outer 43 · TODO 0 · In progress 0 · In review 0 · Ready 0 · Done 0", "Inner loop not built yet");
    assert.equal(find(draw(view), "board"), null, "no lanes");
    call(view, "card-a", "on_click");
    has(view, "Card details", "Data loss", "← Back");
    lacks(view, "Outer 43");
    call(view, "details-back", "on_click");
    has(view, "Outer 43");
    call(view, "card-a", "on_click");
    call(view, "mobius", "on_key_down", { key: "escape" });
    has(view, "Outer 43");
    app.exec = answer({ error: { kind: "unreachable", message: "x" } }, 1);
    await poll();
    has(view, "it may be out of date", "Cards vanish");
    app.exec = answer({ board: { ...board(), columns: [] }, settings: settings() });
    await poll();
    has(view, "Nothing found yet.", "Outer 0 · TODO 0");
    resize(view, 640);
    assert.ok(find(draw(view), "board"), "lanes");
    lacks(view, "Outer 0");
    app.exec = good();
    await poll();
    resize(view, 800);
    call(view, "card-a", "on_click");
    has(view, "Card details");
    assert.ok(find(draw(view), "board"), "lanes, also in the space that the details leave");
  },

  async "a new pane beside a terminal gets narrow once, and gives the keyboard back"() {
    const terminal = { pane: "p1", terminal: "t1", tab: "t" };
    const mine = (pane, more) => ({ pane, terminal: null, mod: "mobius", tab: "t", focused: true, zoomed: false, ...more });
    const open = (panes, width, options) => {
      const view = start({ props: { beside: true }, panes, ...options });
      assert.equal(app.focused, 0, "does not take the keyboard");
      resize(view, width);
      return view;
    };
    const back = ["pane.go", { direction: "left" }];
    const narrower = (pane, px) => ["pane.resize", { direction: "right", pane, px }];

    const view = open([terminal, mine("a")], 900);
    assert.deepEqual(app.runs, [narrower("a", 500), back]);
    resize(view, 700);
    assert.equal(app.runs.length, 2, "a later width is the user's");
    for (const width of [900, 400]) {
      open([terminal, mine("a")], width);
      assert.deepEqual(app.runs, [], "nor after a reload or a restart");
    }
    open([terminal, mine("b", { focused: false })], 1000, { zoom: 1.25 });
    assert.deepEqual(app.runs, [narrower("b", 400)], "zoomed; the terminal kept the keyboard");

    const never = (why, panes, width = 900, options = {}) => {
      open(panes, width, options);
      assert.ok(!app.runs.some(([name]) => name === "pane.resize"), why);
      open([terminal, mine(panes.at(-1).pane)], 900);
      assert.deepEqual(app.runs, [], `${why}, and not later`);
    };
    never("narrow", [terminal, mine("c")], 380);
    never("alone", [mine("d")]);
    never("zoomed", [terminal, mine("e", { zoomed: true })]);
    never("three panes", [terminal, { ...terminal, pane: "p2" }, mine("f")]);
    never("two boards", [mine("g1"), mine("g2")]);
    never("another tab", [terminal, mine("h", { tab: "u" })]);
    never("no focus", [terminal, mine("i")], 900, { tab: null });

    open([terminal, mine("j")], 900, { storageFails: true });
    assert.deepEqual(app.runs, [], "without a memory it would do so again and again");
    const tab = start({ panes: [terminal, mine("k")] });
    resize(tab, 900);
    assert.deepEqual(app.runs, [], "only when opened beside a terminal");
    for (let n = 0; n < 300; n++) open([terminal, mine(`n${n}`)], 900);
    assert.equal(JSON.parse(localStorage.getItem("seen")).length, 200);
  },

  async "shows the settings"() {
    const view = start();
    await settle();
    call(view, "tab-settings", "on_click");
    has(view, "General · Read only", "Edit files in /home/u/.mobius", "Off", "10m", "gh issue list\ngh issue view", "Settings · Your override", '"repos"', "Ingester instructions · Default", "# Skill\n\nDo it.", "Grading instructions · Default");
  },

  async "a check starts nothing"() {
    const view = start({ checking: true });
    draw(view);
    assert.deepEqual([app.execs, app.timers, app.commands], [[], [], []]);
  },

  async "relative times and addresses"() {
    const at = secs => new Date(now + secs * 1000).toISOString();
    for (const [secs, want] of [[10, "now"], [-10, "just now"], [300, "in 5 min"], [-300, "5 min ago"], [-7200, "2 hr ago"], [172800, "in 2 day"]]) {
      assert.equal(relative(at(secs), now), want);
    }
    assert.equal(relative(null, now), "Not scheduled");
    for (const url of ["https://a.b/c", "http://a"]) assert.ok(isWebAddress(url), url);
    for (const url of ["", null, "javascript:x", "file:///etc", "https://", "https:///x", " https://a", "-x"]) assert.ok(!isWebAddress(url), url);
  },
};

let failed = 0;
for (const [name, run] of Object.entries(tests)) {
  try { await run(); } catch (error) { failed++; console.error(`FAILED ${name}\n${error.stack}`); }
}
process.exit(failed ? 1 : 0);
