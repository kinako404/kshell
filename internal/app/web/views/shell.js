import { h, mount, errorBox, loading, kv } from '../lib/dom.js';
import { get, del, logout } from '../lib/api.js';
import { ask, copyText, openDialog } from '../lib/dialog.js';
import { prefs, loadPrefs, setPrefs } from '../lib/prefs.js';
import { openWindow, setIdle, setPins, taskBar } from '../lib/window.js';
import { showMenu } from '../lib/menu.js';
import { addrOf } from '../lib/hostform.js';
import { createFileBrowser } from '../lib/filebrowser.js';
import { createSysMonitor } from '../lib/sysmon.js';
import { createAgentPane } from '../lib/agentpane.js';
import { mcpCodeDialog } from '../lib/mcpcode.js';
import { createQuickPanel, resetQuickCmds } from '../lib/quickcmds.js';
import { openManager } from './manager.js';
import { forwardsView } from './forwards.js';
import { keysView, KEYS_WINDOW } from './keys.js';
import { proxiesView, PROXIES_WINDOW } from './proxies.js';
import { settingsView } from './settings.js';
import { openBatch } from './batch.js';
import { countryName } from './autoroute.js';
import { byTouch, touchMode, canFull, isFull, toggleFull, onFull } from '../lib/touch.js';
import { touchTerm, termFont } from '../lib/termtouch.js';

// The one window, laid out like FinalShell: the system monitor down the
// left, tabs across the top, the terminal, and under it (or to its right) a
// dock with 文件 and 命令, plus Agent on servers that have one bound.
// Everything else (connection manager, editors, forwards, keys, settings) opens as a child window over it, with a taskbar for them along
// the bottom (lib/window.js). Every tab has its own monitor, terminal and dock.
//
// The shells belong to the kshell server, not to this page: reloading the
// page, losing the network or closing the browser leaves them (and whatever
// runs in them) alive. When the page opens it asks the server which sessions
// exist and puts a tab on each, replaying the recent output; only closing a
// tab ends its shell.

const LAYOUT_KEY = 'kshell.layout';
const DOCK_TABS = [['files', '文件'], ['cmds', '命令'], ['agent', 'Agent']];
const layout = (() => {
  let p = {};
  try {
    p = JSON.parse(localStorage.getItem(LAYOUT_KEY)) || {};
  } catch {
    p = {};
  }
  const num = (v, def, lo, hi) => (Number(v) >= lo && Number(v) <= hi ? Number(v) : def);
  const phone = touchMode() && window.innerWidth < 760;
  return {
    side: num(p.side, 250, 180, 520), sideOn: p.sideOn !== false,
    dock: num(p.dock, phone ? 0.5 : 0.34, 0.1, 0.85), dockOn: p.dockOn !== false,
    dockRight: p.dockRight === true, dockWidth: num(p.dockWidth, 0.4, 0.1, 0.85),
    dockTab: DOCK_TABS.some(([key]) => key === p.dockTab) ? p.dockTab : 'files',
  };
})();

// drawer: in a narrow window the monitor slides in over the terminal.
let drawer = false;

const tabs = [];
let active = null;
let seq = 0;
let root = null;
let tabBar = null;
let sideBox = null;
let panes = null;

// dockTabOf is the dock page tab t shows: the chosen one, if it has it.
const dockTabOf = (t) => (layout.dockTab === 'agent' && !t.agent ? 'files' : layout.dockTab);

// dockAtRight: a folded dock is just its bar, which stays at the bottom, and
// a narrow window has no room for two columns.
const narrow = window.matchMedia('(max-width: 759px)');
const dockAtRight = () => layout.dockRight && layout.dockOn && !narrow.matches;
narrow.addEventListener('change', () => applyLayout());

function applyLayout() {
  if (!root) return;
  const right = dockAtRight();
  root.style.setProperty('--side', `${layout.side}px`);
  root.classList.toggle('noside', !layout.sideOn);
  root.classList.toggle('drawer', drawer && narrow.matches);
  root.style.setProperty('--dock', `${(right ? layout.dockWidth : layout.dock) * 100}%`);
  root.classList.toggle('dockright', right);
  root.classList.toggle('nodock', !layout.dockOn);
  for (const t of tabs) {
    for (const [key, btn, pane] of t.dockTabs) {
      const on = layout.dockOn && key === dockTabOf(t);
      btn.setAttribute('aria-selected', String(on));
      btn.tabIndex = key === dockTabOf(t) ? 0 : -1;
      btn.hidden = key === 'agent' && !t.agent;
      pane.hidden = !on;
    }
    if (t === active) showAgent(t);
    t.sideBtn.setAttribute('aria-pressed', String(narrow.matches ? drawer : layout.sideOn));
    t.splitter.setAttribute('aria-orientation', right ? 'vertical' : 'horizontal');
    t.splitter.setAttribute('aria-label', right ? '调整终端和右侧面板的宽度' : '调整终端和下方面板的高度');
    t.moveBtn.hidden = narrow.matches;
    t.moveBtn.textContent = layout.dockRight ? '靠下' : '靠右';
    t.moveBtn.title = layout.dockRight ? '把面板放到终端下面' : '把面板放到终端右边';
    t.foldBtn.textContent = right ? '▸' : layout.dockOn ? '▾' : '▴';
    t.foldBtn.title = layout.dockOn ? '收起面板' : '展开面板';
    t.foldBtn.setAttribute('aria-label', t.foldBtn.title);
  }
}

