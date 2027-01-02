'use strict';
const $ = id => document.getElementById(id);
const el = (tag, cls, value) => {
  const n = document.createElement(tag);
  if (cls) n.className = cls;
  if (value !== undefined) n.textContent = value;
  return n;
};
const add = (parent, tag, cls, value) => {
  const n = el(tag, cls, value);
  parent.append(n);
  return n;
};

const PROJECT_MODES = [
  { value: 'inherit', label: 'INHERIT' },
  { value: 'ingest_only', label: 'INGEST ONLY' },
  { value: 'freeze', label: 'FREEZE' },
];

let board = null, boardJSON = '', selected = null, token = '', requestingToken = false, authCanceled = false, offline = false, runMessage = '';
let page = 'loops', selectedProjectId = '', loopsExpanded = true, confirmDeleteProjectId = null, editingProjectId = '', projectBusy = false;
let settings = null, settingsJSON = '', running = new Set();
let pollPending = false, pollQueued = false, pollSeq = 0, settingsPending = false, runMessageTimer = null, runRequest = 0;

const innerNames = ['TODO', 'IN PROGRESS', 'IN REVIEW', 'READY', 'DONE'];
for (const name of innerNames) {
  const col = add($('inner'), 'section', 'panel column');
  add(col, 'div', 'column-head', name);
}

function relative(date) {
  if (!date || !Number.isFinite(Date.parse(date))) return 'Not scheduled';
  const secs = Math.round((Date.parse(date) - Date.now()) / 1000), abs = Math.abs(secs);
  if (abs < 45) return secs >= 0 ? 'now' : 'just now';
  const units = abs < 3600 ? [60, 'min'] : abs < 86400 ? [3600, 'hr'] : [86400, 'day'];
  const value = Math.round(abs / units[0]);
  return secs > 0 ? `in ${value} ${units[1]}` : `${value} ${units[1]} ago`;
}

function outerCards() {
  return (board?.columns || []).find(c => c.id === 'outer')?.cards || [];
}

function projectsOf() {
  return Array.isArray(board?.projects) ? board.projects : [];
}

function projectById(id) {
  return id ? projectsOf().find(p => p.id === id) || null : null;
}

function boardCards(projectId) {
  const target = projectId || '';
  return outerCards().filter(c => (c.project_id || '') === target);
}

function projectModeLabel(mode) {
  if (mode === 'ingest_only') return 'INGEST ONLY';
  if (mode === 'freeze') return 'FREEZE';
  return 'INHERIT';
}

function projectMonogram(name) {
  const s = String(name || '').trim();
  return s ? s.slice(0, 1).toUpperCase() : 'P';
}

function projectColorClass(project, idx) {
  const key = String(project?.id || project?.name || idx);
  let hash = 0;
  for (let i = 0; i < key.length; i++) hash = (hash * 31 + key.charCodeAt(i)) >>> 0;
  return `proj-c${hash % 5}`;
}

function repopulateInfo() {
  const rep = board?.repopulate;
  if (!rep) return { busy: false, text: '', bad: false };
  if (rep.running) return { busy: true, text: 'Repopulating…', bad: false };
  if (rep.queued) return { busy: true, text: 'Repopulate queued…', bad: false };
  if (rep.last_error) return { busy: false, text: `Repopulate error: ${rep.last_error}`, bad: true };
  if (rep.finished_at && Date.parse(rep.finished_at) > 0) {
    const moved = Number(rep.last_moved || 0);
    return { busy: false, text: `Last repopulate moved ${moved} card${moved === 1 ? '' : 's'}`, bad: false };
  }
  return { busy: false, text: '', bad: false };
}

function askToken() {
  if (requestingToken || authCanceled) return;
  requestingToken = true;
  $('token').value = '';
  $('token-dialog').showModal();
  $('token').focus();
}

