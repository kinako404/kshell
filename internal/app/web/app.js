import './lib/touch.js';
import { h, mount } from './lib/dom.js';
import { route, start, render, go } from './lib/router.js';
import { currentSession, loadSession, onSession, loginHash, post } from './lib/api.js';
import { closeMenu } from './lib/menu.js';
import { loginView } from './views/login.js';
import { shellView, closeAllTerminals } from './views/shell.js';
import { editorView } from './views/editor.js';
import { suspendEditors } from './lib/texteditor.js';

// Everything happens in one window (views/shell.js); the other routes are
// the login page and a file opened for editing in its own browser tab.

const guarded = (view) => (ctx) => {
  if (currentSession().logged_in) return view(ctx);
  go(loginHash(location.hash || '#/'));
  return undefined;
};

route('/', guarded(shellView));
route('/edit/:id', guarded(editorView));
route('/login', loginView);

let started = false;
let noticeId = 0;
let lastActivity = 0;
const notice = h('aside', { class: 'login-notice', role: 'status' });
const expiry = h('aside', { class: 'login-notice security-warn', role: 'status' }, '登录即将到期，请先保存编辑内容。');

onSession((s) => {
  noticeId = s.notice?.id || 0;
  lastActivity = 0;
  if (!started) return;
  const hash = location.hash || '';
  if (!s.logged_in) {
    notice.remove();
    expiry.remove();
    s.drafts = suspendEditors(s.expired);
    closeMenu();
    for (const d of document.querySelectorAll('dialog')) d.close();
    closeAllTerminals();
    go(loginHash(hash || '#/'));
  } else if (!hash.startsWith('#/login')) render();
});

async function checkSession() {
  if (!currentSession().logged_in) return;
  const s = await loadSession().catch(() => null);
  if (s?.logged_in && s.expires_in <= 45) document.body.append(expiry);
  else expiry.remove();
  const e = s?.notice;
  if (!s?.logged_in || !e || e.id <= noticeId) return;
  noticeId = e.id;
  mount(notice, h('button', { type: 'button', onclick: () => notice.remove() }, '关闭'),
    h('strong', null, { login: '有新的登录', limited: '多次验证失败，已限流', recovery: '使用了恢复码' }[e.kind]),
    h('p', null, `${e.ip} · ${e.device}`), h('p', { class: 'hint' }, '在「设置 → 登录设备」中查看或退出设备。'));
  document.body.append(notice);
}

function activity(e) {
  if (!e.isTrusted || !currentSession().logged_in || Date.now() - lastActivity < 15000) return;
  lastActivity = Date.now();
  post('security/activity').catch(() => {});
}

async function boot() {
  try {
    await loadSession();
  } catch {
    // the login page shows the problem
  }
  started = true;
  const main = document.getElementById('main');
  mount(main);
  start(main, () => go('#/'), () => { document.title = 'kshell'; });
  for (const type of ['keydown', 'pointerdown', 'wheel', 'input']) {
    document.addEventListener(type, activity, { capture: true, passive: true });
  }
  setInterval(checkSession, 15000);
  document.addEventListener('visibilitychange', () => { if (!document.hidden) checkSession(); });
}

boot();