// showAgent starts omp once its page is really on screen.
function showAgent(t) {
  if (t.agent && layout.dockOn && dockTabOf(t) === 'agent') t.agent.show();
}

// copyTab opens another terminal on tab t's server.
async function copyTab(t) {
  const x = (await get('hosts')).hosts.find((v) => v.id === t.hostId);
  if (!x) throw new Error('服务器已从列表删除');
  await openTab(x);
}

// reviveTab connects tab t's terminal again if it is down, for the omp that
// is about to work in it.
function reviveTab(t) {
  if (!t.term || t.ws) return;
  if (t.retry) retryNow(t);
  else connect(t);
}

// bindAgent adds or removes tab t's Agent page.
function bindAgent(t, on) {
  if (on === Boolean(t.agent)) return;
  if (on) {
    t.agent = createAgentPane(t.hostId, { loadXterm, theme: THEME, onOpen: () => reviveTab(t) });
    mount(t.dockTabs.find(([key]) => key === 'agent')[2], t.agent.el);
  } else {
    t.agent.dispose();
    t.agent = null;
  }
  applyLayout();
}

window.addEventListener('hostsaved', (e) => {
  for (const t of tabs) if (t.hostId === e.detail.id) bindAgent(t, e.detail.agent);
});

function toggleSide() {
  if (!narrow.matches) {
    setLayout({ sideOn: !layout.sideOn });
    return;
  }
  drawer = !drawer;
  applyLayout();
  if (drawer && active) active.mon.refresh();
}

function setLayout(change) {
  Object.assign(layout, change);
  localStorage.setItem(LAYOUT_KEY, JSON.stringify(layout));
  applyLayout();
  if (active) requestAnimationFrame(() => fitTab(active));
}

// splitter is a bar between two panes, moved by dragging or the arrow keys.
// at(event) gives the size for a pointer position, step(n) one key press.
function splitter(cls, label, vertical, at, step) {
  const el = h('div', { class: cls, role: 'separator', tabindex: '0', 'aria-label': label, 'aria-orientation': vertical ? 'vertical' : 'horizontal' });
  el.addEventListener('pointerdown', (e) => {
    if (e.button !== 0) return;
    e.preventDefault();
    el.setPointerCapture(e.pointerId);
    const move = (ev) => {
      at(ev);
      applyLayout();
    };
    const up = () => {
      el.removeEventListener('pointermove', move);
      setLayout({});
    };
    el.addEventListener('pointermove', move);
    el.addEventListener('lostpointercapture', up, { once: true });
  });
  el.addEventListener('keydown', (e) => {
    const n = { ArrowLeft: -1, ArrowUp: -1, ArrowRight: 1, ArrowDown: 1 }[e.key];
    if (!n) return;
    e.preventDefault();
    step(n);
    setLayout({});
  });
  return el;
}

const clamp = (v, lo, hi) => Math.max(lo, Math.min(hi, v));

// runQuick pastes a quick command into tab t's shell (bracketed when the
// shell asked for it, so a multi-line command arrives as one paste) and
// presses Enter if the command says so.
function runQuick(t, c) {
  if (!t.term || !t.ws || t.ws.readyState !== WebSocket.OPEN) return false;
  t.term.paste(c.cmd);
  if (c.enter) t.ws.send(new TextEncoder().encode('\r'));
  focusTerm(t);
  return true;
}

let xtermMods = null;
function loadXterm() {
  if (!xtermMods) {
    if (!document.querySelector('link[data-xterm]')) {
      document.head.appendChild(h('link', { rel: 'stylesheet', href: 'vendor/xterm/xterm.css', 'data-xterm': '1' }));
    }
    xtermMods = Promise.all([import('../vendor/xterm/xterm.mjs'), import('../vendor/xterm/addon-fit.mjs')]);
    xtermMods.catch(() => { xtermMods = null; });
  }
  return xtermMods;
}

const THEME = {
  background: '#11141a', foreground: '#d8dde6', cursor: '#d8dde6', selectionBackground: '#3a4a66',
  black: '#1d2330', red: '#ef7d71', green: '#7bc47f', yellow: '#e0a64a', blue: '#6c9cf0',
  magenta: '#c792ea', cyan: '#5fc9d3', white: '#d8dde6',
  brightBlack: '#6b7280', brightRed: '#ff9b90', brightGreen: '#9be09e', brightYellow: '#f3c06f',
  brightBlue: '#8fb5ff', brightMagenta: '#ddb0ff', brightCyan: '#82e0e8', brightWhite: '#ffffff',
};

// wsURL: with a session id the server attaches to that shell if it is still
// alive, and starts a new one otherwise.
function wsURL(hostId, cols, rows, session) {
  const u = new URL(`api/term/${hostId}/ws`, location.href);
  u.protocol = u.protocol === 'https:' ? 'wss:' : 'ws:';
  u.search = `?cols=${cols}&rows=${rows}${session ? '&session=' + session : ''}`;
  u.hash = '';
  return u.toString();
}

