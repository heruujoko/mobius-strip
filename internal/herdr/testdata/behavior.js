// Drives the mod through what the real app's check cannot: programs that
// answer later, time, clicks and keys.
import assert from "node:assert/strict";
import { app, cx, find, texts } from "./fake.js";
import { copyFileSync } from "node:fs";

copyFileSync(new URL("./states.js", import.meta.url), new URL("./mod/states.js", import.meta.url));
const { board, settings } = await import("./mod/states.js");
const { default: Mobius } = await import("./mod/main.js");
const model = await import("./mod/model.js");
const {
  OUTER, INNER, relative, isWebAddress, parseDurationMs, parseSave, closeAction,
  settingsSections, ingesterSourceSections, boardCards, status, notice,
  STALE_MESSAGE, CLOSE_UNKNOWN_PANE,
} = model;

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
  async "loads, uses uppercase columns, and draws again only for a change"() {
    assert.equal(OUTER.title, "OUTER");
    assert.deepEqual(INNER.map(c => c.title), ["TODO", "IN PROGRESS", "IN REVIEW", "READY", "DONE"]);
    const view = start();
    has(view, "Loading board…");
    await settle();
    assert.deepEqual(app.execs, [["/opt/mobius", "board", "--json"]]);
    has(view, "OUTER", "TODO", "IN PROGRESS", "IN REVIEW", "READY", "DONE", "Cards vanish", "11 P0", "1 ungraded", "Untitled", "None", "Inner loop not built yet", "Checkout", "Mobile", "Legacy");
    // Ingester status rows moved off Loops to the dedicated Ingesters tab.
    lacks(view, "Loading", "Close", "Next run: ", "Run now", "Checkout fails on 3DS", "Legacy export stalls");
    assert.equal(text(view).split("Inner loop not built yet").length, 2, "said once");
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

  async "Ingesters tab shows status rows, runs ingesters, and shows compact source file cards"() {
    const view = start();
    await settle();
    assert.ok(find(draw(view), "tab-loops"));
    assert.ok(find(draw(view), "tab-ingesters"));
    assert.ok(find(draw(view), "tab-settings"));
    assert.equal(find(draw(view), "run-github"), null, "ingesters are not on Loops");

    call(view, "tab-ingesters", "on_click");
    has(
      view,
      "github",
      "clickup",
      "Queued",
      "Next run: ",
      "ok · 3 found · $0.01",
      "Skills folder",
      "/home/u/.mobius/ingester",
      "/home/u/.mobius/ingester/AGENTS.md · Your override",
      "Open folder",
      "Open AGENTS.md",
      "Enabled",
      "Disabled",
      "/home/u/.mobius/ingester/github.md",
      "gh issue list\ngh issue view",
      "/home/u/.mobius/ingester/clickup.md",
      "MCP servers",
      "Allowed tools",
      "mcp__clickup__list_tasks",
      "Open",
    );
    lacks(view, "# Skill\n\nDo it.", "# ClickUp", "Instructions ·");
    assert.ok(find(draw(view), "open-ingester-dir"));
    assert.ok(find(draw(view), "open-ingester-agents"));
    assert.ok(find(draw(view), "open-ingester-github"));
    assert.ok(find(draw(view), "open-ingester-clickup"));
    assert.ok(find(draw(view), "ingester-section-source:github"));
    assert.ok(find(draw(view), "ingester-section-source:clickup"));

    let finish;
    const list = app.exec;
    app.exec = args => args.includes("--run") ? new Promise(resolve => { finish = resolve; }) : list(args);
    call(view, "run-github", "on_click");
    has(view, "Starting…");
    call(view, "run-github", "on_click");
    assert.deepEqual(app.execs.slice(1), [["/opt/mobius", "board", "--json", "--run", "github"]]);
    finish({ code: 0, stdout: '{"ok":true}', stderr: "" });
    await settle();
    has(view, "Run requested for github.");
    lacks(view, "Starting…");
    assert.equal(app.execs.length, 3, "loads after a run");
    app.timers.find(t => t.ms === 5000).run(cx);
    lacks(view, "Run requested");

    call(view, "run-busy\u202e", "on_click");
    assert.equal(app.execs.at(-1).at(-1), "busy\u202e");
    finish({ code: 1, stdout: '{"error":{"kind":"other","message":"ingester is busy"}}', stderr: "" });
    await settle();
    has(view, "Could not start busy: ingester is busy");
    for (const [id, disabled] of [["github", false], ["busy\u202e", true], ["clickup", true], ["off", true], ["bad", false]]) {
      const button = find(draw(view), `run-${id}`);
      assert.equal(button.calls.find(([n]) => n === "disabled")[1], disabled, id);
    }
    const q = status({ name: "clickup", enabled: true, state: "queued" }, false, now);
    assert.equal(q.state, "Queued");
    assert.equal(q.tone, "accent");
    assert.equal(q.disabled, true);
  },

  async "Ingesters tab open actions call mobius ingester open --json and handle errors"() {
    const b = board(), s = settings();
    const openCalls = [];
    let openResult = args => {
      const target = args[3];
      const path = target ? `/home/u/.mobius/ingester/${target}` : "/home/u/.mobius/ingester";
      return { code: 0, stdout: JSON.stringify({ ok: true, path }) + "\n", stderr: "" };
    };
    app.exec = async args => {
      if (args[0] === "ingester" && args[1] === "open") {
        openCalls.push(args);
        return openResult(args);
      }
      return { code: 0, stdout: JSON.stringify({ board: b, settings: s }), stderr: "" };
    };
    const view = start({ exec: app.exec });
    await settle();
    call(view, "tab-ingesters", "on_click");

    call(view, "open-ingester-dir", "on_click");
    await settle();
    assert.deepEqual(openCalls.at(-1), ["ingester", "open", "--json"]);
    has(view, "Opened /home/u/.mobius/ingester.");

    call(view, "open-ingester-agents", "on_click");
    await settle();
    assert.deepEqual(openCalls.at(-1), ["ingester", "open", "--json", "AGENTS.md"]);
    has(view, "Opened /home/u/.mobius/ingester/AGENTS.md.");

    call(view, "open-ingester-clickup", "on_click");
    await settle();
    assert.deepEqual(openCalls.at(-1), ["ingester", "open", "--json", "clickup.md"]);
    has(view, "Opened /home/u/.mobius/ingester/clickup.md.");

    // Invalid target error returned as JSON is shown verbatim.
    openResult = () => ({ code: 1, stdout: '{"error":{"kind":"invalid","message":"unknown ingester or file \\"clickup.md\\""}}\n', stderr: "" });
    call(view, "open-ingester-clickup", "on_click");
    await settle();
    has(view, 'Could not open clickup.md: unknown ingester or file "clickup.md"');

    // Missing opener / runtime error is shown verbatim.
    openResult = () => ({ code: 1, stdout: '{"error":{"kind":"other","message":"could not find xdg-open on PATH"}}\n', stderr: "" });
    call(view, "open-ingester-dir", "on_click");
    await settle();
    has(view, "Could not open skills folder: could not find xdg-open on PATH");

    // Exec spawn failure explains missing mobius binary.
    openResult = () => { throw new Error("ENOENT"); };
    call(view, "open-ingester-agents", "on_click");
    await settle();
    has(view, "Could not open AGENTS.md: Could not run /opt/mobius");
  },

  async "disabled notice points to AGENTS.md"() {
    const n = notice({ board: { columns: [], ingesters: [{ name: "github", enabled: false }] }, settings: settings() }, "/opt/mobius");
    assert.ok(n.text.includes("/home/u/.mobius/ingester/AGENTS.md"), n.text);
    assert.ok(!n.text.includes("ingester.toml"), n.text);
    const fallback = notice({ board: { columns: [], ingesters: [] }, settings: null }, "/opt/mobius");
    assert.ok(fallback.text.includes("~/.mobius/ingester/AGENTS.md"), fallback.text);
  },

  async "filters cards by Loops vs project, toggles sidebar tree, and works in narrow mode"() {
    const view = start();
    await settle();
    // Wide mode (default width 1000 >= 760): sidebar with collapsible tree.
    assert.ok(find(draw(view), "loops-tree-toggle"), "wide sidebar tree toggle shown");
    assert.equal(boardCards(board(), "").length, 43);
    assert.equal(boardCards(board(), "proj_1").length, 1);

    // Collapsing tree hides project rows; expanding restores them.
    call(view, "loops-tree-toggle", "on_click");
    assert.equal(find(draw(view), "board-project-proj_1"), null, "collapsed tree hides projects");
    call(view, "loops-tree-toggle", "on_click");
    assert.ok(find(draw(view), "board-project-proj_1"), "expanded tree shows projects");

    // Select Checkout project board.
    call(view, "board-project-proj_1", "on_click");
    has(view, "Checkout", "Payments and cart reliability", "Checkout fails on 3DS", "INHERIT", "INGEST ONLY", "FREEZE", "Repopulate", "Edit", "Delete");
    lacks(view, "Cards vanish", "Mobile splash flicker", "Legacy export stalls");

    // Switch back to Loops board.
    call(view, "board-loops", "on_click");
    has(view, "Cards vanish");
    lacks(view, "Checkout fails on 3DS", "Payments and cart reliability");

    // Narrow mode (< 760) uses compact switcher bar without sidebar toggle.
    resize(view, 400);
    assert.equal(find(draw(view), "loops-tree-toggle"), null, "no sidebar tree in narrow mode");
    assert.ok(find(draw(view), "board-loops"));
    assert.ok(find(draw(view), "board-project-proj_1"));
    assert.ok(find(draw(view), "project-create-btn"));
    call(view, "board-project-proj_2", "on_click");
    has(view, "Mobile", "Mobile splash flicker");
    lacks(view, "Cards vanish");
  },

  async "creates, edits, switches mode, repopulates, and deletes projects with exact CLI args"() {
    const b = board(), s = settings();
    const calls = [];
    app.exec = async args => {
      calls.push(args);
      if (args.includes("--create-project")) {
        const created = { id: "proj_new", name: "Platform", description: "Infra tasks", mode: "ingest_only", card_count: 0 };
        b.projects.push(created);
        return { code: 0, stdout: JSON.stringify({ ok: true, project: created }), stderr: "" };
      }
      if (args.includes("--update-project")) {
        const id = args[args.indexOf("--update-project") + 1];
        const p = b.projects.find(x => x.id === id);
        if (p) {
          if (args.includes("--name")) p.name = args[args.indexOf("--name") + 1];
          if (args.includes("--description")) p.description = args[args.indexOf("--description") + 1];
          if (args.includes("--mode")) p.mode = args[args.indexOf("--mode") + 1];
        }
        return { code: 0, stdout: JSON.stringify({ ok: true, project: p }), stderr: "" };
      }
      if (args.includes("--delete-project")) {
        const id = args[args.indexOf("--delete-project") + 1];
        b.projects = b.projects.filter(x => x.id !== id);
        return { code: 0, stdout: '{"ok":true}', stderr: "" };
      }
      if (args.includes("--repopulate")) {
        return { code: 0, stdout: '{"ok":true}', stderr: "" };
      }
      return { code: 0, stdout: JSON.stringify({ board: b, settings: s }), stderr: "" };
    };
    const view = start({ exec: app.exec });
    await settle();

    // Create project via inline form.
    call(view, "project-create-btn", "on_click");
    const nameInput = findInput(view, "project.name");
    const descInput = findInput(view, "project.description");
    assert.equal(isDisabled(view, "project-form-save"), true, "cannot save blank project name");
    nameInput.type("Platform");
    descInput.type("Infra tasks");
    call(view, "form-mode-ingest_only", "on_click");
    assert.equal(isDisabled(view, "project-form-save"), false);
    call(view, "project-form-save", "on_click");
    await settle();

    assert.deepEqual(
      calls.find(a => a.includes("--create-project")),
      ["board", "--json", "--create-project", "--name", "Platform", "--description", "Infra tasks", "--mode", "ingest_only"],
    );
    assert.equal(nameInput.released, true, "form inputs released after create");
    assert.equal(descInput.released, true);
    assert.equal(view.selectedProjectId, "proj_new", "switches to newly created project");

    // Edit project.
    call(view, "project-edit", "on_click");
    const editName = findInput(view, "project.name");
    const editDesc = findInput(view, "project.description");
    assert.equal(editName.value(), "Platform");
    assert.equal(editDesc.value(), "Infra tasks");
    editName.type("Platform Core");
    call(view, "form-mode-inherit", "on_click");
    call(view, "project-form-save", "on_click");
    await settle();
    assert.deepEqual(
      calls.find(a => a.includes("--update-project") && a.includes("--name")),
      ["board", "--json", "--update-project", "proj_new", "--name", "Platform Core", "--description", "Infra tasks", "--mode", "inherit"],
    );
    assert.equal(editName.released, true);

    // Quick mode switch on project header.
    call(view, "project-mode-ingest_only", "on_click");
    await settle();
    assert.deepEqual(
      calls.filter(a => a.includes("--update-project")).at(-1),
      ["board", "--json", "--update-project", "proj_new", "--mode", "ingest_only"],
    );

    // Repopulate enabled when active, disabled when frozen or running/queued.
    assert.equal(isDisabled(view, "project-repopulate"), false);
    call(view, "project-repopulate", "on_click");
    await settle();
    assert.deepEqual(
      calls.find(a => a.includes("--repopulate")),
      ["board", "--json", "--repopulate", "--project", "proj_new"],
    );

    b.repopulate = { running: true, queued: false, last_moved: 0, last_error: "" };
    await poll();
    assert.equal(isDisabled(view, "project-repopulate"), true, "disabled while repopulate running");
    b.repopulate = { running: false, queued: true, last_moved: 0, last_error: "" };
    await poll();
    assert.equal(isDisabled(view, "project-repopulate"), true, "disabled while repopulate queued");
    b.repopulate = { running: false, queued: false, last_moved: 3, last_error: "" };
    await poll();
    assert.equal(isDisabled(view, "project-repopulate"), false);

    // Frozen project disables Repopulate.
    call(view, "board-project-proj_3", "on_click");
    assert.equal(isDisabled(view, "project-repopulate"), true, "disabled on FREEZE project");

    // Delete project with two-click confirm falls back to Loops.
    call(view, "board-project-proj_new", "on_click");
    call(view, "project-delete", "on_click");
    assert.ok(find(draw(view), "project-delete-confirm"));
    call(view, "project-delete-confirm", "on_click");
    await settle();
    assert.deepEqual(
      calls.find(a => a.includes("--delete-project")),
      ["board", "--json", "--delete-project", "proj_new"],
    );
    assert.equal(view.selectedProjectId, "", "falls back to Loops after delete");
  },

  async "stale in-flight poll does not reset newly created project and queues a fresh load"() {
    const b = board(), s = settings();
    let finishStalePoll = null;
    let boardReads = 0;
    app.exec = args => {
      if (args.includes("--create-project")) {
        const created = { id: "proj_race", name: "Race Safe", description: "Created during poll", mode: "inherit", card_count: 0 };
        b.projects.push(created);
        return Promise.resolve({ code: 0, stdout: JSON.stringify({ ok: true, project: created }), stderr: "" });
      }
      boardReads++;
      if (boardReads === 2) {
        // Snapshot pre-mutation board with a minor change so raw differs from initial load.
        const staleBoard = structuredClone(b);
        staleBoard.columns[0].cards[0].title = "Stale title";
        const stalePayload = JSON.stringify({ board: staleBoard, settings: s });
        return new Promise(resolve => {
          finishStalePoll = () => resolve({ code: 0, stdout: stalePayload, stderr: "" });
        });
      }
      return Promise.resolve({ code: 0, stdout: JSON.stringify({ board: b, settings: s }), stderr: "" });
    };

    const view = start({ exec: app.exec });
    await settle();
    assert.equal(boardReads, 1);

    // Start a periodic background poll that stays in flight.
    for (const t of app.timers) if (t.every) t.run(cx);
    assert.equal(boardReads, 2);
    assert.ok(finishStalePoll, "background poll is in flight");

    // While the poll is in flight, create a new project.
    call(view, "project-create-btn", "on_click");
    findInput(view, "project.name").type("Race Safe");
    findInput(view, "project.description").type("Created during poll");
    call(view, "project-form-save", "on_click");
    await settle();
    assert.equal(view.selectedProjectId, "proj_race", "selected newly created project");
    assert.equal(boardReads, 2, "does not overlap while stale poll is still in flight");

    // Now the stale pre-mutation poll resolves (without proj_race).
    // It must be discarded, must NOT reset selectedProjectId, and must trigger a follow-up load.
    finishStalePoll();
    await settle();
    assert.equal(boardReads, 3, "queued follow-up load ran after stale poll finished");
    assert.equal(view.selectedProjectId, "proj_race", "stale poll did not kick back to Loops");
    has(view, "Race Safe", "Created during poll");
    lacks(view, "Cards vanish", "Stale title");
  },

  async "assigns card board in details and respects FREEZE locks"() {
    const b = board(), s = settings();
    const calls = [];
    app.exec = async args => {
      calls.push(args);
      if (args.includes("--assign-card")) {
        const cardId = args[args.indexOf("--assign-card") + 1];
        const projId = args[args.indexOf("--project") + 1];
        const card = b.columns[0].cards.find(c => c.id === cardId);
        if (card) { card.project_id = projId; card.project_manual = true; }
        return { code: 0, stdout: '{"ok":true}', stderr: "" };
      }
      return { code: 0, stdout: JSON.stringify({ board: b, settings: s }), stderr: "" };
    };
    const view = start({ exec: app.exec });
    await settle();

    // Open uncategorized card "a" and assign to Checkout (proj_1).
    call(view, "card-a", "on_click");
    has(view, "Board", "Loops", "Checkout", "Mobile", "Legacy (FREEZE)");
    assert.equal(isDisabled(view, "assign-board-loops"), true, "already on Loops");
    assert.equal(isDisabled(view, "assign-board-proj_1"), false);
    assert.equal(isDisabled(view, "assign-board-proj_3"), true, "frozen target disabled");

    call(view, "assign-board-proj_1", "on_click");
    await settle();
    assert.deepEqual(
      calls.find(a => a.includes("--assign-card")),
      ["board", "--json", "--assign-card", "a", "--project", "proj_1"],
    );

    // Reassign back to Loops (empty string project id).
    call(view, "assign-board-loops", "on_click");
    await settle();
    assert.deepEqual(
      calls.filter(a => a.includes("--assign-card")).at(-1),
      ["board", "--json", "--assign-card", "a", "--project", ""],
    );

    // Card on frozen project proj_3 cannot be moved.
    call(view, "board-project-proj_3", "on_click");
    call(view, "card-p3", "on_click");
    has(view, "frozen");
    assert.equal(isDisabled(view, "assign-board-loops"), true, "cannot move card out of frozen project");
    assert.equal(isDisabled(view, "assign-board-proj_1"), true, "cannot move card out of frozen project");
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

    app.runs = [];
    app.panes = [mobiusPane];
    call(view, "close", "on_click");
    assert.deepEqual(app.runs, [["tab.close", { id: "t" }]]);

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

  async "a narrow board is one list by grade with uppercase lane counts"() {
    const view = start();
    resize(view, 639);
    has(view, "Loading board…");
    lacks(view, "OUTER");
    await settle();
    const got = texts(draw(view));
    const from = got.indexOf("P0"), order = ["P0", "11", "Cards vanish", "acme/app#12", "8 min ago", "P1", "P2", "P3", "UNGRADED", "1", "Untitled"];
    let i = from;
    for (const want of order) { i = got.indexOf(want, i); assert.ok(i >= 0, `${want} out of order in:\n${got.join("\n")}`); }
    has(view, "OUTER 43 · TODO 0 · IN PROGRESS 0 · IN REVIEW 0 · READY 0 · DONE 0", "Inner loop not built yet");
    lacks(view, "Next: in 4 min", "ok · 3 found · $0.01");
    assert.equal(find(draw(view), "board"), null, "no lanes");
    call(view, "card-a", "on_click");
    has(view, "Card details", "Data loss", "← Back");
    lacks(view, "OUTER 43");
    call(view, "details-back", "on_click");
    has(view, "OUTER 43");
    call(view, "card-a", "on_click");
    call(view, "mobius", "on_key_down", { key: "escape" });
    has(view, "OUTER 43");
    app.exec = answer({ error: { kind: "unreachable", message: "x" } }, 1);
    await poll();
    has(view, "it may be out of date", "Cards vanish");
    app.exec = answer({ board: { ...board(), columns: [] }, settings: settings() });
    await poll();
    has(view, "Nothing found yet.", "OUTER 0 · TODO 0");
    resize(view, 640);
    assert.ok(find(draw(view), "board"), "lanes");
    lacks(view, "OUTER 0");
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

  async "Settings shows General, editable Ingester, and Grading (without source skill cards)"() {
    const view = start();
    await settle();
    call(view, "tab-settings", "on_click");
    has(
      view,
      "General",
      "/home/u/.mobius",
      "Auto-send to inner loop",
      "Grading model",
      "HTTP address",
      "127.0.0.1:7745",
      "Database",
      "/home/u/.mobius/outer.db",
      "API token",
      "Ingester",
      "Harness",
      "claude",
      "codex",
      "agy",
      "Model",
      "Schedule",
      "Grading instructions · Default",
    );
    lacks(view, "General · Read only", "Repositories", "Run time limit", "Max runs per hour", "github.md", "clickup.md", "MCP servers", "Allowed tools");
    assert.equal(findInput(view, "outer.grading_model").value(), "sonnet");
    assert.equal(findInput(view, "ingester.model").value(), "sonnet");
    assert.equal(findInput(view, "ingester.schedule").value(), "15m0s");
    assert.ok(find(draw(view), "choice-ingester.harness-claude"));
    assert.ok(find(draw(view), "choice-ingester.harness-codex"));
    assert.ok(find(draw(view), "choice-ingester.harness-agy"));
    assert.equal(find(draw(view), "save-general"), null, "save bar hidden without drafts");
    assert.equal(find(draw(view), "save-ingester"), null, "save bar hidden without drafts");
    assert.equal(find(draw(view), "switch-ingester.github.enabled"), null, "no per-source enable switch");
    assert.equal(find(draw(view), "save-source:github"), null, "no per-source save bar");
  },

  async "edits General and Ingester settings (including harness choice), keeps drafts over polls, sends only changed keys"() {
    const b = board();
    const s = settings();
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
    const gradingInput = findInput(view, "outer.grading_model");
    const ingesterModelInput = findInput(view, "ingester.model");
    gradingInput.focus();
    gradingInput.type("opus");
    has(view, "Save", "Cancel");

    // Pick codex harness via segmented control.
    call(view, "choice-ingester.harness-codex", "on_click");
    assert.ok(find(draw(view), "save-ingester"), "Save bar appears for harness change");

    // Change daemon values while drafts exist; drafts and InputStates must survive.
    s.general.grading_model = "haiku";
    s.ingester.model = "gpt-5.4";
    await poll();
    assert.equal(app.inputStates.length, countBefore, "no InputState recreated on poll");
    assert.equal(findInput(view, "outer.grading_model"), gradingInput, "same InputState instance");
    assert.equal(gradingInput.value(), "opus", "draft kept over poll");
    assert.equal(ingesterModelInput.value(), "gpt-5.4", "un-drafted field updated");
    assert.ok(find(draw(view), "save-ingester"), "harness draft kept over poll");

    // Save Ingester sends only ingester.harness=codex.
    call(view, "save-ingester", "on_click");
    await settle();
    const ingesterCall = calls.find(a => a[0] === "settings");
    assert.deepEqual(ingesterCall, ["settings", "set", "--json", "ingester.harness=codex"]);

    // Save General sends only outer.grading_model=opus.
    call(view, "save-general", "on_click");
    await settle();
    const generalCall = calls.filter(a => a[0] === "settings").at(-1);
    assert.deepEqual(generalCall, ["settings", "set", "--json", "outer.grading_model=opus"]);
  },

  async "clicking back to original harness clears draft, and agy can be saved"() {
    const b = board(), s = settings();
    const saves = [];
    app.exec = async args => {
      if (args[0] === "settings") { saves.push(args); return { code: 0, stdout: '{"ok":true}', stderr: "" }; }
      return { code: 0, stdout: JSON.stringify({ board: b, settings: s }), stderr: "" };
    };
    const view = start({ exec: app.exec });
    await settle();
    call(view, "tab-settings", "on_click");
    call(view, "choice-ingester.harness-agy", "on_click");
    assert.ok(find(draw(view), "save-ingester"));
    call(view, "choice-ingester.harness-claude", "on_click");
    assert.equal(find(draw(view), "save-ingester"), null, "reverting choice clears draft");

    call(view, "choice-ingester.harness-agy", "on_click");
    findInput(view, "ingester.model").type("gemini-2.5-pro");
    findInput(view, "ingester.schedule").type("30m");
    call(view, "save-ingester", "on_click");
    await settle();
    assert.deepEqual(saves.at(-1), [
      "settings", "set", "--json",
      "ingester.harness=agy",
      "ingester.model=gemini-2.5-pro",
      "ingester.schedule=30m",
    ]);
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

    app.exec = async args => args[0] === "settings" ? { code: 0, stdout: "not-json", stderr: "" } : { code: 0, stdout: JSON.stringify({ board: b, settings: s }), stderr: "" };
    call(view, "save-general", "on_click");
    await settle();
    has(view, "unexpected answer");
    assert.equal(modelInput.value(), "-bad");

    app.exec = async args => { if (args[0] === "settings") throw new Error("ENOENT"); return { code: 0, stdout: JSON.stringify({ board: b, settings: s }), stderr: "" }; };
    call(view, "save-general", "on_click");
    await settle();
    has(view, "Could not run /opt/mobius", "ENOENT");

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
    findInput(view, "ingester.schedule").type("5m");
    call(view, "save-ingester", "on_click");
    await settle();
    assert.equal(reads, readsBefore + 1, "refreshes immediately after save");
    assert.equal(findInput(view, "ingester.schedule").value(), "5m", "keeps saved value while daemon lags");
    lacks(view, STALE_MESSAGE);

    now += 10000;
    app.timers.filter(t => t.ms === 10000).forEach(t => t.run(cx));
    has(view, STALE_MESSAGE);

    // Daemon reports Go-formatted equivalent "5m0s": pending clears and warning disappears.
    s.ingester.schedule = "5m0s";
    await poll();
    lacks(view, STALE_MESSAGE);
    assert.equal(findInput(view, "ingester.schedule").value(), "5m0s");
  },

  async "Escape in a field leaves the field without closing details or overlay"() {
    const view = start({ props: { overlay: "o1" } });
    await settle();
    call(view, "tab-settings", "on_click");
    view.select("a", cx);
    has(view, "Card details");
    const input = findInput(view, "outer.grading_model");
    input.focus();
    call(view, "mobius", "on_key_down", { key: "escape" });
    assert.equal(input.blurCalls, 1);
    has(view, "Card details");
    assert.deepEqual(app.closed, []);
    call(view, "mobius", "on_key_down", { key: "escape" });
    lacks(view, "Card details");
    assert.deepEqual(app.closed, []);
    call(view, "mobius", "on_key_down", { key: "escape" });
    assert.deepEqual(app.closed, ["o1"]);
  },

  async "releases text states when leaving settings or closing project form"() {
    const b = board(), s = settings();
    app.exec = async () => ({ code: 0, stdout: JSON.stringify({ board: b, settings: s }) });
    const view = start({ exec: app.exec });
    await settle();
    call(view, "tab-settings", "on_click");
    const scheduleInput = findInput(view, "ingester.schedule");
    const modelInput = findInput(view, "outer.grading_model");
    call(view, "tab-loops", "on_click");
    assert.equal(scheduleInput.released, true);
    assert.equal(modelInput.released, true);

    call(view, "project-create-btn", "on_click");
    const projName = findInput(view, "project.name");
    const projDesc = findInput(view, "project.description");
    call(view, "project-form-cancel", "on_click");
    assert.equal(projName.released, true);
    assert.equal(projDesc.released, true);
  },

  async "model helpers: durations, save parsing, closeAction, removed dead helpers"() {
    assert.equal(parseDurationMs("5m"), 300000);
    assert.equal(parseDurationMs("5m0s"), 300000);
    assert.equal(parseDurationMs("1h30m"), 5400000);
    assert.equal(parseDurationMs("500ms"), 500);
    assert.equal(parseDurationMs("bad"), null);
    assert.deepEqual(parseSave('{"ok":true}'), { ok: true });
    assert.throws(() => parseSave('{"board":{}}'), e => e.kind === "output");
    assert.throws(() => parseSave("nope"), e => e.kind === "output");
    assert.throws(() => parseSave('{"error":{"kind":"invalid","message":"bad"}}'), e => e.kind === "invalid" && e.message === "bad");
    assert.deepEqual(closeAction({ pane: "m", tab: "t" }, [{ pane: "m", mod: "mobius", terminal: null, tab: "t" }, { pane: "p", terminal: "t1", tab: "t" }]), { command: "pane.close", args: { pane: "m" } });
    assert.deepEqual(closeAction({ pane: "m", tab: "t" }, [{ pane: "m", mod: "mobius", terminal: null, tab: "t" }]), { command: "tab.close", args: { id: "t" } });
    assert.equal(closeAction({ pane: "p", tab: "t" }, [{ pane: "p", terminal: "t1", tab: "t" }]), null);
    for (const dead of ["hasReposSetting", "validateRepoLoose", "isEnablingSource", "QUOTA_NOTE"]) {
      assert.equal(dead in model, false, `${dead} must be removed from model.js`);
    }
  },

  async "input handlers use current section and field after polls"() {
    const b = board(), s = settings();
    const saves = [];
    app.exec = async args => {
      if (args[0] === "settings") { saves.push(args); return { code: 0, stdout: '{"ok":true}', stderr: "" }; }
      return { code: 0, stdout: JSON.stringify({ board: b, settings: s }), stderr: "" };
    };
    const view = start({ exec: app.exec });
    await settle();
    call(view, "tab-settings", "on_click");

    const scheduleInput = findInput(view, "ingester.schedule");
    s.ingester.schedule = "20m0s";
    await poll();
    assert.equal(scheduleInput.value(), "20m0s");
    scheduleInput.type("15m");
    assert.ok(find(draw(view), "save-ingester"), "Save bar must appear when typing previous baseline");
    scheduleInput.submit();
    await settle();
    assert.deepEqual(saves.at(-1), ["settings", "set", "--json", "ingester.schedule=15m"]);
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
    const scheduleInput = findInput(view, "ingester.schedule");
    const modelInput = findInput(view, "ingester.model");

    scheduleInput.type("2m");
    modelInput.type("opus");
    call(view, "save-ingester", "on_click");
    assert.equal(isDisabled(view, "save-ingester"), true);
    assert.equal(isDisabled(view, "choice-ingester.harness-codex"), true);

    // Edit same field and another field while save is in flight.
    scheduleInput.type("3m");
    call(view, "choice-ingester.harness-codex", "on_click");
    finishSave({ code: 0, stdout: '{"ok":true}', stderr: "" });
    await settle();

    assert.equal(scheduleInput.value(), "3m", "in-flight edit to saved field kept");
    assert.equal(modelInput.value(), "opus", "saved value kept as pending");
    assert.equal(isDisabled(view, "save-ingester"), false, "Save bar stays visible and enabled");
    assert.equal(view.drafts.ingester?.["ingester.model"], undefined, "saved field dropped from draft");

    // Saving again sends only the remaining edits.
    call(view, "save-ingester", "on_click");
    finishSave({ code: 0, stdout: '{"ok":true}', stderr: "" });
    await settle();
    assert.deepEqual(saves.at(-1), ["settings", "set", "--json", "ingester.harness=codex", "ingester.schedule=3m"]);
    assert.equal(find(draw(view), "save-ingester"), null, "Save bar hides once all drafts match saved");
  },

  async "settingsSections and ingesterSourceSections split Settings and Ingesters cleanly"() {
    assert.equal("settingsPage" in model, false, "settingsPage must be removed from model.js");
    const sections = settingsSections(settings(), board());
    assert.deepEqual(sections.map(s => s.id), ["general", "ingester", "grading"]);
    assert.equal(sections[0].title, "General");
    assert.ok(sections[0].intro.includes("/home/u/.mobius"));
    assert.deepEqual(sections[0].readOnlyRows, [
      ["HTTP address", "127.0.0.1:7745"],
      ["Database", "/home/u/.mobius/outer.db"],
      ["API token", "Set"],
    ]);
    assert.equal(sections[1].title, "Ingester");
    assert.deepEqual(sections[1].editable.map(f => [f.key, f.kind]), [
      ["ingester.harness", "choice"],
      ["ingester.model", "text"],
      ["ingester.schedule", "text"],
    ]);
    assert.deepEqual(sections[1].editable[0].choices, ["claude", "codex", "agy"]);
    assert.equal(sections[2].title, "Grading instructions · Default");
    assert.ok(sections[2].text.startsWith("Grade it."));

    const sources = ingesterSourceSections(settings());
    assert.deepEqual(sources.map(s => s.id), ["skills-meta", "source:github", "source:clickup"]);
    assert.equal(sources[0].dir, "/home/u/.mobius/ingester");
    assert.equal(sources[0].openDirAction, true);
    assert.equal(sources[0].agentsFile, "AGENTS.md");
    assert.deepEqual(sources[0].readOnlyRows, [
      ["Skills folder", "/home/u/.mobius/ingester"],
      ["Entry file", "/home/u/.mobius/ingester/AGENTS.md · Your override"],
    ]);
    assert.equal(sources[1].name, "github");
    assert.equal(sources[1].file, "github.md");
    assert.equal(sources[1].fullPath, "/home/u/.mobius/ingester/github.md");
    assert.equal(sources[1].enabled, true);
    assert.equal(sources[1].error, "bad");
    assert.equal("text" in sources[1], false);
    assert.equal("textTitle" in sources[1], false);
    assert.deepEqual(sources[1].readOnlyRows, [
      ["File", "/home/u/.mobius/ingester/github.md"],
      ["Allowed commands", "gh issue list\ngh issue view"],
    ]);
    assert.equal(sources[2].name, "clickup");
    assert.equal(sources[2].file, "clickup.md");
    assert.equal(sources[2].fullPath, "/home/u/.mobius/ingester/clickup.md");
    assert.equal(sources[2].enabled, false);
    assert.equal("text" in sources[2], false);
    assert.equal("textTitle" in sources[2], false);
    assert.deepEqual(sources[2].readOnlyRows, [
      ["File", "/home/u/.mobius/ingester/clickup.md"],
      ["MCP servers", "clickup"],
      ["Allowed tools", "mcp__clickup__list_tasks"],
    ]);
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