$('token-form').addEventListener('submit', event => {
  event.preventDefault();
  token = $('token').value;
  $('token').value = '';
  requestingToken = false;
  authCanceled = false;
  $('token-dialog').close();
  poll(true);
  if (page === 'settings' || page === 'ingesters') loadSettings();
});
$('token-cancel').addEventListener('click', () => { requestingToken = false; authCanceled = true; $('token-dialog').close(); notice(); });
$('token-dialog').addEventListener('cancel', () => { requestingToken = false; authCanceled = true; notice(); });

async function api(path, options = {}) {
  const headers = { ...options.headers };
  if (token) headers.Authorization = `Bearer ${token}`;
  const response = await fetch(path, { ...options, headers, cache: 'no-store' });
  if (response.status === 401) {
    token = '';
    askToken();
    throw new Error('Authentication required.');
  }
  if (!response.ok) {
    let message = '';
    try { message = (await response.json()).error || ''; } catch (_) {}
    throw new Error(message || `Request failed (${response.status}).`);
  }
  const body = await response.text();
  return body ? JSON.parse(body) : {};
}

function notice() {
  const n = $('notice');
  n.replaceChildren();
  let message = '';
  if (authCanceled) message = 'Authentication required.';
  else if (offline) message = board ? 'Daemon unreachable. Showing the last board; it may be out of date.' : 'Daemon unreachable. Start mobius outer and try again.';
  else if (runMessage) message = runMessage;
  else if (!board) message = 'Loading board…';
  else if (board.error) message = board.error;
  else if (!(board.ingesters || []).some(i => i.enabled)) message = `No ingester enabled. Check a source in ${settings?.ingester?.dir || `${settings?.config_dir || '~/.mobius'}/ingester`}/AGENTS.md to enable it.`;
  else if (board.auto_signal_inner) message = 'Automatic handoff is enabled, but it has no effect until the inner loop is built.';
  if (message) {
    n.className = 'notice';
    n.textContent = message;
    if (authCanceled) {
      const retry = add(n, 'button', 'auth-retry', 'Enter token');
      retry.type = 'button';
      retry.addEventListener('click', () => { authCanceled = false; askToken(); });
    }
  } else {
    n.className = '';
  }
}

function focusKey() {
  const active = document.activeElement;
  return active && active.dataset.focusKey;
}

function restoreFocus(key) {
  if (!key) return;
  for (const n of document.querySelectorAll('[data-focus-key]')) {
    if (n.dataset.focusKey === key) {
      n.focus({ preventScroll: true });
      break;
    }
  }
}

function updateNavActive() {
  const loopsNav = $('loops-nav');
  const loopsActive = page === 'loops' && selectedProjectId === '';
  loopsNav.classList.toggle('active', loopsActive);
  if (loopsActive) loopsNav.setAttribute('aria-current', 'page');
  else loopsNav.removeAttribute('aria-current');

  for (const name of ['ingesters', 'settings']) {
    const b = $(`${name}-nav`);
    const active = page === name;
    b.classList.toggle('active', active);
    if (active) b.setAttribute('aria-current', 'page');
    else b.removeAttribute('aria-current');
  }
}

function updateHeading() {
  if (page === 'ingesters') $('page-title').textContent = 'Ingesters';
  else if (page === 'settings') $('page-title').textContent = 'Settings';
  else {
    const proj = projectById(selectedProjectId);
    $('page-title').textContent = proj ? proj.name : 'Loops';
  }
}

