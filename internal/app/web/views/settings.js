import { h, mount, errorBox, field } from '../lib/dom.js';
import { get, post, put } from '../lib/api.js';
import { prefs, loadPrefs, setPrefs } from '../lib/prefs.js';
import { autoRouteSection } from './autoroute.js';
import { mcpSection } from './mcp.js';

const THEMES = [['system', '跟随系统'], ['dark', '黑色'], ['light', '白色']];

export async function settingsView(ctx) {
  await loadPrefs();
  const msg = h('div');
  // change stores a setting; when that fails the controls go back to what
  // is in force
  async function change(next) {
    try {
      await setPrefs(next);
      mount(msg);
    } catch (err) {
      mount(msg, errorBox(err));
    }
    show();
  }

  const themes = THEMES.map(([id, text]) => {
    const radio = h('input', { type: 'radio', name: 'theme', value: id, onchange: () => change({ theme: id }) });
    return { id, radio, el: h('label', { class: 'set-choice' }, radio, text) };
  });
  const confirmClose = h('input', { type: 'checkbox', onchange: () => change({ confirm_close: confirmClose.checked }) });
  const reconnect = h('input', { type: 'checkbox', onchange: () => change({ reconnect: reconnect.checked }) });
  const agentTerminal = h('input', { type: 'checkbox', 'aria-describedby': 'agent-terminal-hint', onchange: () => change({ agent_terminal: agentTerminal.checked }) });
  const limit = h('input', {
    type: 'number', min: '0', max: '1440', step: '1', required: true, class: 'set-num',
    onchange: () => (limit.reportValidity() ? change({ reconnect_min: Number(limit.value) }) : show()),
  });

  function show() {
    for (const t of themes) t.radio.checked = t.id === prefs.theme;
    confirmClose.checked = prefs.confirm_close;
    reconnect.checked = prefs.reconnect;
    limit.value = String(prefs.reconnect_min);
    limit.disabled = !prefs.reconnect;
    agentTerminal.checked = prefs.agent_terminal;
  }
  show();
  // they can change elsewhere too (以后不再提示)
  window.addEventListener('prefschange', show, { signal: ctx.signal });

  ctx.show(
    h('section', { class: 'set-group' }, h('h3', null, '外观'),
      h('div', { class: 'set-row', role: 'radiogroup', 'aria-label': '主题' }, h('span', { class: 'set-name' }, '主题'), themes.map((t) => t.el))),
    h('section', { class: 'set-group' }, h('h3', null, '终端'),
      h('label', { class: 'set-row' }, confirmClose, '关闭终端标签前先提示'),
      h('label', { class: 'set-row' }, reconnect, 'SSH 断开后自动尝试重连'),
      h('label', { class: 'set-row set-sub' }, '重连时间上限', limit, '分钟', h('span', { class: 'hint' }, '超过就停下，0 = 不限'))),
    msg, autoRouteSection(ctx.signal),
    h('section', { class: 'set-group' }, h('h3', null, 'Agent'),
      h('label', { class: 'set-row' }, agentTerminal, '在上面的终端里执行命令，看得到过程'),
      h('p', { class: 'hint set-hint', id: 'agent-terminal-hint' }, '关掉后在后台执行，终端里看不到。没开终端，或终端里正跑着别的程序时，也会自动改在后台执行。'),
      await agentForm(ctx.signal)),
    await mcpSection(ctx.signal),
    h('section', { class: 'set-group' }, h('h3', null, '修改登录密码'), passwordForm()));
}

// agentForm sets the folder that holds every server's agent folder.
async function agentForm(signal) {
  let { root } = await get('agent/settings', signal);
  const dir = h('input', { class: 'mono', value: root, required: true, autocomplete: 'off', spellcheck: 'false', 'aria-describedby': 'agent-root-hint' });
  const msg = h('div', { role: 'status' });
  const ok = h('button', { type: 'submit' }, '保存');
  return h('form', {
    onsubmit: async (e) => {
      e.preventDefault();
      ok.disabled = true;
      mount(msg, h('p', { class: 'muted' }, '处理中…'));
      try {
        const r = await put('agent/settings', { root: dir.value });
        root = r.root;
        dir.value = root;
        mount(msg, h('div', { class: 'notice' }, r.moved ? `已保存，${r.moved} 个文件夹连同对话搬过去了。` : '已保存。'));
      } catch (err) {
        mount(msg, errorBox(err));
      } finally {
        ok.disabled = false;
      }
    },
  },
  h('label', { class: 'field' }, h('span', { class: 'field-label' }, '母目录'), h('div', { class: 'agent-root' }, dir, ok)),
  msg,
  h('p', { class: 'hint', id: 'agent-root-hint' }, '每台绑定了 Agent 的服务器在这里有一个子文件夹。换目录时，已有的文件夹和对话会一起搬过去，正在跑的 omp 会先停下。在母目录里放一个 AGENTS.md，里面的要求对所有服务器都有效。'));
}

function passwordForm() {
  const input = (complete) => h('input', { type: 'password', required: true, autocomplete: complete });
  const current = input('current-password');
  const next = input('new-password');
  const again = input('new-password');
  const msg = h('div');
  const ok = h('button', { type: 'submit', class: 'primary' }, '修改密码');
  const form = h('form', {
    onsubmit: async (e) => {
      e.preventDefault();
      if (next.value !== again.value) {
        mount(msg, errorBox({ message: '两次输入的新密码不一样' }));
        return;
      }
      ok.disabled = true;
      try {
        await post('settings/password', { current: current.value, new: next.value });
        form.reset();
        mount(msg, h('div', { class: 'notice' }, '密码已修改，其它地方的登录都已失效。'));
      } catch (err) {
        mount(msg, errorBox(err));
      } finally {
        ok.disabled = false;
      }
    },
  }, field('当前密码', current), field('新密码', next, '至少 8 个字符'), field('再输入一次', again), msg, ok);
  return form;
}
