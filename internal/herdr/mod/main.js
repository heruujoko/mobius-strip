// The outer loop board of mobius. Installed by "mobius herdr install", which
// replaces every file here; edit a copy (mod.clone) instead.
import { View, div } from "gpui-kit";
import { v_flex, h_flex, Button, Switch, InputState, Input, Scrollbar, ScrollHandle } from "gpui-base";
import { checking, closeOverlay, exec, focused, nextCommand, panes, props, run, settings, theme, window } from "herdr";
import { MOBIUS } from "./config.js";
import {
  CLOSE_UNKNOWN_PANE, INNER, OUTER, Problem, QUOTA_NOTE, STALE_MESSAGE, STALE_MS,
  changedFields, closeAction, effectiveValue, explain, explainSave, grade, gradeGroups,
  isEnablingSource, isWebAddress, notice, outerCards, parse, parseSave, reconcilePending,
  relative, setDraftValue, settingsSections, status, updated, validateRepoLoose, valuesEqual,
} from "./model.js";

const POLL = 4000;
const GAP = 8, PAD = 12, DETAILS = 340;
const COMPACT = 640; // narrower than this, one list takes the place of the lanes
const BESIDE = 400; // the first width beside a terminal

// Runs mobius, which knows the daemon's address and token and cleans all text.
async function mobius(...args) {
  let result;
  try {
    result = await exec(MOBIUS, ["board", "--json", ...args]);
  } catch (error) {
    throw new Problem("missing", String(error?.message ?? error).slice(0, 200));
  }
  return { ...parse(result.stdout), raw: result.stdout };
}

async function saveSettings(assignments) {
  let result;
  try {
    result = await exec(MOBIUS, ["settings", "set", "--json", ...assignments]);
  } catch (error) {
    throw new Problem("missing", String(error?.message ?? error).slice(0, 200));
  }
  return parseSave(result.stdout);
}

const asProblem = error => error instanceof Problem ? error : new Problem("other", String(error));

// Theme colors are #rrggbb or #rrggbbaa.
const tint = (color, alpha) => color.slice(0, 7) + alpha;

const dot = color => div().flex_none().size(7).rounded(4).bg(color);

// The scroll area and its bar are siblings: a bar inside would scroll away.
const scrolling = (id, content) => div().flex_1().min_h(0).relative()
  .child(div().id(id).absolute().inset_0().overflow_y_scroll().child(content))
  .child(Scrollbar.vertical(id).absolute().inset_0());

export default class Mobius extends View {
  init(_props, cx) {
    this.handle = cx.focus_handle();
    this.size = { width: 1000, height: 700 }; // until the first layout
    this.page = "loops";
    this.data = {}; // the last good answer: { board, settings, raw }
    this.problem = null;
    this.message = null; // about the last "Run now" or close warning
    this.starting = new Set();
    this.selected = null;
    this.last = null; // the card opened last, to find it again in the list
    this.scroll = ScrollHandle.new(); // keeps the place in the list behind the details
    this.drafts = {}; // sectionId -> { key: draftValue }
    this.pending = {}; // sectionId -> { values: { key: savedValue }, savedAt, stale }
    this.sectionState = {}; // sectionId -> { saving, error }
    this.repoAdd = {}; // sectionId -> text in the add-repository field
    this.repoAddError = {}; // sectionId -> inline validation message
    this.inputs = {}; // inputKey -> InputState
    this.inputValues = {}; // inputKey -> last synced string value
    this.focusedInput = null; // { id, state }
    if (props()?.overlay) this.handle.focus();
    if (checking()) return;
    this.unplaced = Boolean(props()?.beside);
    cx.spawn(async () => {
      for (;;) if (await nextCommand() === "focus") this.handle.focus();
    });
    cx.timer.every(POLL, cx => this.tick(cx));
    this.load(cx);
  }

  close() {
    this.releaseAllInputs();
  }

  // A split starts half and half, and may have the keyboard. The first time a
  // pane appears, make it narrow and return the keyboard to the terminal.
  place(width) {
    this.unplaced = false;
    try {
      const all = panes(), seen = JSON.parse(localStorage.getItem("seen") ?? "[]");
      const boards = all.filter(p => p.mod === "mobius").map(p => p.pane);
      // First, so that no failure can move a pane that the user has sized.
      localStorage.setItem("seen", JSON.stringify([...new Set([...seen, ...boards])].slice(-200)));
      // A mod is not told its own pane: it is the only new board in this tab.
      const tab = all.filter(p => p.tab === focused()?.tab);
      const fresh = tab.filter(p => boards.includes(p.pane) && !seen.includes(p.pane));
      if (fresh.length !== 1 || fresh[0].zoomed || tab.length < 2) return;
      const [{ pane, focused: here }] = fresh, px = Math.round(width - BESIDE);
      // With more panes the border that moves could be another terminal's.
      if (px > 0 && tab.length === 2 && tab.some(p => p.terminal)) run("pane.resize", { direction: "right", pane, px });
      if (here) run("pane.go", { direction: "left" });
    } catch (error) {
      console.log(`mobius: could not place the board: ${error}`);
    }
  }

  tick(cx) {
    if (window()?.visible === false) {
      this.hidden = true; // render() loads again once the window is back
      return;
    }
    this.hidden = false;
    const rec = reconcilePending(this.pending, this.data.settings, this.data.board, Date.now(), STALE_MS);
    if (rec.changed) {
      this.pending = rec.pending;
      cx.notify();
    } else if (this.times() !== this.shownTimes) {
      cx.notify();
    }
    this.load(cx);
  }

