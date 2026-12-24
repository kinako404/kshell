import { h, mount, errorBox, loading, empty, table, field } from '../lib/dom.js';
import { get, post, put, del, isAbort } from '../lib/api.js';
import { openDialog, confirmDialog } from '../lib/dialog.js';

// Saved SOCKS5 and HTTP proxies, for servers to be reached through.

export const PROXIES_WINDOW = { id: 'proxies', icon: '🌐', width: 760, height: 420 };
export const PROXY_KINDS = { socks5: 'SOCKS5', http: 'HTTP' };
export const proxyAddr = (p) => `${p.host.includes(':') ? `[${p.host}]` : p.host}:${p.port}`;

const PORTS = { socks5: 1080, http: 8080 };

export async function proxiesView(ctx) {
  ctx.show(loading());
  const msg = h('div');
  const box = h('div');

  async function reload() {
    try {
      render((await get('proxies', ctx.signal)).proxies);
      mount(msg);
    } catch (err) {
      if (!isAbort(err)) mount(msg, errorBox(err));
    }
  }

  function render(list) {
    mount(box, list.length ? table([
      { title: '名称', class: 'strong', cell: (p) => p.name },
      { title: '类型', cell: (p) => PROXY_KINDS[p.kind] },
      { title: '地址', class: 'mono', cell: proxyAddr },
      { title: '用户名', cell: (p) => p.user || h('span', { class: 'muted' }, '无需登录') },
      { title: '', class: 'num', cell: (p) => [
        h('button', { type: 'button', class: 'small', onclick: () => edit(p) }, '编辑'), ' ',
        h('button', { type: 'button', class: 'small danger', onclick: () => remove(p) }, '删除')] },
    ], list) : empty('还没有代理。'));
  }

  function remove(p) {
    confirmDialog({
      title: '删除代理',
      message: h('p', null, `删除代理“${p.name}”？`),
      confirmText: '删除',
      danger: true,
      run: async () => {
        await del(`proxies/${p.id}`);
        window.dispatchEvent(new Event('proxieschange'));
        await reload();
      },
    });
  }

  function edit(old) {
    const kind0 = old ? old.kind : ctx.kind || 'socks5';
    const d = openDialog({ title: old ? `编辑代理 - ${old.name}` : '添加代理', icon: '🌐' });
    const input = (value, attrs) => h('input', { value: String(value), autocomplete: 'off', spellcheck: 'false', ...attrs });
    const kind = h('select', null, Object.entries(PROXY_KINDS).map(([k, text]) => h('option', { value: k, selected: k === kind0 }, text)));
    const name = input(old ? old.name : '', { maxlength: '60', placeholder: '不填就用地址' });
    const host = input(old ? old.host : '', { required: true, placeholder: 'IP 或域名' });
    const port = input(old ? old.port : PORTS[kind0], { type: 'number', min: '1', max: '65535', required: true });
    const user = input(old ? old.user : '', { placeholder: '不需要登录就留空' });
    const password = input('', { type: 'password', autocomplete: 'new-password', placeholder: old && old.has_password ? '已保存，不改就留空' : '' });
    // the usual port follows the kind until another one is typed
    kind.addEventListener('change', () => { if (Object.values(PORTS).includes(Number(port.value))) port.value = String(PORTS[kind.value]); });
    const err = h('div');
    const ok = h('button', { type: 'submit', class: 'primary' }, '保存');
    mount(d.body, h('form', {
      onsubmit: async (e) => {
        e.preventDefault();
        ok.disabled = true;
        const body = { kind: kind.value, name: name.value, host: host.value, port: Number(port.value), user: user.value, password: password.value === '' ? undefined : password.value };
        try {
          await (old ? put(`proxies/${old.id}`, body) : post('proxies', body));
          d.close();
          window.dispatchEvent(new Event('proxieschange'));
          await reload();
        } catch (e2) {
          ok.disabled = false;
          mount(err, errorBox(e2));
        }
      },
    },
    h('div', { class: 'host-form' }, field('类型', kind), field('名称', name), field('地址', host), field('端口', port), field('用户名', user), field('密码', password)),
    err,
    h('div', { class: 'toolbar end' }, h('button', { type: 'button', onclick: d.close }, '取消'), ok)));
    host.focus();
  }

  await reload();
  ctx.show(
    h('div', { class: 'toolbar end-top' }, h('button', { type: 'button', class: 'primary', onclick: () => edit(null) }, '+ 添加代理')),
    msg, box);
}
