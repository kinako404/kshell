import { h } from './dom.js';

// Context menu at the pointer. It is a popover inside whatever dialog was
// clicked: a menu left in the page would sit under the dialog, inert.

let menuEl = null;

export function closeMenu() {
  if (menuEl) menuEl.remove();
  menuEl = null;
}

document.addEventListener('click', closeMenu);
document.addEventListener('contextmenu', (e) => { if (menuEl && !menuEl.contains(e.target)) closeMenu(); }, true);
window.addEventListener('blur', closeMenu);
// Esc closes the menu only, not the dialog under it.
document.addEventListener('keydown', (e) => {
  if (!menuEl) return;
  if (e.key === 'Escape') {
    e.preventDefault();
    e.stopPropagation();
    closeMenu();
  } else if (e.key === 'ArrowDown' || e.key === 'ArrowUp') {
    e.preventDefault();
    const items = [...menuEl.querySelectorAll('button')];
    const at = items.indexOf(document.activeElement) + (e.key === 'ArrowDown' ? 1 : -1);
    items[(at + items.length) % items.length].focus();
  }
}, true);

// showMenu opens items ([text, fn, class], ['-'] for a line) at event ev, or
// against the button by. text may be [text, shortcut].
export function showMenu(ev, items, { by } = {}) {
  ev.preventDefault();
  ev.stopPropagation();
  closeMenu();
  menuEl = h('div', { class: 'ctx-menu', role: 'menu', popover: 'manual' },
    items.filter(Boolean).map(([text, fn, cls]) => (text === '-'
      ? h('div', { class: 'ctx-sep', role: 'separator' })
      : h('button', { type: 'button', role: 'menuitem', class: 'ctx-item' + (cls ? ' ' + cls : ''), onclick: () => { closeMenu(); fn(); } },
      Array.isArray(text) ? [h('span', null, text[0]), h('span', { class: 'ctx-key' }, text[1])] : text))));
  (ev.target.closest('dialog') || document.body).appendChild(menuEl);
  if (menuEl.showPopover) menuEl.showPopover();
  const r = menuEl.getBoundingClientRect();
  const b = by && by.getBoundingClientRect();
  const x = b ? b.left : ev.clientX;
  // a menu that does not fit under its button goes above it
  const y = !b ? ev.clientY : b.bottom + r.height < window.innerHeight ? b.bottom : b.top - r.height;
  menuEl.style.left = `${Math.max(4, Math.min(x, window.innerWidth - r.width - 4))}px`;
  menuEl.style.top = `${Math.max(4, Math.min(y, window.innerHeight - r.height - 4))}px`;
  menuEl.querySelector('button').focus({ preventScroll: true });
}