  // Every relative time on the screen, to redraw only when one changes.
  times() {
    const now = Date.now();
    const { board } = this.data;
    return [
      ...(board?.ingesters ?? []).flatMap(i => [relative(i.next_run, now), relative(i.last_run?.finished_at, now)]),
      ...outerCards(board).map(card => updated(card, now)),
    ].join("|");
  }

  load(cx) {
    if (this.loading) return;
    this.loading = true;
    cx.spawn(async cx => {
      const before = this.problem && explain(this.problem, MOBIUS);
      let data = this.data;
      try {
        data = await mobius();
        this.problem = null;
      } catch (error) {
        this.problem = asProblem(error);
      } finally {
        this.loading = false;
      }
      const after = this.problem && explain(this.problem, MOBIUS);
      const rec = reconcilePending(this.pending, data.settings, data.board, Date.now(), STALE_MS);
      this.pending = rec.pending;
      if (data.raw === this.data.raw && after === before && !rec.changed) return;
      this.data = data;
      if (!this.card()) this.selected = null;
      this.syncInputs();
      cx.notify();
    });
  }

  run(ingester, cx) {
    const { name, run_name: id } = ingester;
    if (this.starting.has(id)) return;
    this.starting.add(id);
    this.message = null;
    cx.notify();
    cx.spawn(async cx => {
      let message, duration;
      try {
        await mobius("--run", id);
        message = { text: `Run requested for ${name}.`, bad: false };
        duration = 5000;
      } catch (error) {
        const problem = asProblem(error);
        const reason = problem.kind === "other" ? problem.message : explain(problem, MOBIUS);
        message = { text: `Could not start ${name}: ${reason}`, bad: true };
        duration = 15000;
      } finally {
        this.starting.delete(id);
      }
      this.showMessage(message, duration, cx);
      this.load(cx);
    });
  }

  showMessage(message, duration, cx) {
    this.message = message;
    cx.notify();
    cx.timer.after(duration, cx => {
      if (this.message !== message) return; // a newer one has its own time
      this.message = null;
      cx.notify();
    });
  }

  currentField(sectionId, fieldKey) {
    if (!this.data.settings) return null;
    const section = settingsSections(this.data.settings, this.data.board).find(s => s.id === sectionId);
    if (!section) return null;
    if (fieldKey === undefined) return { section, field: null };
    const field = section.editable.find(f => f.key === fieldKey);
    return field ? { section, field } : null;
  }

  pendingRepoText(section) {
    if (!section.editable.some(f => f.kind === "repos")) return "";
    return String(this.repoAdd[section.id] ?? "");
  }

  // Creates, updates (only without a draft or focus) and releases text states.
  // Called from event handlers and async loads, never from render().
  syncInputs() {
    if (this.page !== "settings" || !this.data.settings) {
      this.releaseAllInputs();
      return;
    }
    const sections = settingsSections(this.data.settings, this.data.board);
    const active = new Set();
    for (const section of sections) {
      const sectionId = section.id;
      for (const field of section.editable) {
        const fieldKey = field.key;
        if (field.kind === "text" || field.kind === "number") {
          const id = fieldKey;
          active.add(id);
          const value = String(effectiveValue(sectionId, field, this.drafts, this.pending) ?? "");
          const existing = this.inputs[id];
          if (!existing) {
            const state = InputState.new({ value, placeholder: field.placeholder });
            state.on("change", (_e, cx) => {
              const cur = this.currentField(sectionId, fieldKey);
              if (!cur) return;
              this.setField(cur.section, cur.field, state.value(), cx);
            });
            state.on("submit", (_e, cx) => {
              const cur = this.currentField(sectionId, fieldKey);
              if (!cur) return;
              if (changedFields(cur.section, this.drafts, this.pending).length > 0 || this.pendingRepoText(cur.section).trim() !== "") {
                this.saveSection(cur.section, cx);
              }
            });
            state.on("focus", (_e, cx) => {
              if (!this.currentField(sectionId, fieldKey)) return;
              this.focusedInput = { id, state };
              cx.notify();
            });
            state.on("blur", (_e, cx) => {
              if (!this.currentField(sectionId, fieldKey)) return;
              if (this.focusedInput?.id === id) { this.focusedInput = null; cx.notify(); }
            });
            this.inputs[id] = state;
            this.inputValues[id] = value;
          } else {
            const hasDraft = Boolean(this.drafts[sectionId] && Object.hasOwn(this.drafts[sectionId], fieldKey));
            if (!hasDraft && this.focusedInput?.id !== id && value !== this.inputValues[id]) {
              if (existing.value() !== value) existing.set_value(value);
              this.inputValues[id] = value;
            }
          }
        } else if (field.kind === "repos") {
          const id = `${sectionId}:repo-add`;
          active.add(id);
          if (!this.inputs[id]) {
            const value = this.repoAdd[sectionId] ?? "";
            const state = InputState.new({ value, placeholder: field.placeholder });
            state.on("change", (_e, cx) => {
              if (!this.currentField(sectionId, fieldKey)) return;
              this.repoAdd[sectionId] = state.value();
              if (this.repoAddError[sectionId]) delete this.repoAddError[sectionId];
              cx.notify();
            });
            state.on("submit", (_e, cx) => {
              const cur = this.currentField(sectionId, fieldKey);
              if (!cur) return;
              this.addRepo(cur.section, cur.field, cx);
            });
            state.on("focus", (_e, cx) => {
              if (!this.currentField(sectionId, fieldKey)) return;
              this.focusedInput = { id, state };
              cx.notify();
            });
            state.on("blur", (_e, cx) => {
              if (!this.currentField(sectionId, fieldKey)) return;
              if (this.focusedInput?.id === id) { this.focusedInput = null; cx.notify(); }
            });
            this.inputs[id] = state;
            this.inputValues[id] = value;
          }
        }
      }
    }
    for (const id of Object.keys(this.inputs)) {
      if (!active.has(id)) this.releaseInput(id);
    }
  }