function renderSidebarProjects() {
  $('loops-count').textContent = String(boardCards('').length);
  const toggle = $('loops-toggle');
  toggle.textContent = loopsExpanded ? '▾' : '▸';
  toggle.setAttribute('aria-expanded', loopsExpanded ? 'true' : 'false');
  const tree = $('projects-tree');
  tree.hidden = !loopsExpanded;
  tree.replaceChildren();
  const projects = projectsOf();
  for (let i = 0; i < projects.length; i++) {
    const p = projects[i];
    const active = page === 'loops' && selectedProjectId === p.id;
    const btn = add(tree, 'button', active ? 'proj-item active' : 'proj-item');
    btn.type = 'button';
    btn.dataset.focusKey = `proj:${p.id}`;
    if (active) btn.setAttribute('aria-current', 'page');
    add(btn, 'span', `proj-badge ${projectColorClass(p, i)}`, projectMonogram(p.name));
    const meta = add(btn, 'span', 'proj-meta');
    add(meta, 'span', 'proj-name', p.name);
    if (p.mode === 'freeze' || p.mode === 'ingest_only') {
      add(meta, 'span', `proj-mode mode-${p.mode}`, projectModeLabel(p.mode));
    }
    add(btn, 'span', 'nav-count', String(boardCards(p.id).length));
    btn.addEventListener('click', () => selectProject(p.id));
  }
  updateNavActive();
}

function renderProjectBar() {
  const bar = $('project-bar');
  bar.replaceChildren();
  const proj = projectById(selectedProjectId);
  const rep = repopulateInfo();
  if (!proj && !(rep.text && (rep.busy || rep.bad))) {
    bar.hidden = true;
    return;
  }
  bar.hidden = false;
  if (!proj) {
    add(bar, 'div', rep.bad ? 'repopulate-status failed' : 'repopulate-status', rep.text);
    return;
  }

  const top = add(bar, 'div', 'project-bar-top');
  const info = add(top, 'div', 'project-info');
  add(info, 'h2', '', proj.name);
  if (proj.description) add(info, 'p', 'project-desc', proj.description);

  const controls = add(top, 'div', 'project-controls');
  const seg = add(controls, 'div', 'segmented');
  seg.setAttribute('role', 'group');
  seg.setAttribute('aria-label', 'Project mode');
  for (const m of PROJECT_MODES) {
    const active = (proj.mode || 'inherit') === m.value;
    const btn = add(seg, 'button', active ? `seg-btn active mode-${m.value}` : 'seg-btn', m.label);
    btn.type = 'button';
    btn.disabled = projectBusy;
    btn.dataset.focusKey = `mode:${proj.id}:${m.value}`;
    btn.addEventListener('click', () => updateProjectMode(proj, m.value));
  }

  const repBtn = add(controls, 'button', 'btn-secondary', rep.busy ? 'Repopulating…' : 'Repopulate');
  repBtn.type = 'button';
  repBtn.dataset.focusKey = `repop:${proj.id}`;
  repBtn.disabled = proj.mode === 'freeze' || rep.busy || projectBusy;
  repBtn.addEventListener('click', () => repopulateProject(proj));

  const editBtn = add(controls, 'button', 'btn-secondary', 'Edit');
  editBtn.type = 'button';
  editBtn.dataset.focusKey = `edit:${proj.id}`;
  editBtn.disabled = projectBusy;
  editBtn.addEventListener('click', () => openProjectDialog(proj));

  if (confirmDeleteProjectId === proj.id) {
    const confirmBtn = add(controls, 'button', 'btn-danger', 'Confirm delete');
    confirmBtn.type = 'button';
    confirmBtn.disabled = projectBusy;
    confirmBtn.addEventListener('click', () => deleteProject(proj));
    const cancelBtn = add(controls, 'button', 'btn-secondary', 'Cancel');
    cancelBtn.type = 'button';
    cancelBtn.disabled = projectBusy;
    cancelBtn.addEventListener('click', () => { confirmDeleteProjectId = null; renderProjectBar(); });
  } else {
    const delBtn = add(controls, 'button', 'btn-secondary', 'Delete');
    delBtn.type = 'button';
    delBtn.dataset.focusKey = `del:${proj.id}`;
    delBtn.disabled = projectBusy;
    delBtn.addEventListener('click', () => { confirmDeleteProjectId = proj.id; renderProjectBar(); });
  }

  if (rep.text) {
    add(bar, 'div', rep.bad ? 'repopulate-status failed' : 'repopulate-status', rep.text);
  }
}

