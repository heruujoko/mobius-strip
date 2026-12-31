// What the screen says, without drawing it. The wording follows mobius's own
// dashboard (internal/dashboard/web/app.js).

// The lanes, with their colors by theme name.
export const OUTER = { title: "Outer", tone: "accent" };
export const INNER = [
  { title: "TODO", tone: "dim" },
  { title: "In progress", tone: "working" },
  { title: "In review", tone: "ansi5" },
  { title: "Ready", tone: "ansi6" },
  { title: "Done", tone: "ansi2" },
];

export const STALE_MS = 10000;
export const STALE_MESSAGE = "Saved, but the daemon does not use it yet. It may run on another machine or with another home folder.";
export const QUOTA_NOTE = "Each check uses Claude quota.";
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
    return info(`No ingester enabled. Edit ${settings?.config_dir || "~/.mobius"}/ingesters/github-issues/ingester.toml to enable one and configure repositories.`);
  }
  if (board.auto_signal_inner) return info("Automatic handoff is enabled, but it has no effect until the inner loop is built.");
  return null;
}

// The texts of one status row.
export function status(ingester, starting, now) {
  const { state, last_run: last } = ingester;
  const busy = state === "fetching" || state === "grading";
  let result = "No runs yet";
  if (last) {
    result = `${last.status || "unknown"} · ${last.found || 0} found · $${Number(last.cost_usd || 0).toFixed(2)}`;
    if (last.finished_at) result += ` · ${relative(last.finished_at, now)}`;
  }
  return {
    name: ingester.name,
    state: (state || "waiting").replace(/^./, c => c.toUpperCase()),
    tone: busy || starting ? "working" : state === "failed" ? "blocked" : ingester.enabled ? "ansi2" : "dim",
    next: relative(ingester.next_run, now),
    result,
    error: ingester.error || last?.error || "",
    button: starting ? "Starting…" : "Run now",
    disabled: !ingester.enabled || busy || starting,
  };
}

export const outerCards = board => (board?.columns ?? []).find(c => c.id === "outer")?.cards ?? [];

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

// Finds the original ingester name for CLI commands. settings.ingesters omits
// run_name, so match the unique entry with the same cleaned name in board.
export function ingesterRunName(ing, board) {
  if (typeof ing?.run_name === "string" && ing.run_name) return ing.run_name;
  const matches = (board?.ingesters ?? []).filter(b => b.name === ing?.name && typeof b.run_name === "string" && b.run_name);
  if (matches.length === 1) return matches[0].run_name;
  return ing?.name ?? "";
}

export const hasReposSetting = ing => Boolean(ing?.settings && typeof ing.settings === "object" && Object.hasOwn(ing.settings, "repos") && Array.isArray(ing.settings.repos));

export function validateRepoLoose(raw) {
  const repo = String(raw ?? "").trim();
  if (!repo) return { ok: false, error: "Enter owner/repo." };
  if (!/^[^\s/]+\/[^\s/]+$/.test(repo)) return { ok: false, error: "Use owner/repo format." };
  return { ok: true, repo };
}

const source = value => value === "override" ? "Your override" : "Default";
const shown = value => value === null || value === undefined ? "—" : String(value);
const isDurationKey = key => key === "outer.run_timeout" || key.endsWith(".schedule");

export function valuesEqual(field, a, b) {
  if (field.kind === "switch") return Boolean(a) === Boolean(b);
  if (field.kind === "repos") {
    const la = Array.isArray(a) ? a : [], lb = Array.isArray(b) ? b : [];
    return la.length === lb.length && la.every((v, i) => v === lb[i]);
  }
  if (field.kind === "number") return String(a ?? "").trim() === String(b ?? "").trim();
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
  if (field.kind === "repos") return (Array.isArray(value) ? value : []).join(",");
  if (field.kind === "number") return String(value ?? "").trim();
  return String(value ?? "");
}

