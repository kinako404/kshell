import { h, mount, errorBox } from './dom.js';
import { titleBar, captionButton, movable } from './frame.js';

// openDialog shows a modal with body built by the caller. While busy, Esc
// and the close helpers do nothing, so a running request is not orphaned.
export function openDialog({ title, icon = '📄', wide }) {
  let busy = false;
  const close = () => { if (!busy) dialog.close(); };
  const body = h('div', { class: 'dlg-body' });
  const bar = titleBar(title, icon, captionButton('close', '关闭', close));
  const dialog = h('dialog', { class: wide ? 'dialog wide' : 'dialog', 'aria-label': title, tabindex: '-1' }, bar.el, body);
  dialog.addEventListener('cancel', (e) => { if (busy) e.preventDefault(); });
  dialog.addEventListener('close', () => dialog.remove());
  movable(dialog, bar);
  document.body.appendChild(dialog);
  dialog.showModal();
  dialog.focus();
  return { dialog, body, close, setBusy: (b) => { busy = b; } };
}

// confirmDialog asks before run(). requireText, when set, must be typed
// exactly to enable the button. run's error is shown in the dialog.
export function confirmDialog({ title, message, confirmText, danger, requireText, run }) {
  const d = openDialog({ title, icon: danger ? '⚠️' : '❔' });
  const msg = h('div');
  const typed = requireText ? h('input', { class: 'mono', autocomplete: 'off', spellcheck: 'false' }) : null;
  const ok = h('button', { type: 'submit', class: danger ? 'danger-solid' : 'primary', disabled: Boolean(requireText) }, confirmText);
  const cancel = h('button', { type: 'button', onclick: d.close }, '取消');
  if (typed) typed.addEventListener('input', () => { ok.disabled = typed.value.trim() !== requireText; });
  mount(d.body, h('form', {
    onsubmit: async (e) => {
      e.preventDefault();
      d.setBusy(true);
      ok.disabled = true;
      cancel.disabled = true;
      mount(msg, h('p', { class: 'muted' }, '处理中…'));
      try {
        await run(typed ? typed.value.trim() : '');
        d.setBusy(false);
        d.close();
      } catch (err) {
        d.setBusy(false);
        cancel.disabled = false;
        ok.disabled = Boolean(typed) && typed.value.trim() !== requireText;
        mount(msg, errorBox(err));
      }
    },
  },
  h('div', { class: 'confirm-text' }, message),
  typed ? h('label', { class: 'field' }, h('span', { class: 'field-label' }, `输入 ${requireText} 确认`), typed) : null,
  msg,
  h('div', { class: 'toolbar end' }, cancel, ok)));
  (typed || ok).focus();
  return d;
}

// ask puts a yes / no question and resolves to the answer; closing the
// dialog is a no. With onNever there is a 以后不再提示 box, and onNever runs
// when it is ticked on a yes.
export function ask({ title, message, confirmText = '确定', danger, onNever }) {
  return new Promise((resolve) => {
    const d = openDialog({ title, icon: '⚠️' });
    const never = onNever ? h('input', { type: 'checkbox' }) : null;
    const ok = h('button', { type: 'submit', class: danger ? 'danger-solid' : 'primary' }, confirmText);
    let answer = false;
    d.dialog.addEventListener('close', () => resolve(answer));
    mount(d.body, h('form', {
      onsubmit: (e) => {
        e.preventDefault();
        answer = true;
        if (never && never.checked) onNever();
        d.close();
      },
    },
    h('div', { class: 'confirm-text' }, h('p', null, message)),
    never ? h('label', { class: 'set-row' }, never, '以后不再提示') : null,
    h('div', { class: 'toolbar end' }, h('button', { type: 'button', onclick: d.close }, '取消'), ok)));
    ok.focus();
  });
}

// promptDialog asks for one line of text and passes it to run(), whose error
// is shown in the dialog.
export function promptDialog({ title, label, value = '', confirmText, run }) {
  const d = openDialog({ title, icon: '✏️' });
  const input = h('input', { value, required: true, autocomplete: 'off', spellcheck: 'false' });
  const msg = h('div');
  const ok = h('button', { type: 'submit', class: 'primary' }, confirmText);
  mount(d.body, h('form', {
    onsubmit: async (e) => {
      e.preventDefault();
      const text = input.value.trim();
      if (!text) return;
      d.setBusy(true);
      ok.disabled = true;
      try {
        await run(text);
        d.setBusy(false);
        d.close();
      } catch (err) {
        d.setBusy(false);
        ok.disabled = false;
        mount(msg, errorBox(err));
      }
    },
  },
  h('label', { class: 'field' }, h('span', { class: 'field-label' }, label), input),
  msg,
  h('div', { class: 'toolbar end' }, h('button', { type: 'button', onclick: d.close }, '取消'), ok)));
  input.focus();
  const dot = value.lastIndexOf('.');
  input.setSelectionRange(0, dot > 0 ? dot : value.length);
}

// copyText copies text; over plain HTTP the async clipboard API is missing,
// so it falls back to a hidden textarea.
export async function copyText(text) {
  if (navigator.clipboard && window.isSecureContext) {
    await navigator.clipboard.writeText(text);
    return;
  }
  const ta = h('textarea', { style: 'position:fixed;left:-9999px;top:0' });
  ta.value = text;
  // outside an open modal dialog nothing can be selected
  ([...document.querySelectorAll('dialog:modal')].at(-1) || document.body).appendChild(ta);
  ta.select();
  const ok = document.execCommand('copy');
  ta.remove();
  if (!ok) throw new Error('浏览器不让复制，请手动选中复制');
}
