import { h, mount, errorBox } from './dom.js';
import { showMenu } from './menu.js';
import { openDialog, copyText } from './dialog.js';
import { byTouch } from './touch.js';

// What a terminal needs on a touch screen: swiping scrolls, two fingers
// change the font size, a long press offers copy and paste, and a row of
// keys has what on-screen keyboards lack.

const FONT_KEY = 'kshell.termFont';
const HOLD_MS = 500;
const SLOP = 8;
const COPY_LINES = 500;

export function termFont(def) {
  const n = Number(localStorage.getItem(FONT_KEY));
  return n >= 7 && n <= 30 ? n : def;
}

// cursor keys, by the letter that ends their sequence; the others by number
const KEYS = [['Esc', '\x1b'], ['Tab', '\t'], ['Ctrl', 'ctrl'], ['Alt', 'alt'], ['↑', 'A'], ['↓', 'B'], ['←', 'D'], ['→', 'C'],
  ['^C', '\x03'], ['Home', 'H'], ['End', 'F'], ['PgUp', '5'], ['PgDn', '6'], ['/', '/'], ['-', '-'], ['|', '|'], ['~', '~']];
const REPEAT = new Set(['↑', '↓', '←', '→', 'PgUp', 'PgDn']);

function control(c) {
  if (c === ' ') return '\0';
  if (c === '?') return '\x7f';
  const n = c.toUpperCase().charCodeAt(0);
  return n >= 64 && n < 96 ? String.fromCharCode(n & 31) : c;
}