function renderStatuses() {
  const statuses = $('statuses');
  statuses.replaceChildren();
  const list = board?.ingesters || [];
  if (!list.length) {
    add(statuses, 'div', 'panel status', board ? 'No ingesters configured.' : 'Loading ingesters…');
    return;
  }
  for (const ing of list) {
    const row = add(statuses, 'div', 'panel status');
    const field = (label, value, cls) => {
      const box = add(row, 'div');
      add(box, 'div', 'small-label', label);
      add(box, 'span', cls || '', value);
    };
    const state = ing.state || 'waiting';
    const busy = ['fetching', 'grading'].includes(state);
    const queued = state === 'queued';
    const stateCls = busy ? 'running' : queued ? 'queued' : state === 'failed' ? 'failed' : '';
    field('INGESTER', ing.name);
    const stBox = add(row, 'div');
    add(stBox, 'div', 'small-label', 'STATUS');
    const stVal = add(stBox, 'span', stateCls);
    add(stVal, 'span', 'dot');
    stVal.append(document.createTextNode(state.replace(/^./, c => c.toUpperCase())));
    const next = add(row, 'div');
    add(next, 'div', 'small-label', 'NEXT RUN');
    const time = add(next, 'span', 'mono relative', relative(ing.next_run));
    time.dataset.time = ing.next_run || '';
    let result = 'No runs yet';
    if (ing.last_run) {
      const last = ing.last_run;
      result = `${last.status || 'unknown'} · ${last.found || 0} found · $${Number(last.cost_usd || 0).toFixed(2)}`;
      if (last.finished_at) result += ` · ${relative(last.finished_at)}`;
    }
    const lastBox = add(row, 'div');
    add(lastBox, 'div', 'small-label', 'LAST RESULT');
    const lastText = add(lastBox, 'span', 'mono', result);
    if (ing.last_run?.finished_at) {
      lastText.dataset.lastTime = ing.last_run.finished_at;
      lastText.dataset.lastPrefix = `${ing.last_run.status || 'unknown'} · ${ing.last_run.found || 0} found · $${Number(ing.last_run.cost_usd || 0).toFixed(2)}`;
    }
    const button = add(row, 'button', 'run', running.has(ing.name) ? 'Starting…' : 'Run now');
    button.type = 'button';
    button.dataset.focusKey = `run:${ing.name}`;
    button.disabled = !ing.enabled || busy || queued || running.has(ing.name);
    button.addEventListener('click', () => run(ing.name));
    if (ing.error || ing.last_run?.error) add(row, 'div', 'status-error', ing.error || ing.last_run.error);
  }
}

function renderBoard() {
  const key = focusKey(), mainScroll = $('main').scrollTop, detailScroll = $('details').scrollTop;
  if (selectedProjectId && !projectById(selectedProjectId)) {
    selectedProjectId = '';
    confirmDeleteProjectId = null;
  }
  renderSidebarProjects();
  renderProjectBar();
  renderStatuses();
  updateHeading();

  $('cards').replaceChildren();
  const cards = boardCards(selectedProjectId);
  $('count').textContent = String(cards.length);
  $('empty-board').textContent = cards.length ? '' : 'Nothing found yet.';
  for (const card of cards) {
    const button = add($('cards'), 'button', 'card');
    button.type = 'button';
    button.dataset.focusKey = `card:${card.id}`;
    const grade = /^P[0-3]$/.test(card.grade) ? card.grade : 'Ungraded';
    add(button, 'span', `badge ${grade.toLowerCase()}`, grade);
    add(button, 'div', 'card-title', card.title || 'Untitled');
    add(button, 'div', 'card-meta', card.source_ref || '');
    button.addEventListener('click', () => { selected = card.id; renderDetails(); });
  }
  renderDetails();
  $('main').scrollTop = mainScroll;
  $('details').scrollTop = detailScroll;
  restoreFocus(key);
  notice();
}

