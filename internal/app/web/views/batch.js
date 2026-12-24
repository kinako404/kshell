import { h, mount, errorBox } from '../lib/dom.js';
import { get, post, isAbort } from '../lib/api.js';
import { openWindow } from '../lib/window.js';
import { addrOf, matchHost } from '../lib/hostform.js';

// 群发消息: one message to the omp of every ticked server. The servers are
// picked from their folders on the left, connected or not; under the message
// are the latest sendings with what each server answered.

const POLL_MS = 2000;
const byName = (a, b) => a.name.localeCompare(b.name, 'zh', { numeric: true }) || a.id - b.id;
const STATES = {
  waiting: ['', '排队中'], starting: ['wait', '启动中'], working: ['wait', '工作中'], asking: ['off', '等你回答'],
  done: ['on', '完成'], failed: ['off', '没做完'], canceled: ['', '已取消'],
};

// kept while the window is closed
const picked = new Set();
const folded = new Set();
const opened = new Set();
let draft = '';
let fresh = true;

// onOpen(host id, conversation id) shows a server's Agent page
export function openBatch({ onOpen }) {
  return openWindow('群发消息', (win) => batchView(win, onOpen), { id: 'batch', icon: '📣', width: 980, height: 660, cls: 'flush batch' });
}

function took(it) {
  if (!it.start) return '';
  const s = Math.max(0, Math.round(((it.end || Date.now()) - it.start) / 1000));
  return s < 60 ? `${s} 秒` : `${Math.floor(s / 60)} 分 ${s % 60} 秒`;
}

const clock = (ms) => new Date(ms).toLocaleTimeString('zh-CN', { hour: '2-digit', minute: '2-digit' });

