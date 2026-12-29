import { byTouch, touchMode } from '../lib/touch.js';
import { h, mount, errorBox, loading, field } from '../lib/dom.js';
import { get, post, put, del, isAbort } from '../lib/api.js';
import { openDialog, confirmDialog, promptDialog, copyText } from '../lib/dialog.js';
import { openWindow } from '../lib/window.js';
import { showMenu } from '../lib/menu.js';
import { hostFilter, openHostDialog } from '../lib/hostform.js';
import { tagChip, tagInput, parseTags, showTags } from '../lib/tags.js';
import { mcpCodeDialog } from '../lib/mcpcode.js';

// The connection manager: folders inside folders with the servers in them.
// Double-click or Enter connects, right-click (or ⋯) has the rest, dragging
// moves a server or folder into the folder it is let go over: on its own row
// or on anything inside it. The empty space below is the outermost level.

const CLOSE_KEY = 'kshell.closeAfterConnect';
const FOLD_KEY = 'kshell.foldedFolders';
const byName = (a, b) => a.name.localeCompare(b.name, 'zh', { numeric: true }) || a.id - b.id;

function loadFolded() {
  try {
    return new Set(JSON.parse(localStorage.getItem(FOLD_KEY)) || []);
  } catch {
    return new Set();
  }
}

export function openManager({ onConnect }) {
  return openWindow('连接管理器', (win) => managerView(win, onConnect), { id: 'manager', icon: '📂', width: 960, height: 680, cls: 'flush manager' });
}

