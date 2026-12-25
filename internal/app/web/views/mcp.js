import { h, mount, errorBox } from '../lib/dom.js';
import { get, post, put, del, isAbort } from '../lib/api.js';
import { confirmDialog, copyText } from '../lib/dialog.js';
import { expiryText } from '../lib/mcpcode.js';
import { fmtAgo } from '../lib/format.js';

// MCP for agents outside kshell: one switch, one token, the text to paste
// into each client, and the codes that say which servers an agent may use.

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
  const codes = h('div', { class: 'mcp-codes' });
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
    h('p', { class: 'hint' }, '地址用的是你现在打开网页的这个，agent 那台机器连不到的话，换成它能连到的。'),
    h('div', { class: 'set-row' }, h('b', null, '口令'), h('span', { class: 'hint' }, '在连接管理器里右键服务器或文件夹来生成')),
    codes);

  function show() {
    on.checked = state.enabled;
    body.hidden = !state.enabled;
    where.textContent = client.where;
    code.textContent = state.enabled ? client.text(url, 'Bearer ' + state.token) : '';
  }

  async function loadCodes() {
    try {
      const [{ codes: list }, { hosts, folders }] = await Promise.all([get('mcp/codes', signal), get('hosts', signal)]);
      const nameOf = (c) => (c.host_id ? hosts.find((x) => x.id === c.host_id)?.name
        : c.folder_id ? `📁 ${folders.find((x) => x.id === c.folder_id)?.name}` : '🌐 全部服务器');
      mount(codes, list.length ? list.map((c) => h('div', { class: 'mcp-codes-row' },
        h('span', { class: 'mg-text' }, nameOf(c)),
        h('span', { class: 'hint' }, expiryText(c.expires)),
        h('span', { class: 'hint' }, c.last_used ? `${fmtAgo(c.last_used)}用过` : '没用过'),
        h('button', { type: 'button', class: 'small danger', 'aria-label': `作废 ${nameOf(c)} 的口令`, onclick: () => run(async () => { await del(`mcp/codes/${c.id}`); await loadCodes(); return state; }) }, '作废')))
        : h('p', { class: 'hint' }, '还没有口令。'));
    } catch (err) {
      if (!isAbort(err)) mount(codes, errorBox(err));
    }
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
  await loadCodes();
  return h('section', { class: 'set-group' }, h('h3', null, 'MCP'),
    h('label', { class: 'set-row' }, on, '让其它 agent 使用这里的服务器'),
    h('p', { class: 'hint set-hint', id: 'mcp-hint' }, '开启后，把配置复制给 agent，再把口令贴进对话，它就能在口令管着的服务器上执行命令、传文件，权限和你保存的登录账号一样。没有口令时什么都看不到。地址、用户名、密码和密钥都不会给它。'),
    body, msg);
}
