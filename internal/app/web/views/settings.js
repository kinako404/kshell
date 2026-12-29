import { h, mount, errorBox, field, loading } from '../lib/dom.js';
import { get, updateSecurity, put, isAbort } from '../lib/api.js';
import { codeInput } from './login.js';
import { securityPage, devicesPage } from './security.js';
import { prefs, loadPrefs, setPrefs } from '../lib/prefs.js';
import { setting, toggle, choice } from '../lib/setting.js';
import { touchChoice, setTouch } from '../lib/touch.js';
import { autoRoutePage } from './autoroute.js';
import { mcpPage } from './mcp.js';

// Keep unfinished edits when switching pages, except for login credentials and device data.

const PAGE_KEY = 'kshell.settingsPage';
const TOUCH = [['auto', '自动'], ['on', '开'], ['off', '关']];
const THEMES = [['system', '跟随系统'], ['dark', '黑色'], ['light', '白色']];

const PAGES = [
  { id: 'general', icon: '🔧', name: '常规', view: generalPage },
  { id: 'route', icon: '🧭', name: '傻瓜跳板', view: autoRoutePage },
  { id: 'agent', icon: '🤖', name: 'Agent', view: agentPage },
  { id: 'mcp', icon: '🔌', name: 'MCP', view: mcpPage },
  { id: 'security', icon: '🛡️', name: '登录安全', view: securityPage, fresh: true },
  { id: 'devices', icon: '💻', name: '登录设备', view: devicesPage, fresh: true },
  { id: 'password', icon: '🔒', name: '登录密码', view: passwordPage, fresh: true },
];

export async function settingsView(ctx) {
  const tabs = PAGES.map((p) => h('button', {
    type: 'button', role: 'tab', id: `set-tab-${p.id}`, class: 'set-tab', onclick: () => open(p),
  }, h('span', { 'aria-hidden': 'true' }, p.icon), p.name));
  const panels = PAGES.map((p) => h('div', { role: 'tabpanel', class: 'set-page', 'aria-labelledby': `set-tab-${p.id}`, hidden: true }));
  const built = new Set();

  async function build(p, body) {
    built.add(p);
    mount(body, loading());
    try {
      mount(body, await p.view(ctx.signal));
    } catch (err) {
      if (isAbort(err)) return;
      built.delete(p); // opening it again tries again
      mount(body, errorBox(err));
    }
  }

  function open(p) {
    PAGES.forEach((x, i) => {
      const on = x === p;
      tabs[i].setAttribute('aria-selected', String(on));
      tabs[i].tabIndex = on ? 0 : -1;
      panels[i].hidden = !on;
      if (!on) {
        if (x.fresh) {
          built.delete(x);
          mount(panels[i]);
        }
        return;
      }
      if (!built.has(p)) {
        const body = h('div', { class: 'set-body' });
        mount(panels[i], h('h3', null, p.name), body);
        build(p, body);
      }
      tabs[i].scrollIntoView({ block: 'nearest', inline: 'nearest' });
    });
    localStorage.setItem(PAGE_KEY, p.id);
  }

  const nav = h('div', {
    class: 'set-nav', role: 'tablist', 'aria-label': '设置分类', 'aria-orientation': 'vertical',
    onkeydown: (e) => {
      const at = tabs.indexOf(e.target);
      const to = { ArrowDown: at + 1, ArrowRight: at + 1, ArrowUp: at - 1, ArrowLeft: at - 1, Home: 0, End: tabs.length - 1 }[e.key];
      if (at < 0 || to === undefined) return;
      e.preventDefault();
      const i = (to + tabs.length) % tabs.length;
      open(PAGES[i]);
      tabs[i].focus();
    },
  }, tabs);

  ctx.show(h('div', { class: 'set' }, nav, h('div', { class: 'set-main' }, panels)));
  open(PAGES.find((p) => p.id === localStorage.getItem(PAGE_KEY)) || PAGES[0]);
}

// prefsPage is a page of prefs: rows(change) builds it, show() puts the
// controls to what is in force, also after a change that failed or was made
// elsewhere.
async function prefsPage(signal, rows) {
  await loadPrefs();
  const msg = h('div');
  const { el, show } = rows(async (next) => {
    try {
      await setPrefs(next);
      mount(msg);
    } catch (err) {
      mount(msg, errorBox(err));
    }
    show();
  });
  show();
  window.addEventListener('prefschange', show, { signal });
  return [el, msg];
}

