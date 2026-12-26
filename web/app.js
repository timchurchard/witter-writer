'use strict';
// Zero-build UI. All untrusted text (documents, transcripts, LLM output) is
// written with textContent, never innerHTML.

const $ = (id) => document.getElementById(id);
const state = { user: localStorage.getItem('user') || 'default', active: null, home: true, shuffle: 0, answering: null, current: null, editing: null, docs: [], dirs: [], bin: [], questions: [], binView: null, binOpen: false, recording: null };

// ---- API ----
// Every request carries X-User-ID from the selector. It separates workspaces on
// this machine; it is not authentication.
async function api(path, opts = {}) {
  const headers = Object.assign({ 'X-User-ID': state.user }, opts.headers || {});
  const res = await fetch(path, Object.assign({}, opts, { headers }));
  if (!res.ok) {
    let msg = res.statusText;
    try { msg = (await res.json()).error || msg; } catch (_) {}
    throw new Error(msg);
  }
  return res;
}
const apiJSON = async (path, opts) => (await api(path, opts)).json();

// <audio> cannot send headers, so fetch the clip and play it from a blob URL.
async function audioEl(id, autoplay) {
  const blob = await (await api('/api/audio/' + encodeURIComponent(id))).blob();
  const a = document.createElement('audio');
  a.controls = true;
  a.src = URL.createObjectURL(blob);
  if (autoplay) a.play().catch(() => { /* autoplay blocked: user can press play */ });
  return a;
}

const el = (tag, props = {}, ...kids) => {
  const n = document.createElement(tag);
  for (const [k, v] of Object.entries(props)) {
    if (k === 'text') n.textContent = v;
    else if (k === 'class') n.className = v;
    else if (k.startsWith('on')) n.addEventListener(k.slice(2), v);
    else n.setAttribute(k, v);
  }
  kids.flat().forEach((c) => c != null && n.append(c));
  return n;
};

// ---- workspace / tree ----
async function loadWorkspace() {
  $('user').value = state.user;
  const { docs, dirs } = await apiJSON('/api/docs');
  state.docs = docs.map((d) => d.path);
  state.dirs = dirs || [];
  await loadBin();
  loadQuestions();
  if (!state.docs.includes(state.active)) {
    state.active = state.docs.includes('book/chapter_05.md') ? 'book/chapter_05.md' : state.docs[0];
  }
  if (state.home) await openHome(); else await openDoc(state.active);
  if (!$('view-layers').hidden) await loadLayers();
}

async function loadBin() {
  state.bin = (await apiJSON('/api/trash')).docs;
}

const docURL = (base, path) => base + path.split('/').map(encodeURIComponent).join('/');

function renderTree(flashPaths = []) {
  const tree = $('tree');
  tree.replaceChildren();
  const home = el('button', { class: 'doc-btn', text: 'Home', onclick: () => openHome() });
  if (state.home) home.setAttribute('aria-current', 'true');
  tree.append(home);
  const groups = { '': [] };
  const addDir = (d) => {
    // A folder implies all its parents.
    for (let i = d.indexOf('/'); ; i = d.indexOf('/', i + 1)) {
      const part = i < 0 ? d : d.slice(0, i);
      groups[part] ||= [];
      if (i < 0) break;
    }
  };
  for (const d of state.dirs) addDir(d);
  for (const p of state.docs) {
    const dir = p.includes('/') ? p.slice(0, p.lastIndexOf('/')) : '';
    if (dir) addDir(dir);
    groups[dir].push(p);
  }
  for (const dir of Object.keys(groups).sort()) {
    if (dir) {
      tree.append(el('div', { class: 'folder' },
        el('span', { text: dir + '/' }),
        el('span', { class: 'folder-actions' },
        el('button', { class: 'add-in', type: 'button', text: '⤓', title: 'Export ' + dir + '/', 'aria-label': 'Export ' + dir + '/', onclick: () => openExport('folder', dir) }),
        el('button', { class: 'add-in', type: 'button', text: '+', title: 'New document in ' + dir, 'aria-label': 'New document in ' + dir, onclick: () => openAddForm('doc', dir + '/index.md') }))));
      if (!groups[dir].length && !Object.keys(groups).some((o) => o.startsWith(dir + '/'))) {
        tree.append(el('div', { class: 'empty', text: '(empty)' }));
      }
    }
    for (const p of groups[dir]) {
      const b = el('button', { class: 'doc-btn', text: p.split('/').pop(), title: p, onclick: () => openDoc(p) });
      if (!state.home && !state.binView && p === state.active) b.setAttribute('aria-current', 'true');
      if (flashPaths.includes(p)) b.classList.add('flash');
      const del = el('button', { class: 'row-del', type: 'button', text: '🗑', title: 'Delete ' + p, 'aria-label': 'Delete ' + p, onclick: () => deleteDoc(p) });
      tree.append(el('div', { class: 'row' }, b, del));
    }
  }
  renderBin(tree);
}

// ---- deleted documents (bin): view, restore or delete forever; never edited ----
function renderBin(tree) {
  const bin = el('div', { class: 'bin' });
  const head = el('button', { class: 'bin-head', type: 'button', 'aria-expanded': String(state.binOpen),
    text: `${state.binOpen ? '▾' : '▸'} Deleted (${state.bin.length})`,
    onclick: () => { state.binOpen = !state.binOpen; renderTree(); } });
  bin.append(head);
  if (state.binOpen) {
    if (!state.bin.length) bin.append(el('div', { class: 'empty', text: '(nothing deleted)' }));
    for (const { path } of state.bin) {
      const name = el('button', { class: 'doc-btn', text: path.split('/').pop(), title: path, onclick: () => viewBinDoc(path) });
      if (state.binView === path) name.setAttribute('aria-current', 'true');
      bin.append(el('div', { class: 'bin-item' }, name,
        el('div', { class: 'bin-actions' },
          el('button', { type: 'button', text: 'View', onclick: () => viewBinDoc(path) }),
          el('button', { type: 'button', text: 'Restore', onclick: () => restoreDoc(path) }),
          el('button', { type: 'button', class: 'danger', text: 'Delete forever', onclick: () => purgeDoc(path) }))));
    }
  }
  tree.append(bin);
}

async function deleteDoc(path) {
  if (state.editing && state.editing.path === path) {
    if (editorDirty() && !confirm('Delete this document? Your unsaved changes will be lost.')) return;
    stopEditing();
  } else if (editorBlocksLeaving()) return;
  try {
    await api(docURL('/api/docs/', path), { method: 'DELETE' });
    await refreshTreeAndHome();
    state.binOpen = true;
    if (!state.home && state.active === path) await openHome(); else renderTree();
    if (state.home) loadHome();
  } catch (err) {
    alert('Could not delete: ' + err.message);
  }
}

async function viewBinDoc(path) {
  if (editorBlocksLeaving()) return;
  try {
    const d = await apiJSON(docURL('/api/trash/', path));
    stopReading();
    state.binView = path;
    state.home = false;
    state.current = null;
    if (!$('view-layers').hidden) loadLayers();
    $('home').hidden = true;
    $('doc-actions').hidden = true;
    $('doc').hidden = false;
    $('active-path').textContent = path + ' (deleted)';
    renderTree();
    renderDoc(d);
    $('doc').prepend(el('div', { class: 'bin-banner' },
      el('span', { text: 'This document is deleted. It is read-only.' }),
      el('button', { type: 'button', text: 'Restore', onclick: () => restoreDoc(path) }),
      el('button', { type: 'button', class: 'danger', text: 'Delete forever', onclick: () => purgeDoc(path) })));
  } catch (err) {
    alert('Could not open: ' + err.message);
  }
}

async function restoreDoc(path) {
  try {
    await api('/api/restore', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ path }) });
    state.binView = null;
    await refreshTreeAndHome();
    await openDoc(path);
  } catch (err) {
    alert('Could not restore: ' + err.message);
  }
}

