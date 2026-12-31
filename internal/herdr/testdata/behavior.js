// Drives the mod through what the real app's check cannot: programs that
// answer later, time, clicks and keys.
import assert from "node:assert/strict";
import { app, cx, find, texts } from "./fake.js";
import { copyFileSync } from "node:fs";

copyFileSync(new URL("./states.js", import.meta.url), new URL("./mod/states.js", import.meta.url));
const { board, settings } = await import("./mod/states.js");
const { default: Mobius } = await import("./mod/main.js");
const model = await import("./mod/model.js");
const { relative, isWebAddress, parseDurationMs, parseSave, validateRepoLoose, closeAction, settingsSections, STALE_MESSAGE, QUOTA_NOTE, CLOSE_UNKNOWN_PANE } = model;

let now = Date.now(); // close to the times in states.js
Date.now = () => now;
const settle = () => new Promise(resolve => setImmediate(resolve));
const answer = (data, code = 0) => async () => ({ code, stdout: JSON.stringify(data) + "\n", stderr: "" });
const good = () => answer({ board: board(), settings: settings() });

function start(options = {}) {
  Object.assign(app, {
    window: { visible: true }, props: null, checking: false, exec: good(), execs: [],
    timers: [], notified: 0, opened: [], closed: [], commands: [], focused: 0,
    panes: [], tab: "t", focusedPane: undefined, runs: [], zoom: 1, storageFails: false,
    inputStates: [],
  }, options);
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
const findInput = (view, id) => {
  const el = find(draw(view), `input-${id}`);
  assert.ok(el, `no input-${id}`);
  const st = el.calls.find(([n]) => n === "state");
  assert.ok(st, `input-${id} has no state`);
  return st[1];
};
const isDisabled = (view, id) => {
  const el = find(draw(view), id);
  assert.ok(el, `no element ${id}`);
  return el.calls.find(([n]) => n === "disabled")?.[1];
};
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
    finish({ code: 1, stdout: '{"error":{"kind":"other","message":"ingester is busy"}}', stderr: "" });
    await settle();
    has(view, "Could not start busy: ingester is busy");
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

  async "works as a tab, and closes only the mobius pane"() {
    const mobiusPane = { pane: "m1", terminal: null, mod: "mobius", tab: "t" };
    const termPane = { pane: "p1", terminal: "t1", tab: "t" };
    const view = start({ panes: [termPane, mobiusPane], focusedPane: { space: "s", tab: "t", pane: "m1", terminal: null } });
    await settle();
    assert.equal(app.focused, 0);
    const closeBtn = find(draw(view), "close");
    assert.ok(closeBtn, "close button shown in pane");
    assert.equal(closeBtn.calls.find(([n]) => n === "accessibility_label")[1], "Close the board");
    closeBtn.calls.find(([n]) => n === "on_click")[1]({}, cx);
    assert.deepEqual(app.runs, [["pane.close", { pane: "m1" }]]);
    assert.deepEqual(app.closed, []);

    // Only pane in its tab uses tab.close without confirmed so Herdr asks before closing the last tab of a space.
    app.runs = [];
    app.panes = [mobiusPane];
    call(view, "close", "on_click");
    assert.deepEqual(app.runs, [["tab.close", { id: "t" }]]);

    // Focused pane is a terminal or unknown: do nothing and warn.
    for (const [panes, fp] of [
      [[termPane, mobiusPane], { space: "s", tab: "t", pane: "p1", terminal: "t1" }],
      [[termPane, { pane: "o1", terminal: null, mod: "files", tab: "t" }], { space: "s", tab: "t", pane: "o1", terminal: null }],
      [[termPane, mobiusPane], { space: "s", tab: "t", pane: null, terminal: "t1" }],
      [[termPane, mobiusPane], null],
    ]) {
      app.runs = [];
      app.panes = panes;
      app.focusedPane = fp;
      call(view, "close", "on_click");
      assert.deepEqual(app.runs, [], "must never close a terminal or unknown pane");
      has(view, CLOSE_UNKNOWN_PANE);
    }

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
    has(view, "General", "Read-only values are changed in the files under /home/u/.mobius", "Read only", "Auto-send to inner loop", "Grading model", "HTTP address", "127.0.0.1:7745", "gh issue list\ngh issue view", "Settings · Your override", '"mode": "fast"', "Ingester instructions · Default", "# Skill\n\nDo it.", "Grading instructions · Default");
    lacks(view, "General · Read only", '"repos"', "Run time limit", "Max runs per hour");
    assert.equal(findInput(view, "outer.grading_model").value(), "sonnet");
    assert.equal(findInput(view, "ingester.github-issues.schedule").value(), "10m0s");
    assert.equal(find(draw(view), "save-general"), null, "save bar hidden without drafts");
    assert.equal(find(draw(view), "input-ingester:custom:repo-add"), null, "repos only shown when present");
  },

  async "edits settings, keeps drafts over polls, sends only changed keys with run_name"() {
    const b = board();
    const s = settings();
    // Use run_name from board when settings omits it.
    s.ingesters = [{ name: "busy", enabled: false, schedule: "5m0s", model: "haiku", allowed_commands: ["x"], settings: { repos: ["o/r"] }, settings_source: "override", skill: "", skill_source: "default", error: "" }];
    const calls = [];
    app.exec = async args => {
      calls.push(args);
      if (args[0] === "settings") return { code: 0, stdout: '{"ok":true}\n', stderr: "" };
      return { code: 0, stdout: JSON.stringify({ board: b, settings: s }) + "\n", stderr: "" };
    };
    const view = start({ exec: app.exec });
    await settle();
    call(view, "tab-settings", "on_click");
    const countBefore = app.inputStates.length;
    const modelInput = findInput(view, "outer.grading_model");
    const busyModelInput = findInput(view, "ingester.busy\u202e.model");
    modelInput.focus();
    modelInput.type("opus");
    has(view, "Save", "Cancel");

    // Change daemon value while draft exists; draft and InputState must survive.
    s.general.grading_model = "haiku";
    s.ingesters[0].model = "opus";
    await poll();
    assert.equal(app.inputStates.length, countBefore, "no InputState recreated on poll");
    assert.equal(findInput(view, "outer.grading_model"), modelInput, "same InputState instance");
    assert.equal(modelInput.value(), "opus", "draft kept over poll");
    assert.equal(findInput(view, "ingester.busy\u202e.model").value(), "opus", "un-drafted field updated");

    // Edit another section using run_name.
    busyModelInput.type("sonnet");
    call(view, "save-ingester:busy\u202e", "on_click");
    await settle();
    const saveCall = calls.find(a => a[0] === "settings");
    assert.deepEqual(saveCall, ["settings", "set", "--json", "ingester.busy\u202e.model=sonnet"]);

    // Save General sends only the changed key.
    call(view, "save-general", "on_click");
    await settle();
    const generalCall = calls.filter(a => a[0] === "settings").at(-1);
    assert.deepEqual(generalCall, ["settings", "set", "--json", "outer.grading_model=opus"]);
  },

  async "save errors keep draft, saving disables controls, cancel resets"() {
    let finishSave;
    const b = board(), s = settings();
    app.exec = args => {
      if (args[0] === "settings") return new Promise(resolve => { finishSave = resolve; });
      return Promise.resolve({ code: 0, stdout: JSON.stringify({ board: b, settings: s }) + "\n", stderr: "" });
    };
    const view = start({ exec: app.exec });
    await settle();
    call(view, "tab-settings", "on_click");
    const modelInput = findInput(view, "outer.grading_model");
    modelInput.type("-bad");
    call(view, "save-general", "on_click");
    has(view, "Saving…");
    assert.equal(isDisabled(view, "save-general"), true);
    assert.equal(isDisabled(view, "cancel-general"), true);

    finishSave({ code: 1, stdout: '{"error":{"kind":"invalid","message":"outer.grading_model must be a valid model name"}}\n', stderr: "" });
    await settle();
    has(view, "outer.grading_model must be a valid model name");
    assert.equal(modelInput.value(), "-bad", "draft kept on error");
    assert.equal(isDisabled(view, "save-general"), false);

    // Unexpected output uses explain().
    app.exec = async args => args[0] === "settings" ? { code: 0, stdout: "not-json", stderr: "" } : { code: 0, stdout: JSON.stringify({ board: b, settings: s }), stderr: "" };
    call(view, "save-general", "on_click");
    await settle();
    has(view, "unexpected answer");
    assert.equal(modelInput.value(), "-bad");

    // Exec failure uses explain().
    app.exec = async args => { if (args[0] === "settings") throw new Error("ENOENT"); return { code: 0, stdout: JSON.stringify({ board: b, settings: s }), stderr: "" }; };
    call(view, "save-general", "on_click");
    await settle();
    has(view, "Could not run /opt/mobius", "ENOENT");

    // Cancel clears draft and error and resets value.
    call(view, "cancel-general", "on_click");
    assert.equal(modelInput.value(), "sonnet");
    assert.equal(find(draw(view), "save-general"), null);
    lacks(view, "Could not run /opt/mobius");
  },

  async "daemon slow to follow keeps saved value, refreshes at once, warns after 10s"() {
    const b = board(), s = settings();
    let reads = 0;
    app.exec = async args => {
      if (args[0] === "settings") return { code: 0, stdout: '{"ok":true}', stderr: "" };
      reads++;
      return { code: 0, stdout: JSON.stringify({ board: b, settings: s }), stderr: "" };
    };
    const view = start({ exec: app.exec });
    await settle();
    call(view, "tab-settings", "on_click");
    const readsBefore = reads;
    findInput(view, "ingester.github-issues.schedule").type("5m");
    call(view, "save-ingester:github-issues", "on_click");
    await settle();
    assert.equal(reads, readsBefore + 1, "refreshes immediately after save");
    assert.equal(findInput(view, "ingester.github-issues.schedule").value(), "5m", "keeps saved value while daemon lags");
    lacks(view, STALE_MESSAGE);

    now += 10000;
    app.timers.filter(t => t.ms === 10000).forEach(t => t.run(cx));
    has(view, STALE_MESSAGE);

    // Daemon reports Go-formatted equivalent "5m0s": pending clears and warning disappears.
    s.ingesters[0].schedule = "5m0s";
    await poll();
    lacks(view, STALE_MESSAGE);
    assert.equal(findInput(view, "ingester.github-issues.schedule").value(), "5m0s");
  },

  async "turning a source on shows quota note before saving"() {
    const view = start();
    await settle();
    call(view, "tab-settings", "on_click");
    lacks(view, QUOTA_NOTE);
    // Turning an already-on source off does not show the note.
    call(view, "switch-ingester.github-issues.enabled", "on_change", false);
    lacks(view, QUOTA_NOTE);
    // Turning an off source on shows the note next to the bar.
    call(view, "switch-ingester.custom.enabled", "on_change", true);
    has(view, QUOTA_NOTE);
    call(view, "switch-ingester.custom.enabled", "on_change", false);
    lacks(view, QUOTA_NOTE);
  },

  async "repositories add, validate, remove, and empty list"() {
    const b = board(), s = settings();
    let lastSave = null;
    app.exec = async args => {
      if (args[0] === "settings") { lastSave = args; return { code: 0, stdout: '{"ok":true}', stderr: "" }; }
      return { code: 0, stdout: JSON.stringify({ board: b, settings: s }), stderr: "" };
    };
    const view = start({ exec: app.exec });
    await settle();
    call(view, "tab-settings", "on_click");
    const addInput = findInput(view, "ingester:github-issues:repo-add");
    addInput.type("badrepo");
    call(view, "repo-add-github-issues", "on_click");
    has(view, "Use owner/repo format.");
    addInput.type("a/b");
    addInput.submit();
    has(view, "Already listed.");
    addInput.type("org/new-repo");
    addInput.submit();
    assert.equal(addInput.value(), "");
    has(view, "org/new-repo");
    call(view, "save-ingester:github-issues", "on_click");
    await settle();
    assert.deepEqual(lastSave, ["settings", "set", "--json", "ingester.github-issues.settings.repos=a/b,c/d,org/new-repo"]);

    // Wait for daemon to match, then remove all repos and verify empty string sent.
    s.ingesters[0].settings.repos = ["a/b", "c/d", "org/new-repo"];
    await poll();
    call(view, "repo-remove-github-issues-2", "on_click");
    call(view, "repo-remove-github-issues-1", "on_click");
    call(view, "repo-remove-github-issues-0", "on_click");
    has(view, "No repositories configured.");
    call(view, "save-ingester:github-issues", "on_click");
    await settle();
    assert.deepEqual(lastSave, ["settings", "set", "--json", "ingester.github-issues.settings.repos="]);
  },

  async "Escape in a field leaves the field without closing details or overlay"() {
    const view = start({ props: { overlay: "o1" } });
    await settle();
    call(view, "tab-settings", "on_click");
    // Open details beside settings (wide default width renders both).
    view.select("a", cx);
    has(view, "Card details");
    const input = findInput(view, "outer.grading_model");
    input.focus();
    call(view, "mobius", "on_key_down", { key: "escape" });
    assert.equal(input.blurCalls, 1);
    has(view, "Card details");
    assert.deepEqual(app.closed, []);
    // Next Escape closes details, the one after closes the overlay.
    call(view, "mobius", "on_key_down", { key: "escape" });
    lacks(view, "Card details");
    assert.deepEqual(app.closed, []);
    call(view, "mobius", "on_key_down", { key: "escape" });
    assert.deepEqual(app.closed, ["o1"]);
  },

  async "releases text states when an ingester disappears or leaving settings"() {
    const b = board(), s = settings();
    app.exec = async () => ({ code: 0, stdout: JSON.stringify({ board: b, settings: s }) });
    const view = start({ exec: app.exec });
    await settle();
    call(view, "tab-settings", "on_click");
    const customSchedule = findInput(view, "ingester.custom.schedule");
    s.ingesters = [s.ingesters[0]];
    await poll();
    assert.equal(customSchedule.released, true);
    const modelInput = findInput(view, "outer.grading_model");
    call(view, "tab-loops", "on_click");
    assert.equal(modelInput.released, true);
  },

  async "model helpers: durations, save parsing, loose repo validation, closeAction"() {
    assert.equal(parseDurationMs("5m"), 300000);
    assert.equal(parseDurationMs("5m0s"), 300000);
    assert.equal(parseDurationMs("1h30m"), 5400000);
    assert.equal(parseDurationMs("500ms"), 500);
    assert.equal(parseDurationMs("bad"), null);
    assert.deepEqual(parseSave('{"ok":true}'), { ok: true });
    assert.throws(() => parseSave('{"board":{}}'), e => e.kind === "output");
    assert.throws(() => parseSave("nope"), e => e.kind === "output");
    assert.throws(() => parseSave('{"error":{"kind":"invalid","message":"bad"}}'), e => e.kind === "invalid" && e.message === "bad");
    assert.deepEqual(validateRepoLoose("a/b"), { ok: true, repo: "a/b" });
    assert.equal(validateRepoLoose("a/b/c").ok, false);
    assert.equal(validateRepoLoose(" ").ok, false);
    assert.deepEqual(closeAction({ pane: "m", tab: "t" }, [{ pane: "m", mod: "mobius", terminal: null, tab: "t" }, { pane: "p", terminal: "t1", tab: "t" }]), { command: "pane.close", args: { pane: "m" } });
    assert.deepEqual(closeAction({ pane: "m", tab: "t" }, [{ pane: "m", mod: "mobius", terminal: null, tab: "t" }]), { command: "tab.close", args: { id: "t" } });
    assert.equal(closeAction({ pane: "p", tab: "t" }, [{ pane: "p", terminal: "t1", tab: "t" }]), null);
  },

  async "input handlers use current section and field after polls and ignore removed ones"() {
    const b = board(), s = settings();
    s.ingesters[0].settings.repos = [];
    const saves = [];
    app.exec = async args => {
      if (args[0] === "settings") { saves.push(args); return { code: 0, stdout: '{"ok":true}', stderr: "" }; }
      return { code: 0, stdout: JSON.stringify({ board: b, settings: s }), stderr: "" };
    };
    const view = start({ exec: app.exec });
    await settle();
    call(view, "tab-settings", "on_click");

    // Repos starts [], save "a/b", daemon reports ["a/b"], then add "c/d" via Enter on same InputState.
    const addInput = findInput(view, "ingester:github-issues:repo-add");
    addInput.type("a/b");
    addInput.submit();
    call(view, "save-ingester:github-issues", "on_click");
    await settle();
    assert.deepEqual(saves.at(-1), ["settings", "set", "--json", "ingester.github-issues.settings.repos=a/b"]);

    s.ingesters[0].settings.repos = ["a/b"];
    await poll();
    addInput.type("c/d");
    addInput.submit();
    has(view, "a/b", "c/d");
    call(view, "save-ingester:github-issues", "on_click");
    await settle();
    assert.deepEqual(saves.at(-1), ["settings", "set", "--json", "ingester.github-issues.settings.repos=a/b,c/d"]);

    // Text field baseline updated by daemon: typing old value "10m" and pressing Enter saves it.
    const scheduleInput = findInput(view, "ingester.github-issues.schedule");
    s.ingesters[0].schedule = "20m0s";
    await poll();
    assert.equal(scheduleInput.value(), "20m0s");
    scheduleInput.type("10m");
    assert.ok(find(draw(view), "save-ingester:github-issues"), "Save bar must appear when typing previous baseline");
    scheduleInput.submit();
    await settle();
    assert.deepEqual(saves.at(-1), ["settings", "set", "--json", "ingester.github-issues.schedule=10m"]);

    // Handlers firing after their section/field disappears must do nothing.
    const customSchedule = findInput(view, "ingester.custom.schedule");
    const repoAddBefore = view.repoAdd["ingester:github-issues"];
    s.ingesters = [s.ingesters[0]];
    delete s.ingesters[0].settings.repos;
    await poll();
    const notifiedBefore = app.notified;
    customSchedule.type("99m");
    customSchedule.submit();
    customSchedule.focus();
    customSchedule.blur();
    addInput.type("x/y");
    addInput.submit();
    assert.equal(view.drafts["ingester:custom"], undefined);
    assert.equal(view.drafts["ingester:github-issues"], undefined);
    assert.equal(view.repoAdd["ingester:github-issues"], repoAddBefore);
    assert.equal(view.focusedInput, null);
    assert.equal(app.notified, notifiedBefore);
  },

  async "saveSection keeps edits made while saving and drops saved values"() {
    let finishSave;
    const b = board(), s = settings();
    const saves = [];
    app.exec = args => {
      if (args[0] === "settings") {
        saves.push(args);
        return new Promise(resolve => { finishSave = resolve; });
      }
      return Promise.resolve({ code: 0, stdout: JSON.stringify({ board: b, settings: s }), stderr: "" });
    };
    const view = start({ exec: app.exec });
    await settle();
    call(view, "tab-settings", "on_click");
    const scheduleInput = findInput(view, "ingester.github-issues.schedule");
    const modelInput = findInput(view, "ingester.github-issues.model");
    const repoAdd = findInput(view, "ingester:github-issues:repo-add");

    scheduleInput.type("2m");
    modelInput.type("opus");
    call(view, "save-ingester:github-issues", "on_click");
    assert.equal(isDisabled(view, "save-ingester:github-issues"), true);

    // Edit same field and another field while save is in flight.
    scheduleInput.type("3m");
    repoAdd.type("org/in-flight");
    repoAdd.submit();
    finishSave({ code: 0, stdout: '{"ok":true}', stderr: "" });
    await settle();

    assert.equal(scheduleInput.value(), "3m", "in-flight edit to saved field kept");
    has(view, "org/in-flight");
    assert.equal(modelInput.value(), "opus", "saved value kept as pending");
    assert.equal(isDisabled(view, "save-ingester:github-issues"), false, "Save bar stays visible and enabled");
    assert.equal(view.drafts["ingester:github-issues"]?.["ingester.github-issues.model"], undefined, "saved field dropped from draft");

    // Saving again sends only the remaining edits.
    call(view, "save-ingester:github-issues", "on_click");
    finishSave({ code: 0, stdout: '{"ok":true}', stderr: "" });
    await settle();
    assert.deepEqual(saves.at(-1), ["settings", "set", "--json", "ingester.github-issues.schedule=3m", "ingester.github-issues.settings.repos=a/b,c/d,org/in-flight"]);
    assert.equal(find(draw(view), "save-ingester:github-issues"), null, "Save bar hides once all drafts match saved");

    // Section removed while save is in flight does not leave stale draft/pending/sectionState.
    const customSchedule = findInput(view, "ingester.custom.schedule");
    customSchedule.type("20m");
    call(view, "save-ingester:custom", "on_click");
    s.ingesters = [s.ingesters[0]];
    await poll();
    finishSave({ code: 0, stdout: '{"ok":true}', stderr: "" });
    await settle();
    assert.equal(view.sectionState["ingester:custom"], undefined);
    assert.equal(view.drafts["ingester:custom"], undefined);
    assert.equal(view.pending["ingester:custom"], undefined);
  },

  async "save handles text left in add-repository field and shows Save bar for it"() {
    const b = board(), s = settings();
    const saves = [];
    app.exec = async args => {
      if (args[0] === "settings") { saves.push(args); return { code: 0, stdout: '{"ok":true}', stderr: "" }; }
      return { code: 0, stdout: JSON.stringify({ board: b, settings: s }), stderr: "" };
    };
    const view = start({ exec: app.exec });
    await settle();
    call(view, "tab-settings", "on_click");

    const addInput = findInput(view, "ingester:github-issues:repo-add");
    assert.equal(find(draw(view), "save-ingester:github-issues"), null);

    // Whitespace alone does not show the Save bar.
    addInput.type("   ");
    assert.equal(find(draw(view), "save-ingester:github-issues"), null);

    // Invalid text alone shows Save bar, blocks save, and shows validation error.
    addInput.type("badrepo");
    assert.ok(find(draw(view), "save-ingester:github-issues"), "Save bar shown for pending repo text");
    assert.ok(find(draw(view), "cancel-ingester:github-issues"), "Cancel shown for pending repo text");
    call(view, "save-ingester:github-issues", "on_click");
    await settle();
    has(view, "Use owner/repo format.");
    assert.equal(saves.length, 0, "must not save with invalid repo text");

    // Duplicate text blocks save.
    addInput.type("a/b");
    call(view, "save-ingester:github-issues", "on_click");
    await settle();
    has(view, "Already listed.");
    assert.equal(saves.length, 0);

    // Invalid repo text also blocks saving another draft in the same section.
    const scheduleInput = findInput(view, "ingester.github-issues.schedule");
    scheduleInput.type("5m");
    addInput.type("badrepo");
    call(view, "save-ingester:github-issues", "on_click");
    await settle();
    has(view, "Use owner/repo format.");
    assert.equal(saves.length, 0);

    // Valid repo text is added first and saved together with other drafts.
    addInput.type("org/new-repo");
    call(view, "save-ingester:github-issues", "on_click");
    await settle();
    assert.equal(addInput.value(), "");
    assert.deepEqual(saves.at(-1), [
      "settings", "set", "--json",
      "ingester.github-issues.schedule=5m",
      "ingester.github-issues.settings.repos=a/b,c/d,org/new-repo",
    ]);

    // Valid repo text alone adds and saves on Save.
    s.ingesters[0].schedule = "5m0s";
    s.ingesters[0].settings.repos = ["a/b", "c/d", "org/new-repo"];
    await poll();
    assert.equal(find(draw(view), "save-ingester:github-issues"), null);
    addInput.type("org/second");
    assert.ok(find(draw(view), "save-ingester:github-issues"));
    call(view, "save-ingester:github-issues", "on_click");
    await settle();
    assert.equal(addInput.value(), "");
    assert.deepEqual(saves.at(-1), [
      "settings", "set", "--json",
      "ingester.github-issues.settings.repos=a/b,c/d,org/new-repo,org/second",
    ]);
  },

  async "settingsPage is removed and settingsSections exposes structured settings"() {
    assert.equal("settingsPage" in model, false, "settingsPage must be removed from model.js");
    const sections = settingsSections(settings(), board());
    assert.deepEqual(sections.map(s => s.id), ["general", "ingester:github-issues", "ingester:custom", "grading"]);
    assert.equal(sections[0].title, "General");
    assert.ok(sections[0].intro.includes("/home/u/.mobius"));
    assert.deepEqual(sections[0].readOnlyRows, [
      ["HTTP address", "127.0.0.1:7745"],
      ["Database", "/home/u/.mobius/outer.db"],
      ["API token set", "Yes"],
    ]);
    assert.equal(sections[1].error, "bad");
    assert.ok(sections[1].editable.some(f => f.kind === "repos" && f.value.join(",") === "a/b,c/d"));
    assert.equal(sections[2].editable.some(f => f.kind === "repos"), false);
    assert.equal(sections[2].textTitle, "Ingester instructions · Your override");
    assert.equal(sections[2].text, "# Custom");
    assert.equal(sections[3].title, "Grading instructions · Default");
    assert.ok(sections[3].text.startsWith("Grade it."));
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
