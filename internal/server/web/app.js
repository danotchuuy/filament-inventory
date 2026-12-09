'use strict';
const $ = (s, el = document) => el.querySelector(s);
const main = $('#main'), dlg = $('#dlg');

// Tag strings and user notes are untrusted: everything goes through esc().
const esc = v => String(v ?? '').replace(/[&<>"']/g, c => ({ '&': '&amp;', '<': '&lt;', '>': '&gt;', '"': '&quot;', "'": '&#39;' }[c]));
const css = hex => /^[0-9a-f]{6,8}$/i.test(hex || '') ? '#' + hex : 'transparent';
const sw = sp => `<span class="sw" style="background:${css(sp.color_hex)}"></span>`;
const name = sp => `${esc(sp.detail)} <span class="muted">${esc(sp.color_name)}</span>`;
const grams = sp => sp.remaining_g == null ? '<span class="muted">not weighed</span>' : `${sp.remaining_g} g`;
const where = sp => sp.location ? esc(sp.location) : '<span class="muted">not placed</span>';
const when = t => t ? new Date(t).toLocaleString() : '';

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
let invFilter = { q: '', form: '', archived: false };
async function inventory() {
  const spools = await api('GET', 'spools' + (invFilter.archived ? '?archived=1' : ''));
  const q = invFilter.q.toLowerCase();
  const rows = spools.filter(s => (!invFilter.form || s.form === invFilter.form) &&
    (!q || `${s.detail} ${s.color_name} ${s.location} ${s.note}`.toLowerCase().includes(q)));
  main.innerHTML = `<div class="panel">
    <div class="row" style="margin-bottom:12px">
      <label>Search <input id="q" value="${esc(invFilter.q)}" placeholder="material, colour, rack"></label>
      <label>Type <select id="form"><option value="">All</option><option value="spool">Spools</option><option value="refill">Refills</option></select></label>
      <label>Show <select id="arch"><option value="">In stock</option><option value="1">Archived</option></select></label>
      <span class="muted">${rows.length} of ${spools.length}</span>
    </div>
    ${rows.length ? `<table><thead><tr><th>Filament</th><th>Type</th><th class="num">Remaining</th><th>Location</th><th>Last weighed</th></tr></thead>
    <tbody>${rows.map(s => `<tr class="click" data-id="${s.id}">
      <td>${sw(s)}${name(s)}</td><td><span class="badge">${esc(s.form)}</span></td>
      <td class="num">${grams(s)}${s.percent == null ? '' : `<span class="bar"><i style="width:${s.percent}%"></i></span>`}</td>
      <td>${where(s)}</td><td class="muted">${esc(when(s.weighed_at))}</td></tr>`).join('')}</tbody></table>`
      : `<div class="empty">${spools.length ? 'Nothing matches.' : 'No spools yet. Scan one at the station, or try the simulator on the Station tab.'}</div>`}
  </div>`;
  $('#form').value = invFilter.form; $('#arch').value = invFilter.archived ? '1' : '';
  $('#q').oninput = e => { invFilter.q = e.target.value; clearTimeout(inventory.t); inventory.t = setTimeout(() => inventory().then(() => { const i = $('#q'); i.focus(); i.setSelectionRange(i.value.length, i.value.length); }), 250); };
  $('#form').onchange = e => { invFilter.form = e.target.value; inventory(); };
  $('#arch').onchange = e => { invFilter.archived = !!e.target.value; inventory(); };
  main.querySelectorAll('tr.click').forEach(tr => tr.onclick = () => spoolDialog(tr.dataset.id));
}

// ---------- spool detail ----------
async function spoolDialog(id) {
  const [{ spool: s, weighings, same_filament }, racks] = await Promise.all([api('GET', 'spools/' + id), api('GET', 'racks')]);
  const free = racks.flatMap(r => r.slots.filter(x => !x.spool).map(x =>
    `<option value="${x.id}">${esc(r.name)}${x.side ? ' / Side ' + esc(x.side) : ''} / Row ${x.row} / Slot ${x.slot}</option>`));
  const others = same_filament.filter(o => o.form !== s.form || o.form === 'refill');
  dlg.innerHTML = `
    <h2>${sw(s)}${name(s)} <span class="badge">${esc(s.form)}</span>${s.archived ? ' <span class="badge">archived</span>' : ''}</h2>
    <div class="bigloc">${where(s)}</div>
    <dl>
      <dt>Remaining</dt><dd>${grams(s)}${s.percent == null ? '' : ` of ${s.nominal_g} g (${s.percent}%)`}</dd>
      <dt>Scale reading</dt><dd>${s.gross_g == null ? '—' : s.gross_g + ' g'}, less ${s.tare_g} g empty ${esc(s.form)}${s.tare_override_g == null ? '' : ' (set for this one)'}</dd>
      <dt>Print temps</dt><dd>nozzle ${s.hotend_min_c}–${s.hotend_max_c} °C, bed ${s.bed_temp_c} °C</dd>
      <dt>Drying</dt><dd>${s.dry_temp_c} °C for ${s.dry_hours} h</dd>
      <dt>Made</dt><dd>${esc(s.produced_at) || '—'}</dd>
      <dt>Tag</dt><dd class="muted">${esc(s.material_id)} ${esc(s.variant_id)} · #${esc(s.color_hex)} · ${esc(s.tray_uid.slice(0, 12))}…</dd>
    </dl>
    ${others.length ? `<h3>Same filament elsewhere</h3><table>${others.map(o =>
      `<tr><td><span class="badge">${esc(o.form)}</span></td><td class="num">${grams(o)}</td><td>${where(o)}</td></tr>`).join('')}</table>` : ''}
    <h3>Edit</h3>
    <div class="row">
      <label>Colour name <input id="d-color" value="${esc(s.color_name)}"></label>
      <label>Scale reading (g) <input id="d-gross" type="number" min="0" style="width:110px" value="${s.gross_g ?? ''}"></label>
      <label>Empty weight (g) <input id="d-tare" type="number" min="0" style="width:110px" placeholder="${s.tare_g}" value="${s.tare_override_g ?? ''}"></label>
    </div>
    <label style="margin-top:10px">Note <input id="d-note" value="${esc(s.note)}"></label>
    <div class="row" style="margin-top:10px">
      <label>Move to <select id="d-slot"><option value="">Keep</option><option value="auto">First free ${esc(s.form)} slot</option><option value="none">Off the racks</option>${free.join('')}</select></label>
      <button class="primary" id="d-save">Save</button>
    </div>
    <h3>Actions</h3>
    <div class="row">
      <button id="d-form">${s.form === 'refill' ? 'Loaded onto a spool' : 'This is a bare refill'}</button>
      <button id="d-arch">${s.archived ? 'Restore' : 'Archive (used up)'}</button>
      <button class="danger" id="d-del">Delete</button>
      <button id="d-close" style="margin-left:auto">Close</button>
    </div>
    ${weighings.length ? `<h3>Weigh history</h3><table>${weighings.slice(0, 8).map(w =>
      `<tr><td class="muted">${esc(when(w.at))}</td><td class="num">${w.gross_g} g on the scale</td></tr>`).join('')}</table>` : ''}`;
  const done = async msg => { toast(msg); dlg.close(); await route(); };
  $('#d-close').onclick = () => dlg.close();
  $('#d-save').onclick = guard(async () => {
    const patch = { color_name: $('#d-color').value, note: $('#d-note').value };
    const g = $('#d-gross').value, t = $('#d-tare').value;
    if (g !== '' && Number(g) !== s.gross_g) patch.gross_g = Number(g);
    if ((t === '' ? null : Number(t)) !== s.tare_override_g) patch.tare_override_g = t === '' ? null : Number(t);
    await api('PATCH', 'spools/' + id, patch);
    const slot = $('#d-slot').value;
    if (slot) await api('POST', `spools/${id}/move`, slot === 'auto' ? { auto: true } : { slot_id: slot === 'none' ? null : Number(slot) });
    await done('Saved');
  });
  $('#d-form').onclick = guard(async () => {
    const r = await api('PATCH', 'spools/' + id, { form: s.form === 'refill' ? 'spool' : 'refill' });
    await done(r.location ? 'Now goes in ' + r.location : `No free ${r.form} slot`);
  });
  $('#d-arch').onclick = guard(async () => { await api('PATCH', 'spools/' + id, { archived: !s.archived }); await done(s.archived ? 'Restored' : 'Archived'); });
  $('#d-del').onclick = guard(async () => {
    if (!confirm('Delete this spool and its weigh history? Scanning it again will register it as new.')) return;
    await api('DELETE', 'spools/' + id); await done('Deleted');
  });
  if (!dlg.open) dlg.showModal();
}

// ---------- find ----------
let findState = { key: '', grams: '' };
async function find() {
  const fils = await api('GET', 'filaments');
  const key = f => f.detail + '|' + f.color_hex;
  main.innerHTML = `<div class="panel"><h2>Do I have enough?</h2>
    ${fils.length ? `<div class="row">
      <label>Filament <select id="f-fil">${fils.map(f => `<option value="${esc(key(f))}">${esc(f.detail)} — ${esc(f.color_name)} (#${esc(f.color_hex.slice(0, 6))}), ${f.total_g} g weighed</option>`).join('')}</select></label>
      <label>Needed (g) <input id="f-g" type="number" min="1" style="width:110px" value="${esc(findState.grams)}" placeholder="from slicer"></label>
      <button class="primary" id="f-go">Check</button></div>
    <div id="f-out"></div>` : '<div class="empty">No filament in stock yet.</div>'}</div>`;
  if (!fils.length) return;
  if (fils.some(f => key(f) === findState.key)) $('#f-fil').value = findState.key;
  const list = (title, l) => l.length ? `<h3>${title}</h3><table>${l.map(s =>
    `<tr class="click" data-id="${s.id}"><td>${sw(s)}<span class="badge">${esc(s.form)}</span></td><td class="num">${grams(s)}</td><td>${where(s)}</td></tr>`).join('')}</table>` : '';
  const go = guard(async () => {
    findState = { key: $('#f-fil').value, grams: $('#f-g').value };
    const g = Number(findState.grams);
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
    $('#f-out').querySelectorAll('tr.click').forEach(tr => tr.onclick = () => spoolDialog(tr.dataset.id));
  });
  $('#f-go').onclick = go;
  $('#f-g').onkeydown = e => { if (e.key === 'Enter') go(); };
  if (findState.grams) go();
}

// ---------- check a MakerWorld model ----------
let modelState = { url: '', profiles: null, data: null };
const hexSw = hex => `<span class="sw" style="background:${css(hex)}"></span>`;
const kitName = k => `${k.product} ${k.name}${k.color_code ? ` (${k.color_code})` : ''}`;
const link = (url, text) => /^https:\/\//.test(url || '') ? `<a href="${esc(url)}" target="_blank" rel="noopener noreferrer">${esc(text)}</a>` : esc(text);
const rollsFor = g => { const n = Math.ceil(g / 1000); return `${n} × 1 kg roll${n > 1 ? 's' : ''}`; };
async function loadModel() {
  let path = 'makerworld?url=' + encodeURIComponent(modelState.url);
  if (modelState.profiles) path += '&profiles=' + modelState.profiles.join(',');
  modelState.data = await api('GET', path);
  modelState.profiles = modelState.data.profiles.filter(p => p.selected).map(p => p.id);
}
function modelResult(d) {
  const label = {
    yes: ['yes', 'In stock'], refill: ['mid', 'In stock as a refill: load it first'], split: ['mid', 'Only across several rolls'],
    short: ['no', 'Not enough'], unweighed: ['mid', 'In stock, not weighed'], missing: ['no', 'Not in stock'],
  };
  const reqRow = r => {
    const m = r.matches[0], [cls, text] = label[r.status];
    const detail = !m ? `Nothing within reach of this colour in ${esc(r.type)}`
      : `${hexSw(m.color_hex)}${esc(m.detail)} <span class="muted">${esc(m.color_name)}, ${m.closeness === 'exact' ? 'the kit filament' : m.closeness + ' colour'}</span><br>` +
        (m.use ? `<b>${where(m.use)}</b> <span class="muted">(${m.use.remaining_g} g left)</span>`
          : `<span class="muted">${m.have_g} g weighed across ${m.rolls.length} roll${m.rolls.length > 1 ? 's' : ''}</span>`);
    const more = r.matches.slice(1, 4).map(o => `${hexSw(o.color_hex)}${esc(o.detail)} ${esc(o.color_name)} (${o.have_g} g)`).join(' &nbsp; ');
    const calls = r.kit ? `${link(r.kit.url, kitName(r.kit))} <span class="muted">${esc(r.kit.code)} · #${esc(r.color_hex)}</span>`
      : `${esc(r.type)} <span class="muted">${esc(r.color_name)} #${esc(r.color_hex)}</span>`;
    return `<tr><td>${hexSw(r.color_hex)}${calls}</td>
      <td class="num">${r.grams} g</td><td class="verdict ${cls}" style="font-size:14px">${text}${r.short_g && m ? `, ${r.short_g} g short` : ''}</td>
      <td>${detail}${more ? `<div class="muted" style="margin-top:4px">Also: ${more}</div>` : ''}</td></tr>`;
  };
  const order = d.requirements.filter(r => r.short_g > 0);
  const extraOrder = d.kit_extras.filter(k => !k.rolls.length);
  const orderText = order.map(r => `${r.kit ? `${kitName(r.kit)} [${r.kit.code}]` : `${r.type} ${r.color_name} (#${r.color_hex})`}: ${r.short_g} g needed, ${rollsFor(r.short_g)}`)
    .concat(extraOrder.map(k => `${kitName(k)} [${k.code}]: amount not known`)).join('\n');
  const extras = d.kit_extras.length ? `<h3>Kit filaments not tied to a colour above</h3>
    <table>${d.kit_extras.map(k => `<tr><td>${link(k.url, kitName(k))} <span class="muted">${esc(k.code)}</span></td>
      <td>${k.rolls.length ? `In stock: ${k.have_g} g weighed, ${k.rolls.map(where).join('; ')}` : '<span class="verdict no" style="font-size:14px">Not in stock</span>'}</td></tr>`).join('')}</table>
    <p class="muted">The selected profiles list more or fewer colours than the kit, so the amount needed of these is not known.</p>` : '';
  return `<div class="panel"><h2>${link(d.design.url, d.design.title)}</h2>
    ${d.kit ? `<p>Ready-to-build kit: ${link(d.kit.url, d.kit.title)} <span class="muted">${esc(d.kit.sku)}</span></p>` : ''}
    <h3>Print profiles to include</h3>
    ${d.profiles.map(p => `<label style="display:block;color:var(--text);font-size:14px"><input type="checkbox" class="m-prof" value="${p.id}" ${p.selected ? 'checked' : ''}>
      ${esc(p.title)} <span class="muted">${esc(p.printer)} · ${Math.round(p.weight_g)} g · ${p.filaments.length} filament${p.filaments.length === 1 ? '' : 's'}</span></label>`).join('')}
    </div>
    <div class="panel"><h2>Filament needed</h2>
    ${d.requirements.length ? `<table><thead><tr><th>Model calls for</th><th class="num">Needed</th><th>Stock</th><th>Best match</th></tr></thead>
      <tbody>${d.requirements.map(reqRow).join('')}</tbody></table>` : '<div class="empty">Select at least one profile.</div>'}
    ${extras}
    <p class="muted">${d.requirements.some(r => r.kit)
      ? 'Named filaments come from the model\'s kit list and are matched to stock by the code on the spool\'s tag. Each is tied to a sliced colour by tag colour or by its name, so check the swatch beside it makes sense.'
      : 'Colours are the ones the designer sliced with, so stock is matched by nearness. Check the swatches before trusting a match.'}</p></div>
    ${d.requirements.length ? `<div class="panel"><h2>To order</h2>${order.length + extraOrder.length
      ? `<pre id="m-order" style="white-space:pre-wrap;margin:0 0 10px">${esc(orderText)}</pre><button id="m-copy">Copy list</button>`
      : '<div class="verdict yes">Nothing. Stock covers every filament.</div>'}</div>` : ''}`;
}
async function model() {
  main.innerHTML = `<div class="panel"><h2>Check a MakerWorld model</h2>
    <div class="row"><label style="flex:1;min-width:260px">Model link <input id="m-url" value="${esc(modelState.url)}" placeholder="https://makerworld.com/en/models/..."></label>
    <button class="primary" id="m-go">Check</button></div></div><div id="m-out"></div>`;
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

// ---------- racks ----------
async function racks() {
  const list = await api('GET', 'racks');
  main.innerHTML = list.map(r => {
    const used = r.slots.filter(s => s.spool).length;
    return `<div class="panel"><div class="row" style="justify-content:space-between">
      <h2>${esc(r.name)} <span class="badge">${esc(r.kind)}s</span> <span class="muted">${used} of ${r.slots.length} used</span></h2>
      <button class="danger" data-del="${r.id}" data-name="${esc(r.name)}" data-used="${used}">Delete rack</button></div>
      ${r.sides.map((side, si) => `${side ? `<h3>Side ${esc(side)}</h3>` : ''}
        <div class="grid" style="grid-template-columns:repeat(${r.slots_per_row}, minmax(44px, 1fr))">
        ${r.slots.filter(s => s.side_idx === si).map(s => s.spool
          ? `<div class="cell full" data-id="${s.spool.id}" style="background:${css(s.spool.color_hex)}" title="${esc(s.spool.detail)} ${esc(s.spool.color_name)}, row ${s.row} slot ${s.slot}">${s.row}-${s.slot}</div>`
          : `<div class="cell" title="Row ${s.row}, slot ${s.slot}: free">${s.row}-${s.slot}</div>`).join('')}
        </div>`).join('')}</div>`;
  }).join('') + `<div class="panel"><h2>Add a rack</h2>
    <p class="muted">Cells are labelled row-slot. New spools take the first free slot, in the order racks were added.</p>
    <div class="row">
      <label>Name <input id="r-name" placeholder="Rack 1"></label>
      <label>Holds <select id="r-kind"><option value="spool">Spools</option><option value="refill">Refills</option></select></label>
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
    <div>${grams(s)} · <span class="muted">${esc(r.message)} · ${esc(when(r.at))}</span></div>`;
}
async function station() {
  const spools = await api('GET', 'spools');
  main.innerHTML = `<div class="panel"><h2>Last scan</h2><div id="s-last"></div></div>
    <div class="panel"><h2>Simulate a scan</h2>
    <p class="muted">Runs the same path as the hardware, so you can try the flow without it. Simulated spools are real inventory entries; delete them when done.</p>
    <div class="row">
      <label>Spool <select id="s-uid"><option value="">New spool</option>${spools.map(s => `<option value="${esc(s.tray_uid)}">${esc(s.detail)} ${esc(s.color_name)} ${esc(s.location)}</option>`).join('')}</select></label>
      <label>Filament <input id="s-detail" value="PLA Basic" style="width:130px"></label>
      <label>Colour <input id="s-color" type="color" value="#00ae42"></label>
      <label>Nominal (g) <input id="s-nom" type="number" value="1000" style="width:90px"></label>
      <label>Scale reading (g) <input id="s-gross" type="number" placeholder="none" style="width:110px"></label>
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
      tray_uid: uid, detail: known ? known.detail : $('#s-detail').value,
      color_hex: known ? known.color_hex : $('#s-color').value.slice(1),
      nominal_g: known ? known.nominal_g : Number($('#s-nom').value), gross_g: g === '' ? null : Number(g),
    });
    await station();
  });
}

// ---------- settings ----------
async function settings() {
  const st = await api('GET', 'settings');
  main.innerHTML = `<div class="panel"><h2>Empty weights</h2>
    <p class="muted">Remaining filament is the scale reading minus the empty carrier. Weigh an empty reusable spool and an empty refill core on your station and enter them here. A single spool can be given its own value from its detail view.</p>
    <div class="row">
      <label>Empty spool (g) <input id="t-spool" type="number" min="0" value="${st.tare_spool_g}" style="width:110px"></label>
      <label>Empty refill core (g) <input id="t-refill" type="number" min="0" value="${st.tare_refill_g}" style="width:110px"></label>
      <button class="primary" id="t-save">Save</button>
    </div></div>`;
  $('#t-save').onclick = guard(async () => {
    await api('PUT', 'settings', { tare_spool_g: Number($('#t-spool').value), tare_refill_g: Number($('#t-refill').value) });
    toast('Saved');
  });
}

const pages = { inventory, find, model, racks, station, settings };
async function route() {
  const page = pages[location.hash.slice(1)] ? location.hash.slice(1) : 'inventory';
  document.querySelectorAll('#nav a').forEach(a => a.classList.toggle('on', a.hash === '#' + page));
  try { await pages[page](); } catch (e) { main.innerHTML = `<div class="panel empty">${esc(e.message)}</div>`; }
}
api('GET', 'version').then(v => { $('#foot').textContent = 'filament-inventory ' + v.version; }).catch(() => { });
addEventListener('hashchange', route);
route();
