// What the screen says, without drawing it. The wording follows mobius's own
// dashboard (internal/dashboard/web/app.js).

// The lanes, with their colors by theme name.
export const OUTER = { title: "OUTER", tone: "accent" };
export const INNER = [
  { title: "TODO", tone: "dim" },
  { title: "IN PROGRESS", tone: "working" },
  { title: "IN REVIEW", tone: "ansi5" },
  { title: "READY", tone: "ansi6" },
  { title: "DONE", tone: "ansi2" },
];

export const PROJECT_MODES = [
  { value: "inherit", label: "INHERIT" },
  { value: "ingest_only", label: "INGEST ONLY" },
  { value: "freeze", label: "FREEZE" },
];

const PROJECT_TONES = ["accent", "ansi2", "ansi5", "ansi6", "working"];

export const STALE_MS = 10000;
export const STALE_MESSAGE = "Saved, but the daemon does not use it yet. It may run on another machine or with another home folder.";
export const CLOSE_UNKNOWN_PANE = "Could not tell which pane is the board. Close it with the pane's close button.";

// A failure to get or change something, with a kind that explain() knows.
export class Problem extends Error {
  constructor(kind, message) {
    super(message);
    this.kind = kind;
  }
}

// Reads the answer of "mobius board --json".
export function parse(stdout) {
  let data;
  try { data = JSON.parse(stdout); } catch { throw new Problem("output", ""); }
  if (data?.error) throw new Problem(data.error.kind, String(data.error.message ?? ""));
  if (!data?.board && !data?.ok) throw new Problem("output", "");
  return data;
}

// Reads the answer of "mobius settings set --json".
export function parseSave(stdout) {
  let data;
  try { data = JSON.parse(stdout); } catch { throw new Problem("output", ""); }
  if (data?.error) throw new Problem(data.error.kind, String(data.error.message ?? ""));
  if (data?.ok !== true) throw new Problem("output", "");
  return data;
}

// Says what went wrong and what to do about it.
export function explain(problem, mobius) {
  switch (problem.kind) {
    case "unreachable": return 'Daemon unreachable. Start it with "mobius outer", or keep it running with "mobius service install".';
    case "auth": return "The API token is missing or wrong. Set daemon.api_token in ~/.mobius/mobius.toml, or MOBIUS_API_TOKEN for the herdr app.";
    case "config": return `mobius cannot use its settings: ${problem.message}. Fix ~/.mobius/mobius.toml.`;
    case "missing": return `Could not run ${mobius}. Install mobius again, or run "mobius herdr install" if it moved. (${problem.message})`;
    case "output": return `${mobius} gave an unexpected answer. Install mobius again, then run "mobius herdr install".`;
    default: return `mobius reported a problem: ${problem.message}`;
  }
}

// Like explain(), but keeps validation messages from "settings set" as written.
export function explainSave(problem, mobius) {
  if ((problem.kind === "invalid" || problem.kind === "other") && problem.message) return problem.message;
  return explain(problem, mobius);
}

export function relative(date, now) {
  const at = Date.parse(date ?? "");
  if (!Number.isFinite(at)) return "Not scheduled";
  const secs = Math.round((at - now) / 1000), abs = Math.abs(secs);
  if (abs < 45) return secs >= 0 ? "now" : "just now";
  const [size, unit] = abs < 3600 ? [60, "min"] : abs < 86400 ? [3600, "hr"] : [86400, "day"];
  const value = Math.round(abs / size);
  return secs > 0 ? `in ${value} ${unit}` : `${value} ${unit} ago`;
}

// When a card last changed, or "" when that is unknown (Go sends year 1).
export const updated = (card, now) => Date.parse(card.updated_at ?? "") > 0 ? relative(card.updated_at, now) : "";

// The one line above the board: { text, bad } or null.
export function notice({ board, settings, problem, message }, mobius) {
  const info = text => ({ text, bad: false }), bad = text => ({ text, bad: true });
  if (problem) return bad(explain(problem, mobius) + (board ? " Showing the last board; it may be out of date." : ""));
  if (message) return message;
  if (!board) return info("Loading board…");
  if (board.error) return bad(board.error);
  if (!(board.ingesters ?? []).some(i => i.enabled)) {
    const dir = settings?.ingester?.dir || `${settings?.config_dir || "~/.mobius"}/ingester`;
    return info(`No ingester enabled. Check a source in ${dir}/AGENTS.md to enable it.`);
  }
  if (board.auto_signal_inner) return info("Automatic handoff is enabled, but it has no effect until the inner loop is built.");
  return null;
}