const manager = () => openManager({ onConnect: (x) => openTab(x) });
// focusTerm gives tab t's terminal the keyboard, except on a touch screen,
// where the on-screen one would pop up; there a tap on the terminal does it.
function focusTerm(t) {
  if (t && t.term && !touchMode()) t.term.focus();
}
setIdle(() => focusTerm(active));

const forwards = () => openWindow('端口转发', forwardsView, { id: 'forwards', icon: '🔀', width: 960, height: 460 });
const keys = () => openWindow('密钥', keysView, KEYS_WINDOW);
const settings = () => openWindow('设置', settingsView, { id: 'settings-pages', key: 'settings', icon: '⚙️', width: 760, height: 560, cls: 'flush' });

const batch = () => openBatch({ onOpen: (id, convo) => openAgent(id, convo).catch(() => {}) });

setPins([
  { key: 'settings', icon: '⚙️', title: '设置', open: settings },
  { key: 'manager', icon: '📂', title: '连接管理器', open: manager },
  { key: 'batch', icon: '📣', title: '群发消息', open: batch },
  { key: 'forwards', icon: '🔀', title: '端口转发', open: forwards },
  { key: 'keys', icon: '🔑', title: '密钥', open: keys },
]);

// iPhones only give the whole screen to a page opened from the home screen.
function fullScreen() {
  if (canFull() === 'yes') {
    toggleFull().catch(() => {});
    return;
  }
  const d = openDialog({ title: '全屏使用', icon: '📱' });
  mount(d.body, h('p', null, '这个浏览器不让网页直接全屏。点浏览器的分享按钮，选“添加到主屏幕”，再从主屏幕的图标打开，就没有地址栏了。'),
    h('p', { class: 'hint' }, '从主屏幕第一次打开要重新登录。'),
    h('div', { class: 'toolbar end' }, h('button', { type: 'button', class: 'primary', onclick: d.close }, '知道了')));
}

function appMenu(ev) {
  showMenu(ev, [
    canFull() ? [isFull() ? '退出全屏' : '全屏', fullScreen] : null,
    ['群发消息', batch],
    ['端口转发', forwards],
    ['密钥', keys],
    ['代理', () => openWindow('代理', proxiesView, PROXIES_WINDOW)],
    ['设置', settings],
    ['-'],
    ['退出登录', () => logout().catch(() => {})],
  ]);
}

// ---- dragging tabs into another order. renderTabs redraws the bar whenever a
// terminal changes state, which would end a native drag, so this follows the
// pointer instead, captured by the bar itself.

const ORDER_KEY = 'kshell.tabOrder';
const DRAG_FROM = 5; // px the pointer moves before a press is a drag
let dragged = null;

function savedOrder() {
  try {
    return JSON.parse(localStorage.getItem(ORDER_KEY)) || [];
  } catch {
    return [];
  }
}

function dragTab(t, down) {
  if (down.button !== 0 || down.pointerType === 'touch' || down.target.closest('.term-tab-close')) return;
  const stop = new AbortController();
  const on = (ev, fn) => window.addEventListener(ev, fn, { signal: stop.signal });
  on('pointermove', (e) => {
    if (!dragged) {
      if (Math.abs(e.clientX - down.clientX) < DRAG_FROM) return;
      dragged = t;
      tabBar.setPointerCapture(down.pointerId);
      activate(t);
    }
    const bar = tabBar.getBoundingClientRect();
    if (e.clientX < bar.left + 30) tabBar.scrollLeft -= 12;
    else if (e.clientX > bar.right - 30) tabBar.scrollLeft += 12;
    const at = tabs.indexOf(t);
    const middle = (el) => { const r = el.getBoundingClientRect(); return r.left + r.width / 2; };
    const els = [...tabBar.querySelectorAll('.term-tab')];
    let to = at;
    while (to + 1 < els.length && e.clientX > middle(els[to + 1])) to++;
    while (to > 0 && e.clientX < middle(els[to - 1])) to--;
    if (to === at || at < 0) return;
    tabs.splice(to, 0, ...tabs.splice(at, 1));
    renderTabs();
  });
  const end = () => {
    stop.abort();
    if (!dragged) return;
    dragged = null;
    renderTabs();
    focusTerm(active);
  };
  on('pointerup', end);
  on('pointercancel', end);
}

// What a reload brings back besides the shells themselves: the tab on screen
// (of this browser window) and each tab's folder in the file list, both by
// session. Nothing is saved while the tabs are still being put back.

const ACTIVE_KEY = 'kshell.activeTab';
const DIRS_KEY = 'kshell.tabDirs';
let restoring = false;

function savedDirs() {
  try {
    return JSON.parse(localStorage.getItem(DIRS_KEY)) || {};
  } catch {
    return {};
  }
}

function saveDir(t) {
  if (t.sessionId && t.dir) localStorage.setItem(DIRS_KEY, JSON.stringify({ ...savedDirs(), [t.sessionId]: t.dir }));
}

function saveActive() {
  if (!restoring && active && active.sessionId) sessionStorage.setItem(ACTIVE_KEY, active.sessionId);
}

function shiftTab(t, by) {
  const at = tabs.indexOf(t);
  tabs.splice(at + by, 0, ...tabs.splice(at, 1));
  renderTabs();
}