function renderDetails() {
  const card = outerCards().find(c => c.id === selected);
  if (!card) {
    $('details').hidden = true;
    if (selected) selected = null;
    return;
  }
  $('details').hidden = false;
  const d = $('detail-content');
  d.replaceChildren();
  add(d, 'h2', '', card.title || 'Untitled');
  add(d, 'p', 'mono', card.source_ref || '');

  add(d, 'h3', '', 'Assign to board');
  const currentProject = projectById(card.project_id || '');
  const currentFrozen = currentProject?.mode === 'freeze';
  const select = add(d, 'select', 'board-select');
  select.setAttribute('aria-label', 'Assign to board');
  select.dataset.focusKey = `assign:${card.id}`;
  select.disabled = currentFrozen || projectBusy;
  const loopsOpt = add(select, 'option', '', 'Loops (Uncategorized)');
  loopsOpt.value = '';
  for (const p of projectsOf()) {
    const opt = add(select, 'option', '', p.mode === 'freeze' ? `${p.name} (FREEZE)` : p.name);
    opt.value = p.id;
    if (p.mode === 'freeze' && p.id !== (card.project_id || '')) opt.disabled = true;
  }
  select.value = card.project_id || '';
  select.addEventListener('change', () => assignCardProject(card.id, select.value));
  if (card.project_manual) {
    add(d, 'p', 'detail-hint', 'Manually assigned (kept during Repopulate).');
  }
  if (currentFrozen) {
    add(d, 'p', 'detail-frozen', 'This board is frozen. Change its mode from FREEZE to move cards.');
  }

  add(d, 'h3', '', 'Grade');
  add(d, 'p', '', `${card.grade || 'Ungraded'}${card.grade_reason ? ' · ' + card.grade_reason : ''}`);
  add(d, 'h3', '', 'Description');
  add(d, 'p', '', card.body || 'No description.');
  try {
    const url = new URL(card.url);
    if (url.protocol === 'https:' || url.protocol === 'http:') {
      const link = add(d, 'a', '', 'Open source ↗');
      link.href = url.href;
      link.target = '_blank';
      link.rel = 'noopener noreferrer';
      link.dataset.focusKey = `source:${card.id}`;
      link.addEventListener('click', event => {
        if (window.runtime?.BrowserOpenURL) {
          event.preventDefault();
          window.runtime.BrowserOpenURL(url.href);
        }
      });
    }
  } catch (_) {}
}

function closeDetails() {
  const id = selected;
  selected = null;
  $('details').hidden = true;
  restoreFocus(`card:${id}`);
}
$('close').addEventListener('click', closeDetails);
document.addEventListener('keydown', event => {
  if (event.key === 'Escape' && !$('token-dialog').open && !$('project-dialog').open && !$('details').hidden) {
    event.preventDefault();
    closeDetails();
  }
});

function openProjectDialog(project) {
  editingProjectId = project ? project.id : '';
  $('project-dialog-title').textContent = project ? 'Edit project' : 'Create project';
  $('project-submit').textContent = project ? 'Save' : 'Create';
  $('project-name').value = project ? (project.name || '') : '';
  $('project-description').value = project ? (project.description || '') : '';
  $('project-mode').value = project ? (project.mode || 'inherit') : 'inherit';
  $('project-form-error').hidden = true;
  $('project-form-error').textContent = '';
  $('project-dialog').showModal();
  $('project-name').focus();
}