// The texts of one status row.
export function status(ingester, starting, now) {
  const { state, last_run: last } = ingester;
  const busy = state === "fetching" || state === "grading";
  const queued = state === "queued";
  let result = "No runs yet";
  if (last) {
    result = `${last.status || "unknown"} · ${last.found || 0} found · $${Number(last.cost_usd || 0).toFixed(2)}`;
    if (last.finished_at) result += ` · ${relative(last.finished_at, now)}`;
  }
  return {
    name: ingester.name,
    state: (state || "waiting").replace(/^./, c => c.toUpperCase()),
    tone: busy || starting ? "working" : queued ? "accent" : state === "failed" ? "blocked" : ingester.enabled ? "ansi2" : "dim",
    next: relative(ingester.next_run, now),
    result,
    error: ingester.error || last?.error || "",
    button: starting ? "Starting…" : "Run now",
    disabled: !ingester.enabled || busy || queued || starting,
  };
}

export const outerCards = board => (board?.columns ?? []).find(c => c.id === "outer")?.cards ?? [];

export const projectsOf = board => Array.isArray(board?.projects) ? board.projects : [];

export const projectById = (board, id) => id ? projectsOf(board).find(p => p.id === id) ?? null : null;

export const boardCards = (board, projectId = "") =>
  outerCards(board).filter(c => (c.project_id || "") === (projectId || ""));

export function projectModeLabel(mode) {
  if (mode === "ingest_only") return "INGEST ONLY";
  if (mode === "freeze") return "FREEZE";
  return "INHERIT";
}

export function projectModeTone(mode) {
  if (mode === "freeze") return "blocked";
  if (mode === "ingest_only") return "working";
  return "accent";
}

export function projectMonogram(name) {
  const trimmed = String(name ?? "").trim();
  return trimmed ? trimmed.slice(0, 1).toUpperCase() : "P";
}

export function projectTone(project, index = 0) {
  const key = String(project?.id || project?.name || index);
  let hash = 0;
  for (let i = 0; i < key.length; i++) hash = (hash * 31 + key.charCodeAt(i)) >>> 0;
  return PROJECT_TONES[hash % PROJECT_TONES.length];
}

export function repopulateSummary(repopulate) {
  if (!repopulate) return { busy: false, text: "", bad: false };
  if (repopulate.running) return { busy: true, text: "Repopulating…", bad: false };
  if (repopulate.queued) return { busy: true, text: "Repopulate queued…", bad: false };
  if (repopulate.last_error) return { busy: false, text: `Repopulate error: ${repopulate.last_error}`, bad: true };
  if (repopulate.finished_at && Date.parse(repopulate.finished_at) > 0) {
    const moved = Number(repopulate.last_moved || 0);
    return { busy: false, text: `Last repopulate moved ${moved} card${moved === 1 ? "" : "s"}`, bad: false };
  }
  return { busy: false, text: "", bad: false };
}

const GRADES = { P0: "blocked", P1: "working", P2: "accent", P3: "muted" };

// A grade's text, and its color by theme name.
export const grade = card => Object.hasOwn(GRADES, card.grade)
  ? { text: card.grade, tone: GRADES[card.grade] } : { text: "Ungraded", tone: "dim" };

// The grades that exist, most urgent first: { text, tone, cards }.
export function gradeGroups(cards) {
  const groups = new Map();
  for (const card of cards) {
    const { text, tone } = grade(card);
    if (!groups.has(text)) groups.set(text, { text, tone, cards: [] });
    groups.get(text).cards.push(card);
  }
  return [...groups.values()].sort((a, b) => a.text < b.text ? -1 : 1); // "P…" before "Ungraded"
}

