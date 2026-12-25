import { h, mount, errorBox } from '../lib/dom.js';
import { get, post, put } from '../lib/api.js';
import { confirmDialog, copyText } from '../lib/dialog.js';

// MCP for agents outside kshell: one switch, one token, and the text to
// paste into each client.

const json = (server) => JSON.stringify({ mcpServers: { kshell: server } }, null, 2);

// calls can take as long as run's own limit, an hour
const CLIENTS = [
  { id: 'kimi', name: 'Kimi Code', where: '写进 ~/.kimi-code/mcp.json',
    text: (url, auth) => json({ url, headers: { Authorization: auth }, toolTimeoutMs: 3660000 }) },
  { id: 'claude', name: 'Claude Code', where: '在终端里执行',
    text: (url, auth) => `claude mcp add --scope user --transport http kshell '${url}' --header 'Authorization: ${auth}'` },
  { id: 'codex', name: 'Codex', where: '加到 ~/.codex/config.toml 末尾',
    text: (url, auth) => `[mcp_servers.kshell]\nurl = "${url}"\nhttp_headers = { Authorization = "${auth}" }\ntool_timeout_sec = 3660` },
  { id: 'omp', name: 'omp', where: '写进 ~/.omp/agent/mcp.json',
    text: (url, auth) => json({ type: 'http', url, headers: { Authorization: auth }, timeout: 3660000 }) },
];

export async function mcpSection(signal) {
  let state = await get('mcp', signal);
  let client = CLIENTS[0];
  const url = new URL('mcp', location.origin + location.pathname).href;
  const msg = h('div', { role: 'status' });
  const code = h('pre', { class: 'mono mcp-code', tabindex: '0', 'aria-label': '配置内容' });
  const where = h('span', { class: 'hint' });
  const pick = h('select', { 'aria-label': 'agent', onchange: () => { client = CLIENTS.find((c) => c.id === pick.value); show(); } },
    CLIENTS.map((c) => h('option', { value: c.id }, c.name)));
  const on = h('input', { type: 'checkbox', 'aria-describedby': 'mcp-hint', onchange: () => run(() => put('mcp', { enabled: on.checked })) });
  const body = h('div', { class: 'mcp-body' },
    h('div', { class: 'set-row' }, pick, where),
    code,
    h('div', { class: 'set-row' },
      h('button', { type: 'button', class: 'small', onclick: copy }, '复制'),
      h('button', { type: 'button', class: 'small', onclick: reset }, '换一个令牌')),
    h('p', { class: 'hint' }, '地址用的是你现在打开网页的这个，agent 那台机器连不到的话，换成它能连到的。'));

  function show() {
    on.checked = state.enabled;
    body.hidden = !state.enabled;
    where.textContent = client.where;
    code.textContent = state.enabled ? client.text(url, 'Bearer ' + state.token) : '';
  }

  async function run(change, done) {
    try {
      state = await change();
      mount(msg, done ? h('div', { class: 'notice' }, done) : null);
    } catch (err) {
      mount(msg, errorBox(err));
    }
    show();
  }

  async function copy() {
    try {
      await copyText(code.textContent);
      mount(msg, h('div', { class: 'notice' }, '已复制。'));
    } catch (err) {
      mount(msg, errorBox(err));
    }
  }

  function reset() {
    confirmDialog({
      title: '换一个令牌',
      message: h('p', null, '旧令牌马上失效，已经配好的 agent 都要换成新的。'),
      confirmText: '换掉',
      run: () => run(() => post('mcp/token'), '已换成新令牌。'),
    });
  }

  show();
  return h('section', { class: 'set-group' }, h('h3', null, 'MCP'),
    h('label', { class: 'set-row' }, on, '让其它 agent 使用这里的服务器'),
    h('p', { class: 'hint set-hint', id: 'mcp-hint' }, '开启后，拿到令牌的 agent 能看到服务器列表，并在所有服务器上执行命令、传文件，权限和你保存的登录账号一样。密码和密钥不会给它。'),
    body, msg);
}