async function managerView(win, onConnect) {
  win.show(loading());
  let hosts = [];
  let folders = [];
  let selected = '';
  let dragging = '';
  const folded = loadFolded();
  const saveFolded = () => localStorage.setItem(FOLD_KEY, JSON.stringify([...folded]));

  const msg = h('div');
  const tree = h('div', { class: 'mg-tree', role: 'tree', tabindex: '0', 'aria-label': '服务器' });
  const search = h('input', { type: 'search', class: 'mg-search', placeholder: '搜索，或 #标签', 'aria-label': '搜索服务器', oninput: () => { render(); selectFirstHost(); } });
  const closeAfter = h('input', {
    type: 'checkbox', checked: localStorage.getItem(CLOSE_KEY) !== '0',
    onchange: () => localStorage.setItem(CLOSE_KEY, closeAfter.checked ? '1' : '0'),
  });

  const foldAll = h('button', { type: 'button', class: 'small', 'aria-label': '全部收起', onclick: () => { for (const f of folders) folded.add(f.id); saveFolded(); render(); } }, '⊟');
  const unfoldAll = h('button', { type: 'button', class: 'small', 'aria-label': '全部展开', onclick: () => { folded.clear(); saveFolded(); render(); } }, '⊞');

  const fail = (err) => { if (!isAbort(err)) mount(msg, errorBox(err)); };
  const hostOf = (key) => (key[0] === 'h' ? hosts.find((x) => x.id === Number(key.slice(1))) : null);
  const folderOf = (key) => (key[0] === 'f' ? folders.find((x) => x.id === Number(key.slice(1))) : null);
  const rowOf = (key) => tree.querySelector(`[data-key="${key}"]`);

  // here is the folder new things go into: the selected one, or the one
  // holding the selected server.
  const here = () => {
    const x = hostOf(selected);
    const f = folderOf(selected);
    return x ? x.folder_id : f ? f.id : 0;
  };

  async function reload() {
    try {
      ({ hosts, folders } = await get('hosts', win.signal));
      mount(msg);
      render();
    } catch (err) {
      fail(err);
    }
  }

  function connect(x) {
    onConnect(x);
    if (closeAfter.checked) win.close();
    else setTimeout(() => { if (!win.signal.aborted) reload(); }, 2000);
  }

  const editHost = (old, copy) => openHostDialog({
    old, copy, hosts, folders, folderId: here(),
    onSaved: async (x) => {
      selected = `h${x.id}`;
      await reload();
      reveal();
    },
  }).catch(fail);

  function newFolder(parentId) {
    promptDialog({
      title: '新建文件夹', label: '名称', value: '', confirmText: '新建',
      run: async (name) => {
        const r = await post('folders', { parent_id: parentId, name });
        folded.delete(parentId);
        saveFolded();
        selected = `f${r.folder.id}`;
        await reload();
        reveal();
      },
    });
  }

  function renameFolder(f) {
    promptDialog({
      title: '重命名文件夹', label: '名称', value: f.name, confirmText: '确定',
      run: async (name) => {
        await put(`folders/${f.id}`, { parent_id: f.parent_id, name });
        await reload();
      },
    });
  }

  function removeFolder(f) {
    confirmDialog({
      title: '删除文件夹',
      message: h('p', null, `删除“${f.name}”？里面的服务器和子文件夹会移到上一层。`),
      confirmText: '删除', danger: true,
      run: async () => {
        await del(`folders/${f.id}`);
        await reload();
      },
    });
  }

  function removeHost(x) {
    confirmDialog({
      title: '删除服务器',
      message: [h('p', null, `从列表里删除“${x.name}”？`),
        h('p', { class: 'muted' }, '保存的密码和它的端口转发会一起删掉，开着的终端会断开。服务器本身不受影响。')],
      confirmText: '删除', danger: true,
      run: async () => {
        await del(`hosts/${x.id}`);
        await reload();
      },
    });
  }

  function editTags(x) {
    const d = openDialog({ title: `标签 - ${x.name}`, icon: '🏷️' });
    const tags = tagInput(x.tags, hosts);
    const err = h('div');
    const ok = h('button', { type: 'submit', class: 'primary' }, '保存');
    mount(d.body, h('form', {
      onsubmit: async (e) => {
        e.preventDefault();
        ok.disabled = true;
        try {
          const r = await put(`hosts/${x.id}/tags`, { tags: tags.value() });
          d.close();
          window.dispatchEvent(new CustomEvent('hostsaved', { detail: { ...x, ...r } }));
        } catch (e2) {
          ok.disabled = false;
          mount(err, errorBox(e2));
        }
      },
    },
    field('标签', tags.input), tags.picks, err,
    h('div', { class: 'toolbar end' }, h('button', { type: 'button', onclick: d.close }, '取消'), ok)));
    tags.input.focus();
    tags.input.setSelectionRange(tags.input.value.length, tags.input.value.length);
  }

  // filterTag adds a tag to the search, or takes it out again.
  function filterTag(tag) {
    const words = search.value.trim().split(/\s+/).filter(Boolean);
    const rest = words.filter((w) => w.toLowerCase() !== `#${tag}`.toLowerCase());
    search.value = (rest.length < words.length ? rest : [...words, `#${tag}`]).join(' ');
    render();
  }

  function forgetKey(x) {
    confirmDialog({
      title: '忘记指纹',
      message: [h('p', null, `忘掉“${x.name}”的主机指纹，下次连接时重新记住新的。`),
        h('p', { class: 'mono' }, x.fingerprint),
        h('p', { class: 'warn-text' }, '只在确定服务器重装过系统或换过密钥时这么做。')],
      confirmText: '忘记',
      run: async () => {
        await del(`hosts/${x.id}/hostkey`);
        await reload();
      },
    });
  }

  function menu(ev, key) {
    select(key);
    const x = hostOf(key);
    const f = folderOf(key);
    showMenu(ev, x ? [
      ['连接', () => connect(x)],
      ['编辑', () => editHost(x)],
      ['标签…', () => editTags(x)],
      ['复制一份', () => editHost(x, true)],
      folders.length ? ['移动到…', () => moveDialog(key, x.name)] : null,
      ['复制地址', () => copyText(x.host).catch(fail)],
      ['复制 MCP 口令…', () => mcpCodeDialog({ host_id: x.id }, x.name).catch(fail)],
      x.fingerprint ? ['忘记指纹…', () => forgetKey(x)] : null,
      ['-'],
      ['删除', () => removeHost(x), 'danger'],
    ] : [
      ['添加服务器', () => editHost(null)],
      ['新建文件夹', () => newFolder(f ? f.id : 0)],
      ['复制 MCP 口令…', () => mcpCodeDialog(f ? { folder_id: f.id } : {}, f ? f.name : '全部服务器').catch(fail)],
      f ? ['-'] : null,
      f ? ['重命名', () => renameFolder(f)] : null,
      f && folders.length > 1 ? ['移动到…', () => moveDialog(key, f.name)] : null,
      f ? ['删除', () => removeFolder(f), 'danger'] : null,
    ]);
  }

  async function moveTo(key, folderId) {
    const x = hostOf(key);
    const f = folderOf(key);
    try {
      if (x && x.folder_id !== folderId) await put(`hosts/${x.id}/folder`, { folder_id: folderId });
      else if (f && f.id !== folderId && f.parent_id !== folderId) await put(`folders/${f.id}`, { parent_id: folderId, name: f.name });
      else return;
      await reload();
    } catch (err) {
      fail(err);
    }
  }

  // moveDialog is dragging without a mouse.
  function moveDialog(key, name) {
    const self = folderOf(key);
    const options = [h('option', { value: '0' }, '最外层')];
    const walk = (parentId, depth) => {
      for (const f of folders.filter((y) => knownFolder(y.parent_id) === parentId).sort(byName)) {
        if (f === self) continue;
        options.push(h('option', { value: String(f.id) }, '\u3000'.repeat(depth) + f.name));
        walk(f.id, depth + 1);
      }
    };
    walk(0, 1);
    const to = h('select', null, options);
    to.value = String(knownFolder(self ? self.parent_id : hostOf(key).folder_id));
    const d = openDialog({ title: `移动 - ${name}`, icon: '📁' });
    mount(d.body, h('form', {
      onsubmit: (e) => {
        e.preventDefault();
        d.close();
        moveTo(key, Number(to.value));
      },
    },
    field('移到', to),
    h('div', { class: 'toolbar end' }, h('button', { type: 'button', onclick: d.close }, '取消'), h('button', { type: 'submit', class: 'primary' }, '移动'))));
  }

  const knownFolder = (id) => (folders.some((f) => f.id === id) ? id : 0);

  // dropFolder is the folder a drop at ev would move the dragged row to, or
  // -1 where it would change nothing or put a folder inside itself.
  function dropFolder(ev) {
    const x = hostOf(dragging);
    const f = folderOf(dragging);
    if (!x && !f) return -1;
    const over = ev.target.closest('.mg-row');
    const key = over ? over.dataset.key : 'f0';
    const id = hostOf(key) ? knownFolder(hostOf(key).folder_id) : Number(key.slice(1));
    if (id === knownFolder(x ? x.folder_id : f.parent_id)) return -1;
    for (let up = f && folderOf(`f${id}`); up; up = folderOf(`f${up.parent_id}`)) if (up.id === f.id) return -1;
    return id;
  }

  // markDrop lights up a folder and what is in it, nothing for -1.
  function markDrop(id) {
    let level = 0;
    for (const r of tree.querySelectorAll('.mg-row')) {
      const own = r.dataset.key === `f${id}`;
      const depth = Number(r.getAttribute('aria-level'));
      if (own) level = depth;
      else if (depth <= level) level = 0;
      r.classList.toggle('drop', own);
      r.classList.toggle('drop-in', !own && level > 0 && id !== 0);
    }
  }

  tree.addEventListener('dragover', (ev) => {
    const id = dropFolder(ev);
    if (id >= 0) ev.preventDefault();
    markDrop(id);
  });
  tree.addEventListener('dragleave', (ev) => { if (!tree.contains(ev.relatedTarget)) markDrop(-1); });
  tree.addEventListener('drop', (ev) => {
    const id = dropFolder(ev);
    markDrop(-1);
    if (id < 0) return;
    ev.preventDefault();
    moveTo(dragging, id);
  });

  // select marks a row without redrawing, so a double-click still lands on
  // the row the first click hit.
  function select(key) {
    selected = key;
    for (const r of tree.querySelectorAll('.mg-row')) r.setAttribute('aria-selected', String(r.dataset.key === key));
  }

  function selectFirstHost() {
    const first = search.value.trim() && tree.querySelector('.mg-row[data-key^="h"]');
    if (first) select(first.dataset.key);
  }

  function reveal() {
    const r = rowOf(selected);
    if (r) r.scrollIntoView({ block: 'nearest' });
  }

  function fold(id, on) {
    if (on) folded.add(id);
    else folded.delete(id);
    saveFolded();
    render();
  }

  function row(key, depth, name, cells, { folder, open } = {}) {
    const activate = () => {
      const x = hostOf(key);
      if (x) connect(x);
      else if (key !== 'f0') fold(Number(key.slice(1)), open);
    };
    const r = h('div', {
      class: 'mg-row', role: 'treeitem', 'data-key': key, 'aria-level': String(depth + 1),
      'aria-selected': String(key === selected), 'aria-expanded': folder && key !== 'f0' ? String(open) : null,
      draggable: key === 'f0' ? null : 'true',
      onclick: (ev) => {
        select(key);
        if (byTouch() && !ev.target.closest('button')) activate();
      },
      oncontextmenu: (ev) => menu(ev, key),
      ondblclick: (ev) => {
        if (!byTouch() && !ev.target.closest('button')) activate();
      },
      ondragstart: (ev) => {
        dragging = key;
        ev.dataTransfer.effectAllowed = 'move';
        ev.dataTransfer.setData('text/plain', '');
      },
      ondragend: () => {
        dragging = '';
        markDrop(-1);
      },
    },
    h('div', { class: 'mg-name' },
      folder && key !== 'f0'
        ? h('button', { type: 'button', class: 'mg-twist', tabindex: '-1', 'aria-label': open ? '收起' : '展开', onclick: () => fold(Number(key.slice(1)), open) }, open ? '▾' : '▸')
        : h('span', { class: 'mg-twist' }),
      name),
    cells);
    r.firstChild.style.paddingInlineStart = `${depth * 22}px`;
    return r;
  }

  // the tags the search asks for
  let asked = new Set();

  const hostRow = (x, depth) => row(`h${x.id}`, depth,
    [h('span', { class: `term-dot ${x.connected ? 'on' : ''}`, title: x.connected ? '已连接' : '未连接' }), h('span', { class: 'mg-text' }, x.name)],
    [h('span', { class: 'mg-text', title: x.host }, x.host), h('span', null, x.port), h('span', { class: 'mg-text' }, x.user),
      h('span', { class: 'mg-tags', title: [showTags(x.tags), x.note].filter(Boolean).join('\n') || null },
        x.tags.map((t) => tagChip(t, { tabindex: '-1', 'aria-pressed': String(asked.has(t.toLowerCase())), onclick: () => filterTag(t) })),
        x.note ? h('span', { class: 'mg-text muted' }, x.note) : null,
        h('button', { type: 'button', class: 'tag-add', tabindex: '-1', 'aria-label': `${x.name} 的标签`, onclick: () => editTags(x) }, x.tags.length ? '✎' : '＋ 标签')),
      h('button', { type: 'button', class: 'mg-more', tabindex: '-1', 'aria-label': `${x.name} 的更多操作`, onclick: (ev) => menu(ev, `h${x.id}`) }, '⋯')]);

  function render() {
    for (const [btn, text] of [[foldAll, '收起所有文件夹'], [unfoldAll, '展开所有文件夹']]) {
      btn.disabled = !folders.length;
      btn.title = folders.length ? text : `${text}（还没有文件夹）`;
    }
    const text = search.value.trim();
    const match = hostFilter(hosts, text);
    asked = new Set(text.split(/\s+/).filter((w) => w[0] === '#').flatMap(parseTags).map((t) => t.toLowerCase()));
    const known = new Set(folders.map((f) => f.id));
    const parentOf = (id) => (known.has(id) ? id : 0);
    // walk adds a folder's rows to out and reports whether it holds a match
    const walk = (parentId, depth, out) => {
      let any = false;
      for (const f of folders.filter((y) => parentOf(y.parent_id) === parentId).sort(byName)) {
        const inside = [];
        const hit = walk(f.id, depth + 1, inside);
        if (text && !hit) continue;
        any = true;
        const open = Boolean(text) || !folded.has(f.id);
        out.push(row(`f${f.id}`, depth, ['📁 ', h('span', { class: 'mg-text' }, f.name)], null, { folder: true, open }));
        if (open) out.push(...inside);
      }
      for (const x of hosts.filter((y) => parentOf(y.folder_id) === parentId && match(y)).sort(byName)) {
        any = true;
        out.push(hostRow(x, depth));
      }
      return any;
    };
    const out = [row('f0', 0, ['🌐 ', h('span', { class: 'mg-text' }, '连接')], null, { folder: true, open: true })];
    walk(0, 1, out);
    if (out.length === 1) out.push(h('p', { class: 'muted mg-empty' }, text ? '没有匹配的服务器。' : '还没有服务器，点左上角“添加服务器”。'));
    const top = tree.scrollTop;
    mount(tree, out);
    tree.scrollTop = top;
  }

  tree.addEventListener('contextmenu', (ev) => { if (!ev.target.closest('.mg-row')) menu(ev, 'f0'); });
  const onKey = (ev) => {
    const keys = [...tree.querySelectorAll('.mg-row')].map((r) => r.dataset.key);
    const at = keys.indexOf(selected);
    const x = hostOf(selected);
    const f = folderOf(selected);
    if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
      select(keys[Math.max(0, Math.min(keys.length - 1, at + (ev.key === 'ArrowDown' ? 1 : -1)))]);
      reveal();
    } else if (ev.key === 'Enter' && x) connect(x);
    else if (ev.key === 'Enter' && f) fold(f.id, !folded.has(f.id));
    else if (ev.currentTarget === tree && f && (ev.key === 'ArrowLeft' || ev.key === 'ArrowRight')) fold(f.id, ev.key === 'ArrowLeft');
    else return;
    ev.preventDefault();
  };
  tree.addEventListener('keydown', (ev) => { if (ev.target === tree) onKey(ev); });
  search.addEventListener('keydown', onKey);

  window.addEventListener('hostsaved', reload, { signal: win.signal });
  await reload();
  win.show(
    h('div', { class: 'mg-tools' },
      h('button', { type: 'button', class: 'small', onclick: () => editHost(null) }, '＋ 添加服务器'),
      h('button', { type: 'button', class: 'small', onclick: () => newFolder(here()) }, '📁 新建文件夹'),
      foldAll, unfoldAll,
      h('span', { class: 'spacer' }), search),
    msg, tree,
    h('label', { class: 'mg-foot' }, closeAfter, '连接后关闭窗口'));
  if (!touchMode()) search.focus();
}
