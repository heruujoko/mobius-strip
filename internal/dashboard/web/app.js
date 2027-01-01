'use strict';
const $ = id => document.getElementById(id);
const el = (tag, cls, value) => { const n = document.createElement(tag); if (cls) n.className = cls; if (value !== undefined) n.textContent = value; return n; };
const add = (parent, tag, cls, value) => { const n = el(tag, cls, value); parent.append(n); return n; };
let board = null, boardJSON = '', selected = null, token = '', requestingToken = false, authCanceled = false, offline = false, runMessage = '', page = 'loops', settings = null, settingsJSON = '', running = new Set();
let pollPending = false, settingsPending = false, runMessageTimer = null, runRequest = 0;
const innerNames = ['TODO', 'In progress', 'In review', 'Ready', 'Done'];
for (const name of innerNames) { const col = add($('inner'), 'section', 'panel column'); add(col, 'div', 'column-head', name); }
function relative(date) {
 if (!date || !Number.isFinite(Date.parse(date))) return 'Not scheduled';
 const secs = Math.round((Date.parse(date) - Date.now()) / 1000), abs = Math.abs(secs);
 if (abs < 45) return secs >= 0 ? 'now' : 'just now';
 const units = abs < 3600 ? [60, 'min'] : abs < 86400 ? [3600, 'hr'] : [86400, 'day'];
 const value = Math.round(abs / units[0]); return secs > 0 ? `in ${value} ${units[1]}` : `${value} ${units[1]} ago`;
}
function askToken() {
 if (requestingToken || authCanceled) return;
 requestingToken = true; $('token').value = ''; $('token-dialog').showModal(); $('token').focus();
}
$('token-form').addEventListener('submit', event => { event.preventDefault(); token = $('token').value; $('token').value = ''; requestingToken = false; authCanceled = false; $('token-dialog').close(); poll(); if (page === 'settings') loadSettings(); });
$('token-cancel').addEventListener('click', () => { requestingToken = false; authCanceled = true; $('token-dialog').close(); notice(); });
$('token-dialog').addEventListener('cancel', () => { requestingToken = false; authCanceled = true; notice(); });
async function api(path, options = {}) {
 const headers = { ...options.headers }; if (token) headers.Authorization = `Bearer ${token}`;
 const response = await fetch(path, { ...options, headers, cache: 'no-store' });
 if (response.status === 401) { token = ''; askToken(); throw new Error('Authentication required.'); }
 if (!response.ok) { let message = ''; try { message = (await response.json()).error || ''; } catch (_) {} throw new Error(message || `Request failed (${response.status}).`); }
 const body = await response.text();
 return body ? JSON.parse(body) : {};
}
function notice() {
 const n = $('notice'); n.replaceChildren(); let message = '';
 if (authCanceled) message = 'Authentication required.';
 else if (offline) message = board ? 'Daemon unreachable. Showing the last board; it may be out of date.' : 'Daemon unreachable. Start mobius outer and try again.';
 else if (runMessage) message = runMessage;
 else if (!board) message = 'Loading board…';
 else if (board.error) message = board.error;
 else if (!(board.ingesters || []).some(i => i.enabled)) message = `No ingester enabled. Check a source in ${settings?.ingester?.dir || `${settings?.config_dir || '~/.mobius'}/ingester`}/AGENTS.md to enable it.`;
 else if (board.auto_signal_inner) message = 'Automatic handoff is enabled, but it has no effect until the inner loop is built.';
 if (message) { n.className = 'notice'; n.textContent = message; if (authCanceled) { const retry = add(n, 'button', 'auth-retry', 'Enter token'); retry.addEventListener('click', () => { authCanceled = false; askToken(); }); } } else n.className = '';
}
function focusKey() { const active = document.activeElement; return active && active.dataset.focusKey; }
function restoreFocus(key) { if (!key) return; for (const n of document.querySelectorAll('[data-focus-key]')) if (n.dataset.focusKey === key) { n.focus({preventScroll:true}); break; } }
function renderBoard() {
 const key = focusKey(), mainScroll = $('main').scrollTop, detailScroll = $('details').scrollTop;
 $('statuses').replaceChildren(); $('cards').replaceChildren();
 for (const ing of board.ingesters || []) {
  const row = add($('statuses'), 'div', 'panel status');
  const field = (label, value, cls) => { const box = add(row, 'div'); add(box, 'div', 'small-label', label); add(box, 'span', cls || '', value); };
  const state = ing.state || 'waiting';
  const busy = ['fetching', 'grading'].includes(state);
  const queued = state === 'queued';
  const stateCls = busy ? 'running' : queued ? 'queued' : state === 'failed' ? 'failed' : '';
  field('INGESTER', ing.name);
  const stBox = add(row, 'div'); add(stBox, 'div', 'small-label', 'STATUS');
  const stVal = add(stBox, 'span', stateCls); add(stVal, 'span', 'dot'); stVal.append(document.createTextNode(state.replace(/^./, c => c.toUpperCase())));
  const next = add(row, 'div'); add(next, 'div', 'small-label', 'NEXT RUN'); const time = add(next, 'span', 'mono relative', relative(ing.next_run)); time.dataset.time = ing.next_run || '';
  let result = 'No runs yet'; if (ing.last_run) { const last = ing.last_run; result = `${last.status || 'unknown'} · ${last.found || 0} found · $${Number(last.cost_usd || 0).toFixed(2)}`; if (last.finished_at) result += ` · ${relative(last.finished_at)}`; }
  const lastBox = add(row, 'div'); add(lastBox, 'div', 'small-label', 'LAST RESULT'); const lastText = add(lastBox, 'span', 'mono', result); if (ing.last_run?.finished_at) { lastText.dataset.lastTime = ing.last_run.finished_at; lastText.dataset.lastPrefix = `${ing.last_run.status || 'unknown'} · ${ing.last_run.found || 0} found · $${Number(ing.last_run.cost_usd || 0).toFixed(2)}`; }
  const button = add(row, 'button', 'run', running.has(ing.name) ? 'Starting…' : 'Run now'); button.type = 'button'; button.dataset.focusKey = `run:${ing.name}`; button.disabled = !ing.enabled || busy || queued || running.has(ing.name); button.addEventListener('click', () => run(ing.name));
  if (ing.error || ing.last_run?.error) add(row, 'div', 'status-error', ing.error || ing.last_run.error);
 }
 const cards = (board.columns || []).find(c => c.id === 'outer')?.cards || []; $('count').textContent = String(cards.length); $('empty-board').textContent = cards.length ? '' : 'Nothing found yet.';
 for (const card of cards) {
  const button = add($('cards'), 'button', 'card'); button.type = 'button'; button.dataset.focusKey = `card:${card.id}`; const grade = /^P[0-3]$/.test(card.grade) ? card.grade : 'Ungraded';
  add(button, 'span', `badge ${grade.toLowerCase()}`, grade); add(button, 'div', 'card-title', card.title || 'Untitled'); add(button, 'div', 'card-meta', card.source_ref || ''); button.addEventListener('click', () => { selected = card.id; renderDetails(); });
 }
 renderDetails(); $('main').scrollTop = mainScroll; $('details').scrollTop = detailScroll; restoreFocus(key); notice();
}
function renderDetails() {
 const card = (board?.columns || []).find(c => c.id === 'outer')?.cards?.find(c => c.id === selected);
 if (!card) { $('details').hidden = true; if (selected) selected = null; return; }
 $('details').hidden = false; const d = $('detail-content'); d.replaceChildren(); add(d, 'h2', '', card.title || 'Untitled'); add(d, 'p', 'mono', card.source_ref || ''); add(d, 'h3', '', 'Description'); add(d, 'p', '', card.body || 'No description.'); add(d, 'h3', '', 'Grade'); add(d, 'p', '', `${card.grade || 'Ungraded'}${card.grade_reason ? ' · ' + card.grade_reason : ''}`);
 try { const url = new URL(card.url); if (url.protocol === 'https:' || url.protocol === 'http:') { const link = add(d, 'a', '', 'Open source ↗'); link.href = url.href; link.target = '_blank'; link.rel = 'noopener noreferrer'; link.dataset.focusKey = `source:${card.id}`; link.addEventListener('click', event => { if (window.runtime?.BrowserOpenURL) { event.preventDefault(); window.runtime.BrowserOpenURL(url.href); } }); } } catch (_) {}
}
function closeDetails() { const id = selected; selected = null; $('details').hidden = true; restoreFocus(`card:${id}`); }
$('close').addEventListener('click', closeDetails);
document.addEventListener('keydown', event => { if (event.key === 'Escape' && !$('token-dialog').open && !$('details').hidden) { event.preventDefault(); closeDetails(); } });
async function run(name) {
 const request = ++runRequest; clearTimeout(runMessageTimer); running.add(name); runMessage = ''; renderBoard();
 try { await api(`/v1/outer/ingesters/${encodeURIComponent(name)}/run`, { method:'POST', headers: { 'Content-Type':'application/json' }, body:'{}' }); if (request === runRequest) showRunMessage(`Run requested for ${name}.`, 5000); }
 catch (error) { if (request === runRequest) showRunMessage(`Could not start ${name}: ${error.message}`, 15000); }
 finally { running.delete(name); renderBoard(); poll(); }
}
function showRunMessage(message, duration) { runMessage = message; runMessageTimer = setTimeout(() => { runMessage = ''; notice(); }, duration); }
async function poll() {
 if (pollPending) return;
 pollPending = true;
 try { const data = await api('/v1/outer/board'); const json = JSON.stringify(data); offline = false; if (json !== boardJSON) { board = data; boardJSON = json; renderBoard(); } else notice(); }
 catch (error) { if (error.message !== 'Authentication required.') offline = true; notice(); }
 finally { pollPending = false; }
}
function setting(root, label, value, cls) { const row = add(root, 'div', 'setting'); add(row, 'strong', '', label); add(row, 'span', cls || 'mono', value == null || value === '' ? '—' : String(value)); }
function source(value) { return value === 'override' ? 'Your override' : 'Default'; }
function renderSettings() {
 const s = $('settings-content'); s.replaceChildren(); add(s, 'h2', '', 'General · Read only'); add(s, 'p', '', `Edit files in ${settings.config_dir || '~/.mobius'} or run "mobius settings set" to change settings. Changes apply on the next tick.`);
 const g = settings.general || {}; setting(s, 'Auto-send to inner loop', g.auto_signal_inner ? 'On · no effect until the inner loop is built' : 'Off');
 for (const [key, label] of [['grading_model','Grading model'],['http_addr','HTTP address'],['db_path','Database'],['api_token_set','API token']]) setting(s, label, key === 'api_token_set' ? (g[key] ? 'Set' : 'Not set') : g[key]);
 const ig = settings.ingester || {};
 add(s, 'h2', '', `Ingester · ${source(ig.settings_source)}`);
 setting(s, 'Harness', ig.harness);
 setting(s, 'Model', ig.model);
 setting(s, 'Schedule', ig.schedule);
 setting(s, 'Skills folder', ig.dir || `${settings.config_dir || '~/.mobius'}/ingester`);
 setting(s, 'Entry file', `AGENTS.md · ${source(ig.agents_source)}`);
 for (const ing of settings.ingesters || []) {
  add(s, 'h2', '', ing.name);
  setting(s, 'Status', ing.enabled ? 'Enabled in AGENTS.md' : 'Disabled in AGENTS.md');
  setting(s, 'File', ing.file);
  if ((ing.allowed_commands || []).length > 0) setting(s, 'Allowed commands', ing.allowed_commands.join('\n'));
  if ((ing.mcp_servers || []).length > 0) setting(s, 'MCP servers', ing.mcp_servers.join('\n'));
  if ((ing.allowed_tools || []).length > 0) setting(s, 'Allowed tools', ing.allowed_tools.join('\n'));
  if (ing.error) setting(s, 'Error', ing.error, 'mono setting-error');
  add(s, 'h3', '', `Instructions · ${source(ing.skill_source)}`);
  add(s, 'pre', '', ing.skill || '');
 }
 add(s, 'h2', '', `Grading instructions · ${source(settings.grading?.source)}`); add(s, 'pre', '', settings.grading?.text || '');
}
async function loadSettings() { if (settingsPending) return; settingsPending = true; try { const data = await api('/v1/outer/settings'); const json = JSON.stringify(data); if (json !== settingsJSON) { settings = data; settingsJSON = json; renderSettings(); notice(); } } catch (error) { if (!settings && error.message !== 'Authentication required.') $('settings-content').textContent = `Could not load settings: ${error.message}`; } finally { settingsPending = false; } }
function navigate(target) { page = target; $('loops').hidden = target !== 'loops'; $('settings').hidden = target !== 'settings'; $('page-title').textContent = target === 'loops' ? 'Loops' : 'Settings'; for (const name of ['loops','settings']) { const b = $(`${name}-nav`); b.classList.toggle('active', name === target); if (name === target) b.setAttribute('aria-current', 'page'); else b.removeAttribute('aria-current'); } if (target === 'settings') loadSettings(); }
$('loops-nav').addEventListener('click', () => navigate('loops')); $('settings-nav').addEventListener('click', () => navigate('settings'));
notice(); poll(); loadSettings(); setInterval(() => { poll(); if (page === 'settings') loadSettings(); for (const time of document.querySelectorAll('.relative')) time.textContent = relative(time.dataset.time); for (const time of document.querySelectorAll('[data-last-time]')) time.textContent = `${time.dataset.lastPrefix} · ${relative(time.dataset.lastTime)}`; }, 1000);