// touchTerm sets term, shown in box, up. send(data) types into it and refit()
// runs when the font has changed. Typed text goes through the returned
// filter(), which applies Ctrl and Alt from the key row.
export function touchTerm(term, box, { send, refit }) {
  const mods = { ctrl: false, alt: false };
  const modBtns = {};
  const setMod = (name, on) => {
    mods[name] = on;
    modBtns[name].setAttribute('aria-pressed', String(on));
  };
  const type = (data) => {
    term.scrollToBottom();
    send(data);
  };

  function filter(data) {
    // longer data is an answer from the terminal or a paste
    if (data.length !== 1 || (!mods.ctrl && !mods.alt)) return data;
    const out = (mods.alt ? '\x1b' : '') + (mods.ctrl ? control(data) : data);
    setMod('ctrl', false);
    setMod('alt', false);
    return out;
  }

  function pressKey(code) {
    if (code === 'ctrl' || code === 'alt') {
      setMod(code, !mods[code]);
      return;
    }
    const mod = 1 + (mods.alt ? 2 : 0) + (mods.ctrl ? 4 : 0);
    if (/^[A-H]$/.test(code)) type(mod > 1 ? `\x1b[1;${mod}${code}` : `\x1b${term.modes.applicationCursorKeysMode ? 'O' : '['}${code}`);
    else if (/^[56]$/.test(code)) type(mod > 1 ? `\x1b[${code};${mod}~` : `\x1b[${code}~`);
    else {
      type(filter(code));
      return;
    }
    setMod('ctrl', false);
    setMod('alt', false);
  }

  function keyButton([text, code]) {
    let timer = 0;
    let repeated = false;
    const stop = () => clearInterval(timer);
    const btn = h('button', {
      type: 'button', tabindex: '-1',
      onpointerdown: () => {
        repeated = false;
        stop();
        if (!REPEAT.has(text)) return;
        timer = setTimeout(() => {
          repeated = true;
          timer = setInterval(() => pressKey(code), 70);
        }, 400);
      },
      onpointerup: stop, onpointercancel: stop, onpointerleave: stop,
      oncontextmenu: (e) => e.preventDefault(),
      onclick: () => { if (!repeated) pressKey(code); },
    }, text);
    if (code === 'ctrl' || code === 'alt') {
      modBtns[code] = btn;
      btn.setAttribute('aria-pressed', 'false');
    }
    return btn;
  }

  async function paste() {
    let text = '';
    try {
      text = await navigator.clipboard.readText();
    } catch { // plain http, or not allowed
      const d = openDialog({ title: '粘贴到终端', icon: '📋' });
      const area = h('textarea', { rows: '5', placeholder: '长按这里，选“粘贴”', autocapitalize: 'off', spellcheck: 'false' });
      mount(d.body, area, h('div', { class: 'toolbar end' },
        h('button', { type: 'button', onclick: d.close }, '取消'),
        h('button', { type: 'button', class: 'primary', onclick: () => { d.close(); if (area.value) term.paste(area.value); } }, '粘贴')));
      area.focus();
      return;
    }
    if (text) term.paste(text);
  }

  // copy shows the output as plain text, which the browser can select.
  function copy() {
    const buf = term.buffer.active;
    let text = '';
    for (let i = Math.max(0, buf.length - COPY_LINES); i < buf.length; i++) {
      const line = buf.getLine(i);
      if (text && !line.isWrapped) text += '\n';
      text += line.translateToString(true);
    }
    text = text.trimEnd();
    const d = openDialog({ title: '复制终端里的文字', icon: '📋', wide: true });
    const msg = h('div', { role: 'status' });
    const pre = h('pre', { class: 'term-copy' }, text);
    mount(d.body, pre, msg, h('div', { class: 'toolbar end' },
      h('button', { type: 'button', onclick: () => copyText(text).then(() => mount(msg, h('p', { class: 'hint' }, '已复制')), (err) => mount(msg, errorBox(err))) }, '复制全部'),
      h('button', { type: 'button', class: 'primary', onclick: d.close }, '关闭')));
    pre.scrollTop = pre.scrollHeight;
  }

  const keyboard = h('button', {
    type: 'button', class: 'term-kbd', tabindex: '-1', 'aria-label': '打开 / 收起键盘',
    onclick: () => (document.activeElement === term.textarea ? term.blur() : term.focus()),
  }, '⌨');
  // the keys must not take the focus, that would close the keyboard
  const bar = h('div', { class: 'term-keys', role: 'toolbar', 'aria-label': '终端按键', onmousedown: (e) => e.preventDefault() },
    h('div', { class: 'term-keys-row' }, KEYS.map(keyButton), h('button', { type: 'button', tabindex: '-1', onclick: paste }, '粘贴')),
    keyboard);
  box.after(bar);

  // ---- fingers on the terminal itself
  let at = null; // {x, y, time, moved, held, speed} of the finger
  let pinch = null; // {dist, size} of two
  let rest = 0;
  let gliding = 0;
  let holding = 0;

  // scroll by dy px; full-screen programs get it as wheel turns
  function scroll(dy, x, y) {
    const screen = term.element.querySelector('.xterm-screen');
    const line = screen.clientHeight / term.rows || 17;
    rest += dy;
    const n = Math.trunc(rest / line);
    if (!n) return;
    rest -= n * line;
    if (term.buffer.active.type !== 'alternate' && term.modes.mouseTrackingMode === 'none') {
      term.scrollLines(-n);
      return;
    }
    for (let i = 0; i < Math.min(Math.abs(n), 10); i++) {
      // past xterm's scrollbar layer, which can swallow a wheel turn here
      term.element.dispatchEvent(new WheelEvent('wheel', { deltaY: -Math.sign(n), deltaMode: 1, clientX: x, clientY: y, bubbles: true, cancelable: true }));
    }
  }

  function glide({ x, y, speed }) {
    let v = speed;
    let then = performance.now();
    const step = (now) => {
      const dt = now - then;
      then = now;
      scroll(v * dt, x, y);
      v *= 0.996 ** dt;
      gliding = Math.abs(v) > 0.03 ? requestAnimationFrame(step) : 0;
    };
    gliding = requestAnimationFrame(step);
  }

  const spread = ([a, b]) => Math.hypot(a.clientX - b.clientX, a.clientY - b.clientY);

  box.addEventListener('touchstart', (e) => {
    cancelAnimationFrame(gliding);
    clearTimeout(holding);
    if (e.touches.length === 2) {
      at = null;
      pinch = { dist: spread(e.touches), size: term.options.fontSize };
      return;
    }
    const p = e.touches[0];
    rest = 0;
    at = { x: p.clientX, y: p.clientY, time: e.timeStamp, moved: false, held: false, speed: 0 };
    holding = setTimeout(() => {
      if (!at || at.moved) return;
      at.held = true;
      const none = () => {};
      showMenu({ preventDefault: none, stopPropagation: none, target: box, clientX: at.x, clientY: at.y }, [['粘贴', paste], ['复制文字…', copy]]);
    }, HOLD_MS);
  }, { passive: true });
  box.addEventListener('touchmove', (e) => {
    if (e.cancelable) e.preventDefault();
    if (pinch && e.touches.length === 2) {
      const size = Math.max(7, Math.min(30, Math.round(pinch.size * spread(e.touches) / pinch.dist)));
      if (size === term.options.fontSize) return;
      term.options.fontSize = size;
      localStorage.setItem(FONT_KEY, String(size));
      refit();
      return;
    }
    if (!at || at.held) return;
    const p = e.touches[0];
    const dy = p.clientY - at.y;
    if (!at.moved && Math.hypot(p.clientX - at.x, dy) < SLOP) return;
    clearTimeout(holding);
    const dt = Math.max(1, e.timeStamp - at.time);
    at = { ...at, x: p.clientX, y: p.clientY, time: e.timeStamp, moved: true, speed: 0.7 * (dy / dt) + 0.3 * at.speed };
    scroll(dy, at.x, at.y);
  }, { passive: false });
  const lift = (e) => {
    clearTimeout(holding);
    if (at && (at.moved || at.held) && e.cancelable) e.preventDefault(); // no click after it
    if (pinch && e.cancelable) e.preventDefault();
    if (at && at.moved && e.type === 'touchend' && e.timeStamp - at.time < 60 && Math.abs(at.speed) > 0.2) glide(at);
    at = null;
    if (!e.touches.length) pinch = null;
  };
  box.addEventListener('touchend', lift, { passive: false });
  box.addEventListener('touchcancel', lift, { passive: false });
  box.addEventListener('contextmenu', (e) => {
    if (!byTouch()) return;
    e.preventDefault();
    e.stopPropagation();
  }, true);

  return { filter };
}