$('create-project-btn').addEventListener('click', () => openProjectDialog(null));
$('project-cancel').addEventListener('click', () => $('project-dialog').close());
$('project-form').addEventListener('submit', async event => {
  event.preventDefault();
  const name = $('project-name').value.trim();
  const description = $('project-description').value;
  const mode = $('project-mode').value || 'inherit';
  const errEl = $('project-form-error');
  if (!name) {
    errEl.textContent = 'Project name is required.';
    errEl.hidden = false;
    return;
  }
  errEl.hidden = true;
  $('project-submit').disabled = true;
  try {
    if (editingProjectId) {
      await api(`/v1/outer/projects/${encodeURIComponent(editingProjectId)}`, {
        method: 'PATCH',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name, description, mode }),
      });
      showRunMessage(`Updated project ${name}.`, 5000);
    } else {
      const created = await api('/v1/outer/projects', {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ name, description, mode }),
      });
      if (created?.id) {
        page = 'loops';
        selectedProjectId = created.id;
        $('loops').hidden = false;
        $('ingesters').hidden = true;
        $('settings').hidden = true;
      }
      showRunMessage(`Created project ${name}.`, 5000);
    }
    $('project-dialog').close();
    poll(true);
  } catch (error) {
    errEl.textContent = error.message;
    errEl.hidden = false;
  } finally {
    $('project-submit').disabled = false;
  }
});

async function updateProjectMode(project, mode) {
  if (!project || project.mode === mode || projectBusy) return;
  projectBusy = true;
  confirmDeleteProjectId = null;
  renderProjectBar();
  try {
    await api(`/v1/outer/projects/${encodeURIComponent(project.id)}`, {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ mode }),
    });
    showRunMessage(`${project.name} set to ${projectModeLabel(mode)}.`, 5000);
  } catch (error) {
    showRunMessage(`Could not update ${project.name}: ${error.message}`, 15000);
  } finally {
    projectBusy = false;
    renderProjectBar();
    poll(true);
  }
}

async function deleteProject(project) {
  if (!project || projectBusy) return;
  projectBusy = true;
  confirmDeleteProjectId = null;
  renderProjectBar();
  try {
    await api(`/v1/outer/projects/${encodeURIComponent(project.id)}`, { method: 'DELETE' });
    if (selectedProjectId === project.id) selectedProjectId = '';
    selected = null;
    showRunMessage(`Deleted project ${project.name}. Cards returned to Loops.`, 5000);
  } catch (error) {
    showRunMessage(`Could not delete ${project.name}: ${error.message}`, 15000);
  } finally {
    projectBusy = false;
    renderProjectBar();
    poll(true);
  }
}

async function repopulateProject(project) {
  if (!project || project.mode === 'freeze' || projectBusy) return;
  projectBusy = true;
  renderProjectBar();
  try {
    await api(`/v1/outer/projects/${encodeURIComponent(project.id)}/repopulate`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    });
    showRunMessage(`Repopulate queued for ${project.name}.`, 5000);
  } catch (error) {
    showRunMessage(`Could not repopulate ${project.name}: ${error.message}`, 15000);
  } finally {
    projectBusy = false;
    renderProjectBar();
    poll(true);
  }
}

async function assignCardProject(cardId, projectId) {
  if (!cardId || projectBusy) return;
  projectBusy = true;
  renderDetails();
  try {
    await api(`/v1/outer/cards/${encodeURIComponent(cardId)}/project`, {
      method: 'PATCH',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ project_id: projectId }),
    });
    const targetName = projectId ? (projectById(projectId)?.name || projectId) : 'Loops';
    showRunMessage(`Assigned card to ${targetName}.`, 5000);
  } catch (error) {
    showRunMessage(`Could not assign card: ${error.message}`, 15000);
  } finally {
    projectBusy = false;
    renderDetails();
    poll(true);
  }
}

async function run(name) {
  const request = ++runRequest;
  clearTimeout(runMessageTimer);
  running.add(name);
  runMessage = '';
  renderStatuses();
  try {
    await api(`/v1/outer/ingesters/${encodeURIComponent(name)}/run`, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: '{}',
    });
    if (request === runRequest) showRunMessage(`Run requested for ${name}.`, 5000);
  } catch (error) {
    if (request === runRequest) showRunMessage(`Could not start ${name}: ${error.message}`, 15000);
  } finally {
    running.delete(name);
    renderStatuses();
    poll(true);
  }
}

