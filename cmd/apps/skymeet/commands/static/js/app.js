// SkyMeet's page. The core owns the meeting; this draws its state, carries
// audio through the media bridge, and sends the person's actions to the API.
import { api, events } from './api.js';
import { t, i18nApply } from './i18n.js';
import { icons, initials } from './icons.js';
import { gridFor, pageOf, SpeakerLights, tileSize } from './layout.js';
import { bridgeOpen } from './media/bridge.js';
import { AudioEngine, audioSupported, micMeter } from './media/audio.js';
import { messageRead, pingMessage, publishMessage, MSG, KIND } from './media/wire.js';

const $ = (id) => document.getElementById(id);
const S = {
  app: null, // the last state from the core
  pending: null, // {kind: 'create'} or {kind: 'join', link}
  lastLink: '',
  muted: false,
  micId: '', speakerId: '',
  engine: null, bridge: null, mediaBusy: false,
  lights: new SpeakerLights(),
  grid: null,
  panel: false, page: 0, since: 0,
  meterStop: null,
  pings: [], pingTimer: 0,
  mediaDown: false,
  mutePending: 0, // mute calls in flight; until they land the core's muted is stale
  seen: new Set(), // participants with decoder state, forgotten when they leave
};

const screen = () => document.body.dataset.screen;
function show(name) { document.body.dataset.screen = name; }
const meeting = () => S.app && S.app.meeting;
const inRoom = () => { const m = meeting(); return !!m && (m.state === 'joined' || m.state === 'reconnecting'); };
const moderator = () => { const m = meeting(); return !!m && (m.role === 'host' || m.role === 'cohost'); };
const shortKey = (pk) => (pk || '').slice(0, 8) + '…' + (pk || '').slice(-4);

function el(tag, attrs = {}, kids = []) {
  const e = document.createElement(tag);
  for (const [k, v] of Object.entries(attrs)) {
    if (k === 'class') e.className = v;
    else if (k === 'html') e.innerHTML = v;
    else if (k === 'text') e.textContent = v;
    else if (k.startsWith('on')) e.addEventListener(k.slice(2), v);
    else e.setAttribute(k, v);
  }
  for (const c of [].concat(kids)) if (c) e.append(c);
  return e;
}

function toast(text, actions = [], ms = 5000) {
  const box = el('div', { class: 'toast', role: 'status' }, el('span', { class: 'msg', text }));
  const done = () => box.remove();
  for (const a of actions) box.append(el('button', { text: a.label, onclick: () => { done(); a.fn(); } }));
  $('toasts').prepend(box);
  while ($('toasts').children.length > 3) $('toasts').lastChild.remove();
  setTimeout(done, ms);
}

function announce(text) { $('announce').textContent = text; }

function dialog(title, buttons, extra) {
  const scrim = el('div', { class: 'scrim' });
  const box = el('div', { class: 'dialog', role: 'dialog', 'aria-modal': 'true' }, el('h3', { text: title }));
  if (extra) box.append(extra);
  for (const b of buttons) box.append(el('button', { class: 'btn ' + (b.cls || 'btn-quiet'), text: b.label, onclick: () => { scrim.remove(); if (b.fn) b.fn(); } }));
  scrim.append(box);
  scrim.addEventListener('keydown', (e) => { if (e.key === 'Escape') scrim.remove(); });
  document.body.append(scrim);
  box.querySelector('button').focus();
}

// ---- Home

$('new').onclick = () => { S.pending = { kind: 'create' }; prejoinOpen(); };
$('joinform').onsubmit = (e) => {
  e.preventDefault();
  const link = $('link').value.trim();
  if (!link) return $('link').focus();
  S.pending = { kind: 'join', link };
  prejoinOpen();
};

function linkFromLocation() {
  const m = location.hash.match(/skymeet=([a-z0-9]+)/i);
  return m ? 'skymeet:' + m[1].toLowerCase() : '';
}

// ---- Pre-join

function micButton(btn) {
  btn.innerHTML = S.muted ? icons.micOff : icons.mic;
  btn.classList.toggle('off', S.muted);
  btn.setAttribute('aria-pressed', String(!S.muted));
}

async function meterStart() {
  meterStopNow();
  try {
    S.meterStop = await micMeter(S.micId, (lv) => { $('meter').style.width = Math.max(0, (lv - 50) / 77 * 100) + '%'; });
    $('pre-error').classList.add('hidden');
  } catch (e) {
    $('pre-error').textContent = t('pre.micBlocked');
    $('pre-error').classList.remove('hidden');
  }
}