// Structured settings sections: editable controls plus grouped read-only text.
export function settingsSections(settings, board) {
  const g = settings?.general ?? {};
  const dir = settings?.config_dir || "~/.mobius";
  const general = {
    id: "general",
    title: "General",
    intro: `Change editable settings below. Read-only values are changed in the files under ${dir}. Saved changes apply on the next tick.`,
    editable: [
      { key: "outer.auto_signal_inner", label: "Auto-send to inner loop", kind: "switch", value: Boolean(g.auto_signal_inner), hint: "No effect until the inner loop is built." },
      { key: "outer.run_timeout", label: "Run time limit", kind: "text", value: g.run_timeout ?? "", placeholder: "10s to 30m" },
      { key: "outer.max_runs_per_hour", label: "Max runs per hour", kind: "number", value: g.max_runs_per_hour === null || g.max_runs_per_hour === undefined ? "" : String(g.max_runs_per_hour), placeholder: "1 or more" },
      { key: "outer.grading_model", label: "Grading model", kind: "text", value: g.grading_model ?? "", placeholder: "model name" },
    ],
    readOnlyTitle: "Read only",
    readOnlyRows: [
      ["HTTP address", shown(g.http_addr)],
      ["Database", shown(g.db_path)],
      ["API token set", g.api_token_set ? "Yes" : "No"],
    ],
  };
  const ingesters = (settings?.ingesters ?? []).map(ing => {
    const runName = ingesterRunName(ing, board);
    const hasRepos = hasReposSetting(ing);
    const otherSettings = {};
    if (ing.settings && typeof ing.settings === "object") {
      for (const [k, v] of Object.entries(ing.settings)) {
        if (!hasRepos || k !== "repos") otherSettings[k] = v;
      }
    }
    const editable = [
      { key: `ingester.${runName}.enabled`, label: "Enabled", kind: "switch", value: Boolean(ing.enabled) },
      { key: `ingester.${runName}.schedule`, label: "Schedule", kind: "text", value: ing.schedule ?? "", placeholder: "1m or more" },
      { key: `ingester.${runName}.model`, label: "Model", kind: "text", value: ing.model ?? "", placeholder: "model name" },
    ];
    if (hasRepos) {
      editable.push({ key: `ingester.${runName}.settings.repos`, label: "Repositories", kind: "repos", value: ing.settings.repos.map(String), placeholder: "owner/repo" });
    }
    const readOnlyRows = [["Allowed commands", (ing.allowed_commands ?? []).join("\n")]];
    if (!hasRepos || Object.keys(otherSettings).length > 0) {
      readOnlyRows.push([`Settings · ${source(ing.settings_source)}`, JSON.stringify(hasRepos ? otherSettings : (ing.settings ?? {}), null, 2)]);
    }
    return {
      id: `ingester:${runName}`,
      runName,
      title: ing.name,
      error: ing.error || "",
      editable,
      readOnlyTitle: "Read only",
      readOnlyRows,
      textTitle: `Ingester instructions · ${source(ing.skill_source)}`,
      text: ing.skill ?? "",
    };
  });
  const grading = {
    id: "grading",
    title: `Grading instructions · ${source(settings?.grading?.source)}`,
    editable: [],
    readOnlyTitle: "",
    readOnlyRows: [],
    text: settings?.grading?.text ?? "",
  };
  return [general, ...ingesters, grading];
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
  else current[field.key] = field.kind === "repos" ? [...nextValue] : nextValue;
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

export function isEnablingSource(section, drafts, pending) {
  if (!section.id.startsWith("ingester:")) return false;
  const field = section.editable.find(f => f.key.endsWith(".enabled"));
  if (!field) return false;
  const d = drafts?.[section.id];
  return Boolean(d && Object.hasOwn(d, field.key) && d[field.key] === true && !baselineValue(section.id, field, pending));
}

// Reconciles saved values waiting for the daemon to report them.
export function reconcilePending(pending, settings, board, now, staleMs = STALE_MS) {
  const sections = settings ? settingsSections(settings, board) : [];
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