  releaseInput(id) {
    const state = this.inputs[id];
    if (!state) return;
    delete this.inputs[id];
    delete this.inputValues[id];
    if (this.focusedInput?.id === id) this.focusedInput = null;
    state.release();
  }

  releaseAllInputs() {
    for (const id of Object.keys(this.inputs)) this.releaseInput(id);
  }

  setField(section, field, nextValue, cx) {
    const cur = this.currentField(section.id, field.key);
    if (!cur) return;
    this.drafts = setDraftValue(this.drafts, cur.section.id, cur.field, nextValue, this.pending);
    if (!this.drafts[cur.section.id] && !this.sectionState[cur.section.id]?.saving) delete this.sectionState[cur.section.id];
    cx.notify();
  }

  addRepo(section, field, cx) {
    const cur = this.currentField(section.id, field.key);
    if (!cur) return false;
    section = cur.section;
    field = cur.field;
    const check = validateRepoLoose(this.repoAdd[section.id] ?? "");
    if (!check.ok) {
      this.repoAddError[section.id] = check.error;
      cx.notify();
      return false;
    }
    const list = effectiveValue(section.id, field, this.drafts, this.pending);
    if (list.includes(check.repo)) {
      this.repoAddError[section.id] = "Already listed.";
      cx.notify();
      return false;
    }
    delete this.repoAddError[section.id];
    this.repoAdd[section.id] = "";
    const addId = `${section.id}:repo-add`;
    if (this.inputs[addId]) {
      this.inputs[addId].set_value("");
      this.inputValues[addId] = "";
    }
    this.setField(section, field, [...list, check.repo], cx);
    return true;
  }

  removeRepo(section, field, index, cx) {
    const cur = this.currentField(section.id, field.key);
    if (!cur) return;
    const list = effectiveValue(cur.section.id, cur.field, this.drafts, this.pending);
    this.setField(cur.section, cur.field, list.filter((_, i) => i !== index), cx);
  }

  saveSection(section, cx) {
    const sectionId = section.id;
    if (this.sectionState[sectionId]?.saving) return;
    const cur = this.currentField(sectionId);
    if (!cur) return;
    section = cur.section;
    const repoField = section.editable.find(f => f.kind === "repos");
    if (repoField && this.pendingRepoText(section).trim() !== "") {
      if (!this.addRepo(section, repoField, cx)) return;
    }
    const changes = changedFields(section, this.drafts, this.pending);
    if (changes.length === 0) return;
    this.sectionState[sectionId] = { saving: true, error: "" };
    cx.notify();
    cx.spawn(async cx => {
      try {
        await saveSettings(changes.map(c => c.assignment));
      } catch (error) {
        if (this.currentField(sectionId)) {
          this.sectionState[sectionId] = { saving: false, error: explainSave(asProblem(error), MOBIUS) };
        } else {
          delete this.sectionState[sectionId];
        }
        cx.notify();
        return;
      }
      const after = this.currentField(sectionId);
      const savedMap = new Map(changes.map(c => [c.field.key, c]));
      if (after) {
        const savedValues = { ...(this.pending[sectionId]?.values ?? {}) };
        for (const c of changes) {
          if (after.section.editable.some(f => f.key === c.field.key)) {
            savedValues[c.field.key] = c.field.kind === "repos" ? [...c.value] : c.value;
          }
        }
        if (Object.keys(savedValues).length > 0) {
          this.pending = { ...this.pending, [sectionId]: { values: savedValues, savedAt: Date.now(), stale: false } };
        }
      }
      const prevDraft = this.drafts[sectionId];
      const nextDrafts = { ...this.drafts };
      if (after && prevDraft) {
        const remaining = {};
        for (const [key, val] of Object.entries(prevDraft)) {
          const field = after.section.editable.find(f => f.key === key);
          if (!field) continue;
          const saved = savedMap.get(key);
          if (!saved || !valuesEqual(field, val, saved.value)) {
            remaining[key] = field.kind === "repos" ? [...val] : val;
          }
        }
        if (Object.keys(remaining).length > 0) nextDrafts[sectionId] = remaining;
        else delete nextDrafts[sectionId];
      } else {
        delete nextDrafts[sectionId];
      }
      this.drafts = nextDrafts;
      delete this.sectionState[sectionId];
      this.syncInputs();
      cx.notify();
      cx.timer.after(STALE_MS, cx => {
        const rec = reconcilePending(this.pending, this.data.settings, this.data.board, Date.now(), STALE_MS);
        if (!rec.changed) return;
        this.pending = rec.pending;
        cx.notify();
      });
      this.load(cx);
    });
  }

