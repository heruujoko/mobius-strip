// Stand-ins for gpui-kit, gpui-base and herdr. An element is a list of the
// calls that built it.
export const app = { window: { visible: true }, props: null, checking: false, exec: null, execs: [], timers: [], notified: 0, opened: [], closed: [], commands: [], focused: 0, panes: [], tab: "t", runs: [] };

function element(kind, id) {
  const calls = [];
  const proxy = new Proxy({}, {
    get(_, name) {
      if (name === "kind") return kind;
      if (name === "calls") return calls;
      if (name === "then" || typeof name === "symbol") return undefined;
      if (name === "when") return (on, build) => { if (on) build(proxy); return proxy; };
      return (...args) => { calls.push([name, ...args]); return proxy; };
    },
  });
  if (id !== undefined) calls.push(["id", id]);
  return proxy;
}
export class View {}
export const div = () => element("div"), h_flex = div, v_flex = div;
export const Button = { new: id => element("button", id) };
export const ScrollHandle = { new: () => ({}) };
export const Scrollbar = { vertical: () => element("bar"), horizontal: () => element("bar") };

export const checking = () => app.checking;
export const window = () => app.window;
export const props = () => app.props;
export const settings = () => ({ zoom: app.zoom ?? 1 });
export const panes = () => app.panes;
export const focused = () => app.tab && { tab: app.tab };
export const run = (command, args) => { app.runs.push([command, args]); };
const stored = new Map();
globalThis.localStorage = {
  getItem: key => stored.get(key) ?? null,
  setItem(key, value) { if (app.storageFails) throw new Error("full"); stored.set(key, value); },
};
export const theme = () => new Proxy({}, { get: () => "#123456" });
export const closeOverlay = id => { app.closed.push(id); };
export const nextCommand = () => new Promise(resolve => app.commands.push(resolve));
export const exec = (command, args) => { app.execs.push([command, ...args]); return app.exec(args); };

export const cx = {
  focus_handle: () => ({ focus() { app.focused++; } }),
  notify() { app.notified++; },
  stop_propagation() {},
  open_url(url) { app.opened.push(url); },
  spawn(body) { return body(cx); },
  timer: {
    every(ms, run) { app.timers.push({ ms, run, every: true }); },
    after(ms, run) { app.timers.push({ ms, run }); },
  },
};

// Every text below an element, and the element with an id.
export function texts(el) {
  if (typeof el === "string") return [el];
  return el.calls.flatMap(([name, arg]) => name === "child" ? texts(arg) : name === "children" ? arg.flatMap(texts) : []);
}
export function find(el, id) {
  if (typeof el === "string") return null;
  if (el.calls.some(([name, arg]) => name === "id" && arg === id)) return el;
  for (const [name, arg] of el.calls) {
    for (const child of name === "child" ? [arg] : name === "children" ? arg : []) {
      const found = find(child, id);
      if (found) return found;
    }
  }
  return null;
}
