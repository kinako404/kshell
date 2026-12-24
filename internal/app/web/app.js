import { mount } from './lib/dom.js';
import { route, start, render, go } from './lib/router.js';
import { currentSession, loadSession, onSession, loginHash } from './lib/api.js';
import { loginView } from './views/login.js';
import { shellView, closeAllTerminals } from './views/shell.js';
import { editorView } from './views/editor.js';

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

// A logout (or an expired session) goes to the login page; a login redraws.
let started = false;

onSession((s) => {
  if (!started) return;
  const hash = location.hash || '';
  if (hash.startsWith('#/login')) return;
  if (!s.logged_in) {
    for (const d of document.querySelectorAll('dialog')) d.close();
    closeAllTerminals();
    go(loginHash(hash || '#/'));
  } else render();
});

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
}

boot();