  cancelSection(section, cx) {
    const sectionId = section.id;
    if (this.sectionState[sectionId]?.saving) return;
    const cur = this.currentField(sectionId);
    if (!cur) return;
    section = cur.section;
    const nextDrafts = { ...this.drafts };
    delete nextDrafts[sectionId];
    this.drafts = nextDrafts;
    delete this.sectionState[sectionId];
    delete this.repoAddError[sectionId];
    delete this.repoAdd[sectionId];
    const addId = `${sectionId}:repo-add`;
    if (this.inputs[addId]) {
      this.inputs[addId].set_value("");
      this.inputValues[addId] = "";
    }
    for (const field of section.editable) {
      if (field.kind !== "text" && field.kind !== "number") continue;
      const state = this.inputs[field.key];
      if (!state) continue;
      const value = String(effectiveValue(sectionId, field, this.drafts, this.pending) ?? "");
      state.set_value(value);
      this.inputValues[field.key] = value;
    }
    cx.notify();
  }

  closePane(cx) {
    const action = closeAction(focused(), panes());
    if (action) {
      run(action.command, action.args);
      return;
    }
    this.showMessage({ text: CLOSE_UNKNOWN_PANE, bad: true }, 8000, cx);
  }

  card() {
    return this.selected === null ? undefined : outerCards(this.data.board).find(c => c.id === this.selected);
  }

  select(id, cx) {
    this.selected = id;
    if (id !== null) this.last = id;
    this.handle.focus(); // so that Escape reaches this view
    cx.notify();
  }

  show(page, cx) {
    this.page = page;
    this.selected = null; // in a narrow view the details would hide the page
    this.syncInputs();
    cx.notify();
  }

  // Escape: leave a field first, then close details, then close the overlay.
  escape(cx) {
    const overlay = props()?.overlay;
    if (this.focusedInput) {
      const { state } = this.focusedInput;
      this.focusedInput = null;
      state.blur();
      this.handle.focus();
      cx.stop_propagation();
      cx.notify();
      return;
    }
    if (this.selected !== null) this.select(null, cx);
    else if (overlay) closeOverlay(overlay);
    else return;
    cx.stop_propagation();
  }

  resized(size, cx) {
    this.size = size;
    if (this.unplaced && size.width > 0) this.place(size.width / (settings().zoom || 1));
    cx.notify();
  }

  render(cx) {
    if (this.hidden && window()?.visible !== false) {
      this.hidden = false;
      this.load(cx);
    }
    this.shownTimes = this.times();
    const t = theme(), zoom = settings().zoom || 1, floating = Boolean(props()?.overlay);
    const width = this.size.width / zoom, height = this.size.height / zoom;
    const card = this.card(), compact = width < COMPACT;
    const beside = Boolean(card) && width >= 760; // else the details take the place of the page
    const inner = width - (beside ? DETAILS : 0);
    const page = this.page === "settings" ? this.settings(t, inner) : this.loops(t, inner, height, compact);
    return v_flex().id("mobius").size_full().min_h(0).overflow_hidden().bg(floating ? t.popover : t.background)
      .text_color(t.foreground).text_size(13).when(floating, el => el.rounded(8))
      .track_focus(this.handle)
      .on_key_down((e, cx) => { if (e.key === "escape") this.escape(cx); })
      .on_size_change((size, cx) => this.resized(size, cx))
      .child(this.header(t, width < 560, floating))
      .child(div().flex().flex_row().items_stretch().flex_1().min_h(0)
        .when(!card || beside, el => el.child(page))
        .when(Boolean(card), el => el.child(this.details(t, card, beside, compact))));
  }

  header(t, narrow, floating) {
    const tab = (page, label) => {
      const active = this.page === page;
      return Button.new(`tab-${page}`).flex().items_center().flex_none().h(24).px(9).rounded(5).cursor_pointer()
        .border_1().border_color(t.background)
        .text_size(12).font_medium().text_color(active ? t.foreground : t.dim)
        .when(active, el => el.bg(t.selected).border_color(t.selected))
        .when(!active, el => el.hover(s => s.text_color(t.foreground)))
        .focus(s => s.border_color(t.accent))
        .on_click((_e, cx) => this.show(page, cx)).child(label);
    };
    const groups = gradeGroups(outerCards(this.data.board));
    const chips = () => groups.map(({ text, tone, cards }) => div().flex_none().px(6).rounded(4).bg(tint(t[tone], "26"))
      .text_size(11).line_height("18px").font_medium().text_color(text === "Ungraded" ? t.muted : t[tone]).child(`${cards.length} ${text === "Ungraded" ? "ungraded" : text}`));
    const close = floating
      ? () => closeOverlay(props().overlay)
      : (_e, cx) => this.closePane(cx);
    return v_flex().flex_none().border_b(1).border_color(t.border)
      .child(h_flex().h(42).pl(PAD).pr(8).gap(10).items_center()
        .child(div().flex_none().text_size(14).font_semibold().child("mobius"))
        .child(h_flex().flex_none().p(2).gap(2).rounded(7).bg(t.background).child(tab("loops", "Loops")).child(tab("settings", "Settings")))
        .child(div().flex_1())
        .when(!narrow, el => el.child(h_flex().flex_none().gap(6).children(chips())))
        .child(this.closeButton(t, "close", "Close the board", close)))
      .when(narrow && groups.length > 0, el => el.child(h_flex().flex_wrap().px(PAD).pb(8).gap(6).children(chips())));
  }

