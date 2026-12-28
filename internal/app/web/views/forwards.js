import { h, mount, errorBox, loading, empty, table, field } from '../lib/dom.js';
import { get, post, put, del, isAbort } from '../lib/api.js';
import { openDialog, confirmDialog, copyText } from '../lib/dialog.js';
import { addrOf } from '../lib/hostform.js';
import { fmtClock } from '../lib/format.js';

// Port forwards and the machines joined with kshell-client. Both ends of a
// forward are nodes: 'kshell', 'h<server id>' or 'c<client id>'.

const STATUS = { off: ['已停止', ''], starting: ['启动中', 'warn'], waiting: ['等客户端上线', 'warn'], on: ['运行中', 'on'], error: ['出错，重试中', 'bad'] };
const RELEASES = 'https://github.com/kinako404/kshell/releases/latest';
const SYSTEMS = [['windows-amd64.exe', 'Windows x64'], ['windows-arm64.exe', 'Windows ARM'], ['linux-amd64', 'Linux x64'], ['linux-arm64', 'Linux ARM64'], ['linux-armv7', 'Linux ARMv7（32 位）']];

export async function forwardsView(ctx) {
  ctx.show(loading());
  let hosts = [];
  let clients = [];
  const msg = h('div');
  const box = h('div', { class: 'card' });
  const clientBox = h('div', { class: 'card' });

  async function reload() {
    try {
      const [f, x] = await Promise.all([get('forwards', ctx.signal), get('hosts', ctx.signal)]);
      hosts = x.hosts;
      clients = f.clients;
      render(f.forwards);
      mount(msg);
    } catch (err) {
      if (!isAbort(err)) mount(msg, errorBox(err));
    }
  }

  const nodeName = (node) => {
    if (node === 'kshell') return 'kshell 本机';
    const x = (node[0] === 'h' ? hosts : clients).find((v) => v.id === Number(node.slice(1)));
    return x ? x.name : '?';
  };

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

  function removeClient(c) {
    confirmDialog({
      title: '删除客户端',
      message: h('p', null, `删除 ${c.name}？它会马上断开，令牌作废，用到它的转发也一起删除。`),
      confirmText: '删除',
      danger: true,
      run: async () => {
        await del(`clients/${c.id}`);
        await reload();
      },
    });
  }

  function render(list) {
    mount(box, list.length ? table([
      { title: '入口', cell: (f) => [nodeName(f.src), h('div', { class: 'mono' }, f.listen)] },
      { title: '出口', cell: (f) => [nodeName(f.dst), h('div', { class: 'mono' }, f.socks ? 'SOCKS5 代理' : f.target)] },
      { title: '状态', cell: (f) => [h('span', { class: `badge ${STATUS[f.status][1]}` }, STATUS[f.status][0]),
        f.conns ? h('span', { class: 'hint' }, ` ${f.conns} 个连接`) : null,
        f.err ? h('div', { class: 'cost-bad' }, f.err) : null] },
      { title: '备注', cell: (f) => f.note },
      { title: '', class: 'num', cell: (f) => [
        h('button', { type: 'button', class: 'small', onclick: () => toggle(f) }, f.enabled ? '停止' : '启动'), ' ',
        h('button', { type: 'button', class: 'small danger', onclick: () => remove(f) }, '删除')] },
    ], list) : empty('还没有端口转发。'));
    mount(clientBox, clients.length ? table([
      { title: '名称', cell: (c) => [h('span', { class: `term-dot ${c.online ? 'on' : ''}` }), ' ', c.name] },
      { title: '状态', cell: (c) => (c.online ? `在线 · ${c.ip}` : c.last_seen ? `离线 · 上次 ${fmtClock(c.last_seen)}` : '还没连过') },
      { title: '机器', cell: (c) => (c.info ? [c.info.host, h('div', { class: 'hint' }, `${c.info.os} · ${c.info.version}${c.info.lan ? ' · 允许访问它的内网' : ''}`)] : '') },
      { title: '', class: 'num', cell: (c) => h('button', { type: 'button', class: 'small danger', onclick: () => removeClient(c) }, '删除') },
    ], clients) : empty('还没有客户端。在自己的电脑上运行客户端，就能把服务器内网的端口开到电脑上。'));
  }

  // showToken gives the command to run; the token cannot be seen again.
  function showToken(name, token) {
    const d = openDialog({ title: `${name} 的连接命令`, icon: '💻', wide: true });
    const sys = h('select', null, SYSTEMS.map(([v, t]) => h('option', { value: v }, t)));
    const lan = h('input', { type: 'checkbox' });
    const link = h('a', { target: '_blank', rel: 'noopener' });
    const cmd = h('pre', { class: 'mono link-cmd' });
    const status = h('div', { role: 'status' });
    const how = h('p');
    const show = () => {
      const file = `kshell-client-${sys.value}`;
      const url = `${location.origin}${location.pathname.replace(/\/$/, '')}`;
      link.href = `${RELEASES}/download/${file}`;
      link.textContent = `下载 ${file}`;
      how.textContent = sys.value.startsWith('windows')
        ? '2. 双击打开，把下面整条命令贴进“令牌”框，点“连接”。也可以直接在终端里运行它：'
        : '2. 在下载的文件夹里打开终端，运行下面的命令。有桌面的话，不带参数运行会打开窗口，把整条命令贴进“令牌”框：';
      const run = `${lan.checked ? '-lan ' : ''}${url} ${token}`;
      cmd.textContent = sys.value.startsWith('windows') ? `.\\${file} ${run}` : `chmod +x ${file}\n./${file} ${run}`;
    };
    sys.addEventListener('change', show);
    lan.addEventListener('change', show);
    show();
    mount(d.body,
      field('这台电脑的系统', sys), h('p', null, '1. ', link),
      how, cmd,
      h('label', { class: 'set-row' }, lan, '允许面板通过它访问它能连到的地址（当出口用时才要勾）'),
      h('p', { class: 'hint' }, '令牌只显示这一次，一个令牌给一台机器用。不要发给别人。要经过 SOCKS5 或 HTTP 代理时，在窗口里选，或者在命令里加 -proxy socks5://地址:端口。'), status,
      h('div', { class: 'toolbar end' },
        h('button', { type: 'button', onclick: () => copyText(cmd.textContent).then(() => mount(status, h('p', { class: 'hint' }, '已复制')), (err) => mount(status, errorBox(err))) }, '复制命令'),
        h('button', { type: 'button', class: 'primary', onclick: d.close }, '完成')));
  }

  function addClient() {
    const d = openDialog({ title: '添加客户端', icon: '💻' });
    const name = h('input', { required: true, maxlength: '60', placeholder: '我的电脑', autocomplete: 'off' });
    const err = h('div');
    const ok = h('button', { type: 'submit', class: 'primary' }, '生成令牌');
    mount(d.body, h('form', {
      onsubmit: async (e) => {
        e.preventDefault();
        ok.disabled = true;
        try {
          const { token } = await post('clients', { name: name.value });
          d.close();
          showToken(name.value.trim(), token);
          await reload();
        } catch (e2) {
          ok.disabled = false;
          mount(err, errorBox(e2));
        }
      },
    }, field('名称', name), err,
    h('div', { class: 'toolbar end' }, h('button', { type: 'button', onclick: d.close }, '取消'), ok)));
    name.focus();
  }

  function add() {
    const d = openDialog({ title: '添加端口转发', icon: '🔀', wide: true });
    const nodes = () => [h('option', { value: 'kshell' }, 'kshell 本机'),
      clients.length ? h('optgroup', { label: '客户端' }, clients.map((c) => h('option', { value: `c${c.id}` }, `${c.name}${c.online ? '' : '（离线）'}`))) : null,
      hosts.length ? h('optgroup', { label: '服务器' }, hosts.map((x) => h('option', { value: `h${x.id}` }, `${x.name}（${addrOf(x)}）`))) : null];
    const src = h('select', null, nodes());
    const dst = h('select', null, nodes());
    const first = clients.find((c) => c.online) || clients[0];
    if (first) src.value = `c${first.id}`;
    if (hosts.length) dst.value = `h${hosts[0].id}`;
    const kind = h('select', null, h('option', { value: 'tcp' }, '一个固定的地址'), h('option', { value: 'socks' }, '任意地址（SOCKS5 代理）'));
    const listen = h('input', { required: true, placeholder: '8080 或 127.0.0.1:8080', autocomplete: 'off' });
    const target = h('input', { placeholder: '127.0.0.1:3306', autocomplete: 'off' });
    const note = h('input', { maxlength: '200', autocomplete: 'off' });
    const targetField = field('目标地址', target, '从出口那台机器看到的地址');
    const hint = h('p', { class: 'hint' });
    const err = h('div');
    const ok = h('button', { type: 'submit', class: 'primary' }, '添加并启动');
    const show = () => {
      const socks = kind.value === 'socks';
      targetField.hidden = socks;
      target.required = !socks;
      const out = dst.value[0] === 'c' && clients.find((c) => `c${c.id}` === dst.value);
      hint.textContent = `在「${nodeName(src.value)}」上打开这个端口，连接从「${nodeName(dst.value)}」出去。${out && !(out.info && out.info.lan) ? '出口客户端启动时要加 -lan。' : ''}`;
    };
    for (const el of [src, dst, kind]) el.addEventListener('change', show);
    show();
    mount(d.body, h('form', {
      onsubmit: async (e) => {
        e.preventDefault();
        ok.disabled = true;
        try {
          await post('forwards', { src: src.value, dst: dst.value, socks: kind.value === 'socks', listen: listen.value, target: target.value, note: note.value });
          d.close();
          await reload();
        } catch (e2) {
          ok.disabled = false;
          mount(err, errorBox(e2));
        }
      },
    },
    field('入口：在哪台机器上开端口', src), field('监听端口', listen, '只写端口时用 127.0.0.1，只有那台机器自己能连'),
    field('出口：从哪台机器连过去', dst), field('连到', kind), targetField, hint, field('备注', note), err,
    h('div', { class: 'toolbar end' }, h('button', { type: 'button', onclick: d.close }, '取消'), ok)));
    listen.focus();
  }

  await reload();
  ctx.show(
    h('div', { class: 'toolbar end-top' },
      h('button', { type: 'button', class: 'primary', onclick: add }, '+ 添加转发'),
      h('button', { type: 'button', onclick: addClient }, '+ 添加客户端')),
    msg, box, h('h4', { class: 'fw-title' }, '客户端'), clientBox);
  const timer = setInterval(reload, 3000);
  ctx.signal.addEventListener('abort', () => clearInterval(timer));
}
