// The fields of the view for every state worth drawing.
import { Problem } from "./model.js";

const now = Date.now(), at = min => new Date(now + min * 60000).toISOString();
const long = "Averylongwordwithoutanyspaces".repeat(8) + " and then **some** <b>markup</b> ";

export const board = () => ({
  auto_signal_inner: false, error: "",
  columns: [
    {
      id: "outer",
      title: "OUTER",
      cards: [
        { id: "a", grade: "P0", grade_reason: "Data loss", title: "Cards vanish", body: "Line one\n\n  indented\nline", source_ref: "acme/app#12", url: "https://example.com/12", project_id: "", project_manual: false, updated_at: at(-7) },
        { id: "b", grade: "P1", grade_reason: long, title: long, body: long.repeat(20), source_ref: long, url: "javascript:alert(1)", project_id: "", project_manual: false, updated_at: at(-4000) },
        { id: "c", grade: "", grade_reason: "", title: "", body: "", source_ref: "", url: "", project_id: "", project_manual: false, updated_at: "0001-01-01T00:00:00Z" },
        ...Array.from({ length: 40 }, (_, i) => ({ id: `m${i}`, grade: `P${i % 4}`, title: `Card ${i}`, source_ref: `acme/app#${i}`, project_id: "", project_manual: false, updated_at: at(-i) })),
        { id: "p1", grade: "P1", grade_reason: "Payment timeout", title: "Checkout fails on 3DS", body: "Users see a spinner.", source_ref: "acme/shop#44", url: "https://example.com/44", project_id: "proj_1", project_manual: false, updated_at: at(-12) },
        { id: "p2", grade: "P2", grade_reason: "UI polish", title: "Mobile splash flicker", body: "Brief white frame on launch.", source_ref: "acme/mobile#9", url: "https://example.com/9", project_id: "proj_2", project_manual: true, updated_at: at(-25) },
        { id: "p3", grade: "P0", grade_reason: "Archive bug", title: "Legacy export stalls", body: "Old CSV pipeline.", source_ref: "acme/legacy#3", url: "https://example.com/3", project_id: "proj_3", project_manual: false, updated_at: at(-90) },
      ],
    },
    { id: "todo", title: "TODO", cards: [] },
    { id: "in_progress", title: "IN PROGRESS", cards: [] },
    { id: "in_review", title: "IN REVIEW", cards: [] },
    { id: "ready", title: "READY", cards: [] },
    { id: "done", title: "DONE", cards: [] },
  ],
  projects: [
    { id: "proj_1", name: "Checkout", description: "Payments and cart reliability", mode: "inherit", card_count: 1 },
    { id: "proj_2", name: "Mobile", description: "iOS and Android clients", mode: "ingest_only", card_count: 1 },
    { id: "proj_3", name: "Legacy", description: "Frozen archive", mode: "freeze", card_count: 1 },
  ],
  repopulate: { running: false, queued: false, last_moved: 0, last_error: "" },
  ingesters: [
    { name: "github", run_name: "github", enabled: true, state: "waiting", next_run: at(5), error: "", last_run: { status: "ok", found: 3, cost_usd: 0.0123, finished_at: at(-10), error: "" } },
    { name: "busy", run_name: "busy\u202e", enabled: true, state: "grading", next_run: null, last_run: null, error: "" },
    { name: "clickup", run_name: "clickup", enabled: true, state: "queued", next_run: null, last_run: null, error: "" },
    { name: "off", run_name: "off", enabled: false, state: "disabled", next_run: null, last_run: null, error: "" },
    { name: "bad", run_name: "bad", enabled: true, state: "failed", next_run: at(1), last_run: { status: "failed", found: 0, cost_usd: 0, error: long }, error: "" },
  ],
});
export const settings = () => ({
  config_dir: "/home/u/.mobius",
  general: { auto_signal_inner: false, grading_model: "sonnet", http_addr: "127.0.0.1:7745", db_path: "/home/u/.mobius/outer.db", api_token_set: true },
  ingester: {
    dir: "/home/u/.mobius/ingester",
    harness: "claude",
    model: "sonnet",
    schedule: "15m0s",
    settings_source: "default",
    agents_source: "override",
  },
  ingesters: [
    { name: "github", file: "github.md", enabled: true, allowed_commands: ["gh issue list", "gh issue view"], mcp_servers: [], allowed_tools: [], skill: "# Skill\n\nDo it.", skill_source: "default", error: "bad" },
    { name: "clickup", file: "clickup.md", enabled: false, allowed_commands: [], mcp_servers: ["clickup"], allowed_tools: ["mcp__clickup__list_tasks"], skill: "# ClickUp", skill_source: "override", error: "" },
  ],
  grading: { text: "Grade it.\n" + long, source: "default" },
});

const draftState = () => ({
  drafts: {
    general: { "outer.grading_model": "opus", "outer.auto_signal_inner": true },
    ingester: { "ingester.harness": "codex", "ingester.model": "gpt-5.4", "ingester.schedule": "5m" },
  },
});

const data = () => ({ board: board(), settings: settings(), raw: "" });
const problem = kind => ({ problem: new Problem(kind, "details") });
const wide = { size: { width: 1400, height: 900 } }, narrow = { size: { width: 360, height: 600 } };
const sized = width => ({ size: { width, height: 800 } });