  closeButton(t, id, label, action) {
    return Button.new(id).flex().items_center().justify_center().flex_none().size(24).rounded(6).text_size(16).text_color(t.muted)
      .border_1().border_color(tint(t.border, "00"))
      .cursor_pointer().hover(s => s.bg(t.hover).text_color(t.foreground)).focus(s => s.border_color(t.accent))
      .accessibility_label(label)
      .on_click(action).child("×");
  }

  notice(t) {
    const n = notice({ ...this.data, problem: this.problem, message: this.message }, MOBIUS);
    return n && div().flex_none().px(10).py(6).rounded(6).border_1().border_color(n.bad ? t.blocked : t.border)
      .when(n.bad, el => el.bg(tint(t.blocked, "14")))
      .text_size(12).line_height("18px").text_color(n.bad ? t.foreground : t.muted).child(n.text);
  }

  loops(t, width, height, compact) {
    const { board } = this.data, line = this.notice(t);
    const ingesters = board?.ingesters ?? [];
    return v_flex().flex_1().min_w(0).min_h(0)
      // As high as its rows, but many of them must leave space for the board.
      .when(ingesters.length > 0, el => el.child(div().flex_none().relative()
        .child(v_flex().id("ingesters").max_h(Math.max(80, height * 0.3)).overflow_y_scroll()
          .children(ingesters.map(ing => this.strip(t, ing, width < 680, compact))))
        .child(Scrollbar.vertical("ingesters").absolute().inset_0())))
      .when(compact, el => el
        .when(Boolean(line), el => el.child(div().flex_none().px(PAD).pt(10).child(line)))
        .when(Boolean(board), el => el.child(this.list(t)).child(this.laneCounts(t))))
      .when(!compact, el => el.child(v_flex().flex_1().min_h(0).p(PAD).gap(8)
        .when(Boolean(line), el => el.child(line))
        .when(Boolean(board), el => el
          .child(this.board(t, width - 2 * PAD))
          .child(div().flex_none().text_size(11).text_color(t.dim).child("Inner loop not built yet")))));
  }

  strip(t, ingester, narrow, compact) {
    const s = status(ingester, this.starting.has(ingester.run_name), Date.now()), color = t[s.tone];
    const next = `Next run: ${s.next}`, last = `Last result: ${s.result}`;
    const text = value => div().text_size(11.5).text_color(t.muted).child(value);
    return v_flex().id(`ingester-${ingester.run_name}`).flex_none().px(PAD).py(6).gap(3).border_b(1).border_color(t.border)
      .child(h_flex().h(24).gap(8).items_center()
        .child(dot(color))
        .child(div().flex_shrink(1).min_w(0).truncate().text_size(12.5).font_medium().child(s.name))
        .child(text(s.state).flex_none().when(s.tone === "working" || s.tone === "blocked", el => el.text_color(color)))
        .when(!narrow, el => el.child(text(next).flex_none().pl(8)).child(text(last).flex_1().min_w(0).truncate().pl(8)))
        .when(narrow, el => el.child(div().flex_1()))
        .child(Button.new(`run-${ingester.run_name}`).flex().items_center().justify_center().flex_none().h(22).w(68).rounded(5).text_size(11.5).font_medium()
          .border_1().border_color(s.disabled ? t.border : t.input).text_color(s.disabled ? t.dim : t.foreground)
          .disabled(s.disabled)
          .accessibility_label(`Run ${s.name} now`)
          .when(!s.disabled, el => el.cursor_pointer().hover(h => h.bg(t.hover)).focus(h => h.border_color(t.accent)))
          .on_click((_e, cx) => this.run(ingester, cx)).child(s.button)))
      .when(narrow && !compact, el => el.child(text(`${next} · ${last}`).w_full().truncate()))
      .when(compact, el => el.child(h_flex().w_full().gap(8).justify_between()
        .child(text(`Next: ${s.next}`).flex_none())
        .child(text(s.result).text_size(11).text_color(t.dim).min_w(0).truncate())))
      .when(Boolean(s.error), el => el.child(div().w_full().max_h(34).overflow_hidden().text_size(11.5).line_height("17px").text_color(t.blocked).child(s.error)));
  }

  board(t, width) {
    // Explicit widths: wide panes show all six lanes, others scroll sideways.
    const outer = Math.min(Math.max(240, Math.floor(width * 0.34)), 440, Math.max(220, width - 40));
    const inner = Math.max(104, Math.floor((width - outer) / INNER.length) - GAP);
    const cards = outerCards(this.data.board);
    const none = text => div().px(10).py(10).text_size(11.5).text_color(t.dim).child(text);
    const lane = ({ title, tone }, w, count, content) => v_flex().flex_none().w(w).min_h(0).overflow_hidden()
      .rounded(8).border_1().border_color(t.border).bg(t.background)
      .child(h_flex().flex_none().h(32).px(10).gap(7).items_center().border_b(2).border_color(t[tone])
        .child(dot(t[tone]))
        .child(div().min_w(0).truncate().text_size(12.5).font_medium().child(title))
        .child(div().flex_none().text_size(11).text_color(t.dim).child(String(count))))
      .child(content);
    return div().flex_1().min_h(110).relative()
      .child(div().id("board").absolute().inset_0().overflow_x_scroll()
        .child(div().flex().flex_row().items_stretch().h_full().w(outer + INNER.length * (inner + GAP)).gap(GAP)
          .child(lane(OUTER, outer, cards.length, cards.length
            ? scrolling("cards", v_flex().p(8).gap(6).children(cards.map(card => this.cardRow(t, card))))
            : none("Nothing found yet.")))
          .children(INNER.map(l => lane(l, inner, 0, none("None"))))))
      .child(Scrollbar.horizontal("board").absolute().inset_0());
  }