function meterStopNow() { if (S.meterStop) { S.meterStop(); S.meterStop = null; } }

async function devicesList() {
  let devs = [];
  try { devs = await navigator.mediaDevices.enumerateDevices(); } catch (e) { /* no devices API */ }
  const fill = (sel, kind, current) => {
    sel.innerHTML = '';
    sel.append(el('option', { value: '', text: t('pre.default') }));
    for (const d of devs.filter((x) => x.kind === kind && x.deviceId && x.deviceId !== 'default')) {
      sel.append(el('option', { value: d.deviceId, text: d.label || kind }));
    }
    sel.value = current || '';
  };
  fill($('mic-select'), 'audioinput', S.micId);
  fill($('speaker-select'), 'audiooutput', S.speakerId);
  const canPick = typeof AudioContext !== 'undefined' && 'setSinkId' in AudioContext.prototype;
  $('speaker-field').classList.toggle('hidden', !canPick);
}

async function prejoinOpen() {
  show('prejoin');
  const create = S.pending.kind === 'create';
  $('pre-title').textContent = t(create ? 'pre.new' : 'pre.join');
  $('go').textContent = t(create ? 'pre.start' : 'pre.joinNow');
  $('name').value = localStorage.getItem('skymeet-name') || '';
  $('pre-avatar').textContent = initials($('name').value || '?');
  $('pre-note').textContent = t(audioSupported() ? 'pre.audioOnly' : 'pre.noAudio');
  $('pre-error').classList.add('hidden');
  micButton($('pre-mic'));
  $('name').focus();
  await meterStart();
  await devicesList();
}

$('name').oninput = () => { $('pre-avatar').textContent = initials($('name').value || '?'); };
$('mic-select').onchange = () => { S.micId = $('mic-select').value; meterStart(); };
$('speaker-select').onchange = () => { S.speakerId = $('speaker-select').value; if (S.engine) S.engine.setSpeaker(S.speakerId); };
$('pre-mic').onclick = () => { S.muted = !S.muted; micButton($('pre-mic')); };
$('pre-back').onclick = () => { meterStopNow(); show('home'); };

$('go').onclick = async () => {
  const name = $('name').value.trim();
  localStorage.setItem('skymeet-name', name);
  // Sound may only start from this click, before any await.
  if (audioSupported()) { S.engine = engineNew(); S.engine.prepare(); }
  meterStopNow();
  $('go').disabled = true;
  try {
    const st = S.pending.kind === 'create'
      ? await api.create({ name, access: 'trusted', muted: S.muted })
      : await api.join({ link: S.pending.link, name, muted: S.muted });
    if (S.pending.link) S.lastLink = S.pending.link;
    onState(st);
  } catch (e) {
    $('pre-error').textContent = e.message;
    $('pre-error').classList.remove('hidden');
    await mediaStop();
    meterStart();
  } finally {
    $('go').disabled = false;
  }
};

// ---- State from the core

function onState(st) {
  S.app = st;
  const m = st.meeting;
  if (st.link) S.lastLink = st.link;
  if (!m) { if (screen() === 'meeting' || screen() === 'waiting') show('home'); return; }
  switch (m.state) {
    case 'waiting':
      show('waiting');
      $('wait-title').textContent = t('wait.title');
      $('wait-body').textContent = t('wait.body') + ' ' + t('wait.position', { n: m.position || 1 });
      break;
    case 'joined':
    case 'reconnecting':
      if (!S.mutePending && !!m.muted !== S.muted) {
        S.muted = !!m.muted;
        if (S.engine) S.engine.setMuted(S.muted);
      }
      if (screen() !== 'meeting') { show('meeting'); S.since = Date.now(); S.page = 0; }
      renderMeeting();
      mediaEnsure();
      break;
    case 'ended':
      if (screen() === 'meeting' || screen() === 'waiting' || screen() === 'prejoin') {
        mediaStop();
        $('after-title').textContent = m.reason || t('after.left');
        const gone = /removed|cannot join|not let you in/i.test(m.reason || '');
        $('rejoin').classList.toggle('hidden', !S.lastLink || gone);
        show('after');
      }
      break;
  }
}

function onKnock(k) {
  if (!moderator()) return;
  toast(t('knock.asks', { name: k.name || shortKey(k.public_key) }), [
    { label: t('people.admit'), fn: () => api.admit(k.participant).catch((e) => toast(e.message)) },
    { label: t('knock.view'), fn: () => panelOpen(true) },
  ], 10000);
  announce(t('knock.asks', { name: k.name || '' }));
}

