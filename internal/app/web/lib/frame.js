import { h } from './dom.js';

// The frame windows and dialogs share: a Windows-like title bar and moving
// by it.

const GLYPHS = {
  minimize: 'M0 5.5h10',
  maximize: 'M.5.5h9v9h-9z',
  restore: 'M2.5 2.5v-2h7v7h-2M.5 2.5h7v7h-7z',
  close: 'M.5.5l9 9M9.5.5l-9 9',
};

export function setGlyph(btn, kind, label) {
  btn.innerHTML = `<svg width="10" height="10" viewBox="0 0 10 10" aria-hidden="true"><path d="${GLYPHS[kind]}" fill="none" stroke="currentColor"/></svg>`;
  btn.setAttribute('aria-label', label);
  btn.title = label;
}

export function captionButton(kind, label, onclick) {
  const btn = h('button', { type: 'button', class: `cap cap-${kind}`, onclick });
  setGlyph(btn, kind, label);
  return btn;
}

// titleBar's icon is a button: with it focused the arrow keys move the
// window, for those who cannot drag.
export function titleBar(title, icon, buttons) {
  const text = h('h2', { class: 'win-title' }, title);
  const grip = h('button', { type: 'button', class: 'win-icon', 'aria-label': '移动窗口：按方向键' }, icon);
  return {
    el: h('div', { class: 'win-head' }, grip, text, buttons),
    grip,
    setTitle: (s) => { text.textContent = s; },
  };
}

// desk is the area windows live in: the page above the taskbar.
export const desk = { bottom: () => window.innerHeight };

// place moves dialog, keeping its title bar within reach.
export function place(dialog, left, top) {
  const w = dialog.offsetWidth;
  const x = Math.max(90 - w, Math.min(window.innerWidth - 90, left));
  const y = Math.max(0, Math.min(desk.bottom() - 32, top));
  dialog.style.margin = '0';
  dialog.style.inset = `${y}px auto auto ${x}px`;
}

// movable lets bar (from titleBar) move dialog. before() runs when a drag
// really starts, after() when the dialog has been moved.
export function movable(dialog, bar, { before, after } = {}) {
  const head = bar.el;
  let grab = null;
  head.addEventListener('pointerdown', (e) => {
    if (e.button !== 0 || e.target.closest('button:not(.win-icon)')) return;
    const r = dialog.getBoundingClientRect();
    grab = { x: e.clientX, y: e.clientY, dx: e.clientX - r.left, dy: e.clientY - r.top, w: r.width, moved: false };
    head.setPointerCapture(e.pointerId);
  });
  head.addEventListener('pointermove', (e) => {
    if (!grab) return;
    if (!grab.moved) {
      if (Math.hypot(e.clientX - grab.x, e.clientY - grab.y) < 4) return;
      grab.moved = true;
      if (before) before();
      // a maximized window shrinks as it is dragged off: keep the pointer at
      // the same relative spot of the title bar
      grab.dx *= dialog.offsetWidth / grab.w;
    }
    place(dialog, e.clientX - grab.dx, e.clientY - grab.dy);
  });
  head.addEventListener('lostpointercapture', () => {
    const moved = grab && grab.moved;
    grab = null;
    if (moved && after) after();
  });
  bar.grip.addEventListener('keydown', (e) => {
    const d = { ArrowLeft: [-1, 0], ArrowRight: [1, 0], ArrowUp: [0, -1], ArrowDown: [0, 1] }[e.key];
    if (!d) return;
    e.preventDefault();
    if (before) before();
    const r = dialog.getBoundingClientRect();
    place(dialog, r.left + d[0] * 20, r.top + d[1] * 20);
    if (after) after();
  });
}