  cardRow(t, card) {
    const { text, tone } = grade(card), color = t[tone], age = updated(card, Date.now());
    const open = this.selected === card.id, urgent = text === "P0";
    const small = value => div().text_size(11).child(value);
    return v_flex().id(`card-${card.id}`).flex_none().w_full().px(10).py(8).gap(5).rounded(7).border_1().cursor_pointer()
      .border_color(urgent ? t.blocked : open ? t.accent : t.border)
      .bg(urgent ? tint(t.blocked, open ? "33" : "14") : open ? t.selected : t.popover)
      .when(!open, el => el.hover(s => s.bg(urgent ? tint(t.blocked, "26") : t.hover)))
      .on_click((_e, cx) => this.select(card.id, cx))
      .child(h_flex().w_full().gap(8).items_center()
        .child(div().flex_1().min_w(0).truncate().text_size(12.5).font_medium().child(card.title || "Untitled"))
        .child(dot(color)))
      .child(h_flex().w_full().gap(6).items_center().justify_between()
        .child(h_flex().flex_none().gap(4).child(small(text).font_medium().text_color(text === "Ungraded" ? t.muted : color))
          .when(Boolean(age), el => el.child(small(`· ${age}`).text_color(t.dim))))
        .child(small(card.source_ref || "").min_w(0).truncate().text_color(t.dim)));
  }

  // The compact view: every card in one list, the most urgent grade first.
  list(t) {
    const groups = gradeGroups(outerCards(this.data.board));
    return div().id("list").flex_1().min_h(60).overflow_y_scrollbar().track_scroll(this.scroll)
      .child(v_flex().w_full().px(6).pb(8)
        .when(groups.length === 0, el => el.child(div().px(6).py(12).text_size(12).text_color(t.dim).child("Nothing found yet.")))
        .children(groups.map(({ text, tone, cards }) => v_flex().flex_none().w_full().pt(12).gap(1)
          .child(h_flex().w_full().px(6).pb(4).gap(6).items_center().text_size(11)
            .child(div().flex_none().font_semibold().text_color(text === "Ungraded" ? t.muted : t[tone]).child(text.toUpperCase()))
            .child(div().flex_none().text_color(t.muted).child(String(cards.length)))
            .child(div().flex_1().h(1).bg(t.border)))
          .children(cards.map(card => this.listRow(t, card))))));
  }

  listRow(t, card) {
    const { text, tone } = grade(card), age = updated(card, Date.now());
    const open = this.last === card.id, urgent = text === "P0";
    return h_flex().id(`card-${card.id}`).flex_none().w_full().px(6).py(6).gap(8).items_start().rounded(6).cursor_pointer()
      .when(open || urgent, el => el.bg(urgent ? tint(t.blocked, open ? "33" : "14") : t.selected))
      .when(!open, el => el.hover(s => s.bg(urgent ? tint(t.blocked, "26") : t.hover)))
      .on_click((_e, cx) => this.select(card.id, cx))
      .child(dot(t[tone]).mt(5))
      .child(v_flex().flex_1().min_w(0).gap(2)
        // Two lines; the app has no ellipsis for more than one.
        .child(div().w_full().max_h(34).overflow_hidden().text_size(12.5).line_height("17px").font_medium().child(card.title || "Untitled"))
        .child(h_flex().w_full().gap(8).justify_between().text_size(11).text_color(t.dim)
          .child(div().min_w(0).truncate().child(card.source_ref || ""))
          .child(div().flex_none().child(age))));
  }

  laneCounts(t) {
    const counts = [`${OUTER.title} ${outerCards(this.data.board).length}`, ...INNER.map(lane => `${lane.title} 0`)];
    return v_flex().flex_none().w_full().px(PAD).py(7).gap(2).border_t(1).border_color(t.border).text_size(11).line_height("16px")
      .child(div().w_full().text_color(t.muted).child(counts.join(" · ")))
      .child(div().w_full().text_color(t.dim).child("Inner loop not built yet"));
  }

  badge(t, card) {
    const { text, tone } = grade(card);
    return div().flex_none().px(6).rounded(4).bg(tint(t[tone], "26")).text_color(text === "Ungraded" ? t.muted : t[tone])
      .text_size(11).line_height("19px").font_medium().child(text);
  }

  mono(el, size) {
    return el.font_family(settings().font_family ?? "JetBrains Mono").text_size(size);
  }