// ---- Media

function engineNew() {
  return new AudioEngine({
    onPublish: (h, bytes) => { if (S.bridge) S.bridge.send(publishMessage(h, bytes)); },
    onLevel: (lv) => { const m = meeting(); if (m && m.me) S.lights.update(m.me, S.muted ? 0 : lv, performance.now()); },
  });
}

function onBridge(bytes) {
  const r = messageRead(bytes);
  if (r && r.type === MSG.ping) {
    S.pings.push(performance.now() - r.clock);
    if (S.pings.length > 30) S.pings.shift();
  }
  if (!r || r.type !== MSG.frame) return;
  if (r.header.kind === KIND.mic) {
    if (S.engine && S.engine.playout) S.engine.receive(r.header.sender, r.header, r.payload);
    S.seen.add(r.header.sender);
    S.lights.update(r.header.sender, r.header.level, performance.now());
  }
}

// bannerRender shows the one notice that matters most now, or none.
function bannerRender() {
  const m = meeting();
  const ctx = S.engine && S.engine.ctx;
  if (m && m.state === 'reconnecting') banner(t('wait.reconnecting'));
  else if (S.mediaDown) banner(t('room.noMedia'));
  else if (ctx && ctx.state === 'suspended') banner(t('room.audioOff'), { label: t('room.audio'), fn: audioResume });
  else banner('');
}

// audioResume starts held back sound. Browsers allow it only inside a click.
function audioResume() {
  const ctx = S.engine && S.engine.ctx;
  if (ctx && ctx.state === 'suspended') ctx.resume().then(bannerRender, () => {});
}
document.addEventListener('pointerdown', audioResume, true);
document.addEventListener('keydown', audioResume, true);

function banner(text, action) {
  const b = $('banner');
  b.innerHTML = '';
  if (!text) return b.classList.add('hidden');
  b.append(el('span', { text }));
  if (action) b.append(' ', el('button', { class: 'btn-quiet', text: action.label, onclick: action.fn }));
  b.classList.remove('hidden');
}

async function mediaEnsure() {
  if (S.bridge || S.mediaBusy || !inRoom()) return;
  S.mediaBusy = true;
  try {
    if (!S.engine && audioSupported()) S.engine = engineNew();
    S.bridge = await bridgeOpen(onBridge, () => { S.bridge = null; if (inRoom()) setTimeout(mediaEnsure, 1000); });
    clearInterval(S.pingTimer);
    S.pingTimer = setInterval(() => { if (S.bridge) S.bridge.send(pingMessage(performance.now())); }, 1000);
    S.mediaDown = false;
    if (S.engine && !S.engine.capture) {
      try {
        await S.engine.start({ micId: S.micId, speakerId: S.speakerId });
      } catch (e) {
        toast(t('pre.micBlocked'));
      }
      if (S.engine && S.engine.ctx) S.engine.ctx.onstatechange = bannerRender;
    }
    if (S.engine) S.engine.setMuted(S.muted);
    bannerRender();
  } catch (e) {
    S.mediaDown = true;
    bannerRender();
    setTimeout(mediaEnsure, 2000);
  } finally {
    S.mediaBusy = false;
  }
}

async function mediaStop() {
  const b = S.bridge, eng = S.engine;
  S.bridge = null;
  S.engine = null;
  clearInterval(S.pingTimer);
  S.pings = [];
  if (b) b.close();
  if (eng) await eng.stop();
}

// ---- Meeting room

function roleText(m) { return m.role === 'host' ? t('room.host') : m.role === 'cohost' ? t('room.cohost') : ''; }

