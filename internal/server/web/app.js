'use strict';
const $ = (s, el = document) => el.querySelector(s);
const main = $('#main'), dlg = $('#dlg');

// Tag strings and user notes are untrusted: everything goes through esc().
const esc = v => String(v ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
// A colour for a CSS background. A clear filament (little or no alpha) is
// drawn as a pale checker so that it does not look like a missing colour.
const CLEAR = 'repeating-conic-gradient(#c3cad3 0% 25%, #f4f6f8 0% 50%) 50% / 14px 14px';
const css = hex => !/^[0-9a-f]{6,8}$/i.test(hex || '') ? 'transparent'
  : hex.length === 8 && parseInt(hex.slice(6), 16) < 0x80 && parseInt(hex.slice(0, 6), 16) === 0 ? CLEAR : '#' + hex;
// Whether a colour is dark enough to need light text on it.
const dark = hex => { if (css(hex) === CLEAR) return false; const n = parseInt((hex || '').slice(0, 6), 16); return !isNaN(n) && (0.299 * (n >> 16) + 0.587 * ((n >> 8) & 255) + 0.114 * (n & 255)) < 140; };
const sw = sp => `<span class="sw" style="background:${css(sp.color_hex)}"></span>`;
const name = sp => `${esc(sp.detail)} <span class="muted">${esc(sp.color_name)}</span>`;
const grams = sp => sp.remaining_g == null ? '<span class="muted">not weighed</span>'
  : sp.estimated ? `<span title="Estimated: ${sp.est_used_g} g printed since it was last weighed${sp.gross_g == null ? ', and it has never been weighed, so it is taken to have started full' : ''}">≈ ${sp.remaining_g} g</span>` : `${sp.remaining_g} g`;
const where = sp => sp.location ? esc(sp.location) : '<span class="muted">not placed</span>';
const when = t => t ? new Date(t).toLocaleString() : '';
const money = (cents, cur = 'USD') => cents == null ? '' : new Intl.NumberFormat(undefined, { style: 'currency', currency: cur }).format(cents / 100);
const toCents = v => Math.round(Number(String(v).replace(',', '.')) * 100);

async function api(method, path, body) {
  const r = await fetch('/api/' + path, {
    method, headers: body ? { 'Content-Type': 'application/json' } : {}, body: body ? JSON.stringify(body) : undefined,
  });
  const data = r.status === 204 ? null : await r.json().catch(() => null);
  if (!r.ok) throw new Error(data?.error || r.statusText);
  return data;
}
function toast(msg) {
  const t = $('#toast');
  t.textContent = msg; t.style.display = 'block';
  clearTimeout(toast.t); toast.t = setTimeout(() => t.style.display = 'none', 3500);
}
const guard = fn => async (...a) => { try { await fn(...a); } catch (e) { toast(e.message); } };

// ---------- inventory ----------
let invFilter = { q: '', form: '', archived: '', summary: true }; // archived: '' in stock, 'used' used up, 'all' everything archived
// A table of filament left, by filament type down and roll state across.
function stockSummary(rows, states) {
  const NONE = 'No state';
  const cols = [...states.map(t => t.name), NONE].filter(c => rows.some(s => (s.state || NONE) === c));
  const types = [...new Set(rows.map(s => s.detail || s.material || 'Unknown'))].sort((a, b) => a.localeCompare(b));
  if (!types.length) return '';
  const kg = g => (g / 1000).toFixed(g >= 10000 ? 1 : 2) + ' kg';
  const cell = l => {
    if (!l.length) return '<td class="num muted">–</td>';
    const unweighed = l.filter(s => s.remaining_g == null).length;
    return `<td class="num" title="${l.length} roll${l.length === 1 ? '' : 's'}${unweighed ? `, ${unweighed} not weighed` : ''}">${kg(l.reduce((t, s) => t + (s.remaining_g || 0), 0))} <span class="muted">(${l.length})</span></td>`;
  };
  const pick = (type, col) => rows.filter(s => (type == null || (s.detail || s.material || 'Unknown') === type) && (col == null || (s.state || NONE) === col));
  return `<details class="panel" ${invFilter.summary ? 'open' : ''} id="summary"><summary><b>Summary</b> <span class="muted">filament left by type and state; rolls in brackets</span></summary>
    <div style="overflow-x:auto"><table><thead><tr><th>Filament</th>${cols.map(c => `<th class="num">${esc(c)}</th>`).join('')}<th class="num">Total</th></tr></thead>
    <tbody>${types.map(t => `<tr><td>${esc(t)}</td>${cols.map(c => cell(pick(t, c))).join('')}${cell(pick(t, null))}</tr>`).join('')}
    <tr style="font-weight:600"><td>Total</td>${cols.map(c => cell(pick(null, c))).join('')}${cell(rows)}</tr></tbody></table></div></details>`;
}

async function inventory() {
  const [spools, states, st] = await Promise.all([api('GET', 'spools' + (invFilter.archived ? '?archived=1' : '')), api('GET', 'states'), api('GET', 'settings')]);
  const flags = s => (s.unscanned ? ' <span class="badge">not scanned</span>' : '') + (s.empty ? ' <span class="badge warn">empty</span>' : '') + (s.needs_dry ? ' <span class="badge warn" title="Has taken up enough moisture to be due for drying">needs drying</span>' : '');
  const q = invFilter.q.toLowerCase();
  const rows = spools.filter(s => (!invFilter.form || s.form === invFilter.form) && (invFilter.archived !== 'used' || s.empty) &&
    (!q || `${s.detail} ${s.color_name} ${s.location} ${s.note}`.toLowerCase().includes(q)));
  if (invFilter.archived) rows.sort((a, b) => (b.archived_at || '').localeCompare(a.archived_at || ''));
  const day = t => t ? new Date(t).toLocaleDateString() : '';
  // How long a roll was in use: from first seen out of its wrapping to archived.
  const lasted = s => {
    if (!s.opened_at || !s.archived_at) return '';
    const d = Math.round((new Date(s.archived_at) - new Date(s.opened_at)) / 864e5);
    return d < 1 ? 'under a day' : d === 1 ? '1 day' : d + ' days';
  };
  const gone = rows.filter(s => s.empty), spent = gone.filter(s => s.cost_cents != null);
  const tally = !invFilter.archived
    ? `${rows.length} of ${spools.length}${rows.some(s => s.value_cents != null) ? ` · ${money(rows.reduce((t, s) => t + (s.value_cents || 0), 0))} of filament left on the rolls with a known cost` : ''}`
    : `${gone.length} used up${spent.length ? ` (${money(spent.reduce((t, s) => t + s.cost_cents, 0))}${spent.length < gone.length ? ' for the ' + spent.length + ' with a known cost' : ''})` : ''}${rows.length > gone.length ? ` · ${rows.length - gone.length} archived with filament left` : ''}`;
  const head = invFilter.archived
    ? '<th>Filament</th><th>Type</th><th class="num">Left</th><th>Archived</th><th>In use for</th><th class="num">Cost</th>'
    : '<th>Filament</th><th>Type</th><th class="num">Remaining</th><th>Location</th><th>Last weighed</th>';
  const line = s => invFilter.archived
    ? `<td>${sw(s)}${name(s)}</td><td><span class="badge">${esc(s.form)}</span> <span class="badge${s.empty ? '' : ' warn'}">${s.empty ? 'used up' : 'not used up'}</span></td>
      <td class="num">${grams(s)}</td><td>${esc(day(s.archived_at))}</td><td class="muted">${esc(lasted(s))}</td><td class="num">${esc(money(s.cost_cents))}</td>`
    : `<td>${sw(s)}${name(s)}</td><td><span class="badge">${esc(s.state || s.form)}</span>${flags(s)}</td>
      <td class="num">${grams(s)}${s.percent == null ? '' : `<span class="bar"><i style="width:${s.percent}%"></i></span>`}</td>
      <td>${where(s)}</td><td class="muted">${esc(when(s.weighed_at))}</td>`;
  main.innerHTML = `${invFilter.archived ? '' : stockSummary(rows, states)}<div class="panel">
    <div class="row" style="margin-bottom:12px">
      <label>Search <input id="q" value="${esc(invFilter.q)}" placeholder="material, colour, rack"></label>
      <label>Type <select id="form"><option value="">All</option><option value="spool">Spools</option><option value="refill">Refills</option></select></label>
      <label>Show <select id="arch"><option value="">In stock</option><option value="used">Used up</option><option value="all">All archived</option></select></label>
      <span class="muted">${tally} · ${st.empty_spools} empty spool${st.empty_spools === 1 ? '' : 's'} on hand</span>
    </div>
    ${rows.length ? `<table><thead><tr>${head}</tr></thead>
    <tbody>${rows.map(s => `<tr class="click" data-id="${s.id}">${line(s)}</tr>`).join('')}</tbody></table>`
      : `<div class="empty">${invFilter.archived ? (invFilter.archived === 'used' ? 'No rolls have been used up yet.' : 'Nothing has been archived.') : spools.length ? 'Nothing matches.' : 'No spools yet. Scan one at the station, or try the simulator on the Station tab.'}</div>`}
  </div>`;
  if ($('#summary')) $('#summary').ontoggle = e => { invFilter.summary = e.target.open; };
  $('#form').value = invFilter.form; $('#arch').value = invFilter.archived;
  $('#q').oninput = e => { invFilter.q = e.target.value; clearTimeout(inventory.t); inventory.t = setTimeout(() => inventory().then(() => { const i = $('#q'); i.focus(); i.setSelectionRange(i.value.length, i.value.length); }), 250); };
  $('#form').onchange = e => { invFilter.form = e.target.value; inventory(); };
  $('#arch').onchange = e => { invFilter.archived = e.target.value; inventory(); };
  main.querySelectorAll('tr.click').forEach(tr => tr.onclick = () => spoolDialog(tr.dataset.id));
}

// ---------- spool detail ----------
async function spoolDialog(id) {
  const [{ spool: s, weighings, same_filament }, racks, orders] = await Promise.all([api('GET', 'spools/' + id), api('GET', 'racks'), api('GET', 'orders')]);
  const states = await api('GET', 'states');
  const pendingOpts = orders.flatMap(o => o.items.filter(i => i.pending > 0 || i.open || i.id === s.order_item_id).map(i =>
    `<option value="${i.id}" ${i.id === s.order_item_id ? 'selected' : ''}>${esc(i.product)} ${esc(i.name)} · ${esc(money(i.unit_cost_cents, o.currency))} · ${esc(o.order_no || o.ordered_at)}</option>`));
  const free = racks.flatMap(r => r.slots.filter(x => !x.spool).map(x =>
    `<option value="${x.id}">${esc(r.name)}${x.side ? ' / Side ' + esc(x.side) : ''} / Row ${x.row} / Slot ${x.slot}</option>`));
  // Printer slots holding a roll whose tag the printer could not read: this
  // roll can be said to be the one in there.
  const unread = ((await api('GET', 'printer').catch(() => null)) || {}).unread || [];
  free.push(...unread.map(u => `<option value="printer:${esc(u)}">Printer: ${esc(u)} (the printer cannot read its tag)</option>`));
  const others = same_filament.filter(o => o.form !== s.form || o.form === 'refill');
  dlg.innerHTML = `
    <h2>${sw(s)}${name(s)} <span class="badge">${esc(s.form)}</span>${s.archived ? ' <span class="badge">archived</span>' : ''}${s.unscanned ? ' <span class="badge">not scanned yet</span>' : ''}${s.custom ? ' <span class="badge" title="Known by a plain NFC sticker, not a Bambu Lab tag">sticker</span>' : ''}</h2>
    <div class="bigloc">${where(s)}</div>
    <dl>
      <dt>Remaining</dt><dd>${grams(s)}${s.percent == null ? '' : ` of ${s.nominal_g} g (${s.percent}%)`}</dd>
      <dt>State</dt><dd>${esc(s.state) || '<span class="muted">not set</span>'}${s.sealed ? ' <span class="muted">(unopened, counted as full)</span>' : ''}</dd>
      <dt>Scale reading</dt><dd>${s.gross_g == null ? '—' : s.gross_g + ' g'}${s.sealed ? '' : `, less ${s.tare_g} g empty weight${s.tare_override_g == null ? '' : ' (set for this one)'}`}</dd>
      <dt>Cost</dt><dd>${s.cost_cents == null ? '<span class="muted">not known</span>' : `${esc(money(s.cost_cents))} new${s.value_cents == null ? '' : `, ${esc(money(s.value_cents))} of filament left`}`}</dd>
      <dt>Print temps</dt><dd>nozzle ${s.hotend_min_c}–${s.hotend_max_c} °C, bed ${s.bed_temp_c} °C</dd>
      <dt>Drying</dt><dd>${s.dry_temp_c} °C for ${s.dry_hours} h${s.dried_at ? ` · last dried ${esc(new Date(s.dried_at).toLocaleDateString())}` : ''}${s.opened_at ? ` · opened ${esc(new Date(s.opened_at).toLocaleDateString())}` : ''}${s.needs_dry ? ' <span class="badge warn">needs drying</span>' : ''}</dd>
      ${s.damp_pct == null ? '' : `<dt>Moisture</dt><dd><span title="Counted from when it was opened or last dried: time in the room by the humidity set for it in Settings, time in the printer by the humidity there, time in a kept-dry state not at all. The limit is for ${esc(s.damp_class)}.">${Math.min(s.damp_pct, 999)}% of the way to needing drying</span> <span class="muted">· ${s.damp_rate === 0 ? 'not adding to it where it is now' : `adding to it at ${Math.round(s.damp_rate * 100)}% of the speed of air at 50% humidity`}</span></dd>`}
      <dt>Made</dt><dd>${esc(s.produced_at) || '—'}</dd>
      <dt>Tag</dt><dd class="muted">${esc(s.material_id)} ${esc(s.variant_id)} · #${esc(s.color_hex)} · ${esc(s.tray_uid.slice(0, 12))}…</dd>
    </dl>
    ${others.length ? `<h3>Same filament elsewhere</h3><table>${others.map(o =>
      `<tr><td><span class="badge">${esc(o.form)}</span></td><td class="num">${grams(o)}</td><td>${where(o)}</td></tr>`).join('')}</table>` : ''}
    <h3>Edit</h3>
    <div class="row">
      <label>State <select id="d-state"><option value="">Not set</option>${states.map(t => `<option value="${t.id}" ${t.id === s.state_id ? 'selected' : ''}>${esc(t.name)}</option>`).join('')}</select></label>
      <label>Colour name <input id="d-color" value="${esc(s.color_name)}"></label>
      <label>Colour <input id="d-hex" type="color" value="#${/^[0-9a-f]{6}/i.test(s.color_hex) ? esc(s.color_hex.slice(0, 6)) : '808080'}"></label>
      <label>Scale reading (g) <input id="d-gross" type="number" min="0" style="width:110px" value="${s.gross_g ?? ''}"></label>
      <label>Empty weight (g) <input id="d-tare" type="number" min="0" style="width:110px" placeholder="${s.tare_g}" value="${s.tare_override_g ?? ''}"></label>
    </div>
    ${s.custom ? `<div class="row" style="margin-top:10px" title="This roll is known by a plain NFC sticker, so what it is is typed in here">
      <label>Filament <input id="c-detail" value="${esc(s.detail)}" maxlength="60" placeholder="Brand and product" style="width:220px"></label>
      <label>Material <input id="c-material" value="${esc(s.material)}" placeholder="PLA" style="width:90px" list="c-materials"><datalist id="c-materials">${['PLA', 'PETG', 'ABS', 'ASA', 'TPU', 'PC', 'PA', 'PVA'].map(m => `<option value="${m}">`).join('')}</datalist></label>
      <label>Sold as (g) <input id="c-nominal" type="number" min="1" value="${s.nominal_g}" style="width:90px"></label>
      <label>Nozzle (°C) <span class="nowrap"><input id="c-hmin" type="number" min="0" value="${s.hotend_min_c}" style="width:70px"> – <input id="c-hmax" type="number" min="0" value="${s.hotend_max_c}" style="width:70px"></span></label>
      <label>Bed (°C) <input id="c-bed" type="number" min="0" value="${s.bed_temp_c}" style="width:70px"></label>
      <label>Dry at (°C) <input id="c-dtemp" type="number" min="0" value="${s.dry_temp_c}" style="width:70px"></label>
      <label>for (h) <input id="c-dhours" type="number" min="0" value="${s.dry_hours}" style="width:70px"></label>
    </div>` : ''}
    <div class="row" style="margin-top:10px">
      <label>Cost when new <input id="d-cost" type="number" min="0" step="0.01" style="width:110px" value="${s.cost_cents == null ? '' : (s.cost_cents / 100).toFixed(2)}"></label>
      <label>From purchase <select id="d-item"><option value="">None</option>${pendingOpts.join('')}</select></label>
    </div>
    <label style="margin-top:10px">Note <input id="d-note" value="${esc(s.note)}"></label>
    <div class="row" style="margin-top:10px">
      <label>Move to <select id="d-slot"><option value="">Keep</option><option value="auto">First free ${esc(s.form)} slot</option><option value="none">Off the racks</option>${free.join('')}</select></label>
      <button class="primary" id="d-save">Save</button>
    </div>
    <h3>Actions</h3>
    <div class="row">
      <button id="d-form">${s.form === 'refill' ? 'Loaded onto a spool' : 'This is a bare refill'}</button>
      ${s.archived ? '' : `<button id="d-printer">${s.in_printer ? 'Back from the printer' : 'Take to the printer'}</button><button id="d-dried">Dried today</button>`}
      <button id="d-arch">${s.archived ? 'Restore' : 'Archive (used up)'}</button>
      <button class="danger" id="d-del">Delete</button>
      <button id="d-close" style="margin-left:auto">Close</button>
    </div>
    ${weighings.length ? `<h3>Weigh history</h3><table>${weighings.slice(0, 8).map(w =>
      `<tr><td class="muted">${esc(when(w.at))}</td><td class="num">${w.gross_g} g on the scale</td></tr>`).join('')}</table>` : ''}`;
  const done = async msg => { toast(msg); dlg.close(); await route(); };
  $('#d-close').onclick = () => dlg.close();
  $('#d-hex').oninput = e => { e.target.dataset.touched = '1'; };
  $('#d-save').onclick = guard(async () => {
    const patch = { color_name: $('#d-color').value, note: $('#d-note').value };
    if (s.custom) {
      for (const [f, el, cur] of [['detail', '#c-detail', s.detail], ['material', '#c-material', s.material]]) if ($(el).value.trim() !== cur) patch[f] = $(el).value;
      for (const [f, el, cur] of [['nominal_g', '#c-nominal', s.nominal_g], ['hotend_min_c', '#c-hmin', s.hotend_min_c], ['hotend_max_c', '#c-hmax', s.hotend_max_c],
        ['bed_temp_c', '#c-bed', s.bed_temp_c], ['dry_temp_c', '#c-dtemp', s.dry_temp_c], ['dry_hours', '#c-dhours', s.dry_hours]]) if (Number($(el).value) !== cur) patch[f] = Number($(el).value);
    }
    if ($('#d-hex').value.slice(1).toLowerCase() !== (s.color_hex || '').slice(0, 6).toLowerCase() && $('#d-hex').dataset.touched) patch.color_hex = $('#d-hex').value.slice(1);
    const g = $('#d-gross').value, t = $('#d-tare').value;
    if (g !== '' && Number(g) !== s.gross_g) patch.gross_g = Number(g);
    if ((t === '' ? null : Number(t)) !== s.tare_override_g) patch.tare_override_g = t === '' ? null : Number(t);
    const state = $('#d-state').value === '' ? null : Number($('#d-state').value);
    if (state !== s.state_id) patch.state_id = state;
    const item = $('#d-item').value === '' ? null : Number($('#d-item').value), cost = $('#d-cost').value;
    if (item !== s.order_item_id) patch.order_item_id = item; // linking takes the purchase's cost
    else if ((cost === '' ? null : toCents(cost)) !== s.cost_cents) patch.cost_cents = cost === '' ? null : toCents(cost);
    await api('PATCH', 'spools/' + id, patch);
    const slot = $('#d-slot').value;
    if (slot.startsWith('printer:')) await api('PATCH', 'spools/' + id, { in_printer: true, printer_slot: slot.slice(8) });
    else if (slot) await api('POST', `spools/${id}/move`, slot === 'auto' ? { auto: true } : { slot_id: slot === 'none' ? null : Number(slot) });
    await done('Saved');
  });
  $('#d-form').onclick = guard(async () => {
    const r = await api('PATCH', 'spools/' + id, { form: s.form === 'refill' ? 'spool' : 'refill' });
    await done(r.location ? 'Now goes in ' + r.location : `No free ${r.form} slot`);
  });
  if ($('#d-printer')) $('#d-printer').onclick = guard(async () => {
    const r = await api('PATCH', 'spools/' + id, { in_printer: !s.in_printer });
    await done(r.location ? 'Now: ' + r.location : `No free ${r.form} slot`);
  });
  if ($('#d-dried')) $('#d-dried').onclick = guard(async () => { await api('PATCH', 'spools/' + id, { dried: true }); await done('Marked as dried today'); });
  $('#d-arch').onclick = guard(async () => { await api('PATCH', 'spools/' + id, { archived: !s.archived }); await done(s.archived ? 'Restored' : 'Archived'); });
  $('#d-del').onclick = guard(async () => {
    if (!confirm(s.unscanned ? 'Remove this roll from the rack? It goes back to the waiting list on the Purchases page.' : 'Delete this spool and its weigh history? Scanning it again will register it as new.')) return;
    await api('DELETE', 'spools/' + id); await done('Deleted');
  });
  if (!dlg.open) dlg.showModal();
}

// ---------- find ----------
let findState = { key: '', grams: '' };
async function find() {
  const fils = await api('GET', 'filaments');
  const key = f => f.detail + '|' + f.color_hex;
  // Types to search across every colour: the materials, then the product lines.
  const count = {}, bump = t => { if (t) count[t] = (count[t] || 0) + 1; };
  fils.forEach(f => { bump(f.material); if (f.detail !== f.material) bump(f.detail); });
  const mats = [...new Set(fils.map(f => f.material).filter(Boolean))].sort();
  const lines = [...new Set(fils.map(f => f.detail).filter(d => d && !mats.includes(d)))].sort();
  const typeOpt = t => `<option value="type:${esc(t)}">Any ${esc(t)} (${count[t]} colour${count[t] === 1 ? '' : 's'})</option>`;
  main.innerHTML = `<div class="panel"><h2>Find filament</h2>
    ${fils.length ? `<div class="row">
      <label>Filament <select id="f-fil">
        <optgroup label="Any colour of a type">${mats.map(typeOpt).join('')}${lines.map(typeOpt).join('')}</optgroup>
        <optgroup label="One filament">${fils.map(f => `<option value="${esc(key(f))}">${esc(f.detail)} — ${esc(f.color_name)} (#${esc(f.color_hex.slice(0, 6))}), ${f.total_g} g weighed</option>`).join('')}</optgroup>
      </select></label>
      <label>Needed (g) <input id="f-g" type="number" min="1" style="width:110px" value="${esc(findState.grams)}" placeholder="from slicer"></label>
      <button class="primary" id="f-go">Find</button></div>
    <p class="muted" id="f-hint"></p>
    <div id="f-out"></div>` : '<div class="empty">No filament in stock yet.</div>'}</div>`;
  if (!fils.length) return;
  if ([...$('#f-fil').options].some(o => o.value === findState.key)) $('#f-fil').value = findState.key;
  const isType = () => $('#f-fil').value.startsWith('type:');
  const hint = () => { $('#f-hint').textContent = isType()
    ? 'Suggests a roll of that type in any colour. Leave the grams empty to see every roll of the type.'
    : 'Checks one filament against the grams the slicer reports.'; };
  hint();
  const list = (title, l) => l.length ? `<h3>${title}</h3><table>${l.map(s =>
    `<tr class="click" data-id="${s.id}"><td>${sw(s)}<span class="badge">${esc(s.form)}</span></td><td class="num">${grams(s)}</td><td>${where(s)}</td></tr>`).join('')}</table>` : '';
  const named = s => `${sw(s)}${esc(s.detail)} — ${esc(s.color_name || 'no colour name')}`;
  const why = s => [s.needs_dry && '<span class="badge warn">needs drying</span>', s.in_printer && '<span class="badge">in the printer</span>',
    s.form === 'refill' && '<span class="badge">refill</span>', s.sealed ? '<span class="badge">unopened</span>' : '<span class="badge">opened</span>'].filter(Boolean).join(' ');
  const typeList = (title, l) => l.length ? `<h3>${title}</h3><table>${l.map(s =>
    `<tr class="click" data-id="${s.id}"><td>${named(s)}</td><td>${why(s)}</td><td class="num">${grams(s)}</td><td>${where(s)}</td></tr>`).join('')}</table>` : '';
  const clicks = () => $('#f-out').querySelectorAll('tr.click').forEach(tr => tr.onclick = () => spoolDialog(tr.dataset.id));
  const goType = async (type, g) => {
    const r = await api('GET', `find?type=${encodeURIComponent(type)}&grams=${g}`);
    const best = r.fits[0], need = g ? `${g} g` : 'filament';
    const at = best && (best.location || 'no assigned place');
    const v = {
      yes: ['yes', best && `Use ${best.detail} ${best.color_name} at ${at} (${best.remaining_g} g left).`],
      damp: ['mid', best && `${best.detail} ${best.color_name} at ${at} holds enough, but is due for drying first.`],
      split: ['mid', `No single ${type} roll has ${need}: ${r.total_g} g in total across ${r.short.length} roll${r.short.length === 1 ? '' : 's'}.`],
      unknown: ['mid', `Can't tell: the only ${type} rolls that might do have not been weighed.`],
      no: ['no', `No ${type} in stock.`],
    }[r.verdict];
    $('#f-out').innerHTML = `<div class="verdict ${v[0]}">${esc(v[1])}</div>` +
      typeList(g ? 'Rolls that fit, best first' : `Every ${esc(type)} roll, best first`, r.fits) +
      typeList('Rolls without enough', r.short) + typeList('Not weighed yet', r.unweighed);
    clicks();
  };
  const go = guard(async () => {
    findState = { key: $('#f-fil').value, grams: $('#f-g').value };
    const g = Number(findState.grams);
    if (isType()) return goType(findState.key.slice(5), g > 0 ? Math.round(g) : 0);
    if (!(g > 0)) return toast('Enter the grams the slicer reports');
    const [detail, color] = findState.key.split('|');
    const r = await api('GET', `find?detail=${encodeURIComponent(detail)}&color=${color}&grams=${g}`);
    const best = r.enough[0];
    const v = {
      yes: ['yes', best && `Yes. Use the spool at ${best.location || 'no assigned place'} (${best.remaining_g} g left).`],
      refill: ['mid', `No loaded spool has ${g} g, but a refill does. Load it first.`],
      split: ['mid', `Only by swapping rolls mid-print: ${r.total_g} g in total, no single roll has ${g} g.`],
      unknown: ['mid', 'Can\'t tell: the matching rolls have not been weighed.'],
      no: ['no', `No. Only ${r.total_g} g in stock, ${g - r.total_g} g short.`],
    }[r.verdict];
    $('#f-out').innerHTML = `<div class="verdict ${v[0]}">${esc(v[1])}</div>` +
      list('Spools with enough', r.enough) + list('Spools without enough', r.short) +
      list('Refills', r.refills) + list('Not weighed yet', r.unweighed);
    clicks();
  });
  $('#f-fil').onchange = () => { hint(); $('#f-out').innerHTML = ''; if (isType()) go(); };
  $('#f-go').onclick = go;
  $('#f-g').onkeydown = e => { if (e.key === 'Enter') go(); };
  if (findState.grams || isType()) go();
}

// ---------- check a MakerWorld model ----------
let modelState = { url: '', profiles: null, data: null };
const hexSw = hex => `<span class="sw" style="background:${css(hex)}"></span>`;
// The store names a colour with its line in front ("Matte Terracotta" of "PLA Matte"); say the line once.
const kitName = k => {
  const line = k.product.split(' ').pop();
  const colour = k.name.toLowerCase().startsWith(line.toLowerCase() + ' ') ? k.name.slice(line.length + 1) : k.name;
  return `${k.product} ${colour}${k.color_code ? ` (${k.color_code})` : ''}`;
};
const link = (url, text) => /^https:\/\//.test(url || '') ? `<a href="${esc(url)}" target="_blank" rel="noopener noreferrer">${esc(text)}</a>` : esc(text);
const rollsFor = g => { const n = Math.ceil(g / 1000); return `${n} × 1 kg roll${n > 1 ? 's' : ''}`; };
// How strictly stock is matched to what a model calls for; remembered between visits.
const matchMode = () => localStorage.getItem('modelMatch') === 'close' ? 'close' : 'exact';

async function loadModel() {
  let path = 'makerworld?url=' + encodeURIComponent(modelState.url);
  path += '&match=' + matchMode();
  if (modelState.profiles) path += '&profiles=' + modelState.profiles.join(',');
  modelState.data = await api('GET', path);
  modelState.profiles = modelState.data.profiles.filter(p => p.selected).map(p => p.id);
}
function modelResult(d) {
  const label = {
    yes: ['yes', 'In stock'], refill: ['mid', 'In stock as a refill: load it first'], split: ['mid', 'Only across several rolls'],
    short: ['no', 'Not enough'], unweighed: ['mid', 'In stock, not weighed'], missing: ['no', 'Not in stock'], incoming: ['mid', 'On order'],
  };
  const reqRow = r => {
    const m = r.matches[0];
    // A different filament of a similar colour is worth knowing about, but it is not the one asked for.
    const [cls, text] = r.status === 'yes' && m && m.closeness !== 'exact' && (r.kit || m.closeness === 'similar')
      ? ['mid', m.closeness === 'close' ? 'Close colour in stock' : 'Similar colour in stock'] : label[r.status];
    const near = (r.near || []).slice(0, 3).map(o => `${hexSw(o.color_hex)}${esc(o.detail)} ${esc(o.color_name)} <span class="muted">(${o.closeness} colour, ${o.have_g} g${o.use ? ', ' + where(o.use) : ''})</span>`).join('<br>');
    const detail = !m ? (near ? `<span class="muted">Not the same filament, but near:</span><br>${near}` : r.incoming.some(i => i.exact) ? 'None in stock yet' : `Nothing within reach of this colour in ${esc(r.type)}`)
      : `${hexSw(m.color_hex)}${esc(m.detail)} <span class="muted">${esc(m.color_name)}, ${m.closeness === 'exact' ? 'the kit filament' : m.closeness + ' colour'}</span><br>` +
        (m.use ? `<b>${where(m.use)}</b> <span class="muted">(${m.use.remaining_g} g left${m.use.cost_cents == null ? '' : `, ${esc(money(m.use.cost_cents))} a roll`})</span>`
          : `<span class="muted">${m.have_g} g weighed across ${m.rolls.length} roll${m.rolls.length > 1 ? 's' : ''}</span>`);
    const inc = r.incoming.map(i => `<div class="muted" style="margin-top:4px">${i.exact ? 'On order' : 'Possibly on order'}: ${i.rolls} × ${esc(i.product)} ${esc(i.name)}${i.color_code ? ` (${esc(i.color_code)})` : ''}, ${esc(i.order_no || 'order')} ${esc(i.ordered_at)}${i.gift ? ', free gift' : i.unit_cost_cents ? `, ${esc(money(i.unit_cost_cents))} a roll` : ''}</div>`).join('');
    const more = r.matches.slice(1, 4).map(o => `${hexSw(o.color_hex)}${esc(o.detail)} ${esc(o.color_name)} (${o.have_g} g)`).join(' &nbsp; ');
    const calls = r.kit ? `${link(r.kit.url, kitName(r.kit))} <span class="muted">${esc(r.kit.code)} · #${esc(r.color_hex)}</span>`
      : `${esc(r.type)} <span class="muted">${esc(r.color_name)} #${esc(r.color_hex)}</span>`;
    const price = r.cost_cents == null ? '<span class="muted">–</span>'
      : `${esc(money(r.cost_cents))}${r.cost_from === 'order' ? '<div class="muted" style="font-size:12px">roll on order</div>' : ''}`;
    return `<tr><td>${hexSw(r.color_hex)}${calls}</td>
      <td class="num">${r.grams} g</td><td class="num nowrap">${price}</td><td class="verdict ${cls} nowrap" style="font-size:14px">${text}${r.short_g && m ? `, ${r.short_g} g short` : ''}</td>
      <td>${detail}${inc}${more ? `<div class="muted" style="margin-top:4px">Also: ${more}</div>` : ''}</td></tr>`;
  };
  const order = d.requirements.filter(r => r.short_g > 0);
  const priced = d.requirements.filter(r => r.cost_cents != null);
  const costRow = priced.length ? `<tr style="font-weight:600"><td>Filament cost of this print</td><td class="num">${priced.reduce((t, r) => t + r.grams, 0)} g</td>
    <td class="num nowrap">${esc(money(priced.reduce((t, r) => t + r.cost_cents, 0)))}</td>
    <td colspan="2" class="muted" style="font-weight:400">${priced.length === d.requirements.length ? 'every filament priced' : `${priced.length} of ${d.requirements.length} filaments priced; the rest have no roll in stock or on order with a known price`}</td></tr>` : '';
  const extraOrder = d.kit_extras.filter(k => !k.rolls.length && !k.incoming_rolls);
  const orderText = order.map(r => `${r.kit ? `${kitName(r.kit)} [${r.kit.code}]` : `${r.type} ${r.color_name} (#${r.color_hex})`}: ${r.short_g} g needed, ${rollsFor(r.short_g)}`)
    .concat(extraOrder.map(k => `${kitName(k)} [${k.code}]: amount not known`)).join('\n');
  const extras = d.kit_extras.length ? `<h3>Kit filaments not tied to a colour above</h3>
    <table>${d.kit_extras.map(k => `<tr><td>${link(k.url, kitName(k))} <span class="muted">${esc(k.code)}</span></td>
      <td>${k.rolls.length ? `In stock: ${k.have_g} g weighed, ${k.rolls.map(where).join('; ')}` : k.incoming_rolls ? '' : '<span class="verdict no" style="font-size:14px">Not in stock</span>'}
        ${k.incoming_rolls ? `<span class="verdict mid" style="font-size:14px">On order: ${k.incoming_rolls} roll${k.incoming_rolls > 1 ? 's' : ''}</span>` : ''}</td></tr>`).join('')}</table>
    <p class="muted">The selected profiles list more or fewer colours than the kit, so the amount needed of these is not known.</p>` : '';
  return `<div class="panel"><h2>${link(d.design.url, d.design.title)}</h2>
    ${d.kit ? `<p>Ready-to-build kit: ${link(d.kit.url, d.kit.title)} <span class="muted">${esc(d.kit.sku)}</span></p>` : ''}
    <h3>Print profiles to include</h3>
    ${d.profiles.map(p => `<label style="display:block;color:var(--text);font-size:14px"><input type="checkbox" class="m-prof" value="${p.id}" ${p.selected ? 'checked' : ''}>
      ${esc(p.title)} <span class="muted">${esc(p.printer)} · ${Math.round(p.weight_g)} g · ${p.filaments.length} filament${p.filaments.length === 1 ? '' : 's'}</span></label>`).join('')}
    </div>
    <div class="panel"><h2>Filament needed</h2>
    ${d.requirements.length ? `<table><thead><tr><th>Model calls for</th><th class="num">Needed</th><th class="num">Cost</th><th>Stock</th><th>Best match</th></tr></thead>
      <tbody>${d.requirements.map(reqRow).join('')}${costRow}</tbody></table>` : '<div class="empty">Select at least one profile.</div>'}
    ${extras}
    <p class="muted">${d.requirements.some(r => r.kit)
      ? 'Named filaments come from the model\'s kit list and are matched to stock by the code on the spool\'s tag. Each is tied to a sliced colour by tag colour or by its name, so check the swatch beside it makes sense.'
      : 'Colours are the ones the designer sliced with, so stock is matched by nearness. Check the swatches before trusting a match.'}</p></div>
    ${d.requirements.length ? `<div class="panel"><h2>To order</h2>${order.length + extraOrder.length
      ? `<pre id="m-order" style="white-space:pre-wrap;margin:0 0 10px">${esc(orderText)}</pre><button id="m-copy">Copy list</button>`
      : `<div class="verdict yes">Nothing. ${d.requirements.some(r => r.status === 'incoming') ? 'Stock and rolls already on order cover every filament.' : 'Stock covers every filament.'}</div>`}</div>` : ''}`;
}
async function model() {
  main.innerHTML = `<div class="panel"><h2>Check a MakerWorld model</h2>
    <div class="row"><label style="flex:1;min-width:260px">Model link <input id="m-url" value="${esc(modelState.url)}" placeholder="https://makerworld.com/en/models/..."></label>
    <label>Match stock by <select id="m-match">
      <option value="exact" title="Only the filament the model names counts; for colours with no named filament, only a close colour">Exact filament</option>
      <option value="close" title="A close or similar colour of the same material also counts">Close colour</option></select></label>
    <button class="primary" id="m-go">Check</button></div>
    <p class="muted" style="margin:8px 0 0">Exact counts only the filament the model names (or, for a colour with no named filament, a close colour). Close also counts a similar colour of the same material, and leaves it off the order list.</p></div><div id="m-out"></div>`;
  $('#m-match').value = matchMode();
  $('#m-match').onchange = guard(async e => {
    localStorage.setItem('modelMatch', e.target.value);
    if (modelState.data) { await loadModel(); show(); }
  });
  const show = () => {
    const d = modelState.data;
    if (!d) return;
    $('#m-out').innerHTML = modelResult(d);
    main.querySelectorAll('.m-prof').forEach(c => c.onchange = guard(async () => {
      modelState.profiles = [...main.querySelectorAll('.m-prof:checked')].map(x => Number(x.value));
      await loadModel(); show();
    }));
    const copy = $('#m-copy');
    if (copy) copy.onclick = guard(async () => { await navigator.clipboard.writeText($('#m-order').textContent); toast('Copied'); });
  };
  const go = guard(async () => {
    const url = $('#m-url').value.trim();
    if (!url) return toast('Paste a MakerWorld model link');
    modelState = { url, profiles: null, data: null };
    $('#m-out').innerHTML = '<div class="panel empty">Asking MakerWorld…</div>';
    try { await loadModel(); } catch (e) { $('#m-out').innerHTML = `<div class="panel empty">${esc(e.message)}</div>`; return; }
    show();
  });
  $('#m-go').onclick = go;
  $('#m-url').onkeydown = e => { if (e.key === 'Enter') go(); };
  show();
}

// ---------- purchases ----------
const blankItem = () => ({ product: '', name: '', color_code: '', code: '', form: '', nominal_g: 1000, qty: 1, cost: '' });
let draft = { vendor: 'Bambu Lab', order_no: '', ordered_at: '', currency: 'USD', items: [blankItem()], text: '', invoice_id: null };
async function purchases() {
  const orders = await api('GET', 'orders');
  const pending = orders.flatMap(o => o.items.filter(i => !i.box && i.pending > 0).map(i => ({ ...i, o })));
  const boxes = orders.flatMap(o => o.items.filter(i => i.box && i.open).map(i => ({ ...i, o })));
  const itemName = i => `${esc(i.product)} ${esc(i.name)}${i.color_code ? ` <span class="muted">(${esc(i.color_code)})</span>` : ''}`;
  const formOpt = v => ['', 'refill', 'spool'].map(f => `<option value="${f}" ${f === v ? 'selected' : ''}>${f || 'not stated'}</option>`).join('');
  main.innerHTML = `<div class="panel"><h2>Waiting to be scanned</h2>
    ${pending.length ? `<table><thead><tr><th>Filament</th><th>Tag code</th><th>Type</th><th class="num">Each</th><th class="num">Waiting</th><th>Order</th><th></th></tr></thead>
      <tbody>${pending.map(i => `<tr><td>${itemName(i)}</td>
        <td>${i.code ? esc(i.code) : `<button data-code="${i.id}">Set code</button>`}</td><td>${esc(i.form) || '<span class="muted">not stated</span>'}</td>
        <td class="num">${esc(money(i.unit_cost_cents, i.o.currency))}</td><td class="num">${i.pending} of ${i.qty}</td>
        <td class="muted nowrap">${esc(i.o.order_no)} ${esc(i.o.ordered_at)}</td>
        <td class="nowrap"><button data-place="${i.id}" title="Put one of these in a rack without scanning it">Place</button>
          <button data-drop="${i.id}" data-recv="${i.received}" title="Stop waiting for the rest of this item">Not coming</button></td></tr>`).join('')}</tbody></table>
      <p class="muted">Scanning a new spool at the station takes the oldest waiting roll with the same tag code off this list and gives the spool its cost. Rolls without a code are matched on the product name when only one colour of it is waiting; otherwise link them from the spool's detail view. A roll whose tag cannot be read through its wrapping can be put in a rack with Place; it joins the inventory as unopened and takes on its tag the first time that is scanned.</p>`
      : '<div class="empty">Nothing is waiting. Add an order below when you buy filament.</div>'}</div>

    ${boxes.length ? `<div class="panel"><h2>Boxes being unpacked</h2>
      <table><thead><tr><th>Box</th><th>Holds</th><th class="num">Rolls scanned</th><th class="num">Each</th><th class="num">Not filament</th><th>Order</th><th></th></tr></thead>
      <tbody>${boxes.map(i => `<tr><td>${esc(i.product)}</td><td>${esc(i.materials) || '<span class="muted">anything</span>'}</td>
        <td class="num">${i.received}${i.qty ? ` of ${i.qty}` : ' so far'}</td>
        <td class="num">${esc(money(i.unit_cost_cents, i.o.currency))}</td><td class="num">${esc(money(i.other_cents, i.o.currency))}</td>
        <td class="muted nowrap">${esc(i.o.order_no)} ${esc(i.o.ordered_at)}</td>
        <td class="nowrap"><button data-boxqty="${i.id}" title="Say how many rolls were in the box">Roll count</button>
          <button data-boxother="${i.id}" title="The part of the price that paid for things other than filament">Not filament</button>
          <button data-boxclose="${i.id}" title="Everything in it has been scanned">Box is empty</button></td></tr>`).join('')}</tbody></table>
      <p class="muted">A pack or mystery box does not say which filaments are in it. While the station is in Receiving shipment mode, a new roll that no order names goes to the oldest open box that holds its material, and the box's price is shared equally among its rolls. To move a roll to another box, change its purchase in the roll's detail view.</p></div>` : ''}

    <div class="panel"><h2>Add an order</h2>
    <div class="row" style="margin-bottom:12px"><label>Upload a Bambu Lab invoice (PDF) <input id="p-file" type="file" accept="application/pdf,.pdf"></label>
      ${draft.invoice_id ? `<span class="muted">Invoice attached. <a href="/api/invoices/${draft.invoice_id}" target="_blank" rel="noopener">View PDF</a></span>` : ''}</div>
    <label>Or paste the invoice text here <textarea id="p-text" rows="4" placeholder="Copy the text of the invoice PDF, order e-mail or order page and paste it here">${esc(draft.text)}</textarea></label>
    <div class="row" style="margin:8px 0 14px"><button id="p-parse">Read items from text</button><span class="muted">Check what it found before saving; the reader is a best effort.</span></div>
    ${(draft.notes || []).map(n => `<p class="muted">${esc(n)}</p>`).join('')}
    <div class="row">
      <label>Vendor <input id="p-vendor" value="${esc(draft.vendor)}" style="width:140px"></label>
      <label>Order number <input id="p-no" value="${esc(draft.order_no)}" style="width:170px"></label>
      <label>Date <input id="p-date" type="date" value="${esc(draft.ordered_at)}"></label>
      <label>Currency <input id="p-cur" value="${esc(draft.currency)}" style="width:70px" maxlength="3"></label>
    </div>
    <table style="margin-top:10px"><thead><tr><th>Product</th><th>Colour name</th><th>Colour code</th><th>Tag code</th><th>Type</th><th>Grams</th><th>Qty</th><th title="Leave empty if not known; enter 0 for a free gift">Price each</th><th></th></tr></thead>
    <tbody>${draft.items.map((it, n) => it.box ? `<tr data-n="${n}">
      <td><input data-f="product" value="${esc(it.product)}" placeholder="Mystery box" style="width:120px"></td>
      <td colspan="3">Box holding <input data-f="materials" value="${esc(it.materials)}" placeholder="any filament" title="Filament types in it, like PETG or PLA Basic; several separated by commas" style="width:190px"></td>
      <td><select data-f="form">${formOpt(it.form)}</select></td>
      <td><input data-f="nominal_g" type="number" min="0" value="${esc(it.nominal_g)}" style="width:80px"></td>
      <td><input data-f="qty" type="number" min="0" value="${esc(it.qty || '')}" placeholder="?" title="Rolls in the box; leave empty if unknown" style="width:64px"></td>
      <td><input data-f="cost" type="number" min="0" step="0.01" value="${esc(it.cost)}" title="Price of the whole box" style="width:90px"></td>
      <td><button data-rm="${n}" title="Remove this line">✕</button></td></tr>` : `<tr data-n="${n}">
      <td><input data-f="product" value="${esc(it.product)}" placeholder="PLA Basic" style="width:120px"></td>
      <td><input data-f="name" value="${esc(it.name)}" placeholder="Black" style="width:150px"></td>
      <td><input data-f="color_code" value="${esc(it.color_code)}" placeholder="10101" style="width:80px"></td>
      <td><input data-f="code" value="${esc(it.code)}" placeholder="A00-K0" style="width:80px"></td>
      <td><select data-f="form">${formOpt(it.form)}</select></td>
      <td><input data-f="nominal_g" type="number" min="0" value="${esc(it.nominal_g)}" style="width:80px"></td>
      <td><input data-f="qty" type="number" min="1" value="${esc(it.qty)}" style="width:64px"></td>
      <td><input data-f="cost" type="number" min="0" step="0.01" value="${esc(it.cost)}" style="width:90px"></td>
      <td><button data-rm="${n}" title="Remove this line">✕</button></td></tr>`).join('')}</tbody></table>
    <div class="row" style="margin-top:10px"><button id="p-add">Add a line</button><button id="p-addbox">Add a box</button><button class="primary" id="p-save">Save order</button></div>
    <p class="muted">The tag code (like A00-K0) is what lets a scan find its purchase. It is the start of the store SKU and is shown in a spool's detail view under Tag.</p></div>

    <div class="panel"><h2>Orders</h2>
    ${orders.length ? orders.map(o => `<h3>${esc(o.vendor)} ${esc(o.order_no)} <span class="muted">${esc(o.ordered_at)} · ${esc(money(o.items.reduce((t, i) => t + (i.box ? i.box_cost_cents : i.unit_cost_cents * i.qty), 0), o.currency))}</span>
      ${o.invoice_id ? `<a href="/api/invoices/${o.invoice_id}" target="_blank" rel="noopener" style="font-weight:400">invoice PDF</a>` : ''}
      <button class="danger" data-delorder="${o.id}" style="float:right">Delete</button></h3>
      <table>${o.items.map(i => `<tr><td>${itemName(i)}</td><td class="muted">${esc(i.code)}</td><td class="num">${i.box ? `box, ${esc(money(i.box_cost_cents, o.currency))}` : `${i.qty} × ${esc(money(i.unit_cost_cents, o.currency))}`}</td>
        <td class="num">${i.received} received${i.pending ? `, ${i.pending} waiting` : ''}${i.box ? (i.open ? ', open' : ` <button data-boxopen="${i.id}" title="Let it take more rolls">Reopen</button>`) : ''}</td></tr>`).join('')}</table>`).join('')
      : '<div class="empty">No orders yet.</div>'}</div>`;

  const sync = () => {
    Object.assign(draft, { text: $('#p-text').value, vendor: $('#p-vendor').value, order_no: $('#p-no').value, ordered_at: $('#p-date').value, currency: $('#p-cur').value });
    main.querySelectorAll('tr[data-n]').forEach(tr => tr.querySelectorAll('[data-f]').forEach(el => { draft.items[tr.dataset.n][el.dataset.f] = el.value; }));
  };
  $('#p-add').onclick = () => { sync(); draft.items.push(blankItem()); purchases(); };
  $('#p-addbox').onclick = () => { sync(); draft.items.push({ ...blankItem(), box: true, materials: '', qty: 0 }); purchases(); };
  main.querySelectorAll('[data-rm]').forEach(b => b.onclick = () => { sync(); draft.items.splice(Number(b.dataset.rm), 1); if (!draft.items.length) draft.items.push(blankItem()); purchases(); });
  const fill = o => {
    if (o.items.length) draft.items = o.items.map(i => { const c = i.box ? i.box_cost_cents : i.unit_cost_cents; return { ...i, cost: c || i.gift ? (c / 100).toFixed(2) : '' }; });
    if (o.order_no) draft.order_no = o.order_no;
    if (o.ordered_at) draft.ordered_at = o.ordered_at;
    if (o.vendor) draft.vendor = o.vendor;
    if (o.currency) draft.currency = o.currency;
    draft.notes = [o.warning, o.skipped && o.skipped.length ? 'Left out because they are not filament: ' + o.skipped.join(', ') + '.' : ''].filter(Boolean);
    toast(o.items.length ? `Found ${o.items.length} filament line${o.items.length === 1 ? '' : 's'}. Check them before saving.` : 'No filament lines recognised. The text read from the PDF is shown; add the items by hand.');
    purchases();
  };
  $('#p-parse').onclick = guard(async () => { sync(); fill(await api('POST', 'orders/parse', { text: draft.text })); });
  $('#p-file').onchange = guard(async e => {
    const file = e.target.files[0];
    if (!file) return;
    sync();
    const r = await fetch('/api/invoices?name=' + encodeURIComponent(file.name), { method: 'POST', headers: { 'Content-Type': 'application/pdf' }, body: file });
    const data = await r.json().catch(() => null);
    if (!r.ok) throw new Error(data?.error || r.statusText);
    draft.invoice_id = data.invoice_id; draft.text = data.text;
    fill(data.order);
  });
  $('#p-save').onclick = guard(async () => {
    sync();
    const items = draft.items.filter(i => i.product.trim() || i.name.trim()).map(i => i.box ? {
      product: i.product, box: true, materials: i.materials || '', form: i.form, sku: i.sku || '',
      nominal_g: Number(i.nominal_g) || 1000, qty: Number(i.qty) || 0, box_cost_cents: i.cost === '' ? 0 : toCents(i.cost),
    } : ({
      product: i.product, name: i.name, color_code: i.color_code, code: i.code, form: i.form, sku: i.sku || '',
      nominal_g: Number(i.nominal_g) || 1000, qty: Number(i.qty) || 1, unit_cost_cents: i.cost === '' ? 0 : toCents(i.cost),
      gift: i.cost !== '' && toCents(i.cost) === 0, // a price typed as 0 is a free roll; left empty it is not known
    }));
    if (!items.length) return toast('Add at least one line');
    await api('POST', 'orders', { vendor: draft.vendor, order_no: draft.order_no, ordered_at: draft.ordered_at, currency: draft.currency, invoice_id: draft.invoice_id, items });
    draft = { vendor: draft.vendor, order_no: '', ordered_at: '', currency: draft.currency, items: [blankItem()], text: '', invoice_id: null };
    toast('Order saved'); purchases();
  });
  main.querySelectorAll('[data-delorder]').forEach(b => b.onclick = guard(async () => {
    if (!confirm('Delete this order? Rolls still waiting from it leave the list. Spools already received keep their cost.')) return;
    await api('DELETE', 'orders/' + b.dataset.delorder); purchases();
  }));
  main.querySelectorAll('[data-drop]').forEach(b => b.onclick = guard(async () => {
    await api('PATCH', 'order-items/' + b.dataset.drop, { qty: Number(b.dataset.recv) }); purchases();
  }));
  main.querySelectorAll('[data-boxqty]').forEach(b => b.onclick = guard(async () => {
    const n = prompt('How many rolls of filament were in this box? Enter 0 if you do not know yet.');
    if (n !== null && n.trim() !== '' && Number(n) >= 0) { await api('PATCH', 'order-items/' + b.dataset.boxqty, { qty: Math.round(Number(n)) }); purchases(); }
  }));
  main.querySelectorAll('[data-boxother]').forEach(b => b.onclick = guard(async () => {
    const v = prompt('How much of the box price paid for things that are not filament? This part is left out of the cost per roll.');
    if (v !== null && v.trim() !== '' && Number(v) >= 0) { await api('PATCH', 'order-items/' + b.dataset.boxother, { other_cents: toCents(v) }); purchases(); }
  }));
  main.querySelectorAll('[data-boxclose]').forEach(b => b.onclick = guard(async () => {
    await api('PATCH', 'order-items/' + b.dataset.boxclose, { closed: true }); purchases();
  }));
  main.querySelectorAll('[data-boxopen]').forEach(b => b.onclick = guard(async () => {
    await api('PATCH', 'order-items/' + b.dataset.boxopen, { closed: false }); purchases();
  }));
  main.querySelectorAll('[data-place]').forEach(b => b.onclick = guard(async () => {
    const it = pending.find(i => i.id === Number(b.dataset.place));
    const free = (await api('GET', 'racks')).flatMap(r => r.slots.filter(x => !x.spool).map(x =>
      `<option value="${x.id}">${esc(r.name)}${x.side ? ' / Side ' + esc(x.side) : ''} / Row ${x.row} / Slot ${x.slot}</option>`));
    dlg.innerHTML = `<h2>Place without scanning</h2>
      <p>${itemName(it)}</p>
      <p class="muted">Use this for a roll the reader cannot see through its wrapping. It goes into the inventory as unopened and full. Scan it once it is open and it keeps this place.</p>
      <div class="row">
        ${it.form ? '' : '<label>Kind <select id="pl-form"><option value="spool">Spool</option><option value="refill">Refill</option></select></label>'}
        <label>Slot <select id="pl-slot"><option value="">First free slot for its kind</option>${free.join('')}</select></label>
      </div>
      <div class="row" style="margin-top:14px"><button class="primary" id="pl-go">Place</button><button id="pl-cancel">Cancel</button></div>`;
    $('#pl-cancel').onclick = () => dlg.close();
    $('#pl-go').onclick = guard(async () => {
      const body = { form: it.form || $('#pl-form').value };
      if ($('#pl-slot').value) body.slot_id = Number($('#pl-slot').value);
      const sp = await api('POST', `order-items/${it.id}/place`, body);
      dlg.close(); toast('Put it in ' + sp.location); purchases();
    });
    dlg.showModal();
  }));
  main.querySelectorAll('[data-code]').forEach(b => b.onclick = guard(async () => {
    const code = prompt('Tag code for this filament, like A00-K0:');
    if (code) { await api('PATCH', 'order-items/' + b.dataset.code, { code }); purchases(); }
  }));
}

// ---------- racks ----------
const kindOpts = sel => [['spool', 'Spools'], ['refill', 'Refills'], ['any', 'Spools and refills']]
  .map(([v, t]) => `<option value="${v}" ${v === sel ? 'selected' : ''}>${t}</option>`).join('');
// The printer as one more rack: its AMS slots as the printer reports them,
// then any roll taken to the printer that it does not report (an external
// spool, or one checked out at the station).
function printerPanel(pr, spools) {
  const byId = new Map(spools.map(s => [s.id, s]));
  const roll = (s, label, where) => `<div class="cell full ${dark(s.color_hex) ? 'dark' : ''}" data-id="${s.id}" style="background:${css(s.color_hex)}" title="${esc(s.detail)} ${esc(s.color_name)}, ${esc(where)}">${esc(label)}</div>`;
  const units = new Map(); // "AMS 1" -> Map(slot number -> tray)
  const unread = new Set((pr && pr.unread) || []);
  for (const u of unread) { const m = /^(.*) \/ Slot (\d+)$/.exec(u); if (m && !units.has(m[1])) units.set(m[1], new Map()); }
  const other = [];
  for (const t of (pr && pr.trays) || []) {
    const m = /^(.*) \/ Slot (\d+)$/.exec(t.slot);
    if (!m) { other.push(t); continue; }
    if (!units.has(m[1])) units.set(m[1], new Map());
    units.get(m[1]).set(Number(m[2]), t);
  }
  const inAms = new Set(((pr && pr.trays) || []).map(t => t.spool_id).filter(Boolean));
  const loose = [];
  for (const s of spools.filter(s => s.in_printer && !s.archived && !inAms.has(s.id))) {
    // Not in the printer's report (it may not be connected): go by the slot it was last seen in.
    const m = /^(.*) \/ Slot (\d+)$/.exec(s.printer_slot || '');
    if (m && !(units.get(m[1]) || new Map()).has(Number(m[2]))) {
      if (!units.has(m[1])) units.set(m[1], new Map());
      units.get(m[1]).set(Number(m[2]), { slot: s.printer_slot, spool_id: s.id });
      inAms.add(s.id);
    } else loose.push(s);
  }
  if (!units.size && !other.length && !loose.length) return '';
  const count = inAms.size + loose.length;
  let html = `<div class="panel"><div class="row" style="justify-content:space-between">
    <h2>Printer <span class="muted">${count} roll${count === 1 ? '' : 's'}</span></h2>
    <span class="muted">${pr && pr.connected ? 'As the printer reports it' : 'Printer not connected: as last known'}</span></div>`;
  for (const [unit, trays] of [...units].sort((a, b) => a[0].localeCompare(b[0]))) {
    const n = Math.max(4, ...trays.keys());
    html += `<h3>${esc(unit)}</h3><div class="grid" style="grid-template-columns:repeat(${Math.min(n, 8)}, minmax(44px, 1fr))">`;
    for (let i = 1; i <= n; i++) {
      const t = trays.get(i), s = t && byId.get(t.spool_id);
      html += s ? roll(s, i, t.slot)
        : !t && unread.has(`${unit} / Slot ${i}`) ? `<div class="cell" title="${esc(unit)} / Slot ${i}: a roll whose tag the printer cannot read. Open the roll it is and move it here.">${i} ?</div>`
        : t ? `<div class="cell" title="${esc(t.slot)}: ${esc(t.name || t.filament || 'a roll that is not in the inventory')}">${i} ?</div>`
          : `<div class="cell" title="${esc(unit)} / Slot ${i}: empty">${i}</div>`;
    }
    html += '</div>';
  }
  if (loose.length) {
    html += `<h3>At the printer, not in an AMS slot</h3><div class="grid" style="grid-template-columns:repeat(8, minmax(44px, 1fr))">
      ${loose.map(s => roll(s, s.printer_slot || '·', s.printer_slot || 'taken to the printer')).join('')}</div>`;
  }
  return html + '</div>';
}

async function racks() {
  const [list, pr, spools] = await Promise.all([api('GET', 'racks'), api('GET', 'printer').catch(() => null), api('GET', 'spools').catch(() => [])]);
  main.innerHTML = printerPanel(pr, spools) + list.map(r => {
    const used = r.slots.filter(s => s.spool).length;
    return `<div class="panel"><div class="row" style="justify-content:space-between">
      <h2>${esc(r.name)} <span class="muted">${used} of ${r.slots.length} used</span></h2>
      <label>Holds <select data-kind="${r.id}">${kindOpts(r.kind)}</select></label>
      <button class="danger" data-del="${r.id}" data-name="${esc(r.name)}" data-used="${used}">Delete rack</button></div>
      ${r.sides.map((side, si) => `${side ? `<h3>Side ${esc(side)}</h3>` : ''}
        <div class="grid" style="grid-template-columns:repeat(${r.slots_per_row}, minmax(44px, 1fr))">
        ${r.slots.filter(s => s.side_idx === si).map(s => s.spool
          ? `<div class="cell full ${dark(s.spool.color_hex) ? 'dark' : ''}" data-id="${s.spool.id}" style="background:${css(s.spool.color_hex)}" title="${esc(s.spool.detail)} ${esc(s.spool.color_name)}, row ${s.row} slot ${s.slot}">${s.row}-${s.slot}</div>`
          : `<div class="cell" title="Row ${s.row}, slot ${s.slot}: free">${s.row}-${s.slot}</div>`).join('')}
        </div>`).join('')}</div>`;
  }).join('') + `<div class="panel"><h2>Add a rack</h2>
    <p class="muted">Cells are labelled row-slot. A new roll takes the first free slot in a rack that holds its kind, in the order racks were added.</p>
    <div class="row">
      <label>Name <input id="r-name" placeholder="Rack 1"></label>
      <label>Holds <select id="r-kind">${kindOpts('spool')}</select></label>
      <label>Sides <input id="r-sides" placeholder="A, B" style="width:110px" title="Comma separated. Leave blank for a one-sided rack."></label>
      <label>Rows <input id="r-rows" type="number" min="1" max="50" value="3" style="width:80px"></label>
      <label>Slots per row <input id="r-cols" type="number" min="1" max="50" value="6" style="width:80px"></label>
      <button class="primary" id="r-add">Add rack</button>
    </div></div>`;
  $('#r-add').onclick = guard(async () => {
    await api('POST', 'racks', {
      name: $('#r-name').value, kind: $('#r-kind').value, sides: $('#r-sides').value.split(','),
      rows: Number($('#r-rows').value), slots_per_row: Number($('#r-cols').value),
    });
    toast('Rack added'); racks();
  });
  main.querySelectorAll('[data-kind]').forEach(sel => sel.onchange = guard(async () => {
    await api('PATCH', 'racks/' + sel.dataset.kind, { kind: sel.value }); toast('Saved. Rolls already in the rack stay where they are.'); racks();
  }));
  main.querySelectorAll('[data-del]').forEach(b => b.onclick = guard(async () => {
    const n = Number(b.dataset.used);
    if (!confirm(`Delete ${b.dataset.name}?` + (n ? ` The ${n} spool(s) in it stay in the inventory but lose their place.` : ''))) return;
    await api('DELETE', 'racks/' + b.dataset.del); racks();
  }));
  main.querySelectorAll('.cell.full').forEach(c => c.onclick = () => spoolDialog(c.dataset.id));
}

// ---------- station ----------
function scanCard(r) {
  if (!r) return '<div class="empty">Nothing scanned since the server started.</div>';
  const s = r.spool;
  return `<div>${sw(s)}${name(s)} <span class="badge">${esc(s.form)}</span></div>
    <div class="bigloc">${r.location ? esc(r.location) : 'No free slot'}</div>
    <div>${grams(s)} · ${esc(s.state)} · <span class="muted">${esc(r.message)} · ${esc(when(r.at))}</span></div>`;
}
async function station() {
  const [spools, simStates] = await Promise.all([api('GET', 'spools'), api('GET', 'states')]);
  main.innerHTML = `<div class="panel"><h2>Last scan</h2><div id="s-last"></div></div>
    <div class="panel"><h2>Simulate a scan</h2>
    <p class="muted">Runs the same path as the hardware, so you can try the flow without it. Simulated spools are real inventory entries; delete them when done.</p>
    <div class="row">
      <label>Spool <select id="s-uid"><option value="">New spool</option>${spools.map(s => `<option value="${esc(s.tray_uid)}">${esc(s.detail)} ${esc(s.color_name)} ${esc(s.location)}</option>`).join('')}</select></label>
      <label>Filament <input id="s-detail" value="PLA Basic" style="width:130px"></label>
      <label>Colour <input id="s-color" type="color" value="#00ae42"></label>
      <label>Nominal (g) <input id="s-nom" type="number" value="1000" style="width:90px"></label>
      <label>Scale reading (g) <input id="s-gross" type="number" placeholder="none" style="width:110px"></label>
      <label>State <select id="s-state"><option value="">Let the server pick</option>${simStates.map(t => `<option value="${t.id}">${esc(t.name)}</option>`).join('')}</select></label>
      <label>Station mode <select id="s-mode"><option value="">Normal</option><option value="receive">Receive shipment</option><option value="checkout">Taking out</option></select></label>
      <button class="primary" id="s-go">Scan</button>
    </div></div>
    <div class="panel"><h2>Hardware station</h2>
    <p>Point the firmware at <code>${esc(location.origin)}/api/station/scan</code>. Wiring and flashing steps are in the README.</p></div>`;
  const refresh = async () => { const el = $('#s-last'); if (el) el.innerHTML = scanCard(await api('GET', 'station/last')); };
  await refresh();
  clearInterval(station.t);
  station.t = setInterval(() => $('#s-last') ? refresh().catch(() => { }) : clearInterval(station.t), 3000);
  $('#s-go').onclick = guard(async () => {
    const uid = $('#s-uid').value, known = spools.find(s => s.tray_uid === uid), g = $('#s-gross').value;
    await api('POST', 'sim/scan', {
      sticker: uid.startsWith('nfc') ? uid.slice(3) : '', tray_uid: uid, detail: known ? known.detail : $('#s-detail').value,
      color_hex: known ? known.color_hex : $('#s-color').value.slice(1),
      nominal_g: known ? known.nominal_g : Number($('#s-nom').value), gross_g: g === '' ? null : Number(g),
      state_id: $('#s-state').value === '' ? null : Number($('#s-state').value), mode: $('#s-mode').value,
    });
    await station();
  });
}

// ---------- settings ----------
async function settings() {
  const [st, states, pr] = await Promise.all([api('GET', 'settings'), api('GET', 'states'), api('GET', 'printer')]);
  const formSel = v => `<select data-f="form"><option value="spool" ${v === 'spool' ? 'selected' : ''}>Spool</option><option value="refill" ${v === 'refill' ? 'selected' : ''}>Refill</option></select>`;
  const stateRow = t => `<tr data-state="${t.id || ''}">
      <td><input data-f="name" value="${esc(t.name)}" maxlength="40" style="width:240px" placeholder="New state"></td><td>${formSel(t.form)}</td>
      <td><input data-f="tare_g" type="number" min="0" value="${esc(t.tare_g)}" style="width:90px"></td>
      <td><input data-f="sealed" type="checkbox" ${t.sealed ? 'checked' : ''}></td>
      <td><input data-f="used" type="checkbox" ${t.used ? 'checked' : ''}></td>
      <td><input data-f="dry" type="checkbox" ${t.dry ? 'checked' : ''}></td>
      <td><button data-save>${t.id ? 'Save' : 'Add'}</button> ${t.id ? '<button class="danger" data-rm>Delete</button>' : ''}</td></tr>`;
  main.innerHTML = `<div class="panel"><h2>Roll states</h2>
    <p class="muted">The conditions a roll can be in when it goes on the scale. The station offers them on its knob, and each has its own empty weight: everything on the scale that is not filament (spool or core, bag, desiccant, wrapping). Weigh each one empty on your station. An unopened state counts the roll as full and ignores the scale. A roll that comes back from the printer lighter than before is moved to the first part-used state in the list; a roll received in a shipment gets the first unopened state for its kind. Time in a kept-dry state, such as a vacuum bag with desiccant, does not count towards needing drying.</p>
    <table><thead><tr><th>Name</th><th>Kind</th><th>Empty weight (g)</th><th>Unopened</th><th>Part-used</th><th title="Keeps moisture out, as a vacuum bag with desiccant does: time in it does not count towards drying">Kept dry</th><th></th></tr></thead>
    <tbody>${states.map(stateRow).join('')}${stateRow({ name: '', form: 'spool', tare_g: 250, sealed: false })}</tbody></table></div>
    <div class="panel"><h2>Empty weights for rolls with no state</h2>
    <p class="muted">Used only for a roll that has no state set. A single roll can also be given its own empty weight from its detail view.</p>
    <div class="row">
      <label>Empty spool (g) <input id="t-spool" type="number" min="0" value="${st.tare_spool_g}" style="width:110px"></label>
      <label>Empty refill core (g) <input id="t-refill" type="number" min="0" value="${st.tare_refill_g}" style="width:110px"></label>
      <button class="primary" id="t-save">Save</button>
    </div></div>
    <div class="panel"><h2>Empty rolls and drying</h2>
    <div class="row">
      <label title="A weighed roll with this little filament left is offered for archiving">Count as empty at or below (g) <input id="g-empty" type="number" min="0" value="${st.empty_below_g}" style="width:90px"></label>
      <label title="Goes up when an empty spool is archived, down when a refill is loaded onto one">Empty spools on hand <input id="g-spools" type="number" min="0" value="${st.empty_spools}" style="width:90px"></label>
      <label title="How long PETG may sit in air at 50% humidity after it was opened or last dried. Other filaments scale from it: nylon and PVA a fifteenth, TPU and PC a quarter, ABS and ASA one and a half times, PLA three times. Time in an unopened or kept-dry state does not count, and time in the printer counts by the humidity there. 0 turns it off">Flag PETG for drying after (days at 50% humidity) <input id="g-dry" type="number" min="0" value="${st.dry_days}" style="width:90px"></label>
      <label title="The relative humidity where open rolls sit outside the printer. A roll gains nothing below its material's safe level: 10% for nylon and PVA, 15% for TPU and PC, 20% for PETG, 25% for ABS and ASA, 30% for PLA">Room humidity (%) <input id="g-room" type="number" min="0" max="100" value="${st.room_pct}" style="width:90px"></label>
      <label title="A zone of the printer's filament unit at or above this humidity is marked as wanting its desiccant changed; 0 for no warning">Filament unit is damp at (%) <input id="g-ams" type="number" min="0" max="100" value="${st.ams_humid_pct}" style="width:90px"></label>
      <button class="primary" id="g-save">Save</button>
    </div></div>
    <div class="panel"><h2>Notices</h2>
    <p class="muted">Sends a short message when a print finishes, stops or pauses, when a loaded roll will not last the print that has just started, when a roll comes due for drying, and when the printer's filament unit grows damp. Give the address of an <a href="https://ntfy.sh" target="_blank" rel="noopener">ntfy</a> topic (like https://ntfy.sh/a-name-only-you-know), or a Discord or Slack webhook. Leave it empty to send nothing.</p>
    <div class="row">
      <label>Send notices to <input id="n-url" value="${esc(st.notify_url)}" placeholder="https://ntfy.sh/…" style="width:420px" autocomplete="off"></label>
      <button class="primary" id="n-save">Save</button><button id="n-test">Send a test</button>
    </div></div>
    <div class="panel"><h2>Printer link</h2>
    <p class="muted">Watches what a Bambu Lab printer has loaded, over the local network, so a tagged roll is marked as in the printer when it is loaded and loses that mark when it is removed. The address is the printer's IP; the serial number and LAN access code are in the printer's network settings.</p>
    <div class="row">
      <label>Printer address <input id="p-host" value="${esc(st.printer_host)}" placeholder="192.168.1.50" style="width:150px"></label>
      <label>Serial number <input id="p-serial" value="${esc(st.printer_serial)}" style="width:180px"></label>
      <label>Access code <input id="p-code" type="password" placeholder="${st.printer_code_set ? 'saved; type to change' : ''}" style="width:160px" autocomplete="off"></label>
      <button class="primary" id="p-link">Save</button>
    </div>
    <p>${!pr.configured ? '<span class="muted">Not set up.</span>' : pr.connected ? `Connected.${pr.last_report ? ' Last report ' + esc(when(pr.last_report)) + '.' : pr.messages ? ` ${pr.messages} messages received, none listing filament slots.` : ' Nothing received yet: if this stays, check the serial number.'}` : `<b>Not connected.</b> ${esc(pr.error || 'Trying…')}`}
      ${pr.messages ? ' <a href="/api/printer/raw" target="_blank" rel="noopener">Raw report</a>' : ''}</p>
    ${pr.trays.length ? `<table><thead><tr><th>Slot</th><th>Roll</th><th></th></tr></thead><tbody>${pr.trays.map(t => `<tr><td class="nowrap">${esc(t.slot)}</td>
      <td>${t.spool_id ? esc(t.name) : `${t.color_hex ? hexSw(t.color_hex) : ''}${esc(t.filament || 'Unknown roll')}${t.remain_g != null ? '' : t.remain == null ? '' : `, ${t.remain}% left`} <span class="muted">not in the inventory</span>`}</td>
      <td>${t.spool_id ? '' : `<button class="p-add" data-uid="${esc(t.tray_uid)}">Add to inventory</button>`}</td></tr>`).join('')}</tbody></table>
      ${pr.trays.filter(t => !t.spool_id).length > 1 ? '<p><button id="p-add-all">Add all to inventory</button></p>' : ''}
      ${pr.trays.some(t => !t.spool_id) ? '<p class="muted">A roll added from the printer is marked as in the printer and has no weight until it is next weighed at the station.</p>' : ''}` : ''}</div>
    <div class="panel"><h2>Backup</h2>
    <p class="muted">A copy of the database is also saved once a day in the <code>backups</code> folder of the data volume; the last seven are kept. Uploaded invoice PDFs are not in the database: they are in the <code>invoices</code> folder beside it.</p>
    <a class="button" href="/api/backup" download>Download the database</a></div>`;
  const addRolls = uid => guard(async () => {
    const r = await api('POST', 'printer/add', { tray_uid: uid });
    toast(r.added === 1 ? 'Added 1 roll' : `Added ${r.added} rolls`);
    settings();
  });
  document.querySelectorAll('.p-add').forEach(b => { b.onclick = addRolls(b.dataset.uid); });
  if ($('#p-add-all')) $('#p-add-all').onclick = addRolls('');
  $('#g-save').onclick = guard(async () => {
    await api('PUT', 'settings', { empty_below_g: Number($('#g-empty').value), empty_spools: Number($('#g-spools').value), dry_days: Number($('#g-dry').value), room_pct: Number($('#g-room').value), ams_humid_pct: Number($('#g-ams').value) });
    toast('Saved');
  });
  $('#n-save').onclick = guard(async () => { await api('PUT', 'settings', { notify_url: $('#n-url').value }); toast('Saved'); });
  $('#n-test').onclick = guard(async () => { await api('PUT', 'settings', { notify_url: $('#n-url').value }); await api('POST', 'notify/test'); toast('Sent'); });
  $('#p-link').onclick = guard(async () => {
    const body = { printer_host: $('#p-host').value, printer_serial: $('#p-serial').value };
    if ($('#p-code').value) body.printer_code = $('#p-code').value;
    await api('PUT', 'settings', body); toast('Saved. Connecting…'); setTimeout(() => location.hash === '#settings' && settings(), 4000);
  });
  main.querySelectorAll('tr[data-state]').forEach(tr => {
    const id = tr.dataset.state, f = n => tr.querySelector(`[data-f="${n}"]`);
    tr.querySelector('[data-save]').onclick = guard(async () => {
      const body = { name: f('name').value, form: f('form').value, tare_g: Number(f('tare_g').value), sealed: f('sealed').checked, used: f('used').checked, dry: f('dry').checked };
      await api(id ? 'PUT' : 'POST', 'states' + (id ? '/' + id : ''), body); toast('Saved'); settings();
    });
    const rm = tr.querySelector('[data-rm]');
    if (rm) rm.onclick = guard(async () => {
      if (!confirm('Delete this state? Rolls in it fall back to the general empty weight until they are next scanned.')) return;
      await api('DELETE', 'states/' + id); settings();
    });
  });
  $('#t-save').onclick = guard(async () => {
    await api('PUT', 'settings', { tare_spool_g: Number($('#t-spool').value), tare_refill_g: Number($('#t-refill').value) });
    toast('Saved');
  });
}

// ---------- what to order ----------
async function reorder() {
  const list = await api('GET', 'reorder');
  const short = list.filter(r => r.short_g > 0);
  const kg = g => (g / 1000).toFixed(2) + ' kg';
  main.innerHTML = `<div class="panel"><h2>To order</h2>
    ${short.length ? `<table><thead><tr><th>Filament</th><th>Tag code</th><th class="num">In stock</th><th class="num">On its way</th><th class="num">Minimum</th><th class="num">Short by</th><th class="num">Order</th></tr></thead>
      <tbody>${short.map(r => `<tr><td>${sw(r)}${name(r)}</td><td class="muted">${esc(r.variant_id)}</td><td class="num">${kg(r.stock_g)}</td><td class="num">${r.incoming_rolls ? kg(r.incoming_g) : '–'}</td>
        <td class="num">${kg(r.min_g)}</td><td class="num">${kg(r.short_g)}</td><td class="num"><b>${r.order_rolls} roll${r.order_rolls === 1 ? '' : 's'}</b></td></tr>`).join('')}</tbody></table>`
      : `<div class="empty">${list.some(r => r.min_g) ? 'Nothing is below its minimum.' : 'No minimums set yet. Set one below for each filament you always want on hand.'}</div>`}</div>
    <div class="panel"><h2>Minimums</h2>
    <p class="muted">The amount of each filament to keep on hand, in grams. Unopened rolls count as full, and rolls waiting on the Purchases page count as on their way. Leave a minimum empty for filaments you do not restock.</p>
    ${list.length ? `<table><thead><tr><th>Filament</th><th class="num">Rolls</th><th class="num">In stock</th><th class="num">On its way</th><th>Keep at least (g)</th></tr></thead>
      <tbody>${list.map((r, n) => `<tr><td>${sw(r)}${name(r)}</td><td class="num">${r.rolls}</td><td class="num">${kg(r.stock_g)}</td><td class="num">${r.incoming_rolls ? kg(r.incoming_g) : '–'}</td>
        <td><input data-min="${n}" type="number" min="0" step="100" value="${r.min_g || ''}" placeholder="none" style="width:110px"></td></tr>`).join('')}</tbody></table>`
      : '<div class="empty">No filament in the inventory yet.</div>'}</div>`;
  main.querySelectorAll('[data-min]').forEach(i => i.onchange = guard(async () => {
    const r = list[i.dataset.min];
    await api('PUT', 'minimums', { detail: r.detail, color_hex: r.color_hex, color_name: r.color_name, variant_id: r.variant_id, min_g: Math.max(Math.round(Number(i.value) || 0), 0) });
    toast('Saved'); reorder();
  }));
}

// ---------- usage ----------
async function uploadSlice(file, printId) {
  const r = await fetch('/api/slices?name=' + encodeURIComponent(file.name) + (printId ? '&print=' + printId : ''), { method: 'POST', body: file });
  const data = await r.json().catch(() => null);
  if (!r.ok) throw new Error(data?.error || r.statusText);
  return data;
}
async function usage() {
  const [months, prints, slices, spools] = await Promise.all([api('GET', 'usage'), api('GET', 'prints'), api('GET', 'slices'), api('GET', 'spools')]);
  const rolls = spools.filter(sp => !sp.archived).sort((x, y) => (y.in_printer - x.in_printer) || (x.detail + x.color_name).localeCompare(y.detail + y.color_name));
  const source = p => p.source === 'printer' ? 'counted by the printer' : p.source === 'slice' ? 'from its sliced file' : p.source === 'makerworld' ? 'estimated from MakerWorld' : '';
  const printPanel = `<div class="panel"><h2>Prints</h2>
    ${prints.length ? `<table><thead><tr><th>Print</th><th>Filament</th><th class="num">Used</th><th class="num">Cost</th><th></th></tr></thead><tbody>${prints.map(p => {
      const rows = p.uses.length ? p.uses : [null];
      const title = p.design_id ? `<a href="https://makerworld.com/en/models/${p.design_id}" target="_blank" rel="noopener">${esc(p.name || 'Print')}</a>` : esc(p.name || 'Print');
      return rows.map((u, i) => `<tr>${i ? '' : `<td rowspan="${rows.length}">${title}
        <div class="muted" style="font-size:12px">${esc(when(p.at))}${source(p) ? ' · ' + source(p) : ''}${p.uses.length > 1 ? ` · ${p.grams} g${p.cost_cents == null ? '' : ' · ' + esc(money(p.cost_cents))}` : ''}</div>${p.note ? `<div class="muted" style="font-size:12px">${esc(p.note)}</div>` : ''}</td>`}
        ${u ? `<td>${u.color_hex ? hexSw(u.color_hex) : ''}${esc(u.filament)} <span class="muted">${esc(u.slot)}${u.spool_id == null ? (u.slot ? ', ' : '') + 'roll not in the inventory' : ''}</span></td>
        <td class="num">${u.grams} g</td><td class="num">${u.cost_cents == null ? '<span class="muted">–</span>' : esc(money(u.cost_cents))}</td>`
        : `<td colspan="3">${p.pending ? `<label class="muted">Sliced file <input data-print-file="${p.id}" type="file" accept=".3mf"></label>` : '<span class="muted">nothing counted</span>'}</td>`}
        ${i ? '' : `<td rowspan="${rows.length}"><button data-del-print="${p.id}" title="Remove this print and give its grams back to the rolls">Remove</button></td>`}</tr>`).join('');
    }).join('')}</tbody></table>` : '<div class="empty">No prints recorded yet.</div>'}
    <p class="muted">The printer link records each print as it ends and charges it to the rolls that fed it: by the printer's own count of the grams left in each slot where it keeps one, else from the print's sliced file when one of the same name has been uploaded below, else from MakerWorld's figures when the print was started from there. The grams come off each roll until it is next weighed.</p></div>`;
  const slicePanel = `<div class="panel"><h2>Sliced files</h2>
    <div class="row" style="margin-bottom:12px"><label>Upload a sliced file (.gcode.3mf) <input id="sl-file" type="file" accept=".3mf"></label></div>
    ${slices.length ? `<table><thead><tr><th>File</th><th>Plate</th><th>Filament</th><th class="num">Grams</th><th>Roll</th><th></th></tr></thead><tbody>${slices.map(sl => sl.plates.map((pl, pi) => {
      const fils = pl.filaments.length ? pl.filaments : [null];
      return fils.map((f, fi) => `<tr>
        ${pi || fi ? '' : `<td rowspan="${sl.plates.reduce((t, x) => t + Math.max(x.filaments.length, 1), 0)}">${esc(sl.name)}<div class="muted" style="font-size:12px">${esc(when(sl.at))}</div>
          <button data-del-slice="${sl.id}" style="margin-top:6px">Delete</button></td>`}
        ${fi ? '' : `<td rowspan="${fils.length}">${pl.index}</td>`}
        ${f ? `<td>${f.color_hex ? hexSw(f.color_hex) : ''}${esc(f.type)}</td><td class="num">${f.used_g} g</td>
          <td><select data-roll="${sl.id}/${pl.index}/${f.slot}" style="max-width:260px"><option value="">not in the inventory</option>${rolls.map(sp =>
            `<option value="${sp.id}" ${sp.id === f.suggest_spool_id ? 'selected' : ''}>${esc(sp.detail)} ${esc(sp.color_name)}${sp.in_printer ? ' · ' + esc(sp.printer_slot || 'in printer') : ''}</option>`).join('')}</select></td>` : '<td colspan="3" class="muted">no filament</td>'}
        ${fi ? '' : `<td rowspan="${fils.length}" class="nowrap"><input data-pct="${sl.id}/${pl.index}" type="number" min="1" max="100" value="100" style="width:64px" title="How far the print got"> % <button data-record="${sl.id}/${pl.index}">Record a print</button></td>`}</tr>`).join('');
    }).join('')).join('')}</tbody></table>` : '<div class="empty">No sliced files uploaded yet.</div>'}
    <p class="muted">In Bambu Studio, slice the plate, then use the arrow beside <b>Print plate</b> and choose <b>Export plate sliced file</b>. Keep the name the print is sent under: a print the printer reports under the same name is counted from the file, each time it is printed. <b>Record a print</b> counts one by hand, for a print the link did not see; the rolls offered first are the ones in the printer.</p></div>`;
  const label = m => new Date(m + '-15').toLocaleDateString(undefined, { year: 'numeric', month: 'long' });
  main.innerHTML = printPanel + slicePanel + (months.length ? months.map(m => `<div class="panel"><h2>${esc(label(m.month))} <span class="muted" style="font-weight:400">${m.grams} g used${m.cost_cents ? ' · ' + esc(money(m.cost_cents)) : ''}</span></h2>
    <table><thead><tr><th>Filament</th><th class="num">Used</th><th class="num">Cost</th></tr></thead>
    <tbody>${m.filaments.map(f => `<tr><td>${sw(f)}${name(f)}</td><td class="num">${f.grams} g</td><td class="num">${f.cost_cents ? esc(money(f.cost_cents)) : '<span class="muted">–</span>'}</td></tr>`).join('')}</tbody></table></div>`).join('')
    + '<p class="muted">Usage is the drop in filament between one weighing of a roll and its next, counted in the month of the later one. Cost covers only rolls whose price is known.</p>'
    : '<div class="panel empty">No usage recorded yet. It builds up as rolls come back from the printer and are weighed again.</div>');
  const said = d => toast(d.applied ? `Counted ${d.applied} waiting print${d.applied === 1 ? '' : 's'}` : 'Sliced file saved');
  $('#sl-file').onchange = guard(async e => {
    if (!e.target.files[0]) return;
    said(await uploadSlice(e.target.files[0])); usage();
  });
  main.querySelectorAll('[data-print-file]').forEach(i => i.onchange = guard(async () => {
    if (!i.files[0]) return;
    said(await uploadSlice(i.files[0], i.dataset.printFile)); usage();
  }));
  main.querySelectorAll('[data-del-print]').forEach(b => b.onclick = guard(async () => {
    if (!confirm('Remove this print? Its grams go back to rolls not weighed since.')) return;
    await api('DELETE', 'prints/' + b.dataset.delPrint); usage();
  }));
  main.querySelectorAll('[data-del-slice]').forEach(b => b.onclick = guard(async () => {
    await api('DELETE', 'slices/' + b.dataset.delSlice); usage();
  }));
  main.querySelectorAll('[data-record]').forEach(b => b.onclick = guard(async () => {
    const [id, plate] = b.dataset.record.split('/');
    const rolls = {};
    main.querySelectorAll(`[data-roll^="${id}/${plate}/"]`).forEach(sel => { if (sel.value) rolls[sel.dataset.roll.split('/')[2]] = Number(sel.value); });
    const percent = Math.round(Number(main.querySelector(`[data-pct="${id}/${plate}"]`).value)) || 100;
    await api('POST', `slices/${id}/record`, { plate: Number(plate), percent, rolls });
    toast('Print recorded'); usage();
  }));
}

// ---------- printer ----------
const printerStates = { RUNNING: 'Printing', PREPARE: 'Preparing', PAUSE: 'Paused', FINISH: 'Finished', FAILED: 'Stopped', IDLE: 'Idle', SLICING: 'Slicing' };
async function printer() {
  clearInterval(printer.t);
  main.innerHTML = `<div id="pr-status"></div><div class="panel" id="pr-cam" style="display:none"><h2>Camera <a href="camera.html" target="_blank" class="muted" style="font-size:.7em;font-weight:400" title="The picture alone, also the address for a browser source in OBS">by itself</a></h2><img id="pr-img" alt="Printer camera" style="max-width:100%;border-radius:6px;display:block"></div>`;
  const deg = (v, t) => v == null ? '–' : `${Math.round(v)}°C${t ? ` <span class="muted">→ ${Math.round(t)}°C</span>` : ''}`;
  const left = m => m >= 60 ? `${Math.floor(m / 60)} h ${m % 60} min` : `${m} min`;
  let rolls = {};
  const draw = n => {
    const busy = ['RUNNING', 'PREPARE', 'PAUSE'].includes(n.state);
    $('#pr-status').innerHTML = !n.configured ? '<div class="panel empty">No printer is set up. Add one under <a href="#settings">Settings</a>.</div>'
      : !n.connected ? `<div class="panel empty"><b>Not connected.</b> ${esc(n.error || 'Trying…')}</div>`
      : `<div class="panel"><h2>${esc(printerStates[n.state] || n.state || 'Waiting for the printer')} ${n.job && n.state !== 'IDLE' ? `<span class="muted" style="font-weight:400">${esc(n.job)}</span>` : ''}</h2>
      ${busy || n.state === 'FAILED' ? `<div style="background:#e5e7eb;border-radius:6px;height:14px;overflow:hidden;margin:6px 0 10px"><div style="background:${n.state === 'FAILED' ? '#b91c1c' : '#2563eb'};height:100%;width:${Math.min(Math.max(n.percent, 0), 100)}%"></div></div>
        <p>${n.percent}%${n.layers ? ` · layer ${n.layer} of ${n.layers}` : ''}${busy && n.remaining_min ? ` · ${left(n.remaining_min)} left, done about ${esc(new Date(Date.now() + n.remaining_min * 60000).toLocaleTimeString([], { hour: 'numeric', minute: '2-digit' }))}` : ''}</p>` : ''}
      ${n.errors.length ? `<p><b>Printer reports a problem:</b> ${n.errors.map(esc).join(', ')}</p>` : ''}
      ${n.short.length ? `<p><span class="badge warn">will run out</span> ${n.short.map(esc).join('; ')}</p>` : ''}
      <dl><dt>Nozzle</dt><dd>${deg(n.nozzle_c, n.nozzle_target_c)}${n.nozzle ? ` <span class="muted">${esc(n.nozzle)}</span>` : ''}</dd>
        <dt>Bed</dt><dd>${deg(n.bed_c, n.bed_target_c)}</dd>
        ${n.chamber_c == null ? '' : `<dt>Chamber</dt><dd>${deg(n.chamber_c)}</dd>`}
        ${n.speed ? `<dt>Speed</dt><dd>${esc(n.speed)}</dd>` : ''}
        ${n.active_slot ? `<dt>Feeding from</dt><dd>${esc(n.active_slot)}</dd>` : ''}
        ${n.wifi ? `<dt>Wi-Fi</dt><dd>${esc(n.wifi)}</dd>` : ''}
        ${n.storage ? `<dt>Storage</dt><dd>${esc(n.storage)}</dd>` : ''}
        <dt>Last report</dt><dd>${esc(when(n.last_message || n.last_report)) || '–'}</dd></dl></div>
      <div class="panel"><h2>Filament</h2>
      ${n.trays.length ? `<table><thead><tr><th>Slot</th><th>Roll</th><th class="num">Left</th></tr></thead><tbody>${n.trays.map(t => `<tr><td class="nowrap">${t.slot === n.active_slot ? '<b>' + esc(t.slot) + '</b> <span class="muted">feeding</span>' : esc(t.slot)}</td>
        <td>${t.spool_id ? esc(t.name) : `${t.color_hex ? hexSw(t.color_hex) : ''}${esc(t.filament || 'Unknown roll')} <span class="muted">not in the inventory</span>`}</td>
        <td class="num nowrap">${rolls[t.spool_id] ? grams(rolls[t.spool_id]) : t.remain_g != null ? `<span class="muted" title="The printer's count since this roll was loaded; it starts every roll at full">${t.remain_g} g by the printer's count</span>` : ''}</td></tr>`).join('')}</tbody></table>` : '<div class="empty">No tagged rolls loaded.</div>'}
      ${n.zones.map(z => `<p class="muted">${esc(z.slots.length && z.slots.every(x => x.includes(' / Slot ')) ? 'Slots ' + z.slots.map(x => x.split(' / Slot ')[1]).join(', ') : z.slots.join(', '))}: ${[z.humidity_pct == null ? '' : Math.round(z.humidity_pct) + '% humidity', z.temp_c == null ? '' : Math.round(z.temp_c) + '°C', z.drying ? 'drying' : ''].filter(Boolean).join(', ')}${z.damp ? ' <span class="badge warn">change the desiccant</span>' : ''}</p>`).join('')}</div>`;
  };
  // One picture is fetched first, so a printer that offers none leaves the
  // panel hidden; after that the picture element takes the moving stream.
  // If the stream stops, it starts over from a single picture.
  const run = printer.run = {};
  const shot = () => {
    if (printer.run !== run || !$('#pr-img')) return;
    const i = new Image();
    i.onload = () => {
      const img = $('#pr-img');
      if (!img || printer.run !== run) return;
      $('#pr-cam').style.display = '';
      img.onerror = () => { img.onerror = null; setTimeout(shot, 3000); };
      img.src = '/api/printer/camera/stream?t=' + Date.now();
      // Leaving the page must end the stream, or the server keeps converting.
      const watch = setInterval(() => { if (!document.contains(img)) { clearInterval(watch); img.onerror = null; img.src = ''; } }, 2000);
    };
    i.onerror = () => setTimeout(shot, 10000);
    i.src = '/api/printer/camera?t=' + Date.now();
  };
  const refresh = async () => {
    const [n, spools] = await Promise.all([api('GET', 'printer/now'), api('GET', 'spools')]);
    rolls = Object.fromEntries(spools.map(sp => [sp.id, sp]));
    draw(n);
  };
  await refresh();
  shot();
  printer.t = setInterval(() => $('#pr-status') ? refresh().catch(() => { }) : clearInterval(printer.t), 3000);
}

const pages = { inventory, find, model, purchases, reorder, usage, printer, racks, station, settings };
async function route() {
  const page = pages[location.hash.slice(1)] ? location.hash.slice(1) : 'inventory';
  document.querySelectorAll('#nav a').forEach(a => a.classList.toggle('on', a.hash === '#' + page));
  try { await pages[page](); } catch (e) { main.innerHTML = `<div class="panel empty">${esc(e.message)}</div>`; }
}
api('GET', 'version').then(v => { $('#foot').textContent = 'filament-inventory ' + v.version; }).catch(() => { });
addEventListener('hashchange', route);
route();