async function purgeDoc(path) {
  if (!confirm(`Permanently delete ${path}? This cannot be undone.`)) return;
  try {
    await api(docURL('/api/trash/', path), { method: 'DELETE' });
    const wasViewing = state.binView === path;
    await refreshTreeAndHome();
    if (wasViewing) { state.binView = null; await openHome(); }
  } catch (err) {
    alert('Could not delete: ' + err.message);
  }
}

// ---- editing (saved as a rewrite_doc event) ----
const stripMarkers = (body) => body.replace(/[ \t]*<!--[\s\S]*?-->[ \t]*/g, '').replace(/\n{3,}/g, '\n\n').trim();
const editorDirty = () => !!state.editing && $('editor-text').value !== state.editing.original;

function setEditorStatus(msg, isError, action) {
  const box = $('editor-status');
  box.className = isError ? 'error' : '';
  box.replaceChildren(document.createTextNode(msg));
  if (action) box.append(el('button', { type: 'button', text: action.label, onclick: action.run }));
}

// Navigating away from an edit with unsaved changes is refused, not silently discarded.
function editorBlocksLeaving() {
  if (!editorDirty()) { if (state.editing) stopEditing(); return false; }
  setEditorStatus('Save or cancel your changes before leaving this document.', true);
  return true;
}

// ---- read aloud (browser speech synthesis; nothing is sent to the server) ----
const canSpeak = 'speechSynthesis' in window;
let reading = 0; // bumped on every start/stop so late callbacks from a cancelled read are ignored

function setReadBtn(on) {
  const b = $('read-btn');
  b.textContent = on ? 'Stop' : 'Read aloud';
  b.setAttribute('aria-pressed', String(on));
}