function renderMeeting() {
  const m = meeting();
  if (!m) return;
  $('room-title').textContent = m.room.title || '';
  const all = m.roster || [];
  const { tiles, pages } = pageOf(all, S.page);
  S.grid = gridFor(tiles.length);
  stageFit();
  const stage = $('stage');
  const keep = new Set();
  for (const p of tiles) {
    const key = 'tile-' + p.participant;
    keep.add(key);
    let tile = document.getElementById(key);
    if (!tile) {
      tile = el('div', { class: 'tile', id: key, 'data-id': String(p.participant) }, [
        el('div', { class: 'avatar', 'data-no-i18n': '' }),
        el('div', { class: 'chip' }, [el('span', { class: 'name', 'data-no-i18n': '' })]),
        el('div', { class: 'badge hidden' }),
      ]);
      stage.append(tile);
    }
    const me = p.participant === m.me;
    tile.querySelector('.avatar').textContent = initials(p.name);
    tile.querySelector('.name').textContent = p.name + (me ? ' ' + t('room.you') : '');
    const chip = tile.querySelector('.chip');
    const mutedIcon = chip.querySelector('svg');
    const muted = me ? S.muted : p.muted;
    if (muted && !mutedIcon) chip.insertAdjacentHTML('afterbegin', icons.micOff);
    if (!muted && mutedIcon) mutedIcon.remove();
    const badge = tile.querySelector('.badge');
    const b = p.away ? t('room.away') : roleText(p);
    badge.textContent = b;
    badge.classList.toggle('hidden', !b);
    tile.setAttribute('aria-label', p.name + (muted ? ', ' + t('room.muted') : '') + (b ? ', ' + b : ''));
  }
  for (const tile of [...stage.children]) if (!keep.has(tile.id)) tile.remove();
  stage.dataset.pages = String(pages);

  micButton($('mic'));
  const pb = $('people-btn');
  pb.innerHTML = icons.people;
  pb.append(el('span', { class: 'count', text: String(all.length) }));
  if (moderator() && (m.lobby || []).length) pb.append(el('span', { class: 'dot' }));
  bannerRender();
  const present = new Set(all.map((p) => p.participant));
  for (const id of S.seen) {
    if (present.has(id)) continue;
    S.seen.delete(id);
    if (S.engine) S.engine.forget(id);
    S.lights.forget(id);
  }
  if (S.panel) renderPeople();
}

// stageFit sizes the tiles so the whole grid fits the stage, however short or
// wide the window is.
function stageFit() {
  const stage = $('stage'), g = S.grid;
  if (!g) return;
  const cs = getComputedStyle(stage);
  const w = stage.clientWidth - parseFloat(cs.paddingLeft) - parseFloat(cs.paddingRight);
  const h = stage.clientHeight - parseFloat(cs.paddingTop) - parseFloat(cs.paddingBottom);
  const tile = tileSize(g.cols, g.rows, w, h, parseFloat(cs.rowGap) || 8);
  stage.style.gridTemplateColumns = 'repeat(' + g.cols + ', ' + tile.w + 'px)';
  stage.style.gridAutoRows = tile.h + 'px';
}
new ResizeObserver(stageFit).observe($('stage'));

function renderPeople() {
  const m = meeting();
  const list = $('people');
  list.innerHTML = '';
  if (!m) return;
  const lobby = m.lobby || [];
  if (moderator() && lobby.length) {
    list.append(el('h4', {}, [el('span', { text: t('people.waiting') + ' ' + lobby.length }),
      el('button', { class: 'btn-quiet', text: t('people.admitAll'), onclick: () => Promise.all(lobby.map((p) => api.admit(p.participant))).catch((e) => toast(e.message)) })]));
    for (const p of lobby) {
      list.append(el('div', { class: 'person' }, [
        el('div', { class: 'avatar', text: initials(p.name) }),
        el('div', { class: 'who' }, [el('div', { class: 'n', text: p.name }), el('div', { class: 'r', text: shortKey(p.public_key) })]),
        el('div', { class: 'acts' }, [
          el('button', { text: t('people.admit'), onclick: () => api.admit(p.participant).catch((e) => toast(e.message)) }),
          el('button', { class: 'bad', text: t('people.deny'), onclick: () => api.deny(p.participant).catch((e) => toast(e.message)) }),
        ]),
      ]));
    }
  }
  list.append(el('h4', { text: t('people.in') + ' ' + (m.roster || []).length }));
  for (const p of m.roster || []) {
    const me = p.participant === m.me;
    const acts = el('div', { class: 'acts' });
    if ((me ? S.muted : p.muted)) acts.insertAdjacentHTML('beforeend', icons.micOff);
    if (moderator() && !me && p.role !== 'host') acts.append(el('button', { class: 'bad', text: t('people.remove'), onclick: () => removeAsk(p) }));
    list.append(el('div', { class: 'person' }, [
      el('div', { class: 'avatar', text: initials(p.name) }),
      el('div', { class: 'who' }, [el('div', { class: 'n', text: p.name + (me ? ' ' + t('room.you') : '') }), el('div', { class: 'r', text: [roleText(p), shortKey(p.public_key)].filter(Boolean).join(' · ') })]),
      acts,
    ]));
  }
}