  details(t, card, beside, compact) {
    const { text } = grade(card);
    const label = value => div().pt(10).text_size(11).font_semibold().text_color(t.muted).child(value);
    const body = value => div().w_full().text_size(12.5).line_height("19px").child(value);
    return v_flex().min_h(0)
      .when(beside, el => el.flex_none().w(DETAILS).border_l(1).border_color(t.border))
      .when(!beside, el => el.flex_1().min_w(0))
      .child(h_flex().flex_none().h(40).pl(PAD).pr(8).gap(8).items_center().border_b(1).border_color(t.border)
        .when(compact, el => el.child(Button.new("details-back").flex().items_center().flex_none().h(24).px(8).ml(-8).rounded(5).cursor_pointer()
          .border_1().border_color(tint(t.border, "00"))
          .text_size(12).font_medium().text_color(t.muted).hover(s => s.bg(t.hover).text_color(t.foreground)).focus(s => s.border_color(t.accent))
          .on_click((_e, cx) => this.select(null, cx)).child("← Back")))
        .child(div().flex_1().font_medium().child("Card details"))
        .when(!compact, el => el.child(this.closeButton(t, "details-close", "Close details", (_e, cx) => this.select(null, cx)))))
      // The id has the card, so another card starts at its top.
      .child(scrolling(`details-${card.id}`, v_flex().w_full().p(PAD).gap(4)
        .child(div().w_full().text_size(15).line_height("21px").font_semibold().child(card.title || "Untitled"))
        .child(this.mono(div().w_full(), 11.5).text_color(t.muted).child(card.source_ref || ""))
        .child(label("Grade"))
        .child(h_flex().w_full().gap(8).items_start()
          .child(this.badge(t, card))
          .child(body(card.grade_reason || (text === "Ungraded" ? "Not graded yet." : "No reason given.")).flex_1().min_w(0)))
        .child(label("Description"))
        .child(body(card.body || "No description."))))
      .when(isWebAddress(card.url), el => el.child(h_flex().flex_none().p(10).border_t(1).border_color(t.border)
        .child(Button.new("open-source").flex().items_center().h(28).px(12).rounded(6).border_1().border_color(t.input).text_size(12).font_medium()
          .cursor_pointer().hover(s => s.bg(t.hover)).focus(s => s.border_color(t.accent))
          .on_click((_e, cx) => {
            try {
              cx.open_url(card.url);
            } catch (error) {
              this.message = { text: `Could not open the source: ${error?.message ?? error}`, bad: true };
              cx.notify();
            }
          }).child("Open source ↗"))));
  }

  actionButton(t, id, label, { primary = false, disabled = false, aria, onClick }) {
    return Button.new(id).flex().items_center().justify_center().flex_none().h(26).px(10).rounded(6)
      .border_1().border_color(primary ? t.solid : t.input)
      .bg(primary ? t.solid : t.raised)
      .text_size(12).font_medium().text_color(primary ? t.solid_foreground : t.foreground)
      .disabled(disabled)
      .accessibility_label(aria ?? label)
      .when(disabled, el => el.opacity(0.5))
      .when(!disabled, el => el.cursor_pointer().hover(s => s.opacity(0.88)).focus(s => s.border_color(t.accent)))
      .on_click(onClick).child(label);
  }

  switchControl(t, id, label, checked, disabled, onChange) {
    // GPUI ignores hover/focus state styles placed directly on Switch, so put
    // them on the surrounding element instead.
    return h_flex().gap(8).items_center().px(4).py(2).ml(-4).rounded(6).border_1().border_color(tint(t.border, "00"))
      .when(!disabled, el => el.hover(s => s.bg(t.hover)).focus(s => s.border_color(t.accent)))
      .when(disabled, el => el.opacity(0.5))
      .child(Switch.new(id).checked(checked).disabled(disabled).accessibility_label(label)
        .flex().items_center().flex_none().w(34).h(20).px(2).rounded(10).border_1()
        .border_color(checked ? t.accent : t.input)
        .bg(checked ? t.accent : t.background)
        .when(!disabled, el => el.cursor_pointer())
        .on_change((next, cx) => onChange(next, cx))
        .child(div().size(14).rounded(7).bg(checked ? t.accent_foreground : t.muted).when(checked, el => el.ml(14))))
      .child(div().text_size(12).text_color(checked ? t.foreground : t.muted).child(checked ? "On" : "Off"));
  }

  fieldInput(t, id, value, placeholder) {
    const state = this.inputs[id];
    const focusedNow = this.focusedInput?.id === id;
    if (!state) {
      return this.mono(div().w_full().h(28).px(8).flex().items_center().rounded(6).border_1().border_color(t.input).bg(t.background), 12)
        .text_color(value ? t.foreground : t.dim).child(value || placeholder || "");
    }
    return Input.new(state).id(`input-${id}`).w_full().h(28).px(8).rounded(6).border_1()
      .border_color(focusedNow ? t.accent : t.input).bg(t.background)
      .text_size(12).text_color(t.foreground);
  }

