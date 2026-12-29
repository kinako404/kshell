import { h, mount, errorBox } from './dom.js';
import { get, del, post } from './api.js';
import { fmtClock } from './format.js';
import { showMenu } from './menu.js';
import { ask, confirmDialog, promptDialog, copyText } from './dialog.js';
import { openViewer, mediaKind } from './viewer.js';
import { createDirTree, join, parent } from './dirtree.js';
import { createTextEditor, openEditorWindow, TEXT_LIMIT } from './texteditor.js';
import { openPermDialog, octal, rwx } from './perms.js';
import { byTouch, touchMode } from './touch.js';

// createFileBrowser lists files on a server over SFTP: click a folder to
// open it, double-click a picture or video to view it and any other file to
// edit it as text in a window, right-click for the rest (download, edit in a
// new tab, permissions, delete, copy the path, cd the terminal there). Files
// dropped on it or picked with 上传 go to the current folder. Entries are
// picked with a click (Ctrl and Shift for several) and moved by dragging them
// onto a folder in the list or the tree. With a finger, which cannot drag, a
// tap opens an entry and 选择多个 in its menu starts picking.
//
// There is a folder tree for jumping around, which follows the list. When
// the browser is tall (beside the terminal) the tree sits below the list,
// resized by dragging its title bar and hideable; when it is wide (under
// the terminal) the tree sits to the left of the list, as in FinalShell.
// opts.onCd(dir), when given, adds “在终端 cd 到这里”; opts.onDir(dir) runs
// when another folder is on show; opts.hostName goes into the titles of
// editor windows.

// TREE_KEY is the localStorage key for the tree's share of the height and
// whether it is hidden (below the list), and its width (beside the list),
// shared by every file browser.
const TREE_KEY = 'kshell.fileTree';

// DRAG marks a drag of entries started on this page; dragging is what it
// carries: {owner, paths, folder}, owner being the browser it started in. It
// can outlive the drag: no dragend comes when the tree is redrawn meanwhile.
const DRAG = `application/x-kshell-${Math.random().toString(36).slice(2)}`;
let dragging = null;
const EXPAND_MS = 700;
const POLL_MS = 1000;

function treePrefs() {
  let p = null;
  try {
    p = JSON.parse(localStorage.getItem(TREE_KEY));
  } catch {
    p = null;
  }
  const size = Number(p && p.size);
  const width = Number(p && p.width);
  return { size: size >= 0.1 && size <= 0.8 ? size : 0.4, hidden: p ? Boolean(p.hidden) : touchMode() && window.innerWidth < 760, width: width >= 120 && width <= 1200 ? width : 220 };
}

// allDocs are the files open for editing in every file browser; leaving the
// page with unsaved text in one of them, or while uploads are running (they
// end with the page), asks first.
const allDocs = new Set();
let uploads = 0;
window.addEventListener('beforeunload', (e) => {
  if (uploads || [...allDocs].some((d) => d.ed.dirty())) {
    e.preventDefault();
    e.returnValue = '';
  }
});

// allFavs are the favourite folders by server, shared by its tabs; favschange
// on window tells them to redraw.
const allFavs = new Map();
function setFavs(hostId, favs) {
  allFavs.set(hostId, favs);
  window.dispatchEvent(new Event('favschange'));
}

export function fmtBytes(n) {
  if (!Number.isFinite(n)) return '—';
  const u = ['B', 'KB', 'MB', 'GB', 'TB'];
  let i = 0;
  let v = n;
  while (v >= 1024 && i < u.length - 1) {
    v /= 1024;
    i++;
  }
  return `${i ? v.toFixed(v < 10 ? 1 : 0) : v} ${u[i]}`;
}

function icon(e) {
  if (e.dir) return '📁';
  const k = mediaKind(e.name);
  if (k === 'image') return '🖼️';
  if (k === 'video') return '🎬';
  return '📄';
}

const several = (ev) => ev.ctrlKey || ev.metaKey || ev.shiftKey;