export const isWebAddress = url => /^https?:\/\/[^\s/?#]/i.test(url ?? "");

// Parses a Go duration string such as "5m", "5m0s", or "1h30m" into ms, or null.
const DURATION_UNITS = { ns: 1e-6, us: 1e-3, "µs": 1e-3, "μs": 1e-3, ms: 1, s: 1000, m: 60000, h: 3600000 };
export function parseDurationMs(raw) {
  if (typeof raw !== "string") return null;
  const s = raw.trim();
  if (!s || s === "0") return s === "0" ? 0 : null;
  let rest = s, sign = 1, total = 0;
  if (rest[0] === "+" || rest[0] === "-") {
    if (rest[0] === "-") sign = -1;
    rest = rest.slice(1);
  }
  if (!rest) return null;
  const part = /^(\d+(?:\.\d*)?|\.\d+)(ns|us|µs|μs|ms|s|m|h)/;
  while (rest.length > 0) {
    const m = part.exec(rest);
    if (!m) return null;
    total += Number(m[1]) * DURATION_UNITS[m[2]];
    rest = rest.slice(m[0].length);
  }
  return Number.isFinite(total) ? sign * total : null;
}

const source = value => value === "override" ? "Your override" : "Default";
const shown = value => value === null || value === undefined || value === "" ? "—" : String(value);
const isDurationKey = key => key.endsWith(".schedule");

export function valuesEqual(field, a, b) {
  if (field.kind === "switch") return Boolean(a) === Boolean(b);
  const sa = String(a ?? ""), sb = String(b ?? "");
  if (sa === sb) return true;
  if (isDurationKey(field.key)) {
    const da = parseDurationMs(sa), db = parseDurationMs(sb);
    return da !== null && db !== null && da === db;
  }
  return false;
}

export function formatAssignmentValue(field, value) {
  if (field.kind === "switch") return value ? "true" : "false";
  return String(value ?? "");
}

// Structured settings sections: editable General + Ingester config, plus Grading instructions.
export function settingsSections(settings) {
  const g = settings?.general ?? {};
  const ig = settings?.ingester ?? {};
  const dir = settings?.config_dir || "~/.mobius";
  const general = {
    id: "general",
    title: "General",
    intro: `Change editable settings below. Read-only values and source skills are managed in ${dir}. Saved changes apply on the next tick.`,
    editable: [
      { key: "outer.auto_signal_inner", label: "Auto-send to inner loop", kind: "switch", value: Boolean(g.auto_signal_inner), hint: "No effect until the inner loop is built." },
      { key: "outer.grading_model", label: "Grading model", kind: "text", value: g.grading_model ?? "", placeholder: "model name" },
    ],
    readOnlyTitle: "Read only",
    readOnlyRows: [
      ["HTTP address", shown(g.http_addr)],
      ["Database", shown(g.db_path)],
      ["API token", g.api_token_set ? "Set" : "Not set"],
    ],
  };
  const ingester = {
    id: "ingester",
    title: "Ingester",
    editable: [
      { key: "ingester.harness", label: "Harness", kind: "choice", choices: ["claude", "codex", "agy"], value: ig.harness ?? "claude" },
      { key: "ingester.model", label: "Model", kind: "text", value: ig.model ?? "", placeholder: "model name" },
      { key: "ingester.schedule", label: "Schedule", kind: "text", value: ig.schedule ?? "", placeholder: "e.g. 15m" },
    ],
    readOnlyTitle: "",
    readOnlyRows: [],
  };
  const grading = {
    id: "grading",
    title: `Grading instructions · ${source(settings?.grading?.source)}`,
    editable: [],
    readOnlyTitle: "",
    readOnlyRows: [],
    text: settings?.grading?.text ?? "",
  };
  return [general, ingester, grading];
}

// Read-only source skill metadata & openable file list for the dedicated Ingesters tab.
export function ingesterSourceSections(settings) {
  if (!settings) return [];
  const ig = settings?.ingester ?? {};
  const rawDir = ig.dir || `${settings?.config_dir || "~/.mobius"}/ingester`;
  const dir = String(rawDir).replace(/\/+$/, "");
  const meta = {
    id: "skills-meta",
    title: "Skills",
    dir,
    openDirAction: true,
    agentsFile: "AGENTS.md",
    error: "",
    readOnlyRows: [
      ["Skills folder", shown(dir)],
      ["Entry file", `${dir}/AGENTS.md · ${source(ig.agents_source)}`],
    ],
  };
  const sources = (settings?.ingesters ?? []).map(ing => {
    const file = ing.file || "";
    const fullPath = file ? `${dir}/${file}` : "";
    const readOnlyRows = [
      ["File", shown(fullPath || file)],
    ];
    if ((ing.allowed_commands ?? []).length > 0) {
      readOnlyRows.push(["Allowed commands", ing.allowed_commands.join("\n")]);
    }
    if ((ing.mcp_servers ?? []).length > 0) {
      readOnlyRows.push(["MCP servers", ing.mcp_servers.join("\n")]);
    }
    if ((ing.allowed_tools ?? []).length > 0) {
      readOnlyRows.push(["Allowed tools", ing.allowed_tools.join("\n")]);
    }
    return {
      id: `source:${ing.name}`,
      title: ing.name,
      name: ing.name,
      file,
      fullPath,
      enabled: Boolean(ing.enabled),
      error: ing.error || "",
      readOnlyRows,
    };
  });
  return [meta, ...sources];
}

export function effectiveValue(sectionId, field, drafts, pending) {
  const d = drafts?.[sectionId];
  if (d && Object.hasOwn(d, field.key)) return d[field.key];
  const p = pending?.[sectionId]?.values;
  if (p && Object.hasOwn(p, field.key)) return p[field.key];
  return field.value;
}

function baselineValue(sectionId, field, pending) {
  const p = pending?.[sectionId]?.values;
  if (p && Object.hasOwn(p, field.key)) return p[field.key];
  return field.value;
}

export function setDraftValue(drafts, sectionId, field, nextValue, pending) {
  const next = { ...drafts };
  const base = baselineValue(sectionId, field, pending);
  const current = { ...(next[sectionId] ?? {}) };
  if (valuesEqual(field, nextValue, base)) delete current[field.key];
  else current[field.key] = nextValue;
  if (Object.keys(current).length > 0) next[sectionId] = current;
  else delete next[sectionId];
  return next;
}

export function changedFields(section, drafts, pending) {
  const d = drafts?.[section.id];
  if (!d) return [];
  const changes = [];
  for (const field of section.editable) {
    if (!Object.hasOwn(d, field.key)) continue;
    const value = d[field.key];
    if (valuesEqual(field, value, baselineValue(section.id, field, pending))) continue;
    changes.push({ field, value, assignment: `${field.key}=${formatAssignmentValue(field, value)}` });
  }
  return changes;
}

// Reconciles saved values waiting for the daemon to report them.
export function reconcilePending(pending, settings, _board, now, staleMs = STALE_MS) {
  const sections = settings ? settingsSections(settings) : [];
  const byId = new Map(sections.map(s => [s.id, s]));
  const next = {};
  let changed = false;
  for (const [id, entry] of Object.entries(pending ?? {})) {
    const section = byId.get(id);
    if (!section) { changed = true; continue; }
    const remaining = {};
    for (const [key, val] of Object.entries(entry.values ?? {})) {
      const field = section.editable.find(f => f.key === key);
      if (field && valuesEqual(field, field.value, val)) {
        changed = true;
      } else {
        remaining[key] = val;
      }
    }
    if (Object.keys(remaining).length === 0) {
      changed = true;
      continue;
    }
    const stale = Boolean(entry.stale) || now - entry.savedAt >= staleMs;
    if (stale !== Boolean(entry.stale)) changed = true;
    next[id] = { values: remaining, savedAt: entry.savedAt, stale };
  }
  return { pending: next, changed };
}

// Picks the safe close command for the board's own pane, or null when unsure.
export function closeAction(focusedInfo, allPanes) {
  const paneId = focusedInfo?.pane;
  if (!paneId) return null;
  const list = Array.isArray(allPanes) ? allPanes : [];
  const mine = list.find(p => p.pane === paneId);
  if (!mine || mine.terminal || mine.mod !== "mobius") return null;
  const sameTab = list.filter(p => p.tab === mine.tab);
  // Closing the only pane of a tab uses tab.close without confirmed so Herdr
  // asks before closing the last tab of a space.
  if (sameTab.length === 1) return { command: "tab.close", args: { id: mine.tab } };
  return { command: "pane.close", args: { pane: mine.pane } };
}
