import { h, mount, errorBox, field } from './dom.js';
import { get, post, put } from './api.js';
import { openDialog } from './dialog.js';
import { openWindow } from './window.js';
import { tagInput, allTags } from './tags.js';
import { keysView, KEYS_WINDOW } from '../views/keys.js';
import { proxiesView, proxyAddr, PROXIES_WINDOW, PROXY_KINDS } from '../views/proxies.js';

export const addrOf = (x) => `${x.user}@${x.host.includes(':') ? `[${x.host}]` : x.host}${x.port === 22 ? '' : ':' + x.port}`;

// hostFilter turns what is in a search box into a test for one of hosts: every
// word has to be found. #word asks for that tag, or while no server has it (it
// is still being typed) for tags starting with it.
export function hostFilter(hosts, text) {
  const known = new Set(allTags(hosts).map((t) => t.toLowerCase()));
  const tests = text.toLowerCase().replaceAll('＃', '#').split(/\s+/).filter(Boolean).map((w) => {
    if (w[0] !== '#') return (x) => `${x.name} ${addrOf(x)} ${x.tags.join(' ')} ${x.note}`.toLowerCase().includes(w);
    const tag = w.slice(1);
    return (x) => x.tags.some((t) => (known.has(tag) ? t.toLowerCase() === tag : t.toLowerCase().startsWith(tag)));
  });
  return (x) => tests.every((ok) => ok(x));
}

// folderOptions lists the folders as <option>s, indented by depth.
function folderOptions(folders, current) {
  const out = [h('option', { value: '0' }, '（最外层）')];
  const walk = (parent, depth) => {
    for (const f of folders.filter((x) => x.parent_id === parent)) {
      out.push(h('option', { value: String(f.id), selected: f.id === current }, '\u3000'.repeat(depth) + f.name));
      walk(f.id, depth + 1);
    }
  };
  walk(0, 0);
  return out;
}