function showRunMessage(message, duration) {
  clearTimeout(runMessageTimer);
  runMessage = message;
  notice();
  runMessageTimer = setTimeout(() => { runMessage = ''; notice(); }, duration);
}

async function poll(force = false) {
  if (force) pollSeq++;
  if (pollPending) {
    if (force) pollQueued = true;
    return;
  }
  pollPending = true;
  const seq = ++pollSeq;
  try {
    const data = await api('/v1/outer/board');
    if (seq !== pollSeq) return;
    const json = JSON.stringify(data);
    offline = false;
    if (json !== boardJSON) {
      board = data;
      boardJSON = json;
      renderBoard();
    } else {
      notice();
    }
  } catch (error) {
    if (seq !== pollSeq) return;
    if (error.message !== 'Authentication required.') offline = true;
    notice();
  } finally {
    pollPending = false;
    if (pollQueued) {
      pollQueued = false;
      poll();
    }
  }
}

function setting(root, label, value, cls) {
  const row = add(root, 'div', 'setting');
  add(row, 'strong', '', label);
  add(row, 'span', cls || 'mono', value == null || value === '' ? '—' : String(value));
}

function source(value) {
  return value === 'override' ? 'Your override' : 'Default';
}

async function copyPath(path, btn) {
  try {
    if (!navigator.clipboard || typeof navigator.clipboard.writeText !== 'function') {
      throw new Error('Clipboard unavailable');
    }
    await navigator.clipboard.writeText(path);
    const orig = btn.dataset.origLabel || btn.textContent;
    btn.dataset.origLabel = orig;
    btn.textContent = 'Copied';
    clearTimeout(Number(btn.dataset.copyTimer || 0));
    btn.dataset.copyTimer = String(setTimeout(() => {
      btn.textContent = orig;
    }, 1500));
  } catch (_) {
    showRunMessage(`Path: ${path}`, 6000);
  }
}

function settingWithCopy(root, label, displayValue, copyValue, key) {
  const row = add(root, 'div', 'setting setting-with-action');
  add(row, 'strong', '', label);
  const valRow = add(row, 'div', 'setting-value-row');
  add(valRow, 'span', 'mono', displayValue == null || displayValue === '' ? '—' : String(displayValue));
  if (copyValue) {
    const btn = add(valRow, 'button', 'btn-secondary copy-btn', 'Copy path');
    btn.type = 'button';
    btn.dataset.focusKey = key;
    btn.addEventListener('click', () => copyPath(copyValue, btn));
  }
}

function renderIngesterSkills() {
  const root = $('ingester-skills');
  root.replaceChildren();
  if (!settings) {
    add(root, 'p', '', 'Loading ingester skills…');
    return;
  }
  const ig = settings.ingester || {};
  const dir = String(ig.dir || `${settings.config_dir || '~/.mobius'}/ingester`).replace(/\/+$/, '');
  const agentsPath = `${dir}/AGENTS.md`;
  add(root, 'h2', '', 'Skills');
  add(root, 'p', 'skills-hint', 'Edit skill files locally or run "mobius ingester open <name>" to open them.');
  settingWithCopy(root, 'Skills folder', dir, dir, 'copy:skills-dir');
  settingWithCopy(root, 'Entry file', `${agentsPath} · ${source(ig.agents_source)}`, agentsPath, 'copy:agents');
  const cards = add(root, 'div', 'ingester-cards');
  for (const ing of settings.ingesters || []) {
    const card = add(cards, 'div', 'ingester-card');
    const head = add(card, 'div', 'ingester-card-head');
    const title = add(head, 'div', 'ingester-card-title');
    add(title, 'h3', '', ing.name);
    add(title, 'span', ing.enabled ? 'ingester-badge enabled' : 'ingester-badge disabled', ing.enabled ? 'Enabled' : 'Disabled');
    const filePath = ing.file ? `${dir}/${ing.file}` : '';
    if (filePath) {
      const copyBtn = add(head, 'button', 'btn-secondary copy-btn', 'Copy path');
      copyBtn.type = 'button';
      copyBtn.dataset.focusKey = `copy:ingester:${ing.name}`;
      copyBtn.addEventListener('click', () => copyPath(filePath, copyBtn));
    }
    setting(card, 'File', filePath || ing.file);
    if ((ing.allowed_commands || []).length > 0) setting(card, 'Allowed commands', ing.allowed_commands.join('\n'));
    if ((ing.mcp_servers || []).length > 0) setting(card, 'MCP servers', ing.mcp_servers.join('\n'));
    if ((ing.allowed_tools || []).length > 0) setting(card, 'Allowed tools', ing.allowed_tools.join('\n'));
    if (ing.error) setting(card, 'Error', ing.error, 'mono setting-error');
  }
}