function generalPage(signal) {
  return prefsPage(signal, (change) => {
    const theme = choice(THEMES, (id) => change({ theme: id }));
    const touch = choice(TOUCH, setTouch);
    const confirmClose = toggle({ onchange: () => change({ confirm_close: confirmClose.checked }) });
    const reconnect = toggle({ onchange: () => change({ reconnect: reconnect.checked }) });
    const limit = h('input', {
      type: 'number', min: '0', max: '1440', step: '1', required: true, class: 'set-num',
      onchange: () => (limit.reportValidity() ? change({ reconnect_min: Number(limit.value) }) : show()),
    });
    const show = () => {
      theme.set(prefs.theme);
      touch.set(touchChoice());
      confirmClose.checked = prefs.confirm_close;
      reconnect.checked = prefs.reconnect;
      limit.value = String(prefs.reconnect_min);
      limit.disabled = !prefs.reconnect;
    };
    return {
      el: [
        setting('主题', theme.el, '所有浏览器共用'),
        setting('触控布局', touch.el, '按钮更大，终端下面多一排按键。只管这个浏览器，自动 = 主要用手指操作的设备打开'),
        setting('关闭终端标签前先提示', confirmClose),
        setting('SSH 断开后自动重连', reconnect),
        setting('重连时间上限', limit, '超过就停下，0 = 不限', '分钟'),
      ],
      show,
    };
  });
}

async function agentPage(signal) {
  const rows = await prefsPage(signal, (change) => {
    const inTerm = toggle({ onchange: () => change({ agent_terminal: inTerm.checked }) });
    return {
      el: setting('在终端里执行命令', inTerm, '看得到过程。关掉后在后台执行；没开终端，或终端里正跑着别的程序时，也会自动改在后台。'),
      show: () => { inTerm.checked = prefs.agent_terminal; },
    };
  });
  return [rows, await agentForm(signal)];
}

// agentForm sets the folder that holds every server's agent folder.
async function agentForm(signal) {
  let { root } = await get('agent/settings', signal);
  const dir = h('input', { class: 'mono', value: root, required: true, autocomplete: 'off', spellcheck: 'false', 'aria-describedby': 'agent-root-hint' });
  const msg = h('div', { role: 'status' });
  const ok = h('button', { type: 'submit' }, '保存');
  return h('form', {
    class: 'set-block',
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
  h('label', { class: 'set-stack' }, '母目录', h('div', { class: 'set-join' }, dir, ok)),
  h('p', { class: 'hint', id: 'agent-root-hint' }, '每台绑定了 Agent 的服务器在里面有一个子文件夹。换目录时，文件夹和对话会一起搬过去，正在跑的 omp 会先停下。'),
  h('p', { class: 'hint' }, '在母目录里放一个 AGENTS.md，里面的要求对所有服务器都有效。'),
  msg);
}

async function passwordPage(signal) {
  const { totp } = await get('security', signal);
  const code = totp ? codeInput() : null;
  const input = (complete) => h('input', { type: 'password', required: true, autocomplete: complete });
  const current = input('current-password');
  const next = input('new-password');
  const again = input('new-password');
  const msg = h('div', { role: 'status' });
  const ok = h('button', { type: 'submit', class: 'primary' }, '修改密码');
  const form = h('form', {
    class: 'set-password',
    onsubmit: async (e) => {
      e.preventDefault();
      if (next.value !== again.value) {
        mount(msg, errorBox({ message: '两次输入的新密码不一样' }));
        return;
      }
      ok.disabled = true;
      try {
        await updateSecurity('settings/password', { current: current.value, new: next.value, code: code?.value.trim() });
        form.reset();
        mount(msg, h('div', { class: 'notice' }, '密码已修改，其它地方的登录都已失效。'));
      } catch (err) {
        mount(msg, errorBox(err));
      } finally {
        ok.disabled = false;
      }
    },
  }, field('当前密码', current), field('新密码', next, '8–128 个字符'), field('再输入一次', again),
  code && field('验证码或恢复码', code), msg, ok);
  return form;
}