export function createFileBrowser(hostId, opts = {}) {
  let cwd = '';
  let entries = [];
  // inflight is the folder change in progress; uploads wait for it so files
  // land in the folder on show, not the one being left.
  let inflight = Promise.resolve();
  const base = `api/files/${hostId}`;
  // loadSeq numbers folder changes, so a slow answer for a folder already
  // left is dropped.
  let loadSeq = 0;
  let wide = false;
  // picked are the names selected in the list; anchor is where a Shift
  // selection starts.
  let picked = new Set();
  let anchor = '';
  // picking: taps select. held is what 移动… took along: {paths, folder}.
  let picking = false;
  let held = null;
  const pickBar = h('div', { class: 'fb-pick', hidden: true });
  const pathInput = h('input', { class: 'mono fb-path', spellcheck: 'false', title: '输入路径后回车；点一下全选，方便复制或整段换掉' });
  const fileInput = h('input', { type: 'file', multiple: true, hidden: true });
  const status = h('div', { class: 'fb-status' });
  const jobList = h('div', { class: 'fb-jobs' });
  const tbody = h('tbody');
  const listWrap = h('div', { class: 'fb-list' },
    h('table', null, h('thead', null, h('tr', null, h('th', null, '名称'), h('th', { class: 'num' }, '大小'), h('th', { class: 'num' }, '修改时间'))), tbody));
  const setStatus = (...nodes) => mount(status, ...nodes);

  // The favourites pop up over their button in the bottom right corner.
  const favList = h('div', { class: 'fb-fav-list' });
  const favHere = h('button', { type: 'button', class: 'small', onclick: () => toggleFav(cwd) });
  const favPop = h('div', { class: 'fb-favs', popover: 'auto', 'aria-label': '收藏的文件夹' },
    h('div', { class: 'fb-fav-head' }, h('strong', null, '收藏的文件夹'), favHere), favList);
  const favBtn = h('button', { type: 'button', class: 'small fb-fav-btn', title: '收藏的文件夹' });
  favBtn.popoverTargetElement = favPop;
  favPop.addEventListener('beforetoggle', (e) => {
    favBtn.classList.toggle('open', e.newState === 'open');
    if (e.newState !== 'open') return;
    const r = favBtn.getBoundingClientRect();
    favPop.style.right = `${window.innerWidth - r.right}px`;
    favPop.style.bottom = `${window.innerHeight - r.top + 6}px`;
    favPop.style.maxHeight = `${r.top - 14}px`;
    loadFavs();
  });
  const favs = () => allFavs.get(hostId) || [];

  function renderFavs() {
    const here = favs().includes(cwd);
    favBtn.textContent = `${here ? '★' : '☆'} 收藏`;
    favHere.textContent = here ? '取消收藏当前' : '+ 收藏当前';
    favHere.disabled = !cwd;
    mount(favList, favs().length ? favs().map((p) => h('div', { class: `fb-fav${p === cwd ? ' current' : ''}` },
      h('button', { type: 'button', class: 'fb-fav-go', title: p, onclick: () => { favPop.hidePopover(); load(p); } },
        h('span', null, `📁 ${p === '/' ? '/' : baseName(p)}`), h('span', { class: 'hint' }, p)),
      h('button', { type: 'button', class: 'fb-fav-del', title: '取消收藏', 'aria-label': `取消收藏 ${p}`, onclick: () => toggleFav(p) }, '×')))
      : h('p', { class: 'hint' }, '还没有收藏。打开常用的文件夹，点上面的“收藏当前”，或者右键文件夹收藏。'));
  }
  window.addEventListener('favschange', renderFavs);

  async function loadFavs() {
    try {
      setFavs(hostId, (await get(`files/${hostId}/favs`)).favs);
    } catch (err) {
      setStatus(errorBox(err));
    }
  }

  async function toggleFav(p) {
    const had = favs().includes(p);
    try {
      const res = await (had ? del(`files/${hostId}/favs?path=${encodeURIComponent(p)}`) : post(`files/${hostId}/favs`, { path: p }));
      setFavs(hostId, res.favs);
      setStatus(`${had ? '已取消收藏' : '已收藏'} ${p}`);
    } catch (err) {
      setStatus(errorBox(err));
    }
  }
  const favItem = (p) => [favs().includes(p) ? '取消收藏' : '收藏', () => toggleFav(p)];

  async function copyPath(p) {
    try {
      await copyText(p);
      setStatus(`已复制 ${p}`);
    } catch (err) {
      setStatus(errorBox(err));
    }
  }

  const tree = createDirTree({
    list: (p) => get(`files/${hostId}/list?dirs=1&path=${encodeURIComponent(p)}`).then((res) => res.entries),
    onOpen: (p) => load(p),
    onMenu: (ev, p) => showMenu(ev, [
      ['打开', () => load(p)],
      opts.onCd ? ['在终端 cd 到这里', () => opts.onCd(p)] : null,
      ['复制路径', () => copyPath(p)],
      favItem(p),
      ['-'],
      ['刷新这一层', () => tree.refresh(p)],
    ]),
    onDrag: (ev, p) => startDrag(ev, [p], true),
    onDragEnd: () => endDrag(),
  });
  const prefs = treePrefs();
  const treeToggle = h('button', { type: 'button', class: 'link small', onclick: () => { prefs.hidden = !prefs.hidden; applyTree(true); } });
  const treeBar = h('div', { class: 'fb-tree-bar' }, h('span', null, '目录树'), treeToggle);
  const vsplit = h('div', { class: 'fb-vsplit', title: '左右拖动调整目录树的宽度' });
  const main = h('div', { class: 'fb-main' }, listWrap, treeBar, tree.el, vsplit);
  const el = h('div', { class: 'fb' },
    h('div', { class: 'fb-toolbar' },
      h('button', { type: 'button', class: 'small', title: '上一级', onclick: () => load(parent(cwd)) }, '↑'),
      pathInput,
      h('button', { type: 'button', class: 'small', title: '刷新', onclick: () => load(cwd || pathInput.value.trim()) }, '刷新'),
      h('button', { type: 'button', class: 'small primary', onclick: () => fileInput.click() }, '上传')),
    main, jobList, pickBar, h('div', { class: 'fb-foot' }, status, favBtn, favPop), fileInput);

  // applyTree lays the tree out: beside the list at its saved width when the
  // browser is wide; otherwise below it at its saved height, or hidden with
  // just its title bar left.
  function applyTree(save) {
    const hidden = prefs.hidden && !wide;
    el.classList.toggle('wide', wide);
    tree.el.hidden = hidden;
    tree.el.style.flexBasis = wide ? `${prefs.width}px` : `${prefs.size * 100}%`;
    treeBar.classList.toggle('closed', prefs.hidden);
    treeBar.title = prefs.hidden ? '' : '上下拖动调整高度';
    treeToggle.textContent = prefs.hidden ? '展开 ▴' : '收起 ▾';
    if (!hidden) tree.showCurrent();
    if (save) localStorage.setItem(TREE_KEY, JSON.stringify(prefs));
  }
  applyTree(false);
  new ResizeObserver(() => {
    const w = el.clientWidth;
    const next = w >= 640 && w >= el.clientHeight * 1.6;
    if (next === wide) return;
    wide = next;
    applyTree(false);
  }).observe(el);

  vsplit.addEventListener('pointerdown', (e) => {
    if (e.button !== 0) return;
    e.preventDefault();
    vsplit.setPointerCapture(e.pointerId);
    const box = main.getBoundingClientRect();
    const move = (ev) => {
      prefs.width = Math.round(Math.min(box.width - 240, Math.max(120, ev.clientX - box.left)));
      tree.el.style.flexBasis = `${prefs.width}px`;
    };
    const up = () => {
      vsplit.removeEventListener('pointermove', move);
      vsplit.removeEventListener('pointerup', up);
      vsplit.removeEventListener('pointercancel', up);
      applyTree(true);
    };
    vsplit.addEventListener('pointermove', move);
    vsplit.addEventListener('pointerup', up);
    vsplit.addEventListener('pointercancel', up);
  });

  treeBar.addEventListener('pointerdown', (e) => {
    if (prefs.hidden || e.button !== 0 || e.target.closest('button')) return;
    e.preventDefault();
    treeBar.setPointerCapture(e.pointerId);
    const grab = treeBar.getBoundingClientRect().bottom - e.clientY;
    const move = (ev) => {
      const frac = (tree.el.getBoundingClientRect().bottom - ev.clientY - grab) / main.getBoundingClientRect().height;
      prefs.size = Math.min(0.8, Math.max(0.1, frac));
      tree.el.style.flexBasis = `${prefs.size * 100}%`;
    };
    const up = () => {
      treeBar.removeEventListener('pointermove', move);
      treeBar.removeEventListener('pointerup', up);
      treeBar.removeEventListener('pointercancel', up);
      applyTree(true);
    };
    treeBar.addEventListener('pointermove', move);
    treeBar.addEventListener('pointerup', up);
    treeBar.addEventListener('pointercancel', up);
  });

  const rawURL = (p, dl) => `${base}/raw?path=${encodeURIComponent(p)}${dl ? '&dl=1' : ''}`;

  function download(e) {
    const a = h('a', { href: rawURL(join(cwd, e.name), true), download: e.name });
    document.body.appendChild(a);
    a.click();
    a.remove();
  }

  function downloadDir(p) {
    const a = h('a', { href: `${base}/archive?path=${encodeURIComponent(p)}`, download: '' });
    document.body.appendChild(a);
    a.click();
    a.remove();
    setStatus(`正在打包下载 ${p}，进度看浏览器的下载列表`);
  }

  // create asks for a name and makes an empty file or a folder here.
  function create(kind, title) {
    const dir = cwd;
    promptDialog({
      title,
      label: `名称（建在 ${dir}）`,
      confirmText: '新建',
      run: async (name) => {
        await post(`files/${hostId}/${kind}`, { path: join(dir, name) });
        if (dir === cwd) await load(dir);
        setStatus(`已新建 ${join(dir, name)}`);
      },
    });
  }

  // rename takes a new name, or a full path to move the entry elsewhere.
  function rename(e) {
    const dir = cwd;
    promptDialog({
      title: '重命名 / 移动',
      label: '新名字，或者以 / 开头的完整路径',
      value: e.name,
      confirmText: '确定',
      run: async (name) => {
        const to = name.startsWith('/') ? name : join(dir, name);
        await post(`files/${hostId}/rename`, { from: join(dir, e.name), to });
        if (dir === cwd) await load(dir);
        setStatus(`${e.name} → ${to}`);
      },
    });
  }

  const baseName = (p) => p.slice(p.lastIndexOf('/') + 1);
  const within = (p, dir) => p === dir || p.startsWith(dir + '/');
  renderFavs();

  // moveInto moves paths into folder to. Folders ask first: one slip in the
  // tree could move a system folder.
  async function moveInto({ paths, folder }, to) {
    const what = paths.length === 1 ? baseName(paths[0]) : `${paths.length} 项`;
    const editing = [...docs.keys()].find((p) => paths.some((from) => within(p, from)));
    if (editing) {
      setStatus(errorBox({ message: `${baseName(editing)} 正在编辑，先关闭编辑窗口再移动` }));
      return;
    }
    if (folder && !(await ask({ title: '移动文件夹', message: `把 ${paths.length === 1 ? paths[0] : what} 移动到 ${to}？`, confirmText: '移动' }))) return;
    const send = (overwrite) => post(`files/${hostId}/move`, { from: paths, to, overwrite });
    setStatus(`正在移动 ${what} 到 ${to}…`);
    let result;
    let next = cwd;
    try {
      let res;
      try {
        res = await send(false);
      } catch (err) {
        if (err.code !== 'EXISTS') throw err;
        if (!(await ask({ title: '移动', message: `${err.message}，要覆盖吗？`, confirmText: '覆盖', danger: true }))) {
          setStatus('已取消移动');
          return;
        }
        res = await send(true);
      }
      if (res.job) {
        addJob({ id: res.job, from: paths, to }, what);
        result = res.moved ? `已移动 ${res.moved} 项，其余的跨磁盘，正在拷贝` : '跨磁盘移动，正在拷贝，关掉网页也会继续';
      } else {
        result = `已移动 ${what} 到 ${to}`;
        next = movedTo(paths, to);
      }
    } catch (err) {
      result = errorBox(err);
    }
    await afterMove(paths, to, next, result);
  }

  // movedTo is where the folder on show is after paths moved into to.
  function movedTo(paths, to) {
    const moved = paths.find((p) => within(cwd, p));
    return moved ? join(to, baseName(moved)) + cwd.slice(moved.length) : cwd;
  }

  async function afterMove(paths, to, next, result) {
    await load(next);
    for (const p of new Set([to, ...paths.map(parent)])) if (p !== cwd) tree.refresh(p);
    setStatus(result);
  }

  // jobs are the moves to another disk that the server is still copying, by
  // id, each with a row of its own above the status line.
  const jobs = new Map();
  let jobTimer = 0;
  let disposed = false;

  function addJob({ id, from, to }, what = from.length === 1 ? baseName(from[0]) : `${from.length} 项`) {
    if (jobs.has(id)) return;
    const bar = h('progress', { max: '100', 'aria-label': `移动 ${what}` });
    const text = h('span', { class: 'fb-job-text' }, '正在统计大小…');
    const stop = h('button', {
      type: 'button', class: 'small',
      onclick: () => {
        stop.disabled = true;
        del(`files/${hostId}/moves/${id}`).catch((err) => {
          stop.disabled = false;
          setStatus(errorBox(err));
        });
      },
    }, '取消');
    const row = h('div', { class: 'fb-job' }, h('span', { class: 'fb-job-name', title: `${from.join('\n')}\n→ ${to}` }, `${what} → ${to}`), bar, text, stop);
    jobs.set(id, { from, to, what, bar, text, stop, row, seen: [] });
    jobList.append(row);
    clearTimeout(jobTimer);
    jobTimer = setTimeout(pollJobs, POLL_MS / 4);
  }

  function showJob(j, m) {
    if (m.state === 'finishing') {
      j.stop.disabled = true;
      j.bar.value = 100;
      j.text.textContent = '拷完了，正在删除原来的…';
      return;
    }
    if (!m.total) return;
    j.seen = [...j.seen, { at: performance.now(), done: m.done }].slice(-6);
    const [first] = j.seen;
    const last = j.seen.at(-1);
    const speed = last.done > first.done ? ` · ${fmtBytes(Math.round((last.done - first.done) / (last.at - first.at) * 1000))}/s` : '';
    // the size on disk is only known roughly, so 100 waits for the end
    const pct = Math.min(99, Math.floor(m.done / m.total * 100));
    j.bar.value = pct;
    j.text.textContent = `${pct}% · ${fmtBytes(m.done)} / ${fmtBytes(m.total)}${speed}`;
  }

  async function pollJobs() {
    try {
      const { moves } = await get(`files/${hostId}/moves`);
      for (const [id, j] of [...jobs]) {
        const m = moves.find((x) => x.id === id);
        if (m && ['running', 'finishing'].includes(m.state)) {
          showJob(j, m);
          continue;
        }
        jobs.delete(id);
        j.row.remove();
        const done = m && m.state === 'done';
        const result = done ? `已移动 ${j.what} 到 ${j.to}`
          : m && m.state === 'canceled' ? `已取消移动 ${j.what}，原来的文件没动`
            : errorBox({ message: m ? `移动 ${j.what} 失败：${m.error}` : `移动 ${j.what} 中断了：kshell 重启过，看一下文件还在哪边` });
        if (!disposed) await afterMove(j.from, j.to, done ? movedTo(j.from, j.to) : cwd, result);
      }
    } catch {
      // kshell is out of reach; the copy goes on without us
    }
    clearTimeout(jobTimer);
    if (jobs.size && !disposed) jobTimer = setTimeout(pollJobs, POLL_MS);
  }

  // resumeJobs shows the moves started before the page was opened.
  async function resumeJobs() {
    const { moves } = await get(`files/${hostId}/moves`);
    for (const m of moves) if (['running', 'finishing'].includes(m.state)) addJob(m);
  }

  function startDrag(ev, paths, folder) {
    dragging = { owner: el, paths, folder };
    ev.dataTransfer.effectAllowed = 'move';
    ev.dataTransfer.setData(DRAG, '');
  }

  function endDrag() {
    dragging = null;
    markDrop(null);
  }

  // dropTarget is the folder a drop at ev would move to and the row showing
  // it, or null where it would change nothing or put a folder inside itself.
  function dropTarget(ev) {
    if (!dragging || dragging.owner !== el || !ev.dataTransfer.types.includes(DRAG)) return null;
    const over = ev.target.closest('[data-dir]') || (listWrap.contains(ev.target) ? listWrap : null);
    if (!over) return null;
    const dir = over === listWrap ? cwd : over.dataset.dir;
    return dragging.paths.some((p) => parent(p) === dir || within(dir, p)) ? null : { over, dir };
  }

  let marked = null;
  let expandTimer = 0;
  function markDrop(t) {
    if ((t && t.over) === (marked && marked.over)) return;
    clearTimeout(expandTimer);
    if (marked) marked.over.classList.remove('drop');
    marked = t;
    if (!t) {
      showSummary();
      return;
    }
    t.over.classList.add('drop');
    setStatus(`松开移动${dragging.paths.length > 1 ? ` ${dragging.paths.length} 项` : ''}到 ${t.dir}`);
    if (tree.el.contains(t.over)) expandTimer = setTimeout(() => tree.expand(t.dir), EXPAND_MS);
  }

  // showPicked marks the rows without redrawing, so a double-click still
  // lands on the row the first click hit.
  function showPicked() {
    for (const r of tbody.querySelectorAll('[data-name]')) r.classList.toggle('picked', picked.has(r.dataset.name));
    showPickBar();
  }

  function showPickBar() {
    pickBar.hidden = !picking && !held;
    if (pickBar.hidden) return;
    const button = (text, onclick, disabled, cls = 'small') => h('button', { type: 'button', class: cls, onclick, disabled }, text);
    const stop = () => {
      picking = false;
      held = null;
      picked.clear();
      showPicked();
    };
    mount(pickBar, held ? [
      h('span', null, `移动 ${held.paths.length} 项：打开要放进去的文件夹`),
      button('移到这里', () => {
        const what = held;
        stop();
        moveInto(what, cwd);
      }, held.paths.some((p) => parent(p) === cwd || within(cwd, p)), 'small primary'),
    ] : [
      h('span', null, `已选 ${picked.size} 项`),
      button('移动…', () => {
        const all = entries.filter((x) => picked.has(x.name));
        held = { paths: all.map((x) => join(cwd, x.name)), folder: all.some((x) => x.dir) };
        picking = false;
        picked.clear();
        showPicked();
      }, !picked.size, 'small primary'),
    ], button('取消', stop));
  }

  function pick(name, ev) {
    const names = entries.map((e) => e.name);
    const from = names.indexOf(anchor);
    if (ev && ev.shiftKey && from >= 0) {
      const at = names.indexOf(name);
      picked = new Set(names.slice(Math.min(from, at), Math.max(from, at) + 1));
    } else {
      if (!(ev && (ev.ctrlKey || ev.metaKey))) picked = new Set([name]);
      else if (!picked.delete(name)) picked.add(name);
      anchor = name;
    }
    showPicked();
  }

  const createItems = () => [['新建文件夹', () => create('mkdir', '新建文件夹')], ['新建文件', () => create('touch', '新建文件')]];

  function openEditor(e) {
    window.open(`#/edit/${hostId}?path=${encodeURIComponent(join(cwd, e.name))}`, '_blank');
  }

  // docs are the files open for editing, by path, each in its own window.
  const docs = new Map();

  // openDoc edits file e as text. Whether it is text is the server's call (it
  // refuses files with NUL bytes), so anything can be tried.
  function openDoc(e) {
    const p = join(cwd, e.name);
    if (docs.has(p)) {
      docs.get(p).win.focus();
      return;
    }
    if (e.size > TEXT_LIMIT) {
      setStatus(errorBox({ message: `${e.name} 有 ${fmtBytes(e.size)}，超过 5 MB 不在网页里编辑，可以右键下载` }));
      return;
    }
    const title = () => `${doc.ed.dirty() ? '● ' : ''}${e.name}${opts.hostName ? ` - ${opts.hostName}` : ''}`;
    const doc = { ed: null, win: null };
    doc.ed = createTextEditor(hostId, p, { onState: () => doc.win.setTitle(title()) });
    doc.win = openEditorWindow(doc.ed, {
      title: title(),
      onClosed: () => {
        docs.delete(p);
        allDocs.delete(doc);
      },
    });
    docs.set(p, doc);
    allDocs.add(doc);
    doc.ed.load().then(() => { if (!touchMode()) doc.ed.focus(); });
  }

  // chmod sets entry e's permission bits and shows the result in place.
  async function chmod(e, perm) {
    const dir = cwd;
    const r = await post(`files/${hostId}/chmod`, { path: join(dir, e.name), mode: octal(perm) });
    e.perm = r.perm;
    if (!e.link) e.mode = r.mode;
    if (dir !== cwd) return;
    render();
    setStatus(`${e.name} 的权限改成了 ${octal(r.perm)}（${rwx(r.perm)}）`);
  }

  // permItems are the menu entries for permissions: one click for the
  // executable bit, a dialog for the rest.
  function permItems(e) {
    if (e.broken) return [];
    const quick = (perm) => () => chmod(e, perm).catch((err) => setStatus(errorBox(err)));
    return [
      ['-'],
      e.dir ? null : e.perm & 0o100
        ? ['去掉执行权限（chmod -x）', quick(e.perm & ~0o111)]
        : ['加执行权限（chmod +x）', quick(e.perm | 0o111)],
      [`权限…（现在 ${octal(e.perm)}）`, () => openPermDialog(e, join(cwd, e.name), (perm) => chmod(e, perm))],
    ];
  }

  function view(e) {
    const media = entries.filter((x) => !x.dir && mediaKind(x.name));
    openViewer(cwd, media, Math.max(0, media.indexOf(e)), rawURL);
  }

  // remove deletes a file, or a folder with everything in it, after a
  // confirmation; the list is updated in place so a long folder keeps its
  // scroll position.
  function remove(e) {
    const dir = cwd;
    const p = join(dir, e.name);
    const folder = e.dir && !e.link;
    confirmDialog({
      title: folder ? '删除文件夹' : '删除文件',
      message: [
        h('p', null, folder ? '要删除服务器上的这个文件夹和里面的所有东西吗？删掉之后不能恢复。' : '要删除服务器上的这个文件吗？删掉之后不能恢复。'),
        h('p', { class: 'mono fb-del-path' }, p),
        folder ? null : h('p', { class: 'muted' }, e.link ? '这是一个链接，只删链接本身，它指向的文件不动。' : `大小 ${fmtBytes(e.size)}`),
      ],
      confirmText: '删除',
      danger: true,
      requireText: folder ? e.name : undefined,
      run: async () => {
        await del(`files/${hostId}/file?path=${encodeURIComponent(p)}${folder ? '&recursive=1' : ''}`);
        if (dir !== cwd) return;
        entries = entries.filter((x) => x.name !== e.name);
        render();
        setStatus(`已删除 ${p}`);
      },
    });
  }

  function menuFor(ev, e) {
    const p = e ? join(cwd, e.name) : cwd;
    const pickItem = byTouch() ? ['选择多个', () => { picking = true; showPicked(); }] : null;
    const cd = opts.onCd;
    if (!e) {
      showMenu(ev, [['上传文件到这里', () => fileInput.click()], ...createItems(), ['刷新', () => load(cwd)],
        ['复制当前路径', () => copyPath(cwd)], favItem(cwd), cd ? ['在终端 cd 到这里', () => cd(cwd)] : null]);
    } else if (e.dir) {
      showMenu(ev, [['打开', () => load(p)], cd ? ['在终端 cd 到这里', () => cd(p)] : null, ['复制路径', () => copyPath(p)], favItem(p), pickItem,
        ['重命名 / 移动', () => rename(e)], ['打包下载（tar.gz）', () => downloadDir(p)], ...permItems(e), ['-'], ['删除', () => remove(e), 'danger']]);
    } else {
      const k = mediaKind(e.name);
      showMenu(ev, [
        k ? [k === 'image' ? '查看图片' : '播放视频', () => view(e)] : null,
        ['编辑', () => openDoc(e)],
        ['在新标签页编辑', () => openEditor(e)],
        ['下载', () => download(e)],
        ['-'],
        pickItem,
        ['复制路径', () => copyPath(p)],
        ['重命名 / 移动', () => rename(e)],
        cd ? ['在终端 cd 到所在目录', () => cd(cwd)] : null,
        ...permItems(e),
        ['-'],
        ['删除', () => remove(e), 'danger'],
      ]);
    }
  }

  function showSummary() {
    const files = entries.filter((e) => !e.dir).length;
    const text = touchMode() ? `${entries.length - files} 个文件夹，${files} 个文件 · 点一下打开，长按看更多操作`
      : `${entries.length - files} 个文件夹，${files} 个文件 · 双击打开（图片 / 视频查看，其它当文本编辑），Ctrl / Shift 多选，拖到文件夹里移动，右键看更多操作`;
    setStatus(h('span', { title: text }, text));
  }

  function openEntry(e) {
    if (e.dir) load(join(cwd, e.name));
    else if (mediaKind(e.name)) view(e);
    else openDoc(e);
  }

  function render() {
    pathInput.value = cwd;
    renderFavs();
    picked = new Set(entries.map((e) => e.name).filter((n) => picked.has(n)));
    mount(tbody, cwd !== '/' ? h('tr', { class: 'fb-row', 'data-dir': parent(cwd), onclick: (ev) => { if (byTouch() && !ev.target.closest('button')) load(parent(cwd)); }, ondblclick: () => { if (!byTouch()) load(parent(cwd)); } },
      h('td', { colspan: '3' }, h('button', { type: 'button', class: 'link fb-name', onclick: () => load(parent(cwd)) }, '📁 ..'))) : null,
    entries.map((e) => h('tr', {
      class: 'fb-row' + (e.name.startsWith('.') ? ' fb-hidden' : '') + (picked.has(e.name) ? ' picked' : ''),
      'data-name': e.name,
      'data-dir': e.dir ? join(cwd, e.name) : null,
      draggable: 'true',
      ondragstart: (ev) => {
        if (!picked.has(e.name)) pick(e.name);
        const all = entries.filter((x) => picked.has(x.name));
        startDrag(ev, all.map((x) => join(cwd, x.name)), all.some((x) => x.dir));
      },
      ondragend: endDrag,
      onclick: (ev) => {
        if (picking) pick(e.name, { ctrlKey: true });
        else if (ev.target.closest('button') && !several(ev)) return;
        else if (byTouch()) openEntry(e);
        else pick(e.name, ev);
      },
      title: `${e.mode}${e.broken ? '' : ' · ' + octal(e.perm)}${e.link ? ' · 链接' : ''}${e.broken ? '（目标不存在）' : ''}`,
      ondblclick: () => { if (!byTouch()) openEntry(e); },
      oncontextmenu: (ev) => {
        pick(e.name);
        menuFor(ev, e);
      },
    },
    h('td', null, e.dir
      ? h('button', { type: 'button', class: 'link fb-name dir', onclick: (ev) => { if (!several(ev) && !picking) load(join(cwd, e.name)); } }, `${icon(e)} ${e.name}${e.link ? ' ↪' : ''}`)
      : h('span', { class: 'fb-name' }, `${icon(e)} ${e.name}${e.link ? ' ↪' : ''}`)),
    h('td', { class: 'num' }, e.dir ? '' : fmtBytes(e.size)),
    h('td', { class: 'num' }, fmtClock(e.mtime)))));
    showSummary();
    showPickBar();
  }

  function load(p) {
    inflight = doLoad(p);
    return inflight;
  }

  // doLoad shows folder p. Going somewhere else switches at once (the path
  // and an empty list saying 加载中) and fills the list in when the answer
  // arrives; if it fails, the folder that was on show comes back.
  async function doLoad(p) {
    const seq = ++loadSeq;
    const moving = Boolean(p) && p !== cwd;
    if (moving) {
      pathInput.value = p;
      mount(tbody, h('tr', null, h('td', { colspan: '3', class: 'fb-loading' }, '加载中…')));
      listWrap.scrollTop = 0;
    }
    setStatus('读取中…');
    try {
      const res = await get(`files/${hostId}/list${p ? '?path=' + encodeURIComponent(p) : ''}`);
      if (seq !== loadSeq) return;
      const changed = res.path !== cwd;
      if (!cwd) {
        resumeJobs().catch(() => {});
        loadFavs();
      }
      if (changed) {
        picked.clear();
        picking = false;
      }
      cwd = res.path;
      entries = res.entries;
      if (changed && opts.onDir) opts.onDir(cwd);
      render();
      if (changed) listWrap.scrollTop = 0;
      tree.reveal(cwd, entries.filter((e) => e.dir));
    } catch (err) {
      if (seq !== loadSeq) return;
      if (!cwd && p && err.code === 'FILE') { // the folder left open last time is gone
        await doLoad('');
        return;
      }
      if (cwd) render();
      else pathInput.value = p || '';
      setStatus(errorBox(err));
    }
  }

  // upload sends files to the current folder with progress; an existing name
  // asks before overwriting.
  async function upload(files, overwrite = false) {
    await inflight;
    if (!files.length || !cwd) return;
    const dir = cwd;
    const fd = new FormData();
    let total = 0;
    for (const f of files) {
      fd.append('file', f, f.name);
      total += f.size;
    }
    const bar = h('progress', { max: '100', value: '0' });
    const label = h('span');
    setStatus(bar, ' ', label);
    const names = files.length === 1 ? files[0].name : `${files.length} 个文件`;
    const xhr = new XMLHttpRequest();
    xhr.open('POST', `${base}/upload?dir=${encodeURIComponent(dir)}${overwrite ? '&overwrite=1' : ''}`);
    xhr.setRequestHeader('X-Requested-With', 'kshell');
    xhr.upload.onprogress = (e) => {
      if (!e.lengthComputable) return;
      bar.value = (e.loaded / e.total) * 100;
      label.textContent = ` 上传 ${names}：${fmtBytes(e.loaded)} / ${fmtBytes(total)}`;
    };
    xhr.onloadend = () => { uploads--; };
    xhr.onload = () => {
      let data = null;
      try {
        data = JSON.parse(xhr.responseText);
      } catch {
        data = null;
      }
      if (xhr.status === 409 && data && data.error && data.error.code === 'EXISTS') {
        ask({ title: '上传', message: `${data.error.message}，要覆盖吗？`, confirmText: '覆盖', danger: true })
          .then((yes) => (yes ? upload(files, true) : setStatus('已取消上传')));
        return;
      }
      if (xhr.status >= 400) {
        setStatus(errorBox({ message: (data && data.error && data.error.message) || `上传失败（HTTP ${xhr.status}）` }));
        return;
      }
      const done = `已上传 ${names}（${fmtBytes(total)}）到 ${dir}`;
      if (dir === cwd) load(cwd).then(() => setStatus(done));
      else setStatus(done);
    };
    xhr.onerror = () => setStatus(errorBox({ message: '上传失败：网络断了' }));
    uploads++;
    xhr.send(fd);
  }

  pathInput.addEventListener('keydown', (e) => {
    if (e.key === 'Enter') load(pathInput.value.trim());
  });
  // The first click into the path selects all of it; a click while it
  // already has the focus places the cursor as usual.
  let clickedIn = false;
  pathInput.addEventListener('pointerdown', () => { clickedIn = document.activeElement !== pathInput; });
  pathInput.addEventListener('focus', () => pathInput.select());
  pathInput.addEventListener('mouseup', (e) => {
    if (!clickedIn) return;
    clickedIn = false;
    e.preventDefault();
    pathInput.select();
  });
  fileInput.addEventListener('change', () => {
    upload([...fileInput.files]);
    fileInput.value = '';
  });
  listWrap.addEventListener('contextmenu', (ev) => {
    if (ev.target.closest('tr.fb-row')) return;
    menuFor(ev, null);
  });
  listWrap.addEventListener('click', (ev) => {
    if (ev.target.closest('tr')) return;
    picked.clear();
    showPicked();
  });
  main.addEventListener('dragover', (ev) => {
    const t = dropTarget(ev);
    if (t) {
      ev.preventDefault();
      ev.dataTransfer.dropEffect = 'move';
    }
    markDrop(t);
  });
  main.addEventListener('dragleave', (ev) => { if (!main.contains(ev.relatedTarget)) markDrop(null); });
  main.addEventListener('drop', (ev) => {
    const t = dropTarget(ev);
    const what = dragging;
    markDrop(null);
    if (!t) return;
    ev.preventDefault();
    dragging = null;
    moveInto(what, t.dir);
  });
  let dragDepth = 0;
  el.addEventListener('dragenter', (e) => {
    if (!e.dataTransfer.types.includes('Files')) return;
    e.preventDefault();
    dragDepth++;
    el.classList.add('fb-drop');
  });
  el.addEventListener('dragover', (e) => {
    if (e.dataTransfer.types.includes('Files')) e.preventDefault();
  });
  el.addEventListener('dragleave', (e) => {
    if (!e.dataTransfer.types.includes('Files')) return;
    dragDepth = Math.max(0, dragDepth - 1);
    if (!dragDepth) el.classList.remove('fb-drop');
  });
  el.addEventListener('drop', (e) => {
    if (!e.dataTransfer.types.includes('Files')) return;
    e.preventDefault();
    dragDepth = 0;
    el.classList.remove('fb-drop');
    upload([...e.dataTransfer.files]);
  });

  return {
    el,
    load,
    // unsaved counts the open documents with changes not saved yet.
    unsaved: () => [...docs.values()].filter((d) => d.ed.dirty()).length,
    // dispose closes the open documents and stops asking after moves, when
    // the browser goes away.
    dispose: () => {
      disposed = true;
      window.removeEventListener('favschange', renderFavs);
      clearTimeout(jobTimer);
      for (const d of [...docs.values()]) d.win.close(true);
    },
  };
}