export const states = {
  loading: () => ({}),
  board: () => ({ ...wide, data: data() }),
  details: () => ({ ...wide, data: data(), selected: "a" }),
  narrow: () => ({ ...narrow, data: data() }),
  narrowDetails: () => ({ ...narrow, data: data(), selected: "b" }),
  short: () => ({ size: { width: 700, height: 240 }, data: data(), selected: "c" }),
  zoomed: () => ({ size: { width: 0, height: 0 }, data: data() }),
  ingesters400: () => ({ ...sized(400), data: data(), page: "ingesters" }),
  ingesters1200: () => ({ ...sized(1200), data: data(), page: "ingesters" }),
  projectBoard400: () => ({ ...sized(400), data: data(), selectedProjectId: "proj_1" }),
  projectBoard1200: () => ({ ...sized(1200), data: data(), selectedProjectId: "proj_1" }),
  projectFrozen400: () => ({ ...sized(400), data: data(), selectedProjectId: "proj_3" }),
  projectFrozen1200: () => ({ ...sized(1200), data: data(), selectedProjectId: "proj_3" }),
  projectRepopulating1200: () => ({
    ...sized(1200),
    data: { board: { ...board(), repopulate: { running: true, queued: false, last_moved: 2, last_error: "" } }, settings: settings(), raw: "" },
    selectedProjectId: "proj_1",
  }),
  projectCreate400: () => ({
    ...sized(400),
    data: data(),
    projectForm: { mode: "create", projectId: "", name: "Platform", description: "Core infra", projectMode: "inherit", saving: false, error: "" },
  }),
  projectCreate1200: () => ({
    ...sized(1200),
    data: data(),
    projectForm: { mode: "create", projectId: "", name: "Platform", description: "Core infra", projectMode: "ingest_only", saving: false, error: "" },
  }),
  projectEdit1200: () => ({
    ...sized(1200),
    data: data(),
    selectedProjectId: "proj_1",
    projectForm: { mode: "edit", projectId: "proj_1", name: "Checkout", description: "Payments and cart reliability", projectMode: "inherit", saving: false, error: "" },
  }),
  projectDetailsFrozen1200: () => ({ ...sized(1200), data: data(), selectedProjectId: "proj_3", selected: "p3" }),
  settings: () => ({ ...wide, data: data(), page: "settings" }),
  narrowSettings: () => ({ ...narrow, data: data(), page: "settings", ...problem("unreachable") }),
  settingsDrafts400: () => ({ ...sized(400), data: data(), page: "settings", ...draftState() }),
  settingsDrafts1200: () => ({ ...sized(1200), data: data(), page: "settings", ...draftState() }),
  settingsSaving400: () => ({ ...sized(400), data: data(), page: "settings", ...draftState(), sectionState: { general: { saving: true, error: "" }, ingester: { saving: true, error: "" } } }),
  settingsSaving1200: () => ({ ...sized(1200), data: data(), page: "settings", ...draftState(), sectionState: { general: { saving: true, error: "" }, ingester: { saving: true, error: "" } } }),
  settingsError400: () => ({ ...sized(400), data: data(), page: "settings", ...draftState(), sectionState: { general: { saving: false, error: "outer.grading_model must be a valid model name" }, ingester: { saving: false, error: "ingester.harness must be claude, codex, or agy" } } }),
  settingsError1200: () => ({ ...sized(1200), data: data(), page: "settings", ...draftState(), sectionState: { general: { saving: false, error: "outer.grading_model must be a valid model name" }, ingester: { saving: false, error: "ingester.harness must be claude, codex, or agy" } } }),
  offline: () => ({ data: data(), ...problem("unreachable") }),
  unreachable: () => problem("unreachable"),
  auth: () => problem("auth"),
  config: () => problem("config"),
  missing: () => problem("missing"),
  output: () => problem("output"),
  empty: () => ({ data: { board: { ...board(), columns: null, auto_signal_inner: true }, settings: settings() } }),
  nothingEnabled: () => ({ data: { board: { columns: [], ingesters: null }, settings: null }, page: "settings" }),
  compact300: () => ({ ...sized(300), data: data(), last: "b" }),
  compact400: () => ({ ...sized(400), data: data() }),
  compact639: () => ({ ...sized(639), data: data() }),
  wide1200: () => ({ ...sized(1200), data: data() }),
  compactDetails: () => ({ ...sized(300), data: data(), selected: "b" }),
  compactLoading: () => sized(300),
  compactMissing: () => ({ ...sized(300), ...problem("missing") }),
  compactOffline: () => ({ ...sized(300), data: data(), ...problem("unreachable") }),
  compactEmpty: () => ({ ...sized(300), data: { board: { ...board(), columns: [] }, settings: settings() } }),
  compactNothingEnabled: () => ({ ...sized(300), data: { board: { columns: [], ingesters: [] }, settings: settings() } }),
  odd: () => ({ data: { board: { columns: [{ id: "outer", cards: [{ id: "x", grade: "constructor" }] }], ingesters: [{ name: "x", run_name: "x" }] }, settings: {} } }),
};