// Plain speakable chunks: markdown syntax and provenance markers removed, one
// chunk per paragraph, long paragraphs split at sentence ends (engines cut off
// very long utterances).
function speechChunks(body) {
  const plain = stripMarkers(body)
    .replace(/```[\s\S]*?```/g, ' ')
    .replace(/!?\[([^\]]*)\]\([^)]*\)/g, '$1')
    .replace(/^\s{0,3}#{1,6}\s+/gm, '')
    .replace(/^\s*(?:[-*+]|\d+[.)])\s+(?:\[[ xX]\]\s+)?/gm, '')
    .replace(/[*_`>~]+/g, '');
  const out = [];
  for (const para of plain.split(/\n{2,}|\n(?=\S)/)) {
    const text = para.replace(/\s+/g, ' ').trim();
    if (!text) continue;
    let cur = '';
    for (const sentence of text.match(/[^.!?]+[.!?]*\s*/g) || [text]) {
      if (cur && cur.length + sentence.length > 220) { out.push(cur.trim()); cur = ''; }
      cur += sentence;
    }
    if (cur.trim()) out.push(cur.trim());
  }
  return out;
}

function stopReading() {
  reading++;
  if (canSpeak) speechSynthesis.cancel();
  setReadBtn(false);
}

function startReading() {
  if (!canSpeak || !state.current) return;
  const parts = speechChunks(state.current.body);
  if (!parts.length) return;
  const token = ++reading;
  speechSynthesis.cancel();
  setReadBtn(true);
  parts.forEach((text, i) => {
    const u = new SpeechSynthesisUtterance(text);
    const done = () => { if (token === reading && (i === parts.length - 1 || u.failed)) setReadBtn(false); };
    u.onend = done;
    u.onerror = () => { u.failed = true; done(); };
    speechSynthesis.speak(u);
  });
}

if (canSpeak) $('read-btn').addEventListener('click', () => ($('read-btn').getAttribute('aria-pressed') === 'true' ? stopReading() : startReading()));
else $('read-btn').hidden = true;
window.addEventListener('pagehide', () => canSpeak && speechSynthesis.cancel());

function startEditing() {
  if (!state.current || state.editing) return;
  if (sel) closeSel();
  stopReading();
  const text = stripMarkers(state.current.body);
  state.editing = { path: state.current.path, hash: state.current.hash, original: text };
  $('editor-text').value = text;
  setEditorStatus('');
  $('doc').hidden = true;
  $('doc-actions').hidden = true;
  $('editor').hidden = false;
  $('editor-text').focus();
}

function stopEditing() {
  state.editing = null;
  $('editor').hidden = true;
  setEditorStatus('');
  if (!state.home) { $('doc').hidden = false; $('doc-actions').hidden = false; }
}

async function saveEditing() {
  if (!state.editing) return;
  const { path, hash } = state.editing;
  $('editor-save').disabled = true;
  try {
    const d = await apiJSON('/api/docs/' + path.split('/').map(encodeURIComponent).join('/'), {
      method: 'PUT', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ text: $('editor-text').value, base_hash: hash }),
    });
    stopEditing();
    state.current = d;
    renderDoc(d);
    if (!d.unchanged) await refreshTreeAndHome();
  } catch (err) {
    const stale = /changed while you were editing/.test(err.message);
    setEditorStatus(err.message, true, stale ? {
      label: 'Discard my edit and reload',
      run: () => { stopEditing(); openDoc(path); },
    } : null);
  } finally {
    $('editor-save').disabled = false;
  }
}

async function refreshTreeAndHome() {
  const { docs, dirs } = await apiJSON('/api/docs');
  state.docs = docs.map((d) => d.path);
  state.dirs = dirs || [];
  await loadBin();
  renderTree();
}


// ---- selection tools: highlight text to reword, expand, shorten, explain or chat ----
// Nothing is saved until the writer accepts a suggestion. In the document view
// the server finds the passage and records one edit; in the editor, accepting
// only changes the draft, and Save works as usual.
const SEL_TOOLS = [['reword', 'Reword'], ['expand', 'Expand'], ['shorten', 'Shorten'], ['explain', 'Explain'], ['chat', 'Chat']];
let sel = null; // { id, source, text, before, after, start, end, rect, tool, instruction, phase, result, error, note }
let selSeq = 0;

function readDocSelection() {
  const s = window.getSelection();
  if (!s || s.rangeCount === 0 || s.isCollapsed) return null;
  const range = s.getRangeAt(0);
  const root = $('doc');
  if (root.hidden || !root.contains(range.startContainer) || !root.contains(range.endContainer)) return null;
  const text = s.toString().replace(/^[☐☑]\s+/, '').trim(); // the checkbox glyph is not in the source
  if (text.length < 3) return null;
  const block = (n) => (n.nodeType === 1 ? n : n.parentElement).closest('p,li,h1,h2,h3');
  const sb = block(range.startContainer), eb = block(range.endContainer);
  let before = '', after = '';
  if (sb) { const r = document.createRange(); r.selectNodeContents(sb); r.setEnd(range.startContainer, range.startOffset); before = r.toString().slice(-40); }
  if (eb) { const r = document.createRange(); r.selectNodeContents(eb); r.setStart(range.endContainer, range.endOffset); after = r.toString().slice(0, 40); }
  return { source: 'doc', text, before, after, rect: range.getBoundingClientRect() };
}

function readEditorSelection(anchor) {
  const ta = $('editor-text');
  const { selectionStart: a, selectionEnd: b, value } = ta;
  if (b - a < 3 || !value.slice(a, b).trim()) return null;
  return { source: 'editor', text: value.slice(a, b), before: value.slice(Math.max(0, a - 40), a), after: value.slice(b, b + 40), start: a, end: b, rect: anchor.getBoundingClientRect() };
}

const selPath = () => (sel.source === 'editor' ? state.editing && state.editing.path : state.active);

function closeSel() {
  sel = null;
  const pop = $('sel-pop');
  pop.hidden = true;
  pop.replaceChildren();
}

function openSel(s, phase = 'pick', extra = {}) {
  sel = Object.assign({ id: ++selSeq, instruction: '', phase, tool: null }, s, extra);
  renderSel();
  positionSel();
}

function renderSel() {
  const pop = $('sel-pop');
  pop.hidden = false;
  const busy = sel.phase === 'busy';
  const bar = el('div', { class: 'sel-tools', role: 'toolbar', 'aria-label': 'Selection tools' });
  if (sel.text) {
    for (const [t, label] of SEL_TOOLS) {
      const b = el('button', { type: 'button', text: label, class: sel.tool === t ? 'on' : '' });
      b.disabled = busy;
      b.addEventListener('click', () => pickTool(t));
      bar.append(b);
    }
  }
  const close = el('button', { type: 'button', class: 'sel-close', 'aria-label': 'Close selection tools', text: '×' });
  close.addEventListener('click', closeSel);
  bar.append(close);
  const kids = [bar];

  if (sel.phase === 'chat') {
    const input = el('input', { type: 'text', id: 'sel-instruction', maxlength: '500', placeholder: 'What should I do with this passage?', 'aria-label': 'What should I do with this passage?' });
    input.value = sel.instruction;
    const go = el('button', { type: 'submit', class: 'primary', text: 'Go' });
    const form = el('form', { class: 'sel-chat' }, input, go);
    form.addEventListener('submit', (e) => {
      e.preventDefault();
      sel.instruction = input.value.trim();
      if (sel.instruction) runTool();
    });
    kids.push(form);
  }
  if (busy) kids.push(el('div', { class: 'sel-body', role: 'status', text: 'Thinking…' }));
  if (sel.phase === 'error') kids.push(el('div', { class: 'sel-body', role: 'alert' }, el('p', { class: 'sel-error', text: sel.error }), selErrorAction()));
  if (sel.phase === 'done') kids.push(el('div', { class: 'sel-body', role: 'status', text: sel.note }));
  if (sel.phase === 'result') kids.push(renderSelResult());
  pop.replaceChildren(...kids);
  if (sel.phase === 'chat') $('sel-instruction').focus();
}

// A stale or missing passage cannot be fixed from here: offer to reload.
function selErrorAction() {
  if (!sel.reload || sel.source === 'editor') return null;
  const b = el('button', { type: 'button', text: 'Reload the document' });
  b.addEventListener('click', () => { const p = state.active; closeSel(); openDoc(p); });
  return el('div', { class: 'sel-actions' }, b);
}

function renderSelResult() {
  const r = sel.result;
  const box = el('div', { class: 'sel-body', 'aria-live': 'polite' });
  const actions = el('div', { class: 'sel-actions' });
  const btn = (text, fn, cls) => { const b = el('button', { type: 'button', text, class: cls || '' }); b.addEventListener('click', fn); actions.append(b); return b; };
  if (r.kind === 'replace') {
    box.append(
      el('div', { class: 'sel-label', text: 'Before' }), el('blockquote', { class: 'sel-old', text: sel.text }),
      el('div', { class: 'sel-label', text: 'After' }), el('blockquote', { class: 'sel-new', text: r.text }));
    btn('Accept', acceptSel, 'primary');
    btn('Try again', runTool);
    btn('Discard', closeSel);
  } else {
    box.append(el('p', { text: r.text }));
    btn('Save as note', saveSelNote);
    if (canSpeak) btn('Read aloud', () => { speechSynthesis.cancel(); speechSynthesis.speak(new SpeechSynthesisUtterance(r.text)); });
    btn('Done', closeSel);
  }
  box.append(actions);
  if (sel.error) box.append(el('p', { class: 'sel-error', role: 'alert', text: sel.error }));
  return box;
}

function selFail(err) {
  const msg = err.message || String(err);
  sel.phase = sel.result ? 'result' : 'error';
  sel.error = msg;
  sel.reload = /document changed|no longer in the document/.test(msg);
  if (sel.reload) sel.phase = 'error';
  renderSel();
}

function pickTool(tool) {
  if (!sel || sel.phase === 'busy') return;
  sel.tool = tool;
  sel.error = null;
  sel.result = null;
  if (tool === 'chat') { sel.phase = 'chat'; renderSel(); return; }
  sel.instruction = '';
  runTool();
}

async function runTool() {
  const id = sel.id;
  sel.phase = 'busy';
  sel.error = null;
  renderSel();
  try {
    const out = await apiJSON('/api/selection', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        path: selPath(), tool: sel.tool, selection: sel.text, before: sel.before, after: sel.after, instruction: sel.instruction,
        base_hash: sel.source === 'doc' && state.current ? state.current.hash : '', draft: sel.source === 'editor',
      }),
    });
    if (!sel || sel.id !== id) return; // closed or replaced while waiting
    sel.result = out;
    sel.phase = 'result';
    renderSel();
  } catch (err) {
    if (sel && sel.id === id) { sel.result = null; selFail(err); }
  }
}

async function acceptSel() {
  const id = sel.id, r = sel.result;
  if (sel.source === 'editor') {
    const ta = $('editor-text');
    if (ta.value.slice(sel.start, sel.end) !== sel.text) { sel.error = 'The text changed since you selected it. Select it again.'; renderSel(); return; }
    ta.value = ta.value.slice(0, sel.start) + r.text + ta.value.slice(sel.end);
    ta.focus();
    ta.setSelectionRange(sel.start, sel.start + r.text.length);
    closeSel();
    setEditorStatus('Suggestion applied to your draft. Save to keep it.');
    return;
  }
  sel.phase = 'busy';
  renderSel();
  try {
    const d = await apiJSON('/api/selection/apply', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({
        path: sel.path || state.active, tool: sel.tool, selection: sel.text, before: sel.before, after: sel.after,
        replacement: r.text, instruction: sel.instruction, base_hash: r.base_hash,
      }),
    });
    if (state.active === d.path) { state.current = d; renderDoc(d); }
    window.getSelection().removeAllRanges();
    if (sel && sel.id === id) closeSel();
    refreshTreeAndHome().catch(() => {});
  } catch (err) {
    if (sel && sel.id === id) selFail(err);
  }
}

async function saveSelNote() {
  const id = sel.id, text = sel.result.text;
  sel.phase = 'busy';
  renderSel();
  try {
    const d = await apiJSON('/api/selection/note', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path: selPath(), text, instruction: sel.instruction }),
    });
    if (sel && sel.source === 'doc' && state.active === d.path) { state.current = d; renderDoc(d); }
    if (sel && sel.id === id) { sel.phase = 'done'; sel.note = 'Saved to the editorial notes.'; renderSel(); }
  } catch (err) {
    if (sel && sel.id === id) { sel.phase = 'result'; selFail(err); }
  }
}

function positionSel() {
  const pop = $('sel-pop');
  if (window.innerWidth < 700 || !sel.rect) { pop.classList.add('sheet'); pop.style.left = pop.style.top = ''; return; }
  pop.classList.remove('sheet');
  const w = pop.offsetWidth, h = pop.offsetHeight, r = sel.rect;
  const left = Math.min(Math.max(8, r.left), Math.max(8, window.innerWidth - w - 8));
  let top = r.bottom + 8;
  if (top + h > window.innerHeight - 8) top = Math.max(8, r.top - h - 8);
  pop.style.left = left + 'px';
  pop.style.top = top + 'px';
}

// Show the bar when a stable selection exists in the document view.
let selTimer = 0, mouseIsDown = false;
function onSelectionSettled() {
  if (mouseIsDown || (sel && sel.phase !== 'pick')) return;
  const s = state.home || state.binView || state.editing ? null : readDocSelection();
  if (!s) { if (sel && sel.source === 'doc') closeSel(); return; }
  if (sel && sel.text === s.text && sel.before === s.before) return;
  openSel(s);
}
document.addEventListener('selectionchange', () => { clearTimeout(selTimer); selTimer = setTimeout(onSelectionSettled, 300); });
document.addEventListener('mousedown', (e) => {
  mouseIsDown = true;
  if (sel && sel.phase !== 'busy' && sel.phase !== 'result' && !$('sel-pop').contains(e.target)) closeSel();
});
document.addEventListener('mouseup', () => { mouseIsDown = false; clearTimeout(selTimer); selTimer = setTimeout(onSelectionSettled, 0); });
document.addEventListener('keydown', (e) => { if (e.key === 'Escape' && sel) { closeSel(); } });
window.addEventListener('scroll', () => { if (sel && sel.phase === 'pick') closeSel(); }, true);
// Keep the text selected while a button in the panel is pressed.
$('sel-pop').addEventListener('mousedown', (e) => { if (!e.target.closest('input')) e.preventDefault(); });

$('editor-sel').addEventListener('click', () => {
  const s = readEditorSelection($('editor-sel'));
  if (s) openSel(s);
  else openSel({ rect: $('editor-sel').getBoundingClientRect() }, 'error', { error: 'Select a few words in the editor first.' });
});


// ---- export: download a document, a folder or everything ----
// The server builds the file from the live documents and records nothing. The
// request is a fetch (not a link) so it carries the signed-in user.
const EXPORT_FORMATS = [
  ['docx', 'Word (.docx)'], ['epub', 'EPUB e-book'], ['html', 'Web page (print it to save as PDF)'],
  ['md', 'Markdown (.md)'], ['txt', 'Plain text (.txt)'], ['zip', 'Zip of the Markdown files'],
];
const naturalCmp = (a, b) => a.localeCompare(b, undefined, { numeric: true, sensitivity: 'base' });
const isWorkingDoc = (p) => p === 'todos.md' || p === 'inbox.md';

function exportCandidates(scope, path, includeTodos) {
  const all = [...state.docs].filter((p) => !p.startsWith('prompts/'));
  const list = scope === 'folder' ? all.filter((p) => p.startsWith(path + '/'))
    : scope === 'all' ? all.filter((p) => includeTodos || !isWorkingDoc(p)) : [path];
  return list.sort(naturalCmp);
}

function openExport(scope, path) {
  if (document.getElementById('export-dialog')) return;
  const ex = { scope, path, order: exportCandidates(scope, path, false).map((p) => ({ path: p, on: true })) };
  if (scope !== 'doc' && !ex.order.length) { treeNotice(`There are no documents in ${path ? path + '/' : 'this workspace'} to export.`); return; }
  const multi = scope !== 'doc';
  const dlg = el('dialog', { id: 'export-dialog', class: 'export-dialog', 'aria-labelledby': 'export-title' });
  const label = scope === 'doc' ? path : scope === 'folder' ? path + '/' : 'everything';
  const fmt = el('select', { id: 'export-format' });
  for (const [v, t] of EXPORT_FORMATS) if (multi || v !== 'zip') fmt.append(el('option', { value: v, text: t }));
  fmt.value = [...fmt.options].some((o) => o.value === localStorage.getItem('exportFormat')) ? localStorage.getItem('exportFormat') : 'docx';
  const notes = el('input', { type: 'checkbox', id: 'export-notes' });
  const todos = el('input', { type: 'checkbox', id: 'export-todos' });
  const title = el('input', { type: 'text', id: 'export-title-in', maxlength: '200', placeholder: 'Title (optional)' });
  const author = el('input', { type: 'text', id: 'export-author', maxlength: '200', placeholder: 'Author (optional)' });
  const list = el('ol', { class: 'export-docs', 'aria-label': 'Documents, in order' });
  const status = el('div', { id: 'export-status', role: 'status' });
  const go = el('button', { type: 'submit', class: 'primary', text: 'Export' });
  const cancel = el('button', { type: 'button', text: 'Cancel', onclick: () => dlg.close() });

  const renderList = () => {
    list.replaceChildren(...ex.order.map((d, i) => {
      const cb = el('input', { type: 'checkbox', 'aria-label': 'Include ' + d.path });
      cb.checked = d.on;
      cb.addEventListener('change', () => { d.on = cb.checked; });
      const move = (by) => { const j = i + by; if (j < 0 || j >= ex.order.length) return; [ex.order[i], ex.order[j]] = [ex.order[j], ex.order[i]]; renderList(); };
      return el('li', {},
        el('label', {}, cb, el('span', { text: ' ' + d.path })),
        el('span', { class: 'export-move' },
          el('button', { type: 'button', text: '↑', 'aria-label': 'Move ' + d.path + ' up', onclick: () => move(-1) }),
          el('button', { type: 'button', text: '↓', 'aria-label': 'Move ' + d.path + ' down', onclick: () => move(1) })));
    }));
  };
  todos.addEventListener('change', () => {
    // Re-list, keeping the order and ticks of documents that stay.
    const keep = new Map(ex.order.map((d) => [d.path, d.on]));
    ex.order = exportCandidates(scope, path, todos.checked).map((p) => ({ path: p, on: keep.has(p) ? keep.get(p) : true }));
    renderList();
  });

  const form = el('form', { method: 'dialog' },
    el('h2', { id: 'export-title', text: 'Export ' + label }),
    el('label', { class: 'export-row' }, 'Format ', fmt),
    el('label', { class: 'export-row' }, notes, ' Include editorial notes'),
    scope === 'all' ? el('label', { class: 'export-row' }, todos, ' Include todos and inbox') : null,
    multi ? el('div', { class: 'export-row' }, title, author) : null,
    multi ? el('div', { class: 'export-label', text: 'Documents (untick to leave out, arrows to reorder)' }) : null,
    multi ? list : null,
    status,
    el('div', { class: 'export-buttons' }, go, cancel));
  dlg.append(form);
  dlg.addEventListener('close', () => dlg.remove());
  document.body.append(dlg);
  if (multi) renderList();

  form.addEventListener('submit', async (e) => {
    e.preventDefault();
    const chosen = ex.order.filter((d) => d.on).map((d) => d.path);
    if (multi && !chosen.length) { status.className = 'error'; status.textContent = 'Tick at least one document.'; return; }
    go.disabled = true;
    status.className = '';
    status.textContent = 'Building the file…';
    localStorage.setItem('exportFormat', fmt.value);
    try {
      const body = { scope, path: scope === 'all' ? '' : path, format: fmt.value, include_notes: notes.checked, include_todos: todos.checked };
      if (multi) Object.assign(body, { title: title.value, author: author.value, order: chosen });
      const res = await api('/api/export', { method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify(body) });
      const name = (/filename="([^"]+)"/.exec(res.headers.get('Content-Disposition') || '') || [])[1] || 'export';
      const url = URL.createObjectURL(await res.blob());
      const a = el('a', { href: url, download: name });
      document.body.append(a);
      a.click();
      a.remove();
      setTimeout(() => URL.revokeObjectURL(url), 10000);
      dlg.close();
    } catch (err) {
      status.className = 'error';
      status.textContent = err.message;
      go.disabled = false;
    }
  });
  dlg.showModal();
  fmt.focus();
}

// A plain notice without the browser's modal alert(): shown in the tree area.
function treeNotice(msg) { $('tree').prepend(el('div', { class: 'warn', role: 'alert', text: msg })); }

$('export-btn').addEventListener('click', () => state.active && openExport('doc', state.active));
$('export-all').addEventListener('click', () => openExport('all', ''));

$('editor-delete').addEventListener('click', () => state.editing && deleteDoc(state.editing.path));
$('edit-btn').addEventListener('click', startEditing);
$('editor-cancel').addEventListener('click', stopEditing);
$('editor').addEventListener('submit', (e) => { e.preventDefault(); saveEditing(); });
$('editor-text').addEventListener('keydown', (e) => {
  if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) { e.preventDefault(); saveEditing(); }
});

// ---- add document / folder ----
let addKind = 'doc';
function openAddForm(kind, value) {
  addKind = kind;
  $('add-label').textContent = kind === 'doc' ? 'New document path' : 'New folder path';
  $('add-path').value = value;
  $('add-error').textContent = '';
  $('add-form').hidden = false;
  $('add-path').focus();
  $('add-path').select();
}
function closeAddForm() { $('add-form').hidden = true; $('add-error').textContent = ''; }
$('add-doc').addEventListener('click', () => openAddForm('doc', 'index.md'));
$('add-dir').addEventListener('click', () => openAddForm('dir', 'projects'));
$('add-cancel').addEventListener('click', closeAddForm);
$('add-form').addEventListener('keydown', (e) => { if (e.key === 'Escape') closeAddForm(); });
$('add-form').addEventListener('submit', async (e) => {
  e.preventDefault();
  let path = $('add-path').value.trim();
  if (addKind === 'doc' && path && !path.endsWith('.md')) path += '.md';
  try {
    const r = await apiJSON('/api/docs', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path, kind: addKind }),
    });
    closeAddForm();
    const { docs, dirs } = await apiJSON('/api/docs');
    state.docs = docs.map((d) => d.path);
    state.dirs = dirs || [];
    if (addKind === 'doc') await openDoc(r.path); else { renderTree(); if (state.home) loadHome(); }
  } catch (err) {
    $('add-error').textContent = err.message;
  }
});

async function openDoc(path) {
  if (editorBlocksLeaving()) return;
  if (sel) closeSel();
  stopReading();
  state.active = path;
  state.home = false;
  state.binView = null;
  if (!$('view-layers').hidden) loadLayers();
  $('home').hidden = true;
  $('doc').hidden = false;
  $('doc-actions').hidden = false;
  $('active-path').textContent = path;
  renderTree();
  try {
    const d = await apiJSON('/api/docs/' + path.split('/').map(encodeURIComponent).join('/'));
    state.current = d;
    renderDoc(d);
  } catch (e) {
    $('doc').replaceChildren(el('p', { class: 'warn', text: e.message }));
  }
}

// ---- home timeline ----
function whenLabel(start, end) {
  const day = (d) => new Date(d.getFullYear(), d.getMonth(), d.getDate());
  const days = Math.round((day(new Date()) - day(start)) / 86400000);
  const time = (d) => d.toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  const label = days === 0 ? 'Today' : days === 1 ? 'Yesterday'
    : start.toLocaleDateString([], { weekday: 'short', day: 'numeric', month: 'short' });
  const range = time(start) === time(end) ? time(start) : `${time(start)}–${time(end)}`;
  return `${label}, ${range}`;
}
const plural = (n, w) => `${n} ${w}${n === 1 ? '' : 's'}`;

// A project is a top-level folder. Lists the ones a session touched, busiest
// first; documents in the root belong to no project.
function sessionProjects(s) {
  const counts = new Map();
  const note = (path, n) => {
    const i = path.indexOf('/');
    if (i > 0) counts.set(path.slice(0, i + 1), (counts.get(path.slice(0, i + 1)) || 0) + n);
  };
  for (const d of s.docs) note(d.path, d.count);
  for (const c of s.created) note(c, 0);
  return [...counts.entries()].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0])).map(([k]) => k);
}

function renderSession(s) {
  const card = el('article', { class: 'session' });
  const when = el('div', { class: 'when' });
  const projects = sessionProjects(s);
  if (projects.length) when.append(el('span', { class: 'project', text: projects.join(', ') }), ' · ');
  when.append(whenLabel(new Date(s.start), new Date(s.end)));
  card.append(when);
  const bits = [];
  if (s.captures) bits.push(plural(s.captures, 'capture'));
  if (s.docs.length) bits.push(plural(s.docs.length, 'document'));
  if (s.created.length) bits.push('created ' + s.created.join(', '));
  if (bits.length) card.append(el('div', { class: 'counts', text: bits.join(' · ') }));
  if (s.docs.length) {
    card.append(el('div', { class: 'chips' }, s.docs.map((d) => {
      const known = state.docs.includes(d.path);
      const b = el('button', { type: 'button', text: `${d.path.split('/').pop()} ×${d.count}`, title: d.path });
      if (known) b.addEventListener('click', () => openDoc(d.path)); else b.disabled = true;
      return b;
    })));
  }
  if (s.excerpts.length) card.append(el('ul', { class: 'excerpts' }, s.excerpts.map((x) => el('li', { text: x.text }))));
  if (s.prompt) card.append(el('div', { class: 'prompt', text: s.prompt }));
  return card;
}

// ---- writing prompts (empty state) ----
const WRITING_PROMPTS = [
  { title: 'Pick a monster', text: 'Write a scene or story that includes a monster or another character from a horror movie.' },
  { title: 'Overheard', text: 'Write a scene that begins with a line of dialogue you overheard today, real or imagined.' },
  { title: 'The last day', text: 'Someone is closing a shop, a school or a house for the final time. What do they take with them, and what do they leave behind?' },
  { title: 'Wrong turn', text: 'A character takes a wrong turn on a familiar journey. Where do they end up?' },
  { title: 'The letter', text: 'A character finds a letter that was never meant for them. Write what happens when they read it.' },
  { title: 'Weather', text: 'Write a scene where the weather changes the plans of everyone in it.' },
  { title: 'Two truths', text: 'Write a character who tells two truths and a lie about themselves. Let the reader work out which is which.' },
  { title: 'The door', text: 'Start with the sentence "Nobody knew the door was there until the night the lights went out." and keep going.' },
];

function pickPrompts(n) {
  const pool = WRITING_PROMPTS.slice();
  for (let i = pool.length - 1; i > 0; i--) {
    const j = Math.floor(Math.random() * (i + 1));
    [pool[i], pool[j]] = [pool[j], pool[i]];
  }
  return pool.slice(0, n);
}

// Creates prompts/<slug>.md holding the prompt, or opens it if it exists.
async function startPrompt(p) {
  const slug = p.title.toLowerCase().replace(/[^a-z0-9]+/g, '_').replace(/^_+|_+$/g, '');
  const path = `prompts/${slug}.md`;
  try {
    await apiJSON('/api/docs', {
      method: 'POST', headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify({ path, kind: 'doc', content: p.text }),
    });
  } catch (e) {
    if (!/already exists/.test(e.message)) { showPromptError(e.message); return; }
  }
  const { docs, dirs } = await apiJSON('/api/docs');
  state.docs = docs.map((d) => d.path);
  state.dirs = dirs || [];
  await openDoc(path);
}

function showPromptError(msg) {
  const box = $('home-timeline').querySelector('.prompt-error') || el('p', { class: 'warn prompt-error', role: 'alert' });
  box.textContent = msg;
  $('home-timeline').append(box);
}

function renderPromptCards() {
  const wrap = el('section', { class: 'prompts', 'aria-label': 'Writing prompts' },
    el('h3', { text: 'Need a spark? Pick a prompt to start a new document.' }));
  for (const p of pickPrompts(3)) {
    wrap.append(el('button', { type: 'button', class: 'prompt-card', onclick: () => startPrompt(p) },
      el('strong', { text: p.title }), el('span', { text: p.text })));
  }
  return wrap;
}

// ---- project cards ----
const fmtWords = (n) => (n >= 1000 ? `~${(n / 1000).toFixed(1).replace(/\.0$/, '')}k` : `~${n}`) + ' words';
let projectsSeq = 0;

async function loadProjects(generate = false) {
  const seq = ++projectsSeq;
  const root = $('home-projects');
  let data;
  try {
    data = await apiJSON(`/api/projects?shuffle=${state.shuffle}${generate ? '&generate=1' : ''}`);
  } catch (e) {
    if (seq === projectsSeq) root.replaceChildren(el('p', { class: 'warn', text: e.message }));
    return;
  }
  if (seq !== projectsSeq || !state.home) return;
  root.replaceChildren();
  if (!data.projects.length) return;
  root.append(el('div', { class: 'projects-head' },
    el('h2', { class: 'home-title', text: 'Projects' }),
    el('button', { type: 'button', class: 'shuffle', title: 'Show different prompts', onclick: () => { state.shuffle += 1; loadProjects(); } }, '↻ New prompts')));
  const grid = el('div', { class: 'projects' });
  for (const p of data.projects) grid.append(renderProject(p, (data.pending || []).includes(p.name)));
  root.append(grid);
  // Show the cards straight away, then ask the server to write project-specific
  // prompts for any project that does not have them yet.
  if (!generate && data.pending && data.pending.length) loadProjects(true);
}

function renderProject(p, reading) {
  const card = el('article', { class: 'project' });
  card.append(el('div', { class: 'project-name', text: p.name }));
  card.append(el('div', { class: 'counts', text: `${plural(p.docs, 'document')} · ${fmtWords(p.words)}` }));
  for (const pr of p.prompts) {
    card.append(el('button', { type: 'button', class: 'project-prompt', text: pr.text, onclick: () => answerPrompt(p, pr) }));
  }
  if (reading) card.append(el('div', { class: 'reading muted', text: 'Reading your project for better questions…' }));
  return card;
}

// Clicking a project prompt points captures at the document the question is
// about (or the project's newest one) and shows the question above the capture
// box. The question is sent with the capture so the answer is filed sensibly.
function answerPrompt(project, prompt) {
  const doc = [prompt.doc, project.context_doc].find((d) => d && state.docs.includes(d));
  if (doc) state.active = doc;
  state.answering = prompt.text;
  $('capture-prompt-text').textContent = prompt.text;
  $('capture-prompt').hidden = false;
  $('text').focus();
}
function clearCapturePrompt() { state.answering = null; $('capture-prompt').hidden = true; $('capture-prompt-text').textContent = ''; }
$('capture-prompt-clear').addEventListener('click', clearCapturePrompt);

let homeSeq = 0;
async function openHome() {
  if (editorBlocksLeaving()) return;
  if (sel) closeSel();
  stopReading();
  state.home = true;
  state.binView = null;
  if (!$('view-layers').hidden) loadLayers();
  $('doc-actions').hidden = true;
  $('home').hidden = false;
  $('doc').hidden = true;
  $('active-path').textContent = 'Home';
  renderTree();
  await loadHome();
}

async function loadHome() {
  loadProjects();
  const seq = ++homeSeq;
  const root = $('home-timeline');
  if (!root.children.length) root.replaceChildren(el('p', { class: 'muted', text: 'Loading…' }));
  let data;
  try { data = await apiJSON('/api/feed'); } catch (e) {
    if (seq === homeSeq) root.replaceChildren(el('p', { class: 'warn', text: e.message }));
    return;
  }
  if (seq !== homeSeq || !state.home) return; // a newer load or navigation won
  root.replaceChildren(el('h2', { class: 'home-title', text: 'Where you left off' }));
  if (!data.sessions.length) {
    root.append(el('p', { class: 'muted', text: 'Nothing yet. Record a note or open a document to start, or try a prompt.' }));
    root.append(renderPromptCards());
    return;
  }
  for (const s of data.sessions) root.append(renderSession(s));
}

// ---- tiny Markdown renderer (h1-h3, bullet/numbered lists, paragraphs) ----
// Line based, so a heading or list may follow a line directly without a blank
// line. Lines of one paragraph are joined with a space (soft wraps).
const EV = /\s*<!--\s*ev:([A-Za-z0-9_]+)\s*-->\s*/;
const HEADING = /^(#{1,3})\s+(.*)$/;
const BULLET = /^\s*[-*]\s+(.*)$/;
const ORDERED = /^\s*\d+[.)]\s+(.*)$/;

function renderBlocks(md, root) {
  const todoToggle = state.active === 'todos.md' && !state.home && !state.binView;
  let para = null; // { lines: [], ev }
  let list = null; // { tag, node }
  let last = null; // last element added, for marker-only lines
  const trace = (node, ev) => { if (ev) { node.dataset.ev = ev; node.title = 'Trace ' + ev; } };
  const add = (node) => { root.append(node); last = node; return node; };
  const flush = () => {
    if (para && para.lines.length) {
      const p = add(el('p', { text: para.lines.join(' ') }));
      trace(p, para.ev);
    }
    para = null;
    list = null;
  };

  for (const raw of md.split('\n')) {
    const m = raw.match(EV);
    const ev = m ? m[1] : null;
    const line = raw.replace(EV, ' ').trimEnd();
    if (!line.trim()) {
      if (ev) { // a marker on its own line belongs to the block above
        if (para) para.ev = ev; else if (last) trace(last, ev);
      } else {
        flush();
      }
      continue;
    }
    const h = line.match(HEADING);
    if (h) {
      flush();
      trace(add(el('h' + h[1].length, { text: h[2].trim() })), ev);
      continue;
    }
    const b = line.match(BULLET);
    const o = !b && line.match(ORDERED);
    if (b || o) {
      if (para) { const keep = list; flush(); list = keep; }
      const tag = b ? 'ul' : 'ol';
      if (!list || list.tag !== tag) {
        flush();
        list = { tag, node: add(el(tag)) };
      }
      const item = (b || o)[1];
      const tm = item.match(/^\[( |x|X)\]\s+(.*)$/);
      let li;
      if (tm && ev && todoToggle) {
        // A todo in todos.md: a real checkbox that records a tick or untick.
        const done = tm[1] !== ' ';
        const label = tm[2].trim();
        const box = el('input', { type: 'checkbox', 'aria-label': (done ? 'Mark not done: ' : 'Mark done: ') + label });
        box.checked = done;
        box.addEventListener('click', (e) => e.stopPropagation()); // do not open Layers
        box.addEventListener('change', () => toggleTodo(ev, box));
        li = el('li', { class: 'todo' + (done ? ' done' : '') }, box, el('span', { text: label }));
      } else {
        li = el('li', { text: tm ? (tm[1] === ' ' ? '☐ ' : '☑ ') + tm[2].trim() : item.trim() });
      }
      trace(li, ev);
      list.node.append(li);
      continue;
    }
    list = null;
    if (!para) para = { lines: [], ev: null };
    para.lines.push(line.trim());
    if (ev) para.ev = ev;
  }
  flush();
}

async function toggleTodo(id, box) {
  const want = box.checked;
  box.disabled = true;
  try {
    const d = await apiJSON('/api/todos/' + encodeURIComponent(id), {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ done: want }),
    });
    if (state.active === d.path) { state.current = d; renderDoc(d); }
  } catch (e) {
    box.checked = !want;
    box.disabled = false;
    $('doc').prepend(el('p', { class: 'warn', role: 'alert', text: e.message }));
  }
}

function renderDoc(d) {
  const root = $('doc');
  root.replaceChildren();
  renderBlocks(d.body, root);
  if (d.notes) {
    const notes = el('div', { class: 'notes' });
    // Heading line is "## Editorial Notes"; render the rest as a list.
    renderBlocks(d.notes, notes);
    root.append(notes);
  }
}

$('doc').addEventListener('click', (e) => {
  const t = e.target.closest('[data-ev]');
  if (t) showTab('layers', t.dataset.ev);
});

// ---- tabs / layers inspector ----
function showTab(which, highlightEvent) {
  const layers = which === 'layers';
  $('view-doc').hidden = layers;
  $('view-layers').hidden = !layers;
  $('tab-doc').setAttribute('aria-selected', String(!layers));
  $('tab-layers').setAttribute('aria-selected', String(layers));
  if (layers) loadLayers(highlightEvent);
}
$('tab-doc').onclick = () => showTab('doc');
$('tab-layers').onclick = () => showTab('layers');

// Human wording for Layer 2 events.
function rewriteLabel(ev, name) {
  if (ev.source_layer0_id !== 'ai') return `Edited ${name}`;
  const p = ev.payload || {};
  const verb = { reword: 'reworded', expand: 'expanded', shorten: 'shortened' }[p.tool];
  if (verb) return `AI ${verb} a passage in ${name}`;
  return `AI edited a passage in ${name}` + (p.instruction ? `: “${p.instruction}”` : '');
}

function describeEvent(ev) {
  const doc = ev.target_doc;
  const name = doc ? doc.split('/').pop() : '';
  switch (ev.action_type) {
    case 'add_todo': return 'Added a todo';
    case 'complete_todo': return 'Ticked off a todo';
    case 'reopen_todo': return 'Reopened a todo';
    case 'append_prose': return `Added text to ${name}`;
    case 'add_note': return ev.source_layer0_id === 'ai' ? `Saved an AI answer as a note on ${name}` : `Added a note to ${name}`;
    case 'create_doc': return `Created document ${name}`;
    case 'create_dir': return `Created folder ${doc}/`;
    case 'rewrite_doc': return rewriteLabel(ev, name);
    case 'delete_doc': return `Deleted ${name}`;
    case 'restore_doc': return `Restored ${name}`;
    case 'purge_doc': return `Permanently deleted ${name}`;
    case 'ask_filing': return 'Asked where to file this';
    case 'dismiss_filing': return ev.payload && ev.payload.text ? 'Asked the assistant' : 'Chose not to file it';
    default: return ev.action_type.replace(/_/g, ' ');
  }
}

const CAPTURE_ID = /^(\d{8}T\d{6}Z_[0-9a-f]+)/;
function idTime(id) {
  const m = /^(\d{4})(\d\d)(\d\d)T(\d\d)(\d\d)(\d\d)Z/.exec(id);
  return m ? new Date(Date.UTC(+m[1], m[2] - 1, +m[3], +m[4], +m[5], +m[6])) : new Date(0);
}
const friendlyTime = (d) => whenLabel(d, d);

// "---\nkey: value\n---\n\nbody" -> { meta: [[key, value]], body }
function splitFrontMatter(md) {
  const m = /^---\n([\s\S]*?)\n---\n*([\s\S]*)$/.exec(md);
  if (!m) return { meta: [], body: md.trim() };
  const meta = m[1].split('\n').map((l) => { const i = l.indexOf(':'); return i < 0 ? null : [l.slice(0, i).trim(), l.slice(i + 1).trim()]; }).filter(Boolean);
  return { meta, body: m[2].trim() };
}

const KIND_LABEL = { voice: 'Recording', text: 'Typed text', ui: 'UI action' };

function metaBubble(kind, meta) {
  const d = el('details', { class: `meta-bubble kind-${kind}` }, el('summary', { text: 'Details' }));
  for (const [k, v] of meta) d.append(el('div', {}, el('b', { text: k + ': ' }), v));
  return d;
}

function layerBlock(layer, title, ...kids) {
  return el('div', { class: `lblock l${layer}` }, el('div', { class: 'ltitle', text: title }), ...kids);
}

let pendingAsks = new Set(); // ask_filing event ids still waiting for the writer

function eventLine(ev, highlightEvent) {
  const line = el('div', { class: 'ev' + (ev.event_id === highlightEvent ? ' hl' : ''), 'data-event-id': ev.event_id, title: ev.event_id },
    el('div', { class: 'ev-label', text: describeEvent(ev) }));
  if (ev.action_type === 'ask_filing') {
    line.append(el('span', { class: 'ask-status' + (pendingAsks.has(ev.event_id) ? ' waiting' : ''), text: pendingAsks.has(ev.event_id) ? 'Waiting for you' : 'Answered' }));
  }
  if (ev.source_layer0_id === 'ai' && ev.action_type === 'rewrite_doc' && ev.payload && ev.payload.before) {
    line.append(el('blockquote', { text: `“${ev.payload.before}” → “${ev.payload.after}”` }));
  }
  const text = ev.payload && ev.payload.text;
  if (text) {
    if (ev.action_type === 'rewrite_doc' || text.length > 280) {
      line.append(el('details', { class: 'ev-more' }, el('summary', { text: 'Show text' }), el('pre', { text })));
    } else {
      line.append(el('blockquote', { text }));
    }
  }
  return line;
}

// The document the Layers tab is scoped to; null on Home (show everything).
const layersDoc = () => (state.home ? null : state.binView || state.active);

async function loadLayers(highlightEvent) {
  const root = $('layers');
  root.replaceChildren(el('p', { class: 'muted', text: 'Loading…' }));
  let L;
  const doc = layersDoc();
  try { L = await apiJSON('/api/layers' + (doc ? '?doc=' + encodeURIComponent(doc) : '')); } catch (e) { root.replaceChildren(el('p', { text: e.message })); return; }
  pendingAsks = new Set(L.pending_asks || []);
  root.replaceChildren(el('p', { class: 'muted', text: doc ? `Showing only what touched ${doc}.` : 'Showing everything.' }));

  // One card per capture, holding its layer 0 input, layer 1 transcript and the
  // layer 2 events it produced. Edits made in the app have no layer 0/1.
  const caps = new Map();
  const cap = (id) => {
    if (!caps.has(id)) caps.set(id, { id, time: idTime(id), clips: [], answers: [], text: null, transcript: null, events: [] });
    return caps.get(id);
  };
  const uiEvents = [];
  for (const a of L.audio) { const m = CAPTURE_ID.exec(a.id); if (m) cap(m[1])[a.kind === 'answer' ? 'answers' : 'clips'].push(a); }
  for (const t of L.text) { const m = CAPTURE_ID.exec(t.id); if (m) cap(m[1]).text = t.text; }
  for (const t of L.transcripts) { const m = CAPTURE_ID.exec(t.id); if (m) cap(m[1]).transcript = splitFrontMatter(t.markdown); }
  for (const ev of [...L.events].reverse()) { // oldest first within a capture
    if (ev.source_layer0_id === 'ui' || ev.source_layer0_id === 'ai' || !ev.source_layer0_id) uiEvents.push(ev);
    else cap(ev.source_layer0_id).events.push(ev);
  }

  const items = [...caps.values()].map((c) => ({ time: c.time, cap: c }))
    .concat(uiEvents.map((ev) => ({ time: new Date(ev.timestamp), ev })))
    .sort((a, b) => b.time - a.time);

  for (const it of items) {
    if (it.ev) {
      root.append(el('article', { class: 'lcard kind-ui' },
        el('div', { class: 'lhead' }, el('span', { class: 'badge kind-ui', text: it.ev.source_layer0_id === 'ai' ? 'AI edit' : KIND_LABEL.ui }), el('span', { class: 'when', text: friendlyTime(it.time) })),
        el('div', { class: 'nest' }, eventLine(it.ev, highlightEvent))));
      continue;
    }
    const c = it.cap;
    if (doc && !c.events.length) continue; // other documents' captures
    const kind = c.clips.length || (c.transcript && c.transcript.meta.some(([k, v]) => k === 'source' && v === 'audio')) ? 'voice' : 'text';
    const card = el('article', { class: `lcard kind-${kind}`, title: c.id },
      el('div', { class: 'lhead' }, el('span', { class: `badge kind-${kind}`, text: KIND_LABEL[kind] }), el('span', { class: 'when', text: friendlyTime(c.time) })));

    const raw = [];
    for (const a of c.clips) { const box = el('div'); audioEl(a.id, false).then((n) => box.append(n)).catch(() => {}); raw.push(box); }
    if (c.text != null) raw.push(el('div', { class: 'quote', text: c.text }));
    if (raw.length) card.append(layerBlock(0, 'Layer 0 · what you recorded or typed', ...raw));

    if (c.transcript) {
      card.append(layerBlock(1, 'Layer 1 · transcript', metaBubble(kind, c.transcript.meta), el('div', { class: 'quote', text: c.transcript.body })));
    }
    if (c.answers.length) {
      const box = el('div');
      for (const a of c.answers) audioEl(a.id, false).then((n) => box.append(n)).catch(() => {});
      card.append(layerBlock(0, 'Spoken answer', box));
    }
    if (c.events.length) {
      card.append(el('div', { class: 'nest' }, el('div', { class: 'ltitle', text: 'Layer 2 · what the app did with it' }), c.events.map((ev) => eventLine(ev, highlightEvent))));
    } else if (!doc) {
      card.append(el('div', { class: 'nest muted', text: 'Nothing was added to your documents.' }));
    }
    root.append(card);
  }
  if (!root.querySelector('.lcard')) root.append(el('p', { class: 'muted', text: doc ? 'Nothing has touched this document yet.' : 'Nothing captured yet.' }));
  const hl = root.querySelector('.hl');
  if (hl) hl.scrollIntoView({ block: 'center' });
}

// ---- capture ----
let busy = false;
function setBusy(b, msg) {
  busy = b;
  $('send').disabled = b;
  $('rec').disabled = b;
  $('rec-status').textContent = msg || '';
}

async function submit(body, headers, voice) {
  setBusy(true, voice ? 'Transcribing and routing…' : 'Routing…');
  try {
    const r = await apiJSON('/api/capture', { method: 'POST', body, headers });
    await renderFeed(r, voice);
    await loadQuestions();
    await refreshAfter(r);
  } catch (e) {
    $('feed').prepend(el('div', { class: 'feed-item' }, el('div', { class: 'warn', text: 'Error: ' + e.message })));
  } finally {
    setBusy(false, '');
  }
}

async function refreshAfter(r) {
  clearCapturePrompt();
  const { docs, dirs } = await apiJSON('/api/docs');
  state.docs = docs.map((d) => d.path);
  state.dirs = dirs || [];
  renderTree((r.changed_docs || []).filter((p) => p !== state.active));
  if (state.home) loadHome();
  else if (state.editing && (r.changed_docs || []).includes(state.editing.path)) {
    setEditorStatus('New notes arrived in this document. Saving will ask you to review them first.', false);
  } else if (!$('view-doc').hidden && (r.changed_docs || []).includes(state.active)) await openDoc(state.active);
  if (!$('view-layers').hidden) await loadLayers();
}

// ---- held questions: the router was unsure, so nothing is filed until you choose ----
const ASK_TEXT = {
  note_target: 'Which document is this note about?',
  prose_or_note: 'Is this story text or a note?',
  question_or_statement: 'Is this a question for the assistant?',
  todo_match: 'Which todo did you mean?',
};

async function loadQuestions() {
  try { state.questions = (await apiJSON('/api/questions')).questions; } catch (_) { state.questions = []; }
  renderQuestions();
}

function renderQuestions() {
  const box = $('questions');
  box.replaceChildren();
  box.hidden = !state.questions.length;
  if (!state.questions.length) return;
  box.append(el('h2', { text: `Waiting for you (${state.questions.length})` }));
  for (const q of state.questions) {
    const opts = el('div', { class: 'ask-options' });
    const card = el('div', { class: 'ask-card' },
      el('blockquote', { text: q.text }),
      el('div', { class: 'ask-q', text: ASK_TEXT[q.kind] || 'Where should this go?' }), opts);
    q.options.forEach((o, i) => opts.append(el('button', {
      type: 'button', class: i === 0 ? 'primary' : '', text: o.label,
      onclick: () => answerQuestion(q, i, card),
    })));
    box.append(card);
  }
}

async function answerQuestion(q, option, card) {
  const buttons = card.querySelectorAll('button');
  buttons.forEach((b) => { b.disabled = true; });
  card.querySelector('.warn')?.remove();
  try {
    const r = await apiJSON('/api/questions/' + encodeURIComponent(q.id), {
      method: 'POST', headers: { 'Content-Type': 'application/json' }, body: JSON.stringify({ option }),
    });
    const where = q.options[option].label;
    const item = el('div', { class: 'feed-item' },
      el('div', { class: 'meta', text: `${new Date().toLocaleTimeString()} · you chose` }),
      el('blockquote', { text: q.text }),
      el('div', { text: r.answer ? '' : where }));
    if (r.answer) item.append(el('div', { class: 'answer' }, el('div', { class: 'meta', text: 'Q: ' + q.text }), el('div', { text: r.answer })));
    $('feed').prepend(item);
    await loadQuestions();
    await refreshAfter({ changed_docs: r.changed_docs || [] });
  } catch (e) {
    buttons.forEach((b) => { b.disabled = false; });
    card.append(el('div', { class: 'warn', text: e.message }));
    if (/already been answered/.test(e.message)) loadQuestions();
  }
}

async function renderFeed(r, voice) {
  const item = el('div', { class: 'feed-item' },
    el('div', { class: 'meta', text: `${new Date().toLocaleTimeString()} · ${r.input_type} · ${r.active_context || captureContext()}` }));
  if (r.transcript) item.append(el('blockquote', { text: r.transcript }));
  if (r.summary.length) item.append(el('ul', {}, r.summary.map((s) => el('li', { text: s }))));
  for (const a of r.answers) {
    const box = el('div', { class: 'answer' }, el('div', { class: 'meta', text: 'Q: ' + a.question }), el('div', { text: a.text }));
    if (a.audio_id) { try { box.append(await audioEl(a.audio_id, voice)); } catch (_) {} }
    item.append(box);
  }
  if (r.questions && r.questions.length) {
    item.append(el('div', { class: 'meta', text: `${plural(r.questions.length, 'item')} need${r.questions.length === 1 ? 's' : ''} your answer, see Waiting for you.` }));
  }
  for (const w of r.warnings) item.append(el('div', { class: 'warn', text: w }));
  $('feed').prepend(item);
}

// Captures made from Home (no document open) or while viewing a deleted
// document go to the inbox, not to whichever document was open last. Answering
// a Home prompt keeps the document that prompt is about.
function captureContext() {
  if (state.answering) return state.active;
  return state.home || state.binView ? 'inbox.md' : state.active;
}

$('text-form').addEventListener('submit', (e) => {
  e.preventDefault();
  const text = $('text').value.trim();
  if (!text || busy) return;
  $('text').value = '';
  submit(JSON.stringify({ active_context: captureContext(), text, prompt: state.answering || '' }), { 'Content-Type': 'application/json' }, false);
});
$('text').addEventListener('keydown', (e) => {
  if (e.key === 'Enter' && (e.ctrlKey || e.metaKey)) $('text-form').requestSubmit();
});

// ---- voice (MediaRecorder; click to start, click to stop) ----
function pickMime() {
  for (const m of ['audio/webm;codecs=opus', 'audio/webm', 'audio/mp4', 'audio/ogg;codecs=opus']) {
    if (window.MediaRecorder && MediaRecorder.isTypeSupported(m)) return m;
  }
  return '';
}

async function toggleRecording() {
  if (state.recording) { state.recording.stop(); return; }
  if (!navigator.mediaDevices || !window.MediaRecorder) {
    $('rec-status').textContent = 'Recording is not supported here (needs https or localhost).';
    return;
  }
  let stream;
  try { stream = await navigator.mediaDevices.getUserMedia({ audio: true }); }
  catch (_) { $('rec-status').textContent = 'Microphone permission denied.'; return; }

  const mime = pickMime();
  const rec = new MediaRecorder(stream, mime ? { mimeType: mime } : undefined);
  const chunks = [];
  const context = captureContext(); // fix the context and prompt at record start
  const answering = state.answering;
  rec.ondataavailable = (e) => e.data.size && chunks.push(e.data);
  rec.onstop = () => {
    stream.getTracks().forEach((t) => t.stop());
    state.recording = null;
    $('rec').setAttribute('aria-pressed', 'false');
    $('rec-label').textContent = 'Record';
    const blob = new Blob(chunks, { type: rec.mimeType || 'audio/webm' });
    if (blob.size < 1000) { $('rec-status').textContent = 'Too short, nothing sent.'; return; }
    const fd = new FormData();
    fd.append('active_context', context);
    if (answering) fd.append('prompt', answering);
    fd.append('audio', blob, 'clip');
    submit(fd, {}, true);
  };
  rec.start();
  state.recording = rec;
  $('rec').setAttribute('aria-pressed', 'true');
  $('rec-label').textContent = 'Stop';
  $('rec-status').textContent = 'Recording… click Stop when done.';
}
$('rec').onclick = toggleRecording;

// ---- user switcher ----
$('user').addEventListener('change', async (e) => {
  state.user = e.target.value;
  localStorage.setItem('user', state.user);
  if (state.editing) stopEditing();
  state.active = null;
  clearCapturePrompt();
  state.home = true;
  state.current = null;
  $('home-projects').replaceChildren();
  $('home-timeline').replaceChildren();
  $('feed').replaceChildren();
  await loadWorkspace().catch((err) => $('doc').replaceChildren(el('p', { text: err.message })));
});

loadWorkspace()
  .catch((err) => $('doc').replaceChildren(el('p', { text: err.message })));

// Mobile: document tree is a collapsed dropdown; desktop: always open.
const mobileMQ = window.matchMedia('(max-width: 900px)');
const syncTreeWrap = () => { $('tree-wrap').open = !mobileMQ.matches; };
syncTreeWrap();
mobileMQ.addEventListener('change', syncTreeWrap);
$('tree').addEventListener('click', (e) => {
  if (mobileMQ.matches && e.target.closest('.doc-btn')) $('tree-wrap').open = false;
});