function renderTabs() {
  if (tabs.length && !restoring) localStorage.setItem(ORDER_KEY, JSON.stringify(tabs.map((t) => t.sessionId).filter(Boolean)));
  mount(tabBar, tabs.map((t, i) => h('div', {
    class: `term-tab${t === active ? ' active' : ''}${t === dragged ? ' dragging' : ''}`,
    title: `${t.title}\n${t.sub}`,
    onclick: () => activate(t),
    onpointerdown: (e) => dragTab(t, e),
    onauxclick: (e) => { if (e.button === 1) closeTab(t); },
    oncontextmenu: (e) => showMenu(e, [
      ['复制标签', () => copyTab(t).catch((err) => setState(t, t.state, `复制标签失败：${err.message}`))],
      ['复制 MCP 口令…', () => mcpCodeDialog({ host_id: t.hostId }, t.title).catch((err) => setState(t, t.state, `生成口令失败：${err.message}`))],
      byTouch() && i > 0 ? ['往左移', () => shiftTab(t, -1)] : null,
      byTouch() && i < tabs.length - 1 ? ['往右移', () => shiftTab(t, 1)] : null,
      ['-'],
      ['关闭', () => closeTab(t)],
      tabs.length > 1 ? ['关闭其他', () => closeTabs(tabs.filter((x) => x !== t))] : null,
      tabs.length > 1 ? ['关闭全部', () => closeTabs([...tabs])] : null,
    ]),
  },
  h('span', { class: `term-dot ${t.state}` }),
  h('button', { type: 'button', class: 'term-tab-title', 'aria-current': t === active ? 'true' : null }, `${i + 1} ${t.title}`),
  h('button', {
    type: 'button', class: 'term-tab-close', title: '关闭', 'aria-label': `关闭 ${t.title}`,
    onclick: (e) => { e.stopPropagation(); closeTab(t); },
  }, '×'))),
  h('button', { type: 'button', class: 'tab-add', title: '新建连接', 'aria-label': '新建连接', onclick: manager }, '+'));
  root.classList.toggle('empty', !tabs.length);
  document.title = active ? `${active.title} - kshell` : 'kshell';
}

// markUsed tells the server the user is working in tab t: a bound agent types
// into the shell used last. Asking the terminal's input would not do, xterm
// also answers programs' questions there.
function markUsed(t) {
  if (!t.ws || t.ws.readyState !== WebSocket.OPEN || Date.now() - t.used < 1000) return;
  t.used = Date.now();
  t.ws.send('{"type":"use"}');
}

function activate(t) {
  active = t;
  saveActive();
  t.used = 0;
  markUsed(t);
  for (const x of tabs) {
    x.el.hidden = x !== t;
    x.side.hidden = x !== t;
  }
  renderTabs();
  const el = tabBar.querySelector('.term-tab.active');
  if (el) el.scrollIntoView({ block: 'nearest', inline: 'nearest' });
  t.mon.refresh();
  requestAnimationFrame(() => {
    fitTab(t);
    showAgent(t);
    focusTerm(t);
  });
}

function fitTab(t) {
  if (!t.fit || !t.el.isConnected || t.el.hidden || !t.box.clientHeight) return;
  try {
    t.fit.fit();
  } catch {
    // not laid out yet
  }
}

function disposeTab(t) {
  t.closing = true;
  endRetry(t);
  t.files.dispose();
  t.quick.dispose();
  if (t.agent) t.agent.dispose();
  t.mon.stop();
  if (t.ws) t.ws.close();
  if (t.term) t.term.dispose();
  if (t.ro) t.ro.disconnect();
  t.el.remove();
  t.side.remove();
}

const closeTab = (t) => closeTabs([t]);

// closeTabs closes all of list, asking at most once about the running shells
// and once about unsaved files.
async function closeTabs(list) {
  const one = list.length === 1 ? list[0].title : '';
  if (list.some((t) => t.sessionId) && prefs.confirm_close && !(await ask({
    title: '关闭终端', message: `关闭 ${one ? `${one} ` : `${list.length} 个标签`}的终端？正在跑的前台命令会被中断。`, confirmText: one ? '关闭' : `关闭 ${list.length} 个`,
    onNever: () => setPrefs({ confirm_close: false }).catch(() => {}),
  }))) return;
  const unsaved = list.filter((t) => !t.closing && t.files.unsaved());
  if (unsaved.length && !(await ask({
    title: '还没保存', message: `${unsaved.map((t) => `${t.title} 有 ${t.files.unsaved()} 个`).join('，')}打开的文件没保存，关闭会丢掉修改。`, confirmText: '不保存，关闭', danger: true,
  }))) return;
  const gone = list.filter((t) => !t.closing);
  if (!gone.length) return;
  const before = tabs.slice(0, tabs.indexOf(active)).filter((t) => !gone.includes(t));
  for (const t of gone) {
    // ending the session is what stops the shell; dropping the socket alone
    // would leave it running on the server
    if (t.sessionId) del(`term/sessions/${t.sessionId}`).catch(() => {});
    disposeTab(t);
    tabs.splice(tabs.indexOf(t), 1);
  }
  if (gone.includes(active)) active = before.pop() || tabs[0] || null;
  if (active) activate(active);
  else renderTabs();
}