  editableRow(t, section, field, stacked, saving) {
    const val = effectiveValue(section.id, field, this.drafts, this.pending);
    const labelEl = div().flex_none().w(stacked ? "100%" : 190).font_medium().child(field.label);
    let control;
    if (field.kind === "switch") {
      control = v_flex().w_full().gap(3)
        .child(this.switchControl(t, `switch-${field.key}`, field.label, Boolean(val), saving, (next, cx) => this.setField(section, field, next, cx)))
        .when(Boolean(field.hint && val), el => el.child(div().text_size(11.5).text_color(t.dim).child(field.hint)));
    } else if (field.kind === "repos") {
      const repos = Array.isArray(val) ? val : [];
      const addId = `${section.id}:repo-add`;
      const addErr = this.repoAddError[section.id];
      control = v_flex().w_full().gap(5)
        .when(repos.length === 0, el => el.child(div().text_size(12).text_color(t.dim).child("No repositories configured.")))
        .children(repos.map((repo, index) => h_flex().w_full().gap(6).items_center()
          .child(this.mono(div().flex_1().min_w(0).truncate(), 12).text_color(t.foreground).child(repo))
          .child(this.actionButton(t, `repo-remove-${section.runName}-${index}`, "Remove", {
            disabled: saving,
            aria: `Remove ${repo}`,
            onClick: (_e, cx) => this.removeRepo(section, field, index, cx),
          }))))
        .child(h_flex().w_full().gap(6).items_center()
          .child(div().flex_1().min_w(0).child(this.fieldInput(t, addId, this.repoAdd[section.id] ?? "", field.placeholder)))
          .child(this.actionButton(t, `repo-add-${section.runName}`, "Add", {
            disabled: saving,
            aria: `Add repository for ${section.title}`,
            onClick: (_e, cx) => this.addRepo(section, field, cx),
          })))
        .when(Boolean(addErr), el => el.child(div().text_size(11.5).text_color(t.blocked).child(addErr)));
    } else {
      control = this.fieldInput(t, field.key, String(val ?? ""), field.placeholder);
    }
    return div().flex().w_full().gap(stacked ? 4 : 14).py(7).border_t(1).border_color(t.border).text_size(12).line_height("18px")
      .when(stacked, el => el.flex_col()).when(!stacked, el => el.flex_row().items_start())
      .child(labelEl)
      .child(div().min_w(0).when(stacked, el => el.w_full()).when(!stacked, el => el.flex_1()).child(control));
  }

  settings(t, width) {
    const data = this.data.settings, line = (this.problem || this.message) && this.notice(t);
    const stacked = width < 480;
    const readOnlyRow = ([label, value]) => div().flex().w_full().gap(stacked ? 2 : 14).py(7).border_t(1).border_color(t.border).text_size(12).line_height("18px")
      .when(stacked, el => el.flex_col()).when(!stacked, el => el.flex_row().items_start())
      .child(div().flex_none().w(stacked ? "100%" : 190).font_medium().child(label))
      .child(this.mono(div().min_w(0), 12).when(stacked, el => el.w_full()).when(!stacked, el => el.flex_1()).text_color(t.muted).child(value));
    const long = text => this.mono(div().w_full(), 12).line_height("19px").text_color(t.muted).child(text);
    const sectionView = s => {
      const state = this.sectionState[s.id] ?? {};
      const changes = changedFields(s, this.drafts, this.pending);
      const showBar = changes.length > 0 || this.pendingRepoText(s).trim() !== "" || Boolean(state.saving) || Boolean(state.error);
      const enabling = isEnablingSource(s, this.drafts, this.pending);
      const stale = Boolean(this.pending[s.id]?.stale);
      return v_flex().id(`section-${s.id}`).w_full().pb(20)
        .child(div().pb(8).font_semibold().child(s.title))
        .when(Boolean(s.intro), el => el.child(div().w_full().pb(10).text_size(12).line_height("18px").text_color(t.muted).child(s.intro)))
        .when(Boolean(s.error), el => el.child(div().w_full().mb(8).px(10).py(6).rounded(6).border_1().border_color(t.blocked).bg(tint(t.blocked, "14"))
          .text_size(12).line_height("18px").text_color(t.foreground).child(s.error)))
        .children(s.editable.map(field => this.editableRow(t, s, field, stacked, Boolean(state.saving))))
        .when(showBar, el => el.child(h_flex().w_full().flex_wrap().gap(8).items_center().py(10).border_t(1).border_color(t.border)
          .child(this.actionButton(t, `save-${s.id}`, state.saving ? "Saving…" : "Save", {
            primary: true,
            disabled: Boolean(state.saving),
            aria: `Save ${s.title} settings`,
            onClick: (_e, cx) => this.saveSection(s, cx),
          }))
          .child(this.actionButton(t, `cancel-${s.id}`, "Cancel", {
            disabled: Boolean(state.saving),
            aria: `Cancel ${s.title} changes`,
            onClick: (_e, cx) => this.cancelSection(s, cx),
          }))
          .when(enabling, el => el.child(div().text_size(12).text_color(t.working).child(QUOTA_NOTE)))
          .when(Boolean(state.error), el => el.child(div().text_size(12).text_color(t.blocked).child(state.error)))))
        .when(stale, el => el.child(div().w_full().mt(4).px(10).py(6).rounded(6).border_1().border_color(t.working)
          .bg(tint(t.working, "14")).text_size(12).line_height("18px").text_color(t.foreground).child(STALE_MESSAGE)))
        .when(s.readOnlyRows.length > 0, el => el.child(v_flex().w_full().pt(s.editable.length > 0 ? 10 : 0)
          .when(Boolean(s.readOnlyTitle), el => el.child(div().pb(4).text_size(11.5).font_semibold().text_color(t.dim).child(s.readOnlyTitle)))
          .children(s.readOnlyRows.map(readOnlyRow))))
        .when(Boolean(s.textTitle), el => el.child(div().pt(12).pb(6).text_size(12).font_semibold().child(s.textTitle)))
        .when(Boolean(s.text), el => el.child(long(s.text)));
    };
    return v_flex().flex_1().min_w(0).min_h(0).p(PAD).gap(10)
      .when(Boolean(line), el => el.child(line))
      .child(data
        ? scrolling("settings", v_flex().w_full().max_w(850).pr(10).children(settingsSections(data, this.data.board).map(sectionView)))
        : div().text_size(12).text_color(t.muted).child(line ? "" : "Loading settings…"));
  }
}