function renderSettings() {
  const s = $('settings-content');
  s.replaceChildren();
  add(s, 'h2', '', 'General · Read only');
  add(s, 'p', '', `Edit files in ${settings.config_dir || '~/.mobius'} or run "mobius settings set" to change settings. Changes apply on the next tick.`);
  const g = settings.general || {};
  setting(s, 'Auto-send to inner loop', g.auto_signal_inner ? 'On · no effect until the inner loop is built' : 'Off');
  for (const [key, label] of [['grading_model', 'Grading model'], ['http_addr', 'HTTP address'], ['db_path', 'Database'], ['api_token_set', 'API token']]) {
    setting(s, label, key === 'api_token_set' ? (g[key] ? 'Set' : 'Not set') : g[key]);
  }
  const ig = settings.ingester || {};
  add(s, 'h2', '', `Ingester · ${source(ig.settings_source)}`);
  setting(s, 'Harness', ig.harness);
  setting(s, 'Model', ig.model);
  setting(s, 'Schedule', ig.schedule);
  add(s, 'h2', '', `Grading instructions · ${source(settings.grading?.source)}`);
  add(s, 'pre', '', settings.grading?.text || '');
}

async function loadSettings() {
  if (settingsPending) return;
  settingsPending = true;
  try {
    const data = await api('/v1/outer/settings');
    const json = JSON.stringify(data);
    if (json !== settingsJSON) {
      settings = data;
      settingsJSON = json;
      renderSettings();
      renderIngesterSkills();
      notice();
    }
  } catch (error) {
    if (!settings && error.message !== 'Authentication required.') {
      $('settings-content').textContent = `Could not load settings: ${error.message}`;
      $('ingester-skills').textContent = `Could not load ingester skills: ${error.message}`;
    }
  } finally {
    settingsPending = false;
  }
}

function selectProject(projectId) {
  selectedProjectId = projectId || '';
  confirmDeleteProjectId = null;
  selected = null;
  navigate('loops');
  if (board) renderBoard();
}

function navigate(target) {
  page = target;
  $('loops').hidden = target !== 'loops';
  $('ingesters').hidden = target !== 'ingesters';
  $('settings').hidden = target !== 'settings';
  if (target !== 'loops') {
    selected = null;
    $('details').hidden = true;
  }
  updateHeading();
  updateNavActive();
  if (board) renderSidebarProjects();
  if (target === 'settings' || target === 'ingesters') loadSettings();
}

$('loops-toggle').addEventListener('click', () => {
  loopsExpanded = !loopsExpanded;
  renderSidebarProjects();
});
$('loops-nav').addEventListener('click', () => selectProject(''));
$('ingesters-nav').addEventListener('click', () => navigate('ingesters'));
$('settings-nav').addEventListener('click', () => navigate('settings'));

notice();
poll();
loadSettings();
setInterval(() => {
  poll();
  if (page === 'settings' || page === 'ingesters') loadSettings();
  for (const time of document.querySelectorAll('.relative')) time.textContent = relative(time.dataset.time);
  for (const time of document.querySelectorAll('[data-last-time]')) time.textContent = `${time.dataset.lastPrefix} · ${relative(time.dataset.lastTime)}`;
}, 1000);
