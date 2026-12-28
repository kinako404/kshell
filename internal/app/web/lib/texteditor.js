import { h, mount, errorBox, loading } from './dom.js';
import { get, put } from './api.js';
import { openWindow } from './window.js';
import { showMenu } from './menu.js';
import { ask } from './dialog.js';
import { loadCM, createState, diffView, guessLanguage, keyLabel, languageExt } from './codemirror.js';

// Text editor for one file on a server, laid out like Notepad++: menus and a
// tool bar on top, a status bar below, CodeMirror between. It keeps the
// file's encoding and line ends, and guards against overwriting a file that
// changed on the server after it was loaded. The page at #/edit/… and the
// window opened from the file browser both show its el.

export const TEXT_LIMIT = 5 << 20;

const drafts = new Map();
const editors = new Set();

export function suspendEditors(expired) {
  drafts.clear();
  if (expired) for (const keep of editors) keep();
  return drafts.size;
}

const PREFS_KEY = 'kshell.editor';
const ENCODINGS = [['utf-8', 'UTF-8'], ['utf-8-bom', 'UTF-8 BOM'], ['gb18030', 'GBK / GB18030'], ['iso-8859-1', 'ISO-8859-1']];
const EOLS = { '\n': 'Unix (LF)', '\r\n': 'Windows (CRLF)' };

const prefs = (() => {
  let p = {};
  try {
    p = JSON.parse(localStorage.getItem(PREFS_KEY)) || {};
  } catch {
    p = {};
  }
  return { wrap: Boolean(p.wrap), space: Boolean(p.space), size: p.size >= 9 && p.size <= 32 ? p.size : 13 };
})();

function fmtSize(n) {
  if (n < 1024) return `${n} B`;
  if (n < 1 << 20) return `${(n / 1024).toFixed(1)} KB`;
  return `${(n / (1 << 20)).toFixed(1)} MB`;
}