function setState(t, state, note) {
  t.state = state;
  t.latency = h('span', { class: 'term-latency' });
  mount(t.status, h('span', { class: `term-dot ${state}` }), ' ', note, state === 'on' ? t.latency : null);
  t.sideState.className = `term-dot ${state}`;
  t.sideState.title = note;
  renderTabs();
}

// showLatency shows the kshell → server SSH round trip.
function showLatency(t, ms) {
  if (!t.latency) return;
  const cls = ms < 100 ? 'cost-ok' : ms < 250 ? 'cost-warn' : 'cost-bad';
  t.latency.className = 'term-latency ' + cls;
  t.latency.title = 'kshell 到这台服务器的 SSH 往返延迟，每 3 秒测一次';
  t.latency.textContent = `延迟 ${ms < 10 ? ms.toFixed(1) : Math.round(ms)} ms`;
}

// ---- reconnecting: when a connection that had worked is lost, connect again
// after 1, 2, 4, 8 and then every 15 seconds, up to prefs.reconnect_min.
// t.retry is {since, tries, at, timer} while that goes on.

const RETRY_MAX_MS = 15000;

function endRetry(t) {
  if (t.retry) clearInterval(t.retry.timer);
  t.retry = null;
}

function giveUp(t, msg) {
  endRetry(t);
  setState(t, 'off', `${msg} · 在终端里按回车重连`);
  t.term.write(`\r\n\x1b[33m[${msg}，按回车重连]\x1b[0m\r\n`);
}

function retryLater(t, msg) {
  if (!t.retry) {
    t.retry = { since: Date.now(), tries: 0, at: 0, timer: setInterval(() => retryTick(t), 500) };
    t.term.write(`\r\n\x1b[33m[${msg}，正在自动重连。回车 = 马上重连，Ctrl+C = 停止]\x1b[0m\r\n`);
  }
  const r = t.retry;
  r.msg = msg;
  r.at = Date.now() + Math.min(1000 * 2 ** r.tries, RETRY_MAX_MS);
  setState(t, 'wait', '');
  retryTick(t);
}

function retryTick(t) {
  const r = t.retry;
  if (!r || t.ws) return;
  const spent = Date.now() - r.since;
  if (!prefs.reconnect) giveUp(t, r.msg);
  else if (prefs.reconnect_min && spent >= prefs.reconnect_min * 60000) giveUp(t, `自动重连了 ${prefs.reconnect_min} 分钟没连上（${r.msg}）`);
  else if (Date.now() >= r.at) retryNow(t);
  else {
    const limit = prefs.reconnect_min ? `，最多 ${prefs.reconnect_min} 分钟` : '';
    mount(t.status, h('span', { class: 'term-dot wait' }), ` ${r.msg} · ${Math.ceil((r.at - Date.now()) / 1000)} 秒后第 ${r.tries + 1} 次重连（已等 ${Math.floor(spent / 1000)} 秒${limit}）`);
  }
}

function retryNow(t) {
  t.retry.tries++;
  connect(t);
}

// the network is back: do not sit out the rest of the wait
window.addEventListener('online', () => {
  for (const t of tabs) if (t.retry && !t.ws) retryNow(t);
});

function connect(t) {
  if (t.ws) t.ws.close();
  setState(t, 'wait', t.retry ? `第 ${t.retry.tries} 次重连…` : '连接中…');
  const ws = new WebSocket(wsURL(t.hostId, t.term.cols, t.term.rows, t.sessionId));
  ws.binaryType = 'arraybuffer';
  t.ws = ws;
  let opened = false;
  let replay = false;
  t.muted = false;
  ws.onopen = () => { opened = true; };
  ws.onmessage = (ev) => {
    if (typeof ev.data !== 'string') {
      // the replay holds questions programs asked the terminal earlier; the
      // answers would now end up on the command line
      if (replay) {
        replay = false;
        t.muted = true;
        t.term.write(new Uint8Array(ev.data), () => { t.muted = false; });
      } else t.term.write(new Uint8Array(ev.data));
      return;
    }
    let m = {};
    try {
      m = JSON.parse(ev.data);
    } catch {
      return;
    }
    if (m.type === 'ready') {
      t.sessionId = m.session;
      saveDir(t);
      saveActive();
      // an existing shell sends its recent output next: start from a clean
      // terminal so what is already on screen is not shown twice
      replay = m.resumed;
      if (m.resumed) t.term.reset();
      else if (t.retry) t.term.write('\x1b[32m[已重新连接。这是新的 shell，断开前的前台程序已经中断]\x1b[0m\r\n');
      endRetry(t);
      t.worked = true;
      setState(t, 'on', `已连接 ${t.sub}${m.region ? ` · ${countryName(m.region)} → ${m.via || '直出'}` : m.via ? ` · 经 ${m.via}` : ''}`);
      sendResize(t);
      t.used = 0;
      if (t === active) markUsed(t);
    } else if (m.type === 'latency') {
      showLatency(t, m.ms);
    } else if (m.type === 'exit') {
      // the shell is gone: the next connect starts a new one
      t.exit = m;
      t.sessionId = '';
    }
  };
  ws.onclose = async () => {
    if (t.ws !== ws || t.closing) return;
    t.ws = null;
    // a full-screen program (nvtop, htop, vim) may have been running: leave
    // its alternate screen, scroll region and mouse / key modes so the
    // message and the next shell show normally; the scrollback stays.
    leaveFullScreen(t);
    const { exit } = t;
    t.exit = null;
    // no exit message: the browser lost kshell, the shell may well be alive
    const again = !exit || exit.lost || (t.retry && !exit.fatal);
    if (prefs.reconnect && t.worked && again) retryLater(t, exit ? exit.msg : '和 kshell 的连接断开');
    else giveUp(t, exit ? exit.msg : opened ? '连接断开' : await whyNoSocket(t));
  };
}

