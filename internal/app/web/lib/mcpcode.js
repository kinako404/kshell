import { h, mount, errorBox } from './dom.js';
import { get, post, put } from './api.js';
import { openDialog, copyText } from './dialog.js';
import { fmtClock } from './format.js';

// An MCP code stands for one server, one folder or every server. Pasted into
// a conversation, it lets that agent work on just those.

const PERIODS = [[1, '1 小时'], [24, '24 小时'], [24 * 7, '7 天'], [24 * 30, '30 天'], [0, '不过期']];

export const expiryText = (sec) => (sec ? `${fmtClock(sec)} 到期` : '不过期');

// target is {host_id} or {folder_id}, or {} for every server.
export async function mcpCodeDialog(target, name) {
  let { enabled } = await get('mcp');
  const d = openDialog({ title: `MCP 口令 - ${name}`, icon: '🎫' });
  const hours = h('select', null, PERIODS.map(([v, text]) => h('option', { value: String(v), selected: v === 24 }, text)));
  const msg = h('div', { role: 'status' });
  const ok = h('button', { type: 'submit', class: 'primary' });
  const label = () => { ok.textContent = enabled ? '生成并复制' : '打开 MCP，生成并复制'; };

  function done(code, expires, copied) {
    const text = h('input', { class: 'mono', value: code, readonly: true, 'aria-label': 'MCP 口令', onfocus: () => text.select() });
    mount(d.body,
      h('p', null, copied ? '已复制，贴进和 agent 的对话就行。' : '浏览器不让自动复制，请手动复制。'),
      text,
      h('p', { class: 'hint' }, `${expiryText(expires)}。关掉这个窗口后就看不到了，忘了再生成一个。`),
      h('div', { class: 'toolbar end' }, h('button', { type: 'button', class: 'primary', onclick: d.close }, '关闭')));
    text.focus();
  }

  label();
  mount(d.body, h('form', {
    onsubmit: async (e) => {
      e.preventDefault();
      ok.disabled = true;
      try {
        if (!enabled) {
          await put('mcp', { enabled: true });
          enabled = true;
          label();
        }
        const { code, expires } = await post('mcp/codes', { ...target, hours: Number(hours.value) });
        window.dispatchEvent(new Event('mcpchange'));
        done(code, expires, await copyText(code).then(() => true, () => false));
      } catch (err) {
        ok.disabled = false;
        mount(msg, errorBox(err));
      }
    },
  },
  h('p', null, target.host_id ? '把口令贴进对话，那个 agent 就能操作这台服务器。'
    : `把口令贴进对话，那个 agent 就能操作${target.folder_id ? '这个文件夹里的' : ''}所有服务器，以后加进来的也算。`),
  h('p', { class: 'hint' }, '它只看得到名称和备注，看不到地址、用户名和密码。命令的输出不会改动，里面有 IP 的话它看得到。'),
  h('label', { class: 'field' }, h('span', { class: 'field-label' }, '有效期'), hours),
  enabled ? null : h('p', { class: 'hint' }, 'MCP 还没打开。打开后，还要到 设置 → MCP 把配置复制给 agent，口令才能用。'),
  msg,
  h('div', { class: 'toolbar end' }, h('button', { type: 'button', onclick: d.close }, '取消'), ok)));
  ok.focus();
}
