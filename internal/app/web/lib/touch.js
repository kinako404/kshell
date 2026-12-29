// Touch screens: whether this browser uses the touch layout (class touch on
// <html>, see the end of style.css), long presses as right clicks, room for
// the on-screen keyboard, and full screen.

const KEY = 'kshell.touch';
const HOLD_MS = 450;
const SLOP = 10; // px a finger may wander and still be holding or tapping
const root = document.documentElement;
const coarse = window.matchMedia('(pointer: coarse)');

export const touchChoice = () => localStorage.getItem(KEY) || 'auto';
export const touchMode = () => root.classList.contains('touch');

function apply() {
  const choice = touchChoice();
  root.classList.toggle('touch', choice === 'on' || (choice !== 'off' && coarse.matches));
}

// setTouch: 'auto', 'on' or 'off', for this browser only.
export function setTouch(choice) {
  localStorage.setItem(KEY, choice);
  apply();
}
coarse.addEventListener('change', apply);
apply();

// byTouch is whether the latest press was a finger, on any device.
let last = '';
export const byTouch = () => last === 'touch';

// ---- long press. Safari on iOS never sends contextmenu, so it is sent here;
// where the browser sends one too, only the first counts. The click that may
// follow when the finger lifts is dropped, or it would close the menu.

let press = null;
let swallow = false;

function release() {
  if (press) clearTimeout(press.timer);
  press = null;
}

function hold() {
  const { target, x, y } = press;
  press = null;
  if (!target.isConnected) return;
  const ev = new MouseEvent('contextmenu', { bubbles: true, cancelable: true, clientX: x, clientY: y });
  if (!target.dispatchEvent(ev)) swallow = true;
}

window.addEventListener('pointerdown', (e) => {
  release();
  last = e.pointerType;
  swallow = false;
  if (!byTouch() || !e.isPrimary || e.target.closest('input, textarea, select, .xterm, .cm-editor')) return;
  press = { target: e.target, x: e.clientX, y: e.clientY, timer: setTimeout(hold, HOLD_MS) };
}, true);
window.addEventListener('pointermove', (e) => {
  if (press && Math.hypot(e.clientX - press.x, e.clientY - press.y) > SLOP) release();
}, true);
for (const type of ['pointerup', 'pointercancel']) window.addEventListener(type, release, true);
window.addEventListener('contextmenu', (e) => {
  if (!e.isTrusted || !byTouch()) return;
  release();
  if (swallow) {
    e.preventDefault();
    e.stopImmediatePropagation();
  } else setTimeout(() => { swallow = e.defaultPrevented; });
}, true);
window.addEventListener('click', (e) => {
  if (!swallow || !e.isTrusted) return;
  swallow = false;
  e.preventDefault();
  e.stopImmediatePropagation();
}, true);
// a long press would also start a native drag
window.addEventListener('dragstart', (e) => {
  if (!byTouch()) return;
  e.preventDefault();
  e.stopImmediatePropagation();
}, true);

// ---- the on-screen keyboard: class kbd while it is up. Safari lays it over
// the page, so there the page is told the height that is left.

const vv = window.visualViewport;
let full = vv ? vv.height : 0;

function keyboard() {
  if (vv.scale > 1.01) return;
  const el = document.activeElement;
  const typing = Boolean(el) && (el.isContentEditable || el.matches('input, textarea'));
  if (!typing) full = vv.height;
  const covered = window.innerHeight - vv.height > 80;
  root.classList.toggle('kbd', typing && (covered || full - vv.height > 120));
  if (covered) {
    root.style.setProperty('--vvh', `${vv.height}px`);
    window.scrollTo(0, 0);
  } else root.style.removeProperty('--vvh');
}
if (vv) vv.addEventListener('resize', keyboard);

// ---- full screen

const standalone = () => window.matchMedia('(display-mode: standalone)').matches || navigator.standalone === true;
export const isFull = () => Boolean(document.fullscreenElement || document.webkitFullscreenElement);
// canFull: 'yes', 'home' where only a page on the home screen gets it
// (iPhone), or '' when there is nothing to gain.
export function canFull() {
  if (document.fullscreenEnabled || document.webkitFullscreenEnabled) return 'yes';
  return byTouch() && !standalone() ? 'home' : '';
}

export async function toggleFull() {
  if (isFull()) {
    await (document.exitFullscreen || document.webkitExitFullscreen).call(document);
    return;
  }
  await (root.requestFullscreen || root.webkitRequestFullscreen).call(root);
  // Esc is for the terminal; holding it leaves full screen
  if (navigator.keyboard && navigator.keyboard.lock) navigator.keyboard.lock(['Escape']).catch(() => {});
}

export function onFull(fn) {
  document.addEventListener('fullscreenchange', fn);
  document.addEventListener('webkitfullscreenchange', fn);
}