function removeAsk(p) {
  const box = el('label', { class: 'note' }, [el('input', { type: 'checkbox', id: 'ban' }), ' ', t('people.block')]);
  dialog(t('people.remove') + ' ' + p.name + '?', [
    { label: t('people.remove'), cls: 'btn-bad', fn: () => api.remove(p.participant, document.getElementById('ban') && document.getElementById('ban').checked).catch((e) => toast(e.message)) },
    { label: t('leave.stay') },
  ], box);
}

function panelOpen(open) {
  S.panel = open;
  $('panel').classList.toggle('hidden', !open);
  $('people-btn').classList.toggle('on', open);
  if (open) renderPeople();
}

async function toggleMute() {
  S.muted = !S.muted;
  if (S.engine) S.engine.setMuted(S.muted);
  renderMeeting();
  if (!inRoom()) return;
  S.mutePending++;
  try { await api.mute(S.muted); } catch (e) { toast(e.message); } finally { S.mutePending--; }
}

$('mic').onclick = toggleMute;
$('people-btn').onclick = () => panelOpen(!S.panel);
$('panel-close').innerHTML = icons.close;
$('panel-close').onclick = () => panelOpen(false);
$('leave').innerHTML = icons.leave;
$('leave').onclick = () => {
  const m = meeting();
  if (m && m.role === 'host') {
    dialog(t('leave.title'), [
      { label: t('leave.justMe'), cls: 'btn-quiet', fn: () => api.leave().catch((e) => toast(e.message)) },
      { label: t('leave.everyone'), cls: 'btn-bad', fn: () => api.end(m.room.id).catch((e) => toast(e.message)) },
      { label: t('leave.stay') },
    ]);
  } else {
    api.leave().catch((e) => toast(e.message));
  }
};
$('copy').innerHTML = icons.link + '<span>' + t('room.copy') + '</span>';
$('copy').onclick = async () => {
  try { await navigator.clipboard.writeText(S.app.link); toast(t('room.copied')); } catch (e) { toast(S.app.link, [], 10000); }
};
$('lock').innerHTML = icons.lock + '<span>' + t('room.encrypted') + '</span>';

$('wait-cancel').onclick = () => api.leave().catch(() => {}).finally(() => show('home'));
$('rejoin').onclick = () => { S.pending = { kind: 'join', link: S.lastLink }; prejoinOpen(); };
$('after-home').onclick = () => show('home');

// Appendix C: M toggles the microphone, Escape closes the panel.
document.addEventListener('keydown', (e) => {
  if (e.target.closest('input, textarea, select') || e.metaKey || e.ctrlKey || e.altKey) return;
  if (screen() !== 'meeting') return;
  if (e.key === 'm' || e.key === 'M') toggleMute();
  if (e.key === 'Escape') panelOpen(false);
});

// Speaking rings and the clock.
setInterval(() => {
  const now = performance.now();
  for (const tile of $('stage').children) tile.classList.toggle('speaking', S.lights.speaking(Number(tile.dataset.id), now));
  if (screen() === 'meeting' && S.since) {
    const s = Math.floor((Date.now() - S.since) / 1000);
    const text = Math.floor(s / 60) + ':' + String(s % 60).padStart(2, '0');
    $('clock').textContent = text;
    $('bar-clock').textContent = new Date().toLocaleTimeString([], { hour: '2-digit', minute: '2-digit' });
  }
}, 100);

// skymeetStats is for measurements (gate G2): the parts of the delay the page can see.
window.skymeetStats = () => {
  const e = S.engine, ctx = e && e.ctx;
  const p = [...S.pings].sort((x, y) => x - y);
  return {
    bridgeRttMs: p.length ? p[p.length >> 1] : null,
    encodeMs: e ? e.encodeMs : null,
    baseLatencyMs: ctx ? ctx.baseLatency * 1000 : null,
    outputLatencyMs: ctx && ctx.outputLatency !== undefined ? ctx.outputLatency * 1000 : null,
    playout: e ? e.stats() : {},
    heard: e ? e.heard : {},
  };
};

// ---- Start

i18nApply();
$('link').value = linkFromLocation();
events(onState, onKnock);
api.state().then((st) => {
  S.app = st;
  const m = st.meeting;
  if (m && m.state !== 'ended') onState(st);
  else if ($('link').value) { S.pending = { kind: 'join', link: $('link').value }; prejoinOpen(); }
}).catch(() => {
  $('home-error').textContent = t('home.offline');
  $('home-error').classList.remove('hidden');
});