// createTextEditor: onState() runs whenever the saved / unsaved state may
// have changed.
export function createTextEditor(hostId, path, { onState, signal } = {}) {
  const name = path.split('/').pop() || path;
  let cm = null;
  let view = null;
  let cmds = {};
  let compartments = null;
  let language = null;
  let mtime = 0;
  let info = '';
  // eol and encoding are what the file will be saved with; saved is how it
  // is on the server
  let eol = '\n';
  let encoding = 'utf-8';
  let saved = null;

  const dirty = () => Boolean(view && saved) && (!view.state.doc.eq(saved.doc) || eol !== saved.eol || encoding !== saved.encoding);
  const draftKey = `${hostId}:${path}`;
  const keep = () => {
    if (dirty()) drafts.set(draftKey, { doc: view.state.doc, mtime, eol, encoding });
  };
  editors.add(keep);
  const run = (cmd) => () => {
    if (!view) return;
    view.focus();
    cmds[cmd](view);
  };

  const msg = h('div');
  const host = h('div', { class: 'ed-host' });
  const langBtn = h('button', { type: 'button', class: 'ed-cell', title: '选择语言', onclick: (e) => langMenu(e) });
  const sizeCell = h('span', { class: 'ed-cell' });
  const posBtn = h('button', { type: 'button', class: 'ed-cell', title: '跳转到行', onclick: run('gotoLine') });
  const eolBtn = h('button', { type: 'button', class: 'ed-cell', title: '换行符', onclick: (e) => eolMenu(e) });
  const encBtn = h('button', { type: 'button', class: 'ed-cell', title: '编码', onclick: (e) => encMenu(e) });
  const savedCell = h('span', { class: 'ed-cell ed-saved' });

  function showState() {
    if (!view) return;
    const { doc, selection } = view.state;
    const head = selection.main.head;
    const line = doc.lineAt(head);
    const picked = selection.ranges.reduce((n, r) => n + r.to - r.from, 0);
    langBtn.textContent = language ? language.name : '普通文本';
    sizeCell.textContent = `长度 ${doc.length.toLocaleString()}　行数 ${doc.lines.toLocaleString()}`;
    posBtn.textContent = `行 ${line.number}　列 ${cm.countColumn(line.text, 4, head - line.from) + 1}　${selection.ranges.length > 1 ? `${selection.ranges.length} 处光标　` : ''}选中 ${picked}`;
    eolBtn.textContent = EOLS[eol];
    encBtn.textContent = (ENCODINGS.find(([id]) => id === encoding) || [encoding, encoding])[1];
    mount(savedCell, dirty() ? h('span', { class: 'cost-warn' }, '● 未保存') : info);
    saveBtn.disabled = !dirty();
    if (onState) onState();
  }

  function applyPrefs(change) {
    Object.assign(prefs, change);
    localStorage.setItem(PREFS_KEY, JSON.stringify(prefs));
    el.style.setProperty('--ed-size', `${prefs.size}px`);
    wrapBtn.setAttribute('aria-pressed', String(prefs.wrap));
    spaceBtn.setAttribute('aria-pressed', String(prefs.space));
    if (!view) return;
    view.dispatch({ effects: [
      compartments.wrap.reconfigure(prefs.wrap ? cm.EditorView.lineWrapping : []),
      compartments.space.reconfigure(prefs.space ? cm.highlightWhitespace() : []),
    ] });
    view.requestMeasure();
  }
  const zoom = (n) => applyPrefs({ size: n ? Math.max(9, Math.min(32, prefs.size + n)) : 13 });

  async function setLanguage(next) {
    language = next;
    showState();
    const support = next ? await next.load() : null;
    if (language !== next || !view) return;
    view.dispatch({ effects: compartments.lang.reconfigure(languageExt(cm, support)) });
  }

  // open shows text as the file's content, forgetting the undo history.
  async function open(text) {
    const old = view && view.state.selection.main.head;
    const guess = view ? language : guessLanguage(cm, name, text);
    compartments = { lang: new cm.Compartment(), wrap: new cm.Compartment(), space: new cm.Compartment() };
    // only a file that is CRLF throughout is treated as one; with mixed line
    // ends the \r stay in the text, shown as special characters
    eol = /\r\n/.test(text) && !/(^|[^\r])\n/.test(text) && !/\r(?!\n)/.test(text) ? '\r\n' : '\n';
    const made = createState(cm, { text, crlf: eol === '\r\n', compartments, prefs, onUpdate: (u) => { if (u.docChanged || u.selectionSet) showState(); } });
    cmds = made.cmds;
    if (view) view.setState(made.state);
    else view = new cm.EditorView({ state: made.state, parent: host });
    if (old) view.dispatch({ selection: { anchor: Math.min(old, view.state.doc.length) }, scrollIntoView: true });
    saved = { doc: view.state.doc, eol, encoding };
    await setLanguage(guess).catch(() => {});
  }

  // load reads the file, in encoding enc or else the one the server detects;
  // it resolves to the error when that fails.
  async function load(enc = '') {
    if (dirty() && !(await ask({ title: '重新载入', message: `${name} 有没保存的修改，重新载入会丢掉。`, confirmText: '重新载入', danger: true }))) return null;
    if (!view) mount(msg, loading());
    try {
      const [mod, r] = await Promise.all([loadCM(), get(`files/${hostId}/text?path=${encodeURIComponent(path)}${enc ? `&encoding=${enc}` : ''}`, signal)]);
      cm = mod;
      mtime = r.mtime;
      encoding = r.encoding;
      info = `${fmtSize(r.size)}　${r.mode}`;
      mount(msg);
      await open(r.content);
      const draft = drafts.get(draftKey);
      if (draft) {
        const restore = await ask({ title: '恢复未保存的修改', message: `${name} 在登录过期时有未保存的修改，恢复到编辑器中？`, confirmText: '恢复' });
        if (restore && editors.has(keep)) {
          ({ mtime, eol, encoding } = draft);
          view.dispatch({ changes: { from: 0, to: view.state.doc.length, insert: draft.doc } });
          showState();
        }
        drafts.delete(draftKey);
      }
      return null;
    } catch (err) {
      mount(msg, errorBox(err));
      return err;
    }
  }

  async function save(force = false) {
    if (!view) return;
    const now = { doc: view.state.doc, eol, encoding };
    saveBtn.disabled = true;
    try {
      const text = now.doc.toString();
      const r = await put(`files/${hostId}/text`, { path, content: eol === '\r\n' ? text.replaceAll('\n', '\r\n') : text, encoding, mtime, force });
      saved = now;
      mtime = r.mtime;
      info = `${fmtSize(r.size)}　${new Date().toLocaleTimeString()} 保存`;
      mount(msg);
    } catch (err) {
      if (err.code === 'CHANGED' && await ask({ title: '文件被改过', message: `${err.message}。要用你的版本覆盖吗？`, confirmText: '覆盖', danger: true })) {
        await save(true);
        return;
      }
      mount(msg, errorBox(err));
    } finally {
      showState();
    }
  }

  function setEol(next) {
    // stray \r from mixed line ends go with the conversion
    const changes = [];
    for (let i = 1; i <= view.state.doc.lines; i++) {
      const line = view.state.doc.line(i);
      if (line.text.endsWith('\r')) changes.push({ from: line.to - 1, to: line.to });
    }
    if (changes.length) view.dispatch({ changes });
    eol = next;
    showState();
  }

  function compare() {
    if (!view) return;
    let diff = null;
    openWindow(`修改对比 - ${name}（左：服务器上　右：现在）`, (win) => {
      const box = h('div', { class: 'ed-host ed-diff' });
      win.show(dirty() ? null : h('p', { class: 'muted ed-same' }, '没有未保存的修改。'), box);
      (language ? language.load() : Promise.resolve(null)).then((support) => {
        if (!win.signal.aborted) diff = diffView(cm, box, saved.doc, view.state.doc, support);
      });
    }, { id: 'diff', key: `diff-${hostId}-${path}`, icon: '🔍', width: 1100, height: 640, cls: 'flush', onClosed: () => { if (diff) diff.destroy(); } });
  }

  // ---- menus: [text, shortcut] labels, a tick for what is on
  const cmd = (text, id) => [[text, keyLabel(id)], run(id)];
  const tick = (on, text) => `${on ? '✓' : '　'} ${text}`;
  const menus = {
    文件: () => [
      [['保存', 'Ctrl+S'], () => save()],
      ['重新载入', () => load()],
      ['查看未保存的修改', compare],
      ['-'],
      ['在新标签页打开 ↗', () => window.open(`#/edit/${hostId}?path=${encodeURIComponent(path)}`, '_blank')],
    ],
    编辑: () => [
      cmd('撤销', 'undo'), cmd('重做', 'redo'), cmd('全选', 'selectAll'), ['-'],
      cmd('复制当前行', 'duplicate'), cmd('删除当前行', 'deleteLine'), cmd('上移当前行', 'moveUp'), cmd('下移当前行', 'moveDown'), cmd('合并行', 'join'), ['-'],
      cmd('添加 / 取消行注释', 'comment'), cmd('添加 / 取消块注释', 'blockComment'), ['-'],
      cmd('转成大写', 'upper'), cmd('转成小写', 'lower'),
    ],
    行处理: () => [
      cmd('升序排列', 'sortUp'), cmd('降序排列', 'sortDown'), cmd('删除重复行', 'unique'), cmd('删除空行', 'dropEmpty'), ['-'],
      cmd('去掉行尾空格', 'trim'), cmd('缩进的 Tab 转空格', 'tabsToSpaces'), cmd('缩进的空格转 Tab', 'spacesToTabs'),
    ],
    搜索: () => [
      cmd('查找…', 'find'), cmd('替换…', 'replace'), cmd('查找下一个', 'findNext'), cmd('查找上一个', 'findPrev'), cmd('选中下一个相同的词', 'addNext'), ['-'],
      cmd('跳转到行…', 'gotoLine'), cmd('跳到配对的括号', 'bracket'), ['-'],
      cmd('添加 / 取消书签', 'mark'), cmd('下一个书签', 'markNext'), cmd('上一个书签', 'markPrev'),
    ],
    视图: () => [
      [tick(prefs.wrap, '自动换行'), () => applyPrefs({ wrap: !prefs.wrap })], [tick(prefs.space, '显示空格和 Tab'), () => applyPrefs({ space: !prefs.space })], ['-'],
      cmd('全部折叠', 'foldAll'), cmd('全部展开', 'unfoldAll'), ['-'],
      [['放大', 'Ctrl+滚轮'], () => zoom(1)], [['缩小', 'Ctrl+滚轮'], () => zoom(-1)], ['恢复默认字号', () => zoom(0)],
    ],
  };
  // drop opens a menu under its button; the focus is back in the text before
  // the choice runs
  const drop = (e, items) => showMenu(e, items.map(([text, fn, cls]) => [text, fn && (() => {
    if (view) view.focus();
    fn();
  }), cls]), { by: e.currentTarget });

  function langMenu(e) {
    if (!view) return;
    const pick = (l) => [tick(l === language, l ? l.name : '普通文本'), () => setLanguage(l).catch((err) => mount(msg, errorBox(err)))];
    drop(e, [pick(null), ['-'], ...[...cm.languages].sort((a, b) => a.name.localeCompare(b.name)).map(pick)]);
  }
  const eolMenu = (e) => { if (view) drop(e, Object.entries(EOLS).map(([k, text]) => [tick(k === eol, `转成 ${text}`), () => setEol(k)])); };
  const encMenu = (e) => {
    if (!view) return;
    drop(e, [
      ...ENCODINGS.map(([id, text]) => [tick(id === encoding, `保存为 ${text}`), () => { encoding = id; showState(); }]), ['-'],
      ...ENCODINGS.map(([id, text]) => [`　 用 ${text} 重新打开`, () => load(id)]),
    ]);
  };

  const tool = (text, title, onclick) => h('button', { type: 'button', class: 'ed-tool', title, 'aria-label': title, onclick }, text);
  const saveBtn = tool('💾', '保存（Ctrl+S）', () => save());
  const wrapBtn = tool('↩', '自动换行', () => applyPrefs({ wrap: !prefs.wrap }));
  const spaceBtn = tool('¶', '显示空格和 Tab', () => applyPrefs({ space: !prefs.space }));
  saveBtn.disabled = true;

  const el = h('div', { class: 'ed' },
    h('div', { class: 'ed-bar' },
      h('div', { class: 'ed-menus' }, Object.entries(menus).map(([text, items]) => h('button', { type: 'button', class: 'ed-menu', 'aria-haspopup': 'menu', onclick: (e) => drop(e, items()) }, text))),
      h('span', { class: 'ed-sep' }),
      saveBtn, tool('🔄', '重新载入', () => load()), h('span', { class: 'ed-sep' }),
      tool('↶', '撤销（Ctrl+Z）', run('undo')), tool('↷', '重做（Ctrl+Y）', run('redo')), h('span', { class: 'ed-sep' }),
      tool('🔍', '查找（Ctrl+F）', run('find')), tool('🔖', '添加 / 取消书签（Ctrl+F2）', run('mark')), h('span', { class: 'ed-sep' }),
      wrapBtn, spaceBtn, h('span', { class: 'ed-sep' }),
      tool('⇄', '查看未保存的修改', compare)),
    msg, host,
    h('div', { class: 'ed-status' }, langBtn, sizeCell, posBtn, eolBtn, encBtn, savedCell));
  applyPrefs({});

  // onKey is Ctrl+S; the owner listens for it, on more than el, so that it
  // works wherever the focus is
  const onKey = (e) => {
    if ((e.ctrlKey || e.metaKey) && !e.shiftKey && !e.altKey && e.key.toLowerCase() === 's') {
      e.preventDefault();
      save();
    }
  };
  host.addEventListener('wheel', (e) => {
    if (!e.ctrlKey) return;
    e.preventDefault();
    zoom(e.deltaY < 0 ? 1 : -1);
  }, { passive: false });

  return {
    el, path, name, load, save, dirty, onKey,
    focus: () => { if (view) view.focus(); },
    destroy: () => { editors.delete(keep); if (view) view.destroy(); },
  };
}

// openEditorWindow shows editor ed in a window of its own. Closing it drops
// ed, asking first when there are unsaved changes.
export function openEditorWindow(ed, { title, onClosed }) {
  const win = openWindow(title, (w) => w.show(ed.el), {
    id: 'editor', key: null, icon: '📝', width: 1000, height: 700, cls: 'flush', esc: false,
    onClosed: () => {
      ed.destroy();
      onClosed();
    },
    beforeClose: () => !ed.dirty() || ask({ title: '还没保存', message: `${ed.name} 有没保存的修改，关闭会丢掉。`, confirmText: '不保存，关闭', danger: true }),
  });
  win.el.addEventListener('keydown', ed.onKey);
  return win;
}
