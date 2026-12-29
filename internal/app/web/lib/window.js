import { h, mount, errorBox } from './dom.js';
import { isAbort } from './api.js';
import { titleBar, captionButton, setGlyph, movable, place, desk } from './frame.js';
import { showMenu } from './menu.js';

// Child windows over the terminals, as on a Windows desktop: several can be
// open at once, they are moved by the title bar, resized by the edges,
// minimized to the taskbar and maximized, and the page behind stays usable.
// Sizes and positions are remembered per kind of window.

const GEO_KEY = 'kshell.windows';
const MIN_W = 320;
const MIN_H = 180;

// taskBar goes along the bottom of the page: pinned windows as icons, a
// button for every open one, and 显示桌面 at the far end.
const tasks = h('div', { class: 'tasks' });
const peek = h('button', { type: 'button', class: 'task-peek', title: '显示桌面：全部最小化，再点恢复', 'aria-label': '显示桌面', onclick: () => toggleAll() });
export const taskBar = h('div', { class: 'taskbar', role: 'toolbar', 'aria-label': '任务栏' }, tasks, peek);
desk.bottom = () => (taskBar.offsetHeight ? taskBar.getBoundingClientRect().top : window.innerHeight);

const windows = []; // bottom to top
let active = null;
let onIdle = () => {};
let pins = [];
let peeked = []; // minimized by 显示桌面

// setIdle: fn runs when the last window is closed or minimized, to give the
// focus back.
export function setIdle(fn) {
  onIdle = fn;
}

// setPins sets the windows always on the taskbar: {key, icon, title, open()}.
export function setPins(list) {
  pins = list;
  render();
}

function geometry() {
  try {
    return JSON.parse(localStorage.getItem(GEO_KEY)) || {};
  } catch {
    return {};
  }
}

function render() {
  windows.forEach((w, i) => {
    w.el.style.zIndex = String(50 + i);
    w.el.classList.toggle('active', w === active);
  });
  const running = (w) => h('button', {
    type: 'button', class: `task open${w === active ? ' active' : ''}${w.el.hidden ? ' min' : ''}`, title: w.title,
    onclick: () => (w === active ? w.minimize() : w.focus()),
    onauxclick: (e) => { if (e.button === 1) w.close(); },
    oncontextmenu: (e) => showMenu(e, [
      w.el.hidden ? ['还原', w.focus] : ['最小化', w.minimize],
      [w.el.classList.contains('max') ? '取消最大化' : '最大化', () => { w.focus(); w.toggleMax(); }],
      ['-'],
      ['关闭窗口', () => w.close()],
    ]),
  }, h('span', { 'aria-hidden': 'true' }, w.icon), h('span', { class: 'task-text' }, w.title));
  const rest = [...windows].sort((a, b) => a.seq - b.seq);
  mount(tasks, pins.map((p) => {
    const at = rest.findIndex((w) => w.key === p.key);
    return at >= 0 ? running(rest.splice(at, 1)[0])
      : h('button', { type: 'button', class: 'task', title: p.title, 'aria-label': p.title, onclick: p.open }, p.icon);
  }), rest.map(running));
}

function toggleAll() {
  const shown = windows.filter((w) => !w.el.hidden);
  if (shown.length) {
    peeked = shown;
    for (const w of shown) w.el.hidden = true;
    focusTop();
  } else for (const w of peeked) if (windows.includes(w)) w.focus();
}

// focusTop activates the topmost window still on show.
function focusTop() {
  const next = windows.findLast((w) => !w.el.hidden);
  active = null;
  if (next) next.focus();
  else {
    render();
    onIdle();
  }
}

document.addEventListener('pointerdown', (e) => {
  if (active && !e.target.closest('dialog, .taskbar, .ctx-menu')) {
    active = null;
    render();
  }
}, true);

window.addEventListener('resize', () => {
  for (const w of windows) {
    if (w.el.hidden || w.el.classList.contains('max')) continue;
    const r = w.el.getBoundingClientRect();
    place(w.el, r.left, r.top);
  }
});

let seq = 0;