// whyNoSocket runs when the WebSocket closed before it ever opened: the
// browser does not say why, so ask the server over plain HTTP whether SSH
// to the server works. If it does, a CDN / reverse proxy in front of the
// kshell is dropping WebSocket upgrades.
async function whyNoSocket(t) {
  setState(t, 'wait', '连不上，检查原因…');
  try {
    const r = await get(`term/${t.hostId}/check`);
    if (r.ok) {
      return `kshell 到服务器的 SSH 正常（${Math.round(r.ms)} ms），是浏览器到 kshell 的 WebSocket 连不上：${location.host} 前面的 CDN / 反向代理没放行 WebSocket（要转发 Upgrade、Connection 头）`;
    }
    return `kshell 连不上服务器：${r.error}`;
  } catch (err) {
    return `连接断开（检查原因也失败：${err.message}）`;
  }
}

// MODES_OFF turns off colours, hidden cursor, application cursor keys /
// keypad, mouse tracking and bracketed paste.
const MODES_OFF = '\x1b[0m\x1b[?25h\x1b[?1l\x1b>\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?2004l';

// leaveFullScreen undoes what a full-screen program leaves behind. The
// alternate screen is left only when it is active (leaving it restores the
// cursor saved on entry); resetting the scroll region homes the cursor, so
// it is wrapped in save / restore cursor.
function leaveFullScreen(t) {
  const alt = t.term.buffer.active.type === 'alternate';
  t.term.write((alt ? '\x1b[r\x1b[?1049l' : '') + '\x1b7\x1b[r\x1b8' + MODES_OFF);
}

// clearTerm wipes the terminal (screen, scrollback and modes); when
// connected, Ctrl+L makes the shell (or a full-screen program) redraw.
function clearTerm(t) {
  if (!t.term) return;
  t.term.reset();
  if (t.ws && t.ws.readyState === WebSocket.OPEN) t.ws.send(new TextEncoder().encode('\x0c'));
  focusTerm(t);
}

function sendResize(t) {
  if (t.ws && t.ws.readyState === WebSocket.OPEN) {
    t.ws.send(JSON.stringify({ type: 'resize', cols: t.term.cols, rows: t.term.rows }));
  }
}

// typeCommand sends text as if typed into tab t's shell.
function typeCommand(t, text) {
  if (t.ws && t.ws.readyState === WebSocket.OPEN) {
    t.ws.send(new TextEncoder().encode(text));
    focusTerm(t);
  }
}

