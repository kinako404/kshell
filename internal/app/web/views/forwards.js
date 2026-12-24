import { h, mount, errorBox, loading, empty, table, field } from '../lib/dom.js';
import { get, post, put, del, isAbort } from '../lib/api.js';
import { openDialog, confirmDialog } from '../lib/dialog.js';
import { addrOf } from '../lib/hostform.js';

const KINDS = {
  local: ['本地', '在 kshell 这台机器上开端口，连到服务器那边的地址'],
  remote: ['远程', '在服务器上开端口，连到 kshell 这台机器能访问的地址'],
  dynamic: ['SOCKS5', '在 kshell 这台机器上开一个 SOCKS5 代理，从服务器出去'],
};
const STATUS = { off: ['已停止', ''], starting: ['启动中', 'warn'], on: ['运行中', 'on'], error: ['出错，重试中', 'bad'] };

export async function forwardsView(ctx) {
  ctx.show(loading());
  let hosts = [];
  const msg = h('div');
  const box = h('div', { class: 'card' });

  async function reload() {
    try {
      const [f, x] = await Promise.all([get('forwards', ctx.signal), get('hosts', ctx.signal)]);
      hosts = x.hosts;
      render(f.forwards);
      mount(msg);
    } catch (err) {
      if (!isAbort(err)) mount(msg, errorBox(err));
    }
  }

  async function toggle(f) {
    try {
      await put(`forwards/${f.id}`, { enabled: !f.enabled });
      await reload();
    } catch (err) {
      mount(msg, errorBox(err));
    }
  }

  function remove(f) {
    confirmDialog({
      title: '删除转发',
      message: h('p', null, `删除 ${f.listen} 这条转发？正在用它的连接会断开。`),
      confirmText: '删除',
      danger: true,
      run: async () => {
        await del(`forwards/${f.id}`);
        await reload();
      },
    });
  }

  function render(list) {
    mount(box, list.length ? table([
      { title: '类型', cell: (f) => h('span', { title: KINDS[f.kind][1] }, KINDS[f.kind][0]) },
      { title: '服务器', cell: (f) => (hosts.find((x) => x.id === f.host_id) || { name: '?' }).name },
      { title: '监听', class: 'mono', cell: (f) => `${f.kind === 'remote' ? '服务器 ' : ''}${f.listen}` },
      { title: '连到', class: 'mono', cell: (f) => f.target || '由代理请求决定' },
      { title: '状态', cell: (f) => [h('span', { class: `badge ${STATUS[f.status][1]}` }, STATUS[f.status][0]),
        f.conns ? h('span', { class: 'hint' }, ` ${f.conns} 个连接`) : null,
        f.err ? h('div', { class: 'cost-bad' }, f.err) : null] },
      { title: '备注', cell: (f) => f.note },
      { title: '', class: 'num', cell: (f) => [
        h('button', { type: 'button', class: 'small', onclick: () => toggle(f) }, f.enabled ? '停止' : '启动'), ' ',
        h('button', { type: 'button', class: 'small danger', onclick: () => remove(f) }, '删除')] },
    ], list) : empty('还没有端口转发。'));
  }

  function add() {
    if (!hosts.length) {
      mount(msg, errorBox({ message: '先添加一台服务器' }));
      return;
    }
    const d = openDialog({ title: '添加端口转发', icon: '🔀', wide: true });
    const kind = h('select', null, Object.entries(KINDS).map(([k, [t]]) => h('option', { value: k }, t)));
    const hint = h('p', { class: 'hint' });
    const host = h('select', null, hosts.map((x) => h('option', { value: String(x.id) }, `${x.name}（${addrOf(x)}）`)));
    const listen = h('input', { required: true, placeholder: '8080 或 127.0.0.1:8080', autocomplete: 'off' });
    const target = h('input', { placeholder: '127.0.0.1:3306', autocomplete: 'off' });
    const note = h('input', { maxlength: '200', autocomplete: 'off' });
    const targetField = field('连到', target);
    const err = h('div');
    const ok = h('button', { type: 'submit', class: 'primary' }, '添加并启动');
    const show = () => {
      hint.textContent = KINDS[kind.value][1];
      targetField.hidden = kind.value === 'dynamic';
      target.required = kind.value !== 'dynamic';
    };
    kind.addEventListener('change', show);
    show();
    mount(d.body, h('form', {
      onsubmit: async (e) => {
        e.preventDefault();
        ok.disabled = true;
        try {
          await post('forwards', { kind: kind.value, host_id: Number(host.value), listen: listen.value, target: target.value, note: note.value });
          d.close();
          await reload();
        } catch (e2) {
          ok.disabled = false;
          mount(err, errorBox(e2));
        }
      },
    },
    field('类型', kind), hint, field('服务器', host),
    field('监听', listen, '只写端口时用 127.0.0.1'), targetField, field('备注', note), err,
    h('div', { class: 'toolbar end' }, h('button', { type: 'button', onclick: d.close }, '取消'), ok)));
    listen.focus();
  }

  await reload();
  ctx.show(
    h('div', { class: 'toolbar end-top' },
      h('button', { type: 'button', class: 'primary', onclick: add }, '+ 添加转发')),
    msg, box);
  const timer = setInterval(reload, 3000);
  ctx.signal.addEventListener('abort', () => clearInterval(timer));
}