function batchView(win, onOpen) {
  let hosts = [];
  let folders = [];
  let batches = [];
  let shown = '';

  const msg = h('div');
  const tree = h('div', { class: 'bm-tree', role: 'group', 'aria-label': '发给哪些服务器' });
  const search = h('input', { type: 'search', placeholder: '搜索', 'aria-label': '搜索服务器', oninput: () => renderTree() });
  const all = h('input', { type: 'checkbox', onchange: () => pick(matching(), all.checked) });
  const count = h('span', { class: 'hint' });
  const text = h('textarea', { class: 'bm-text', required: true, placeholder: '写给每台服务器的 omp，可以写多行', oninput: () => { draft = text.value; } });
  text.value = draft;
  const send = h('button', { type: 'submit', class: 'primary' });
  const note = h('span', { class: 'hint' });
  const log = h('div', { class: 'bm-log' });

  const fail = (err) => { if (!isAbort(err)) mount(msg, errorBox(err)); };
  const matching = () => {
    const words = search.value.trim();
    return hosts.filter((x) => !words || matchHost(x, words));
  };

  function pick(list, on) {
    for (const x of list) {
      if (on) picked.add(x.id);
      else picked.delete(x.id);
    }
    renderTree();
  }

  // tick makes a checkbox for some servers: ticked, not, or in between
  function tick(box, list) {
    const n = list.filter((x) => picked.has(x.id)).length;
    box.checked = n > 0 && n === list.length;
    box.indeterminate = n > 0 && n < list.length;
    box.disabled = !list.length;
    return box;
  }

  function renderTree() {
    const known = new Set(folders.map((f) => f.id));
    const home = (id) => (known.has(id) ? id : 0);
    const list = matching();
    const filtering = Boolean(search.value.trim());
    const pad = (el, depth) => { el.style.paddingInlineStart = `${8 + depth * 18}px`; return el; };
    // walk returns the rows of a folder and the servers anywhere in it
    const walk = (parent, depth) => {
      const rows = [];
      const inside = [];
      for (const f of folders.filter((y) => home(y.parent_id) === parent).sort(byName)) {
        const sub = walk(f.id, depth + 1);
        if (!sub.inside.length) continue;
        inside.push(...sub.inside);
        const open = filtering || !folded.has(f.id);
        const box = h('input', { type: 'checkbox', 'data-key': `f${f.id}`, onchange: () => pick(sub.inside, box.checked) });
        rows.push(pad(h('div', { class: 'bm-row' },
          h('button', {
            type: 'button', class: 'mg-twist', 'aria-label': `${open ? '收起' : '展开'} ${f.name}`, 'aria-expanded': String(open),
            onclick: () => { if (open) folded.add(f.id); else folded.delete(f.id); renderTree(); },
          }, open ? '▾' : '▸'),
          h('label', null, tick(box, sub.inside), '📁 ', h('span', { class: 'mg-text' }, f.name))), depth));
        if (open) rows.push(...sub.rows);
      }
      for (const x of list.filter((y) => home(y.folder_id) === parent).sort(byName)) {
        inside.push(x);
        const box = h('input', { type: 'checkbox', 'data-key': `h${x.id}`, checked: picked.has(x.id), onchange: () => pick([x], box.checked) });
        rows.push(pad(h('div', { class: 'bm-row' }, h('span', { class: 'mg-twist' }),
          h('label', { title: addrOf(x) }, box, h('span', { class: `term-dot ${x.connected ? 'on' : ''}` }), h('span', { class: 'mg-text' }, x.name)),
          x.agent ? null : h('span', { class: 'hint' }, '未绑定')), depth));
      }
      return { rows, inside };
    };
    const key = tree.contains(document.activeElement) ? document.activeElement.dataset.key : '';
    const top = tree.scrollTop;
    const { rows } = walk(0, 0);
    mount(tree, rows.length ? rows : h('p', { class: 'muted bm-empty' }, filtering ? '没有匹配的服务器。' : '还没有服务器。'));
    tree.scrollTop = top;
    const again = key && tree.querySelector(`[data-key="${key}"]`);
    if (again) again.focus();
    tick(all, list);
    const chosen = hosts.filter((x) => picked.has(x.id));
    count.textContent = `已选 ${chosen.length} / ${hosts.length}`;
    send.textContent = `发送给 ${chosen.length} 台`;
    send.disabled = !chosen.length;
    const unbound = chosen.filter((x) => !x.agent).length;
    note.textContent = unbound ? `其中 ${unbound} 台还没绑定 Agent，发送时会自动开启。` : 'Ctrl+Enter 发送';
  }

  function itemRow(it) {
    const [dot, state] = it.busy ? ['wait', '等它忙完'] : STATES[it.state];
    const live = !['done', 'failed', 'canceled'].includes(it.state);
    const link = (label, fn) => h('button', { type: 'button', class: 'link small', 'aria-label': `${it.name}：${label}`, onclick: (e) => { e.preventDefault(); fn(); } }, label);
    return h('details', { class: 'bm-item', open: opened.has(it.id), ontoggle: (e) => { if (e.target.open) opened.add(it.id); else opened.delete(it.id); } },
      h('summary', null, h('span', { class: `term-dot ${dot}` }), h('span', { class: 'bm-name' }, it.name),
        h('span', { class: `bm-state ${it.state}` }, state), h('span', { class: 'mg-text hint' }, it.reply.split('\n').find((l) => l.trim()) || ''),
        h('span', { class: 'hint' }, took(it)),
        live ? link('停止', () => post(`agent/batch/${it.id}/stop`).then(refresh).catch(fail)) : null,
        it.convo ? link('对话', () => { win.minimize(); onOpen(it.host, it.convo); }) : null),
      h('pre', null, it.reply || (live ? '还没有回复。' : '（没有回复）')));
  }

  function renderLog() {
    const running = batches.some((b) => b.items.some((it) => it.start && !it.end));
    const key = JSON.stringify(batches) + (running ? Math.floor(Date.now() / POLL_MS) : '');
    if (key === shown || (log.contains(document.activeElement) && !getSelection().isCollapsed)) return;
    shown = key;
    const el = document.activeElement;
    const at = log.contains(el) ? [...log.querySelectorAll('summary, button')].indexOf(el) : -1;
    const tops = [...log.querySelectorAll('pre')].map((x) => x.scrollTop);
    const top = log.scrollTop;
    mount(log, batches.length ? batches.map((b) => h('section', null,
      h('div', { class: 'bm-head' }, h('span', { class: 'hint' }, clock(b.at)), h('span', { class: 'mg-text', title: b.text }, b.text.split('\n')[0]),
        h('span', { class: 'hint' }, `完成 ${b.items.filter((it) => it.state === 'done').length} / ${b.items.length}`)),
      b.items.map(itemRow))) : h('p', { class: 'muted bm-empty' }, '发出去之后，每台的进度和回复显示在这里。'));
    log.scrollTop = top;
    log.querySelectorAll('pre').forEach((x, i) => { x.scrollTop = tops[i] || 0; });
    const again = at >= 0 && log.querySelectorAll('summary, button')[at];
    if (again) again.focus();
  }

  async function refresh() {
    try {
      ({ batches } = await get('agent/batch', win.signal));
      renderLog();
    } catch (err) {
      fail(err);
    }
  }

  async function reload() {
    try {
      ({ hosts, folders } = await get('hosts', win.signal));
      for (const id of [...picked]) if (!hosts.some((x) => x.id === id)) picked.delete(id);
      renderTree();
    } catch (err) {
      fail(err);
    }
  }

  const mode = (value, label) => h('label', { class: 'set-choice' },
    h('input', { type: 'radio', name: 'batch-mode', checked: fresh === value, onchange: () => { fresh = value; } }), label);
  const form = h('form', {
    class: 'bm-form',
    onsubmit: async (e) => {
      e.preventDefault();
      if (send.disabled) return;
      send.disabled = true;
      try {
        const { bound } = await post('agent/batch', { ids: hosts.filter((x) => picked.has(x.id)).map((x) => x.id), text: text.value, fresh });
        draft = '';
        text.value = '';
        mount(msg);
        // open tabs on these servers get their Agent page
        for (const id of bound) window.dispatchEvent(new CustomEvent('hostsaved', { detail: { id, agent: true } }));
        window.dispatchEvent(new Event('batchsent'));
        await refresh();
      } catch (err) {
        fail(err);
      }
      await reload();
    },
  },
  h('label', { class: 'field' }, h('span', { class: 'field-label' }, '消息'), text),
  h('div', { class: 'bm-send' },
    h('div', { role: 'radiogroup', 'aria-label': '发到哪个对话' }, mode(true, '新开对话'), mode(false, '接着最近的对话')),
    h('span', { class: 'spacer' }), note, send));
  text.addEventListener('keydown', (e) => {
    if (e.key !== 'Enter' || !(e.ctrlKey || e.metaKey)) return;
    e.preventDefault();
    form.requestSubmit(send);
  });

  win.show(h('div', { class: 'bm' },
    h('div', { class: 'bm-side' },
      h('div', { class: 'bm-tools' }, h('label', null, all, '全选'), search), tree, h('div', { class: 'bm-foot' }, count)),
    h('div', { class: 'bm-main' }, form, msg, log)));
  reload().then(() => text.focus());
  refresh();
  const timer = setInterval(() => { if (!document.hidden && log.offsetParent) refresh(); }, POLL_MS);
  window.addEventListener('hostsaved', reload, { signal: win.signal });
  win.signal.addEventListener('abort', () => clearInterval(timer));
}
