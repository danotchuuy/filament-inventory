'use strict';
// Full-screen view for a monitor beside the station: the last scan in large
// type, with the mode and the roll's state set by touch.
const $ = s => document.querySelector(s);
const esc = v => String(v ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const css = hex => !/^[0-9a-f]{6,8}$/i.test(hex || '') ? 'transparent'
  : hex.length === 8 && parseInt(hex.slice(6), 16) < 0x80 && parseInt(hex.slice(0, 6), 16) === 0 ? 'repeating-conic-gradient(#c3cad3 0% 25%, #f4f6f8 0% 50%) 50% / 14px 14px' : '#' + hex;

const SHOW_MS = 3 * 60 * 1000; // how long a result stays up after the scan or the last touch
let data = null, drawn = '', dismissedAt = '', touchedAt = 0;

async function api(method, path, body) {
  const r = await fetch('/api/' + path, { method, headers: body ? { 'Content-Type': 'application/json' } : {}, body: body ? JSON.stringify(body) : undefined });
  const d = await r.json().catch(() => null);
  if (!r.ok) throw new Error(d?.error || r.statusText);
  return d;
}

const MODES = [['', 'Normal'], ['receive', 'Receiving shipment'], ['checkout', 'Taking out']];

function showing() {
  const s = data && data.scan;
  if (!s || s.at === dismissedAt) return false;
  return Date.now() - Math.max(new Date(s.at).getTime(), touchedAt) < SHOW_MS;
}

function render() {
  // The running print is drawn apart from the rest (drawPrint), so its
  // percentage ticking up does not redraw the screen and its picture.
  const key = JSON.stringify(Object.assign({}, data, { print: !!data.print })) + showing();
  if (key === drawn) return drawPrint();
  drawn = key;
  $('#modes').innerHTML = MODES.map(([m, label]) => `<button data-mode="${m}" class="${data.mode === m ? 'on ' + m : ''}">${label}</button>`).join('');
  document.querySelectorAll('[data-mode]').forEach(b => b.onclick = () => act(() => api('PUT', 'station/mode', { mode: b.dataset.mode })));
  if (view) {
    // A scan takes the screen back from the print files.
    if (((data.scan || {}).at || '') !== view.scanAt) { view = null; drawn = ''; return render(); }
    return;
  }
  const tile = (n, label, warn) => `<div class="tile ${warn && n ? 'warn' : ''}"><b>${n}</b>${label}</div>`;
  if (!showing()) {
    $('#main').innerHTML = `<div class="idle">
      <div class="big">${data.mode === 'receive' ? 'Scan each new roll' : data.mode === 'checkout' ? 'Scan the roll you are taking' : 'Place a roll on the station'}</div>
      <div class="tiles">${tile(data.waiting, 'waiting to be scanned')}${tile(data.open_boxes, 'boxes being unpacked')}${tile(data.in_printer, 'in the printer')}
        ${tile(data.to_order, 'to order', true)}${tile(data.needs_dry, 'need drying', true)}${tile(data.empty_spools, 'empty spools')}</div>
      ${data.damp.map(d => `<div class="alertline">${esc(d)}</div>`).join('')}
      <div id="print" hidden><img id="cam" alt="" hidden><div id="pinfo"></div></div>
      <button id="files">What does a print need loaded?</button>
    </div>`;
    $('#files').onclick = () => openFolder('/');
    drawPrint();
    camTick();
    return;
  }
  const r = data.scan, s = r.spool;
  // The place is split over two lines so that each can be as large as the
  // screen allows: the rack, then the row and slot.
  const lines = (...l) => l.filter(Boolean).map(t => `<div>${esc(t)}</div>`).join('');
  let cls = '', big = lines(r.location), msg = esc(r.message);
  if (s.archived) { cls = 'gone'; big = lines('Archived'); msg = `${data.empty_spools} empty spool${data.empty_spools === 1 ? '' : 's'} on hand`; }
  else if (s.in_printer) { cls = 'printer'; big = lines('In the printer', s.printer_slot); }
  else if (s.loc) { big = lines(s.loc.rack + (s.loc.side ? ' · Side ' + s.loc.side : ''), `Row ${s.loc.row} · Slot ${s.loc.slot}`); }
  else { cls = 'bad'; big = lines('No free slot'); msg = 'Add a rack on the web page'; }
  const empty = s.empty && !s.archived;
  $('#main').innerHTML = `
    <div class="roll"><span class="sw" style="background:${css(s.color_hex)}"></span>
      <div><div class="name">${esc(s.detail)} <span class="muted">${esc(s.color_name)}</span></div>
        <div class="muted">${esc(s.state || s.form)}${s.needs_dry ? ' · needs drying' : ''}</div></div>
      <div class="left">${s.remaining_g == null ? '<span class="muted">not weighed</span>' : `${s.remaining_g} g${s.percent == null ? '' : ` <span class="muted">${s.percent}%</span>`}`}</div></div>
    <div class="where ${cls}"><div class="big">${big}</div><div class="msg ${empty ? 'alert' : ''}">${empty ? 'Looks empty' : msg}</div></div>
    ${s.archived ? '' : `<div class="row states">${data.states.map(t => `<button data-state="${t.id}" class="${t.id === s.state_id ? 'on' : ''}">${esc(t.name)}</button>`).join('')}</div>`}
    <div class="row">
      ${s.archived ? '<button data-act="restore">Restore</button>' : `
        <button data-act="printer">${s.in_printer ? 'Back on the rack' : 'Take to the printer'}</button>
        <button data-act="dried">Dried today</button>
        <button data-act="archive" class="${empty ? 'alert' : ''}">${empty ? 'Archive empty roll' : 'Archive'}</button>`}
      <button data-act="done" style="margin-left:auto">Done</button>
    </div>`;
  const patch = body => act(() => api('PATCH', 'spools/' + s.id, body));
  document.querySelectorAll('[data-state]').forEach(b => b.onclick = () => patch({ state_id: Number(b.dataset.state) }));
  const acts = {
    printer: () => patch({ in_printer: !s.in_printer }), dried: () => patch({ dried: true }),
    archive: () => patch({ archived: true }), restore: () => patch({ archived: false }),
    done: () => { dismissedAt = r.at; render(); },
  };
  document.querySelectorAll('[data-act]').forEach(b => b.onclick = acts[b.dataset.act]);
  fit();
}

// ---------- the print that is running ----------
const PRINT_STATES = { RUNNING: 'Printing', PREPARE: 'Getting ready', PAUSE: 'Paused' };
function drawPrint() {
  const box = $('#print'), p = data && data.print;
  if (!box) return;
  box.hidden = !p;
  if (!p) return;
  const left = p.remaining_min ? (p.remaining_min < 60 ? `${p.remaining_min} min` : `${Math.floor(p.remaining_min / 60)}h ${p.remaining_min % 60}m`) : '';
  const done = p.remaining_min ? new Date(Date.now() + p.remaining_min * 60000).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' }) : '';
  const html = `<div class="pstate ${p.state === 'PAUSE' ? 'paused' : ''}">${PRINT_STATES[p.state] || p.state} <span class="muted">${esc(p.job)}</span></div>
    <div class="pbar"><i style="width:${Math.min(Math.max(p.percent, 0), 100)}%"></i></div>
    <div class="pline"><b>${p.percent}%</b>${left ? ` · ${left} left · done about ${esc(done)}` : ''}${p.layers ? ` · layer ${p.layer} of ${p.layers}` : ''}</div>
    ${p.short.length ? `<div class="alertline">Will run out: ${p.short.map(esc).join('; ')}</div>` : ''}`;
  if ($('#pinfo').innerHTML !== html) $('#pinfo').innerHTML = html;
}

// The camera, as a still picture taken every few seconds: light enough
// for a small computer to leave running all day.
let camBusy = false;
function camTick() {
  const img = $('#cam');
  if (!img || !data || !data.print || view || camBusy) return;
  camBusy = true;
  const next = new Image();
  next.onload = () => { camBusy = false; const cur = $('#cam'); if (cur) { cur.src = next.src; cur.hidden = false; } };
  next.onerror = () => { camBusy = false; const cur = $('#cam'); if (cur) cur.hidden = true; };
  next.src = '/api/printer/camera?t=' + Date.now();
}
setInterval(camTick, 3000);

// ---------- print files on the printer ----------
// Pick a file, then a plate, to see which rolls it needs and where they are.
let view = null, polls = 0;

function show(v) {
  view = v && Object.assign({ scanAt: ((data || {}).scan || {}).at || '' }, v);
  touchedAt = Date.now();
  drawn = '';
  if (view) drawView(); else render();
}

const bar = (title, right) => `<div class="bar"><button data-back>Back</button><div class="title">${esc(title)}</div>${right ? `<div class="muted">${esc(right)}</div>` : ''}</div>`;
const notice = (title, text, cls) => `${bar(title)}<div class="notice ${cls || ''}">${esc(text)}</div>`;
const printName = n => n.replace(/(\.gcode)?\.3mf$/i, '');
const duration = s => !s ? '' : s < 3600 ? `${Math.max(1, Math.round(s / 60))} min` : `${Math.floor(s / 3600)}h ${Math.round(s % 3600 / 60)}m`;
const grams = g => g < 10 ? `${Math.round(g * 10) / 10} g` : `${Math.round(g)} g`;
const planURL = f => `path=${encodeURIComponent(f.path)}&v=${encodeURIComponent(f.size + '-' + (f.at || ''))}`;

async function openFolder(path) {
  show({ kind: 'wait', title: 'Printer files', text: 'Asking the printer for its files', back: () => show(null) });
  const up = path === '/' ? () => show(null) : () => openFolder(path.replace(/[^/]+\/$/, ''));
  try {
    const all = await api('GET', 'printer/files?path=' + encodeURIComponent(path));
    if (!view) return;
    const at = f => f.at || '';
    const files = all.filter(f => !f.dir && /\.3mf$/i.test(f.name)).sort((a, b) => at(a) < at(b) ? 1 : at(a) > at(b) ? -1 : a.name.localeCompare(b.name));
    const dirs = all.filter(f => f.dir && !/^(System Volume Information|ipcam|timelapse|logger|\..*)$/i.test(f.name)).sort((a, b) => a.name.localeCompare(b.name));
    for (const f of [...files, ...dirs]) f.path = path + f.name + (f.dir ? '/' : '');
    show({ kind: 'files', path, files: [...files, ...dirs], back: up });
  } catch (e) {
    if (view) show({ kind: 'error', title: 'Printer files', text: e.message, back: up });
  }
}

async function openFile(f, folder) {
  const back = () => openFolder(folder);
  const secs = Math.round(f.size / 1.2e6);
  show({ kind: 'wait', title: printName(f.name), text: 'Reading the file from the printer' + (secs > 4 ? `: about ${secs} seconds` : ''), back });
  const mine = view;
  try {
    const plates = await api('GET', 'printer/plan?' + planURL(f));
    if (view !== mine) return;
    if (!plates.length) throw new Error('The file has no sliced plates');
    show({ kind: 'file', file: f, plates, i: plates.length === 1 ? 0 : null, back });
  } catch (e) {
    if (view === mine) show({ kind: 'error', title: printName(f.name), text: e.message, back });
  }
}

async function refreshPlan() {
  const mine = view;
  try {
    const plates = await api('GET', 'printer/plan?' + planURL(mine.file));
    if (view !== mine || JSON.stringify(plates) === JSON.stringify(mine.plates)) return;
    mine.plates = plates;
    drawView();
  } catch (e) { /* the next try may do better */ }
}

const place = r => esc((r.location || 'no place yet').replace(/^In the printer \/ /, ''));
const rollName = r => `${esc(r.detail)} ${esc(r.color_name)}`;
const leftOf = r => r.remaining_g == null ? 'not weighed' : `${r.remaining_g} g left`;

// What to do about one filament of a plate: a verdict, and the place to go.
function verdict(n) {
  const sub = r => n.substitute ? `<div class="muted">Not in stock. Nearest: ${rollName(r)}</div>` : '';
  switch (n.status) {
    case 'loaded': return `<div class="v ok"><div class="muted">${n.substitute ? 'Nearest, in the printer' : 'In the printer'}</div><b>${place(n.roll)}</b>${n.substitute ? `<div class="muted">${rollName(n.roll)}</div>` : ''}</div>`;
    case 'fetch': return `<div class="v get"><div class="muted">${n.substitute ? 'Nearest in stock' : 'Load from'}</div><b>${place(n.fetch)}</b>${n.substitute ? `<div class="muted">${rollName(n.fetch)}</div>` : ''}</div>`;
    case 'low': return n.fetch
      ? `<div class="v get"><div class="muted">${place(n.roll)} has only ${leftOf(n.roll).replace(' left', '')}. Swap in</div><b>${place(n.fetch)}</b>${sub(n.fetch)}</div>`
      : `<div class="v bad"><b>Not enough</b><div class="muted">${place(n.roll)} has ${leftOf(n.roll).replace(' left', '')}, and there is no other roll</div></div>`;
    case 'short': return `<div class="v bad"><b>No roll has enough</b><div class="muted">Fullest: ${place(n.fetch)}, ${leftOf(n.fetch)}</div></div>`;
  }
  return '<div class="v bad"><b>Not in stock</b></div>';
}

function drawView() {
  const v = view, main = $('#main');
  const dots = p => p.needs.map(n => `<span class="dot" style="background:${css(n.color_hex)}"></span>`).join('');
  const badge = p => p.to_load ? `<span class="badge get">${p.to_load} to load</span>` : '<span class="badge ok">Ready</span>';
  if (v.kind === 'wait' || v.kind === 'error') {
    main.innerHTML = notice(v.title, v.text, v.kind);
  } else if (v.kind === 'files') {
    const when = f => f.at ? new Date(f.at).toLocaleDateString([], { month: 'short', day: 'numeric' }) : '';
    main.innerHTML = bar('Printer files' + (v.path === '/' ? '' : ' ' + v.path)) + (v.files.length ? `<div class="list">${v.files.map((f, i) =>
      `<button class="file" data-i="${i}"><span class="fname">${f.dir ? '&#128193; ' : ''}${esc(f.dir ? f.name : printName(f.name))}</span><span class="muted">${f.dir ? '' : when(f)}</span></button>`).join('')}</div>`
      : '<div class="notice">No print files here</div>');
    main.querySelectorAll('[data-i]').forEach(b => b.onclick = () => { const f = v.files[b.dataset.i]; f.dir ? openFolder(f.path) : openFile(f, v.path); });
  } else if (v.i == null) {
    main.innerHTML = bar(printName(v.file.name), `${v.plates.length} plates`) + `<div class="plates">${v.plates.map((p, i) =>
      `<button class="plate" data-i="${i}">${p.thumb ? `<img src="/api/printer/plan/thumb?${planURL(v.file)}&plate=${p.index}" alt="">` : '<span class="nothumb"></span>'}
        <span class="pname">Plate ${p.index} ${badge(p)}</span><span class="muted">${grams(p.weight_g)}${p.seconds ? ' · ' + duration(p.seconds) : ''}</span><span class="dots">${dots(p)}</span></button>`).join('')}</div>`;
    main.querySelectorAll('[data-i]').forEach(b => b.onclick = () => { touchedAt = Date.now(); v.i = Number(b.dataset.i); drawView(); });
  } else {
    const p = v.plates[v.i];
    main.innerHTML = bar(`${printName(v.file.name)} · Plate ${p.index}`, [grams(p.weight_g), duration(p.seconds)].filter(Boolean).join(' · ')) + `
      <div class="needs">${p.thumb ? `<img class="pic" src="/api/printer/plan/thumb?${planURL(v.file)}&plate=${p.index}" alt="">` : ''}
      <div class="list">${p.needs.map(n => `<div class="need"><span class="sw" style="background:${css(n.color_hex)}"></span>
        <div class="what"><div class="name">${esc(n.type)}</div><div class="muted">${esc(n.color_name)} · ${n.grams} g</div></div>${verdict(n)}</div>`).join('') || '<div class="notice">This plate uses no filament</div>'}</div></div>`;
  }
  const back = $('[data-back]');
  if (back) back.onclick = () => {
    touchedAt = Date.now();
    if (v.kind === 'file' && v.i != null && v.plates.length > 1) { v.i = null; drawView(); } else v.back();
  };
}

// Makes the place as large as its box allows, whatever the screen and
// however long the rack's name.
function fit() {
  const box = $('.where'), big = $('.where .big');
  if (!box || !big || !box.clientHeight) return;
  let size = Math.min(Math.floor(box.clientHeight * 0.46), 170);
  big.style.fontSize = size + 'px';
  while (size > 18 && (big.scrollWidth > box.clientWidth - 12 || box.scrollHeight > box.clientHeight)) {
    size -= 2;
    big.style.fontSize = size + 'px';
  }
}
addEventListener('resize', fit);

// A finger needs no pointer on the screen; a mouse gets it back.
addEventListener('pointerdown', e => { if (e.pointerType === 'touch') document.body.classList.add('touch'); });
addEventListener('pointermove', e => { if (e.pointerType === 'mouse') document.body.classList.remove('touch'); });

async function act(fn) {
  touchedAt = Date.now();
  try { await fn(); } catch (e) { /* the next poll shows where things stand */ }
  await poll();
}

async function poll() {
  try {
    const d = await api('GET', 'station/kiosk');
    // The scale reading changes all the time: it is drawn apart from the
    // rest, so that a new reading does not rebuild the page under a finger.
    const zeroing = Date.now() < zeroUntil;
    $('#scale').innerHTML = d.scale_g == null ? '' : `<span class="lbl">${zeroing ? 'Zeroing' : 'On the scale'}</span> ${Number(d.scale_g)} g`;
    $('#zero').hidden = d.scale_g == null;
    $('#zero').disabled = zeroing;
    delete d.scale_g;
    // A new server version means a new page: load it.
    if (version && d.version && d.version !== version) return location.reload();
    version = d.version || version;
    delete d.version;
    data = d;
    $('#dot').className = '';
    render();
    // Loading a roll changes what a plate still needs: keep it current.
    if (view && view.plates && ++polls % 3 === 0) refreshPlan();
  } catch (e) {
    $('#dot').className = 'down';
    $('#scale').textContent = '';
    $('#zero').hidden = true;
  }
}

// Zeroing the scale: the station hears of it with its next reading, within
// a couple of seconds.
let zeroUntil = 0, version = '';
$('#zero').onclick = async () => {
  try { await api('POST', 'station/zero'); zeroUntil = Date.now() + 4000; } catch (e) { /* the station is away */ }
  poll();
};

setInterval(poll, 1500);
const tick = () => { $('#clock').textContent = new Date().toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' }); if (data) render(); };
setInterval(tick, 5000);
tick();
poll();
