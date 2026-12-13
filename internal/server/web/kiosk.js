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
  const key = JSON.stringify(data) + showing();
  if (key === drawn) return;
  drawn = key;
  $('#modes').innerHTML = MODES.map(([m, label]) => `<button data-mode="${m}" class="${data.mode === m ? 'on ' + m : ''}">${label}</button>`).join('');
  document.querySelectorAll('[data-mode]').forEach(b => b.onclick = () => act(() => api('PUT', 'station/mode', { mode: b.dataset.mode })));
  const tile = (n, label, warn) => `<div class="tile ${warn && n ? 'warn' : ''}"><b>${n}</b>${label}</div>`;
  if (!showing()) {
    $('#main').innerHTML = `<div class="idle">
      <div class="big">${data.mode === 'receive' ? 'Scan each new roll' : data.mode === 'checkout' ? 'Scan the roll you are taking' : 'Place a roll on the station'}</div>
      <div class="tiles">${tile(data.waiting, 'waiting to be scanned')}${tile(data.open_boxes, 'boxes being unpacked')}${tile(data.in_printer, 'in the printer')}
        ${tile(data.to_order, 'to order', true)}${tile(data.needs_dry, 'need drying', true)}${tile(data.empty_spools, 'empty spools')}</div>
    </div>`;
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