// openHostDialog adds a server to folderId, edits old, or (copy) starts a new
// one from old's settings. onSaved(host) runs after it is stored.
export async function openHostDialog({ old, copy, hosts, folders, folderId = 0, onSaved }) {
  let [{ keys }, { proxies }, route, { root }] = await Promise.all([get('keys'), get('proxies'), get('autoroute'), get('agent/settings')]);
  const editing = old && !copy;
  const v = old || { name: '', folder_id: folderId, host: '', port: 22, user: 'root', auth: 'password', key_id: 0, jump_id: 0, tags: [], note: '' };
  const d = openDialog({ title: editing ? `编辑服务器 - ${v.name}` : '添加服务器', icon: '🖥️', wide: true });
  const input = (value, attrs) => h('input', { value: String(value), autocomplete: 'off', spellcheck: 'false', ...attrs });

  const name = input(copy ? `${v.name} 副本` : v.name, { maxlength: '60', placeholder: '不填就用地址' });
  const folder = h('select', null, folderOptions(folders, v.folder_id));
  const host = input(v.host, { required: true, placeholder: 'IP 或域名' });
  const port = input(v.port, { type: 'number', min: '1', max: '65535', required: true });
  const user = input(v.user, { required: true });
  const auth = h('select', null,
    h('option', { value: 'password', selected: v.auth === 'password' }, '密码'),
    h('option', { value: 'key', selected: v.auth === 'key' }, '密钥'));
  const keepPassword = editing && v.has_password;
  const password = input('', { type: 'password', autocomplete: 'new-password', placeholder: keepPassword ? '已保存，不改就留空' : '' });
  const key = h('select');
  const fillKeys = () => {
    const now = Number(key.value) || v.key_id;
    mount(key, keys.length ? null : h('option', { value: '0' }, '还没有密钥'),
      keys.map((k) => h('option', { value: String(k.id), selected: k.id === now }, k.name)));
  };
  fillKeys();
  const manageKeys = h('button', {
    type: 'button', class: 'link small',
    onclick: () => openWindow('密钥', keysView, {
      ...KEYS_WINDOW,
      onClosed: async () => {
        ({ keys } = await get('keys').catch(() => ({ keys })));
        fillKeys();
      },
    }),
  }, '导入或生成密钥…');

  // how to get there: by the region rules in the settings (auto), straight,
  // through another server, or through a proxy;
  // the second box lists what there is of the chosen kind
  const viaProxy = proxies.find((p) => p.id === v.proxy_id);
  const viaNow = v.jump_id ? 'ssh' : viaProxy ? viaProxy.kind : v.direct ? 'direct' : 'auto';
  const via = h('select', null, [['auto', '自动（傻瓜跳板）'], ['direct', '直接连接'], ['ssh', 'SSH'], ...Object.entries(PROXY_KINDS)]
    .map(([k, text]) => h('option', { value: k, selected: k === viaNow }, text)));
  const hop = h('select', { 'aria-label': '跳板' });
  const manageProxies = h('button', {
    type: 'button', class: 'link small',
    onclick: () => openWindow('代理', (win) => proxiesView(Object.assign(win, { kind: via.value })), {
      ...PROXIES_WINDOW,
      onClosed: async () => {
        const before = new Set(proxies.map((p) => p.id));
        ({ proxies } = await get('proxies').catch(() => ({ proxies })));
        const added = proxies.find((p) => !before.has(p.id) && p.kind === via.value);
        fillHops(added ? added.id : Number(hop.value));
      },
    }),
  }, '添加或管理代理…');
  function fillHops(current) {
    const list = via.value === 'ssh'
      ? hosts.filter((x) => !editing || x.id !== v.id).map((x) => [x.id, `${x.name}（${addrOf(x)}）`])
      : proxies.filter((p) => p.kind === via.value).map((p) => [p.id, p.name === proxyAddr(p) ? p.name : `${p.name}（${proxyAddr(p)}）`]);
    const none = via.value === 'ssh' ? '没有别的服务器可选' : '还没有这种代理';
    const fixed = { auto: route.enabled ? '按设置里的地区规则' : '还没开启，现在等于直接连接', direct: '不经过跳板' }[via.value];
    hop.disabled = Boolean(fixed);
    hop.required = !fixed;
    mount(hop, fixed ? h('option', { value: '' }, fixed) : !list.length ? h('option', { value: '' }, none) : null,
      list.map(([id, text]) => h('option', { value: String(id), selected: id === current }, text)));
    manageProxies.hidden = !(via.value in PROXY_KINDS);
  }
  via.addEventListener('change', () => fillHops(0));
  fillHops(v.jump_id || v.proxy_id || 0);
  const agent = h('input', { type: 'checkbox', checked: Boolean(v.agent), 'aria-describedby': 'agent-hint' });
  const agentDir = editing && v.agent_dir ? `${root}/${v.agent_dir}` : `${root}/ 下它自己的文件夹里`;
  const tags = tagInput(v.tags, hosts);
  const note = h('textarea', { rows: '2', maxlength: '500' });
  note.value = v.note;

  const passwordField = field('密码', password);
  const keyField = h('div', { class: 'key-field' }, field('密钥', key), manageKeys);
  const showAuth = () => {
    passwordField.hidden = auth.value !== 'password';
    keyField.hidden = auth.value !== 'key';
  };
  auth.addEventListener('change', showAuth);
  showAuth();

  const body = () => ({
    id: editing ? v.id : 0,
    name: name.value,
    folder_id: Number(folder.value),
    host: host.value,
    port: Number(port.value),
    user: user.value,
    auth: auth.value,
    password: password.value === '' ? undefined : password.value,
    key_id: auth.value === 'key' ? Number(key.value) || 0 : 0,
    jump_id: via.value === 'ssh' ? Number(hop.value) : 0,
    proxy_id: via.value in PROXY_KINDS ? Number(hop.value) : 0,
    direct: via.value === 'direct',
    agent: agent.checked,
    tags: tags.value(),
    note: note.value,
  });

  const msg = h('div');
  const save = h('button', { type: 'submit', class: 'primary' }, '保存');
  const test = h('button', {
    type: 'button',
    onclick: async () => {
      if (!form.reportValidity()) return;
      test.disabled = true;
      mount(msg, h('p', { class: 'muted' }, '连接中…'));
      try {
        const r = await post('hosts/test', body());
        mount(msg, r.ok
          ? h('div', { class: 'notice' }, `连接成功，用时 ${r.ms} ms`, h('div', { class: 'hint mono' }, `${r.server} · ${r.fingerprint}`))
          : errorBox({ message: r.error }));
      } catch (err) {
        mount(msg, errorBox(err));
      } finally {
        test.disabled = false;
      }
    },
  }, '测试连接');
  const form = h('form', {
    onsubmit: async (e) => {
      e.preventDefault();
      save.disabled = true;
      try {
        const r = editing ? await put(`hosts/${v.id}`, body()) : await post('hosts', body());
        d.close();
        window.dispatchEvent(new CustomEvent('hostsaved', { detail: r.host }));
        onSaved(r.host);
      } catch (err) {
        save.disabled = false;
        mount(msg, errorBox(err));
      }
    },
  },
  h('div', { class: 'host-form' },
    field('名称', name), field('文件夹', folder),
    field('地址', host), field('端口', port),
    field('用户名', user), field('登录方式', auth)),
  passwordField, keyField,
  h('div', { class: 'host-form' }, field('跳板方式', via), field('跳板', hop)),
  h('div', { class: 'hop-link' }, manageProxies),
  h('div', { class: 'agent-set' },
    h('label', { class: 'set-row' }, agent, '开启绑定 Agent（omp）'),
    h('p', { class: 'hint', id: 'agent-hint' }, `连接后，下方面板多一个 Agent 页。它的对话和配套文件放在 ${agentDir}`)),
  h('div', { class: 'tag-field' }, field('标签', tags.input), tags.picks),
  field('备注', note),
  msg,
  h('div', { class: 'toolbar end' }, test, h('span', { class: 'spacer' }),
    h('button', { type: 'button', onclick: d.close }, '取消'), save));
  mount(d.body, form);
  host.focus();
}
