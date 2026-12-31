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

const source = value => value === "override" ? "Your override" : "Default";
const shown = value => value === null || value === undefined ? "—" : String(value);

// The settings page: sections with rows of [label, value] and long texts.
export function settingsPage(settings) {
  const g = settings.general ?? {};
  return [
    {
      title: "General · Read only",
      intro: `Edit files in ${settings.config_dir || "~/.mobius"} to change settings. Changes apply on the next tick.`,
      rows: [
        ["Auto-send to inner loop", g.auto_signal_inner ? "On · no effect until the inner loop is built" : "Off"],
        ["Run time limit", shown(g.run_timeout)],
        ["Max runs per hour", shown(g.max_runs_per_hour)],
        ["Grading model", shown(g.grading_model)],
        ["HTTP address", shown(g.http_addr)],
        ["Database", shown(g.db_path)],
        ["API token set", g.api_token_set ? "Yes" : "No"],
      ],
    },
    ...(settings.ingesters ?? []).map(ing => ({
      title: ing.name,
      rows: [
        ["Enabled", ing.enabled ? "Yes" : "No"],
        ["Schedule", shown(ing.schedule)],
        ["Model", shown(ing.model)],
        ["Allowed commands", (ing.allowed_commands ?? []).join("\n")],
        [`Settings · ${source(ing.settings_source)}`, JSON.stringify(ing.settings ?? {}, null, 2)],
        ...(ing.error ? [["Error", ing.error]] : []),
      ],
      textTitle: `Ingester instructions · ${source(ing.skill_source)}`,
      text: ing.skill ?? "",
    })),
    { title: `Grading instructions · ${source(settings.grading?.source)}`, rows: [], text: settings.grading?.text ?? "" },
  ];
}