function shellQuote(p) {
  return `'${p.replace(/'/g, `'\\''`)}'`;
}

function sysInfo(x) {
  openWindow(`系统信息 - ${x.name}`, async (win) => {
    win.show(loading());
    const { items } = await get(`hosts/${x.id}/sysinfo`, win.signal);
    win.show(kv(items));
  }, { id: 'sysinfo', key: `sysinfo-${x.id}`, icon: '🖥️', width: 520, height: 440 });
}

// hostBox heads the monitor column: which server this is.
function hostBox(t, x) {
  const copy = h('button', {
    type: 'button', class: 'link small',
    onclick: async () => {
      try {
        await copyText(x.host);
        copy.textContent = '已复制';
      } catch {
        copy.textContent = '复制失败';
      }
      setTimeout(() => { copy.textContent = '复制'; }, 1500);
    },
  }, '复制');
  t.sideState = h('span', { class: 'term-dot' });
  return h('div', { class: 'side-host' },
    h('div', { class: 'side-line' }, '连接状态 ', t.sideState),
    h('div', { class: 'side-line' }, h('span', { class: 'side-ip', title: addrOf(x) }, `IP ${x.host}`), copy),
    h('button', { type: 'button', class: 'small side-info', onclick: () => sysInfo(x) }, '系统信息'));
}

// openTab adds a tab on server x; with sessionId it attaches to that shell
// on the server instead of starting a new one. A quiet tab stays behind the
// one on screen. dir is the folder its file list starts in, '' for home.
async function openTab(x, sessionId = '', quiet = false, dir = '') {
  const t = { id: ++seq, hostId: x.id, state: 'wait', sessionId, dir, title: x.name, sub: addrOf(x) };
  t.mon = createSysMonitor(x.id);
  t.side = h('div', { class: 'side-tab' }, hostBox(t, x), t.mon.el);
  t.status = h('div', { class: 'term-status' });
  t.files = createFileBrowser(x.id, {
    hostName: x.name,
    onCd: (to) => typeCommand(t, `cd ${shellQuote(to)}\r`),
    onDir: (to) => {
      t.dir = to;
      saveDir(t);
    },
  });
  t.quick = createQuickPanel((c) => runQuick(t, c));
  const content = { files: t.files.el, cmds: t.quick.el, agent: null };
  t.dockTabs = DOCK_TABS.map(([key, text]) => [key,
    h('button', { type: 'button', role: 'tab', id: `dock-${t.id}-${key}`, class: 'dock-tab', onclick: () => setLayout({ dockTab: key, dockOn: true }) }, text),
    h('div', { class: 'dock-pane', role: 'tabpanel', 'aria-labelledby': `dock-${t.id}-${key}` }, content[key])]);
  const dockList = h('div', {
    class: 'dock-tabs', role: 'tablist', 'aria-label': '面板',
    onkeydown: (e) => {
      if (e.key !== 'ArrowLeft' && e.key !== 'ArrowRight') return;
      const keys = DOCK_TABS.map(([key]) => key).filter((key) => key !== 'agent' || t.agent);
      const next = keys[(keys.indexOf(dockTabOf(t)) + (e.key === 'ArrowRight' ? 1 : keys.length - 1)) % keys.length];
      setLayout({ dockTab: next, dockOn: true });
      t.dockTabs.find(([key]) => key === next)[1].focus();
    },
  }, t.dockTabs.map(([, btn]) => btn));
  t.sideBtn = h('button', { type: 'button', class: 'dock-btn', title: '显示 / 隐藏左边的系统监控', onclick: toggleSide }, '监控');
  t.foldBtn = h('button', { type: 'button', class: 'dock-btn', onclick: () => setLayout({ dockOn: !layout.dockOn }) });
  t.moveBtn = h('button', { type: 'button', class: 'dock-btn', onclick: () => setLayout({ dockRight: !layout.dockRight, dockOn: true }) });
  t.splitter = splitter('hsplit', '', false, (e) => {
    const box = t.el.getBoundingClientRect();
    if (dockAtRight()) layout.dockWidth = clamp((box.right - e.clientX) / box.width, 0.1, 0.85);
    else layout.dock = clamp((box.bottom - e.clientY) / box.height, 0.1, 0.85);
  }, (n) => {
    const key = dockAtRight() ? 'dockWidth' : 'dock';
    layout[key] = clamp(layout[key] - n * 0.03, 0.1, 0.85);
  });
  const shellBox = h('div', { class: 'term-xterm' });
  t.box = shellBox;
  const dock = h('div', { class: 'dock' },
    h('div', { class: 'dock-bar' }, dockList, t.status, t.sideBtn,
      h('button', { type: 'button', class: 'dock-btn', title: '清掉终端里的内容和残留的显示状态', onclick: () => clearTerm(t) }, '清屏'), t.moveBtn, t.foldBtn),
    t.dockTabs.map(([, , pane]) => pane));
  t.el = h('div', { class: 'term-pane' }, h('div', { class: 'term-shell' }, shellBox),
    t.splitter, dock);
  for (const ev of ['keydown', 'pointerdown', 'paste']) t.el.addEventListener(ev, () => markUsed(t), true);
  tabs.push(t);
  sideBox.appendChild(t.side);
  panes.appendChild(t.el);
  bindAgent(t, x.agent);
  applyLayout();
  if (quiet && active) {
    t.el.hidden = true;
    t.side.hidden = true;
    renderTabs();
  } else activate(t);
  t.quick.render();
  const [{ Terminal }, { FitAddon }] = await loadXterm();
  if (t.closing) return;
  t.term = new Terminal({
    cursorBlink: true, fontSize: termFont(14), scrollback: 10000, theme: THEME, allowProposedApi: false,
    fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, "Noto Sans Mono CJK SC", monospace',
  });
  t.fit = new FitAddon();
  t.term.loadAddon(t.fit);
  t.term.open(shellBox);
  // behind another tab it cannot be measured, but will be as large as that one
  if (t !== active && active && active.term) t.term.resize(active.term.cols, active.term.rows);
  fitTab(t);
  const send = (d) => {
    if (t.ws && t.ws.readyState === WebSocket.OPEN) t.ws.send(new TextEncoder().encode(d));
    else if (t.ws) return;
    else if (d === '\r') {
      if (t.retry) retryNow(t);
      else connect(t);
    } else if (d === '\x03' && t.retry) giveUp(t, '已停止自动重连');
  };
  const touch = touchTerm(t.term, shellBox, { send, refit: () => fitTab(t) });
  t.term.onData((d) => { if (!t.muted) send(touch.filter(d)); });
  t.term.onResize(() => sendResize(t));
  t.ro = new ResizeObserver(() => fitTab(t));
  t.ro.observe(shellBox);
  connect(t);
  t.files.load(t.dir);
  if (t === active) focusTerm(t);
}

// openAgent shows a conversation on server id's Agent page, connecting to the
// server if no tab is.
async function openAgent(id, convo) {
  let t = tabs.find((v) => v.hostId === id);
  setLayout({ dockTab: 'agent', dockOn: true });
  if (t) activate(t);
  else {
    const x = (await get('hosts')).hosts.find((v) => v.id === id);
    if (!x) return;
    await openTab(x);
    t = tabs.find((v) => v.hostId === id);
  }
  if (t && t.agent) t.agent.open(convo);
}

// ---- 群发 opens a terminal on servers that had none: put tabs on those as
// they appear, until every server is through.

const WATCH_MS = 1500;
const adopted = new Set(); // terminals that have or had a tab here
let watching = 0;

async function adoptTerms() {
  const { batches } = await get('agent/batch');
  const items = batches.flatMap((b) => b.items);
  for (const t of tabs) if (t.sessionId) adopted.add(t.sessionId);
  const fresh = items.filter((it) => it.term && !adopted.has(it.term));
  if (fresh.length) {
    const [{ sessions }, { hosts }] = await Promise.all([get('term/sessions'), get('hosts')]);
    for (const it of fresh) {
      const x = hosts.find((v) => v.id === it.host);
      if (adopted.has(it.term) || !x || !sessions.some((s) => s.id === it.term)) continue;
      adopted.add(it.term);
      const down = tabs.find((t) => t.hostId === it.host && t.term && !t.ws && !t.sessionId);
      if (down) {
        down.sessionId = it.term;
        reviveTab(down);
      } else await openTab(x, it.term, true);
    }
  }
  return items.some((it) => !it.end);
}

function watchBatch() {
  clearTimeout(watching);
  watching = setTimeout(async () => {
    let more = true;
    try {
      more = await adoptTerms();
    } catch {
      // logged out or kshell is down; restoreTabs starts over
      more = root && tabs.length > 0;
    }
    if (more) watchBatch();
  }, WATCH_MS);
}

window.addEventListener('batchsent', watchBatch);

// restoreTabs puts a tab on every shell the server still holds: after a
// reload, or when the page is opened in another browser. With none, the
// connection manager opens.
async function restoreTabs() {
  const order = savedOrder();
  const dirs = savedDirs();
  const last = sessionStorage.getItem(ACTIVE_KEY);
  restoring = true;
  const place = (s) => (order.includes(s.id) ? order.indexOf(s.id) : order.length);
  try {
    const [ses, res] = await Promise.all([get('term/sessions'), get('hosts')]);
    localStorage.setItem(DIRS_KEY, JSON.stringify(Object.fromEntries(ses.sessions.filter((s) => dirs[s.id]).map((s) => [s.id, dirs[s.id]]))));
    for (const s of ses.sessions.sort((a, b) => place(a) - place(b))) {
      const x = res.hosts.find((v) => v.id === s.host_id);
      if (x && !tabs.some((t) => t.sessionId === s.id)) await openTab(x, s.id, false, dirs[s.id]);
    }
  } catch (err) {
    mount(panes.querySelector('.term-empty'), errorBox(err), h('button', { type: 'button', onclick: manager }, '打开连接管理器'));
    return;
  } finally {
    restoring = false;
  }
  if (tabs.length) activate(tabs.find((t) => t.sessionId === last) || tabs[0]);
  else if (!document.querySelector('dialog')) manager();
  watchBatch();
}

export function shellView(ctx) {
  if (root) {
    ctx.show(root);
    if (active) activate(active);
    return;
  }
  sideBox = h('aside', { class: 'side', 'aria-label': '系统监控' }, h('p', { class: 'muted side-empty' }, '连接服务器后，这里显示它的运行状态。'));
  tabBar = h('div', { class: 'term-tabs' });
  const fullBtn = h('button', { type: 'button', class: 'tab-menu tab-full', onclick: fullScreen });
  const showFull = () => {
    const text = isFull() ? '退出全屏' : '全屏';
    fullBtn.innerHTML = `<svg width="16" height="16" viewBox="0 0 16 16" aria-hidden="true"><path d="${isFull() ? 'M6 1v5H1M10 1v5h5M6 15v-5H1M10 15v-5h5' : 'M1 6V1h5M15 6V1h-5M1 10v5h5M15 10v5h-5'}" fill="none" stroke="currentColor" stroke-width="1.6"/></svg>`;
    fullBtn.title = text;
    fullBtn.setAttribute('aria-label', text);
  };
  onFull(showFull);
  showFull();
  panes = h('div', { class: 'panes' }, h('div', { class: 'term-empty' },
    h('button', { type: 'button', class: 'primary', onclick: manager }, '打开连接管理器')));
  root = h('div', { class: 'app' }, sideBox,
    splitter('vsplit', '调整监控栏宽度', true, (e) => { layout.side = clamp(e.clientX, 180, 520); }, (n) => { layout.side = clamp(layout.side + n * 10, 180, 520); }),
    h('div', { class: 'work' },
      h('div', { class: 'tabbar' },
        h('button', { type: 'button', class: 'tab-open', title: '连接管理器', 'aria-label': '连接管理器', onclick: manager }, '📂'),
        tabBar, fullBtn,
        h('button', { type: 'button', class: 'tab-menu', title: '群发消息、端口转发、密钥、代理、设置', 'aria-label': '菜单', 'aria-haspopup': 'menu', onclick: appMenu }, '☰')),
      panes),
    taskBar);
  root.querySelector('.work').addEventListener('pointerdown', (e) => {
    if (!drawer || active?.sideBtn.contains(e.target)) return;
    drawer = false;
    applyLayout();
  }, true);
  applyLayout();
  renderTabs();
  ctx.show(root);
  loadPrefs().catch(() => {});
  restoreTabs();
}

// closeAllTerminals drops every tab, as on logout. The shells stay on the
// server and come back with the next login.
export function closeAllTerminals() {
  clearTimeout(watching);
  for (const t of tabs) disposeTab(t);
  resetQuickCmds();
  tabs.length = 0;
  active = null;
  root = null;
}