// openWindow shows view(win) in a new window and returns win:
//   show(...nodes)  replaces the content
//   signal          aborts when the window closes
//   close(force)    asks beforeClose() first (it may take its time) unless
//                   forced
//   focus(), minimize(), setTitle(text), el
// id names the kind of window (for its size and position); a second window
// with the same key (id unless given, null for any number) only brings the
// first one forward. Opened while a dialog is waiting for an answer, it is
// modal like that dialog, or it could not be used.
export function openWindow(title, view, { id, key = id, icon = '📄', width = 760, height = 520, cls = '', esc = true, beforeClose, onClosed } = {}) {
  const modal = Boolean(document.querySelector('dialog:modal'));
  const open = key && windows.find((w) => w.key === key);
  if (open && !modal) {
    open.focus();
    return open;
  }
  if (open) open.close(true);

  const ctl = new AbortController();
  const body = h('div', { class: 'win-body' });
  const maxBtn = captionButton('maximize', '最大化', () => win.toggleMax());
  const bar = titleBar(title, icon, [
    modal ? null : captionButton('minimize', '最小化', () => win.minimize()),
    maxBtn,
    captionButton('close', '关闭', () => win.close()),
  ]);
  const el = h('dialog', { class: `dialog win ${cls}`.trim(), 'aria-label': title, tabindex: '-1' }, bar.el, body,
    ['n', 's', 'e', 'w', 'ne', 'nw', 'se', 'sw'].map((dir) => resizer(dir)));
  let lastFocus = null;
  let asking = false;

  function save() {
    if (!id) return;
    const max = el.classList.contains('max');
    const all = geometry();
    const r = el.getBoundingClientRect();
    all[id] = max ? { ...all[id], max } : { x: Math.round(r.left), y: Math.round(r.top), w: Math.round(r.width), h: Math.round(r.height) };
    localStorage.setItem(GEO_KEY, JSON.stringify(all));
  }

  function setMax(on) {
    el.style.setProperty('--desk-bottom', `${window.innerHeight - desk.bottom()}px`);
    el.classList.toggle('max', on);
    setGlyph(maxBtn, on ? 'restore' : 'maximize', on ? '还原' : '最大化');
    save();
  }

  function resizer(dir) {
    const edge = h('div', { class: `win-edge ${dir}` });
    let from = null;
    edge.addEventListener('pointerdown', (e) => {
      if (e.button !== 0) return;
      e.preventDefault();
      edge.setPointerCapture(e.pointerId);
      from = { x: e.clientX, y: e.clientY, r: el.getBoundingClientRect() };
    });
    edge.addEventListener('pointermove', (e) => {
      if (!from) return;
      const { r } = from;
      let { left, top, right, bottom } = r;
      if (dir.includes('e')) right = Math.max(left + MIN_W, Math.min(window.innerWidth, r.right + e.clientX - from.x));
      if (dir.includes('w')) left = Math.min(right - MIN_W, Math.max(0, r.left + e.clientX - from.x));
      if (dir.includes('s')) bottom = Math.max(top + MIN_H, Math.min(desk.bottom(), r.bottom + e.clientY - from.y));
      if (dir.includes('n')) top = Math.min(bottom - MIN_H, Math.max(0, r.top + e.clientY - from.y));
      el.style.width = `${right - left}px`;
      el.style.height = `${bottom - top}px`;
      el.style.inset = `${top}px auto auto ${left}px`;
    });
    edge.addEventListener('lostpointercapture', () => {
      from = null;
      save();
    });
    return edge;
  }

  const win = {
    el,
    key,
    icon,
    title,
    seq: ++seq,
    signal: ctl.signal,
    show: (...nodes) => { if (!ctl.signal.aborted) mount(body, ...nodes); },
    close(force) {
      if (!el.open || (asking && force !== true)) return;
      if (force === true || !beforeClose) {
        el.close();
        return;
      }
      asking = true;
      Promise.resolve(beforeClose()).then((yes) => {
        asking = false;
        if (yes && el.open) el.close();
      });
    },
    minimize() {
      el.hidden = true;
      focusTop();
    },
    toggleMax: () => setMax(!el.classList.contains('max')),
    // raise brings the window to the top without touching the focus
    raise() {
      if (modal) return;
      el.hidden = false;
      windows.push(...windows.splice(windows.indexOf(win), 1));
      active = win;
      render();
    },
    focus() {
      win.raise();
      (lastFocus && lastFocus.isConnected ? lastFocus : el).focus({ preventScroll: true });
    },
    setTitle(text) {
      if (text === win.title) return;
      win.title = text;
      bar.setTitle(text);
      el.setAttribute('aria-label', text);
      render();
    },
  };

  bar.el.addEventListener('dblclick', (e) => { if (!e.target.closest('button')) win.toggleMax(); });
  movable(el, bar, { before: () => { if (el.classList.contains('max')) setMax(false); }, after: save });
  el.addEventListener('pointerdown', () => { if (win !== active) win.raise(); }, true);
  el.addEventListener('focusin', (e) => { if (e.target !== el && !e.target.closest('.win-head')) lastFocus = e.target; });
  el.addEventListener('keydown', (e) => {
    if (e.key !== 'Escape' || e.defaultPrevented) return;
    // the first Esc in a search box empties it
    if (!esc || (e.target.type === 'search' && e.target.value)) return;
    e.preventDefault();
    win.close();
  });
  el.addEventListener('close', () => {
    ctl.abort();
    el.remove();
    const at = windows.indexOf(win);
    if (at >= 0) windows.splice(at, 1);
    if (win === active) focusTop();
    else render();
    if (onClosed) onClosed();
  });

  const g = (id && geometry()[id]) || {};
  const w = Math.min(g.w || width, window.innerWidth - 16);
  const ht = Math.min(g.h || height, desk.bottom() - 16);
  let x = g.x === undefined ? (window.innerWidth - w) / 2 : g.x;
  let y = g.y === undefined ? Math.max(8, (desk.bottom() - ht) * 0.4) : g.y;
  // like Windows, a window that would exactly cover another one steps aside
  while (windows.some((o) => Math.abs(parseFloat(o.el.style.left) - x) < 8 && Math.abs(parseFloat(o.el.style.top) - y) < 8)) {
    x += 28;
    y += 28;
  }
  el.style.width = `${w}px`;
  el.style.height = `${ht}px`;
  document.body.appendChild(el);
  if (modal) el.showModal();
  else {
    el.show();
    windows.push(win);
    win.raise();
  }
  el.focus();
  place(el, x, y);
  if (g.max || window.innerWidth < 760) setMax(true);
  Promise.resolve(view(win)).catch((err) => { if (!isAbort(err)) win.show(errorBox(err)); });
  return win;
}
