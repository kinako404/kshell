import { h, mount, errorBox } from './dom.js';
import { get, del, isAbort } from './api.js';
import { confirmDialog } from './dialog.js';
import { showMenu } from './menu.js';

// The conversations of one agent folder, after ohub: search, arrow keys and
// Enter (or a double-click) to open, with the last messages of the selected
// one beside the list. Open ones each have an omp of their own and keep
// running while another is on screen.

const POLL_MS = 3000;
const STATES = { starting: ['wait', '启动中'], idle: ['on', '已打开'], busy: ['wait', '工作中'], held: ['off', '别处在用'] };

function when(ms) {
  const d = new Date(ms);
  const time = d.toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' });
  if (d.toDateString() === new Date().toDateString()) return time;
  return `${String(d.getMonth() + 1).padStart(2, '0')}-${String(d.getDate()).padStart(2, '0')} ${time}`;
}

export const NEW = '新对话';
const titleOf = (c) => c.title || NEW;

// id is the server's. onOpen(convo) opens one, onOpen(null)
// starts a new one.
export function createConvoList(id, { onOpen }) {
  let convos = null;
  let selected = '';
  let previewed = '';
  let shown = '';
  let timer = 0;
  const ctl = new AbortController();

  const msg = h('div');
  const list = h('div', { class: 'cv-list', role: 'listbox', tabindex: '0', 'aria-label': '对话' });
  const preview = h('div', { class: 'cv-preview' });
  const search = h('input', { type: 'search', placeholder: '搜索对话', 'aria-label': '搜索对话', oninput: () => render(true) });
  const el = h('div', { class: 'cv' },
    h('div', { class: 'cv-tools' },
      h('button', { type: 'button', class: 'primary small', onclick: () => onOpen(null) }, '＋ 新建对话'), search),
    msg, h('div', { class: 'cv-body' }, list, preview));

  const fail = (err) => { if (!isAbort(err)) mount(msg, errorBox(err)); };
  const visible = () => {
    const words = search.value.trim().toLowerCase().split(/\s+/);
    return (convos || []).filter((c) => words.every((w) => titleOf(c).toLowerCase().includes(w)));
  };
  const current = () => (convos || []).find((c) => c.id === selected);

  function open(c) {
    if (c.state !== 'held') onOpen(c);
  }

  function stop(c) {
    confirmDialog({
      title: '结束 omp', message: h('p', null, `结束“${titleOf(c)}”的 omp？${c.state === 'busy' ? '它正在做的事会被中断，' : ''}对话会保留。`), confirmText: '结束',
      run: async () => {
        await del(`term/sessions/${c.session}`);
        setTimeout(refresh, 800);
      },
    });
  }

  function remove(c) {
    confirmDialog({
      title: '删除对话',
      message: h('p', null, `删除“${titleOf(c)}”？${c.state === 'busy' ? '它正在做的事会被中断，' : c.session ? '它的 omp 会先结束，' : ''}删掉后找不回来。`), confirmText: '删除', danger: true,
      run: async () => {
        await del(`agent/${id}/convos/${c.id}`);
        await refresh();
      },
    });
  }

  async function showPreview(force) {
    const c = current();
    const key = c ? `${c.id} ${c.updated} ${c.state}` : '';
    if (key === previewed && !force) return;
    const same = previewed.split(' ')[0] === selected;
    previewed = key;
    if (!c) {
      mount(preview, h('p', { class: 'muted' }, convos && convos.length ? '选一个对话看它的最近内容。' : ''));
      return;
    }
    let messages = [];
    try {
      ({ messages } = await get(`agent/${id}/convos/${c.id}`, ctl.signal));
    } catch (err) {
      fail(err);
      return;
    }
    if (previewed !== key) return;
    const top = preview.scrollTop;
    mount(preview,
      h('div', { class: 'cv-head' },
        h('button', { type: 'button', class: 'small', disabled: c.state === 'held', onclick: () => open(c) }, '打开'),
        c.session ? h('button', { type: 'button', class: 'small', onclick: () => stop(c) }, '结束 omp') : null,
        h('button', {
          type: 'button', class: 'small', disabled: c.state === 'held', title: c.state === 'held' ? '正被别处的 omp 使用，先在那边退出' : '', onclick: () => remove(c),
        }, '删除'),
        h('span', { class: 'hint mono' }, c.id.slice(0, 8))),
      messages.length ? messages.map((m) => h('div', { class: `cv-msg ${m.role}` }, h('div', { class: 'hint' }, m.role === 'user' ? '你' : 'omp'), m.text))
        : h('p', { class: 'muted' }, '还没有内容。'));
    preview.scrollTop = same ? top : preview.scrollHeight;
  }

  function select(cid) {
    selected = cid;
    for (const r of list.children) if (r.dataset.id) r.setAttribute('aria-selected', String(r.dataset.id === cid));
    showPreview();
  }

  function row(c) {
    const [dot, state] = STATES[c.state] || ['', ''];
    return h('div', {
      class: 'cv-row', role: 'option', 'data-id': c.id, 'aria-selected': String(c.id === selected), title: titleOf(c),
      onclick: () => select(c.id),
      ondblclick: () => open(c),
      oncontextmenu: (ev) => {
        select(c.id);
        showMenu(ev, c.state === 'held' ? [['别处的 omp 在用', () => {}]] : [
          ['打开', () => open(c)],
          c.session ? ['结束 omp', () => stop(c)] : null,
          ['-'],
          ['删除', () => remove(c), 'danger'],
        ]);
      },
    },
    h('span', { class: `term-dot ${dot}` }), h('span', { class: 'mg-text' }, titleOf(c)),
    state ? h('span', { class: 'hint' }, state) : null,
    h('span', { class: 'hint cv-time' }, when(c.updated)));
  }

  function render(force) {
    const rows = visible();
    if (rows.length && !rows.some((c) => c.id === selected)) selected = rows[0].id;
    const key = JSON.stringify(rows);
    if (key !== shown || force) {
      shown = key;
      const top = list.scrollTop;
      mount(list, rows.length ? rows.map(row) : h('p', { class: 'muted' }, search.value.trim() ? '没有匹配的对话。' : '还没有对话，点上面“新建对话”。'));
      list.scrollTop = top;
    }
    showPreview();
  }

  async function refresh() {
    try {
      ({ convos } = await get(`agent/${id}/convos`, ctl.signal));
      mount(msg);
      render();
    } catch (err) {
      fail(err);
    }
    return convos || [];
  }

  const onKey = (ev) => {
    const rows = visible();
    const at = rows.findIndex((c) => c.id === selected);
    if (ev.key === 'ArrowDown' || ev.key === 'ArrowUp') {
      const next = rows[Math.max(0, Math.min(rows.length - 1, at + (ev.key === 'ArrowDown' ? 1 : -1)))];
      if (next) select(next.id);
      const r = list.querySelector('[aria-selected="true"]');
      if (r) r.scrollIntoView({ block: 'nearest' });
    } else if (ev.key === 'Enter' && rows[at]) open(rows[at]);
    else if (ev.key === 'Delete' && ev.currentTarget === list && rows[at] && rows[at].state !== 'held') remove(rows[at]);
    else return;
    ev.preventDefault();
  };
  list.addEventListener('keydown', onKey);
  search.addEventListener('keydown', onKey);

  return {
    el,
    refresh,
    focus: () => list.focus(),
    // follow keeps the list current while it is on screen
    follow(on) {
      clearInterval(timer);
      if (!on) return;
      refresh();
      timer = setInterval(() => { if (!document.hidden && el.offsetParent) refresh(); }, POLL_MS);
    },
    dispose() {
      clearInterval(timer);
      ctl.abort();
    },
  };
}
