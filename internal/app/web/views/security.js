import { h, mount, field, errorBox } from '../lib/dom.js';
import { get, post, logout, updateSecurity } from '../lib/api.js';
import { setting, toggle } from '../lib/setting.js';
import { openDialog, confirmDialog, copyText } from '../lib/dialog.js';
import { codeInput } from './login.js';

const hint = (text) => h('p', { class: 'hint' }, text);
const button = (text, onclick, cls = '') => h('button', { type: 'button', class: cls, onclick }, text);
const when = (t) => new Date(t * 1000).toLocaleString();
const transport = (secure) => h('span', { class: secure ? 'security-ok' : 'security-warn' }, secure ? 'HTTPS' : 'HTTP');

function showRecovery(codes) {
  const d = openDialog({ title: '保存一次性恢复码', icon: '🔑' });
  const msg = h('div', { role: 'status' });
  mount(d.body,
    h('p', null, '双因素认证已开启。请离线保存以下恢复码，关闭后无法再次查看。每个码只能代替一次动态码，登录时仍需密码。'),
    h('pre', { class: 'security-codes' }, codes.join('\n')), msg,
    h('div', { class: 'toolbar end' }, button('复制全部', async () => {
      try {
        await copyText(codes.join('\n'));
        mount(msg, hint('已复制。保存后请清除剪贴板。'));
      } catch (err) { mount(msg, errorBox(err)); }
    }), button('已保存', d.close, 'primary')));
}

function verify({ action, title, detail, totp, policy, done }) {
  const danger = action === 'lock' || action === 'disable';
  const d = openDialog({ title, icon: '🔒' });
  const current = h('input', { type: 'password', required: true, autocomplete: 'current-password' });
  let code = totp ? codeInput() : null;
  const msg = h('div', { role: 'status' });
  const setup = h('div');
  const cancel = button('取消', d.close);
  const ok = h('button', { type: 'submit', class: danger ? 'danger-solid' : 'primary' }, action === 'setup' ? '生成二维码' : title);
  const form = h('form', { onsubmit: async (e) => {
    e.preventDefault();
    if (ok.disabled) return;
    d.setBusy(true);
    ok.disabled = cancel.disabled = true;
    mount(msg);
    try {
      const res = await updateSecurity('security', { action, current: current.value, code: code?.value.trim(), policy });
      if (!d.dialog.open) return;
      if (action === 'setup') {
        action = 'enable';
        code = codeInput(true);
        ok.textContent = '确认绑定';
        mount(setup, h('p', null, '在 5 分钟内用验证器扫码，或手动输入密钥：'),
          h('img', { class: 'security-qr', src: res.qr, alt: '验证器绑定二维码' }),
          h('code', { class: 'security-secret' }, res.secret), field('验证器动态码', code));
        code.focus();
        return;
      }
      d.setBusy(false);
      d.close();
      if (res.codes) showRecovery(res.codes);
      if (res.logged_in) done();
    } catch (err) {
      if (code) code.value = '';
      mount(msg, errorBox(err));
    } finally {
      d.setBusy(false);
      ok.disabled = cancel.disabled = false;
    }
  } }, h('p', null, detail), field('当前密码', current), code && field('验证码或恢复码', code), setup, msg,
  h('div', { class: 'toolbar end' }, cancel, ok));
  mount(d.body, form);
  current.focus();
}

export async function securityPage(signal) {
  const page = h('div');
  const msg = h('div', { role: 'status' });
  async function refresh() {
    const { policy, source, totp, remaining } = await get('security', signal);
    const done = () => refresh().then(() => mount(msg, h('div', { class: 'notice' }, '已更新，其他设备已退出。')))
      .catch((err) => mount(msg, errorBox(err)));
    const confirm = (action, title, detail, values) => verify({ action, title, detail, totp, policy: values, done });
    const num = (value, min, max) => h('input', { type: 'number', min, max, value, required: true, class: 'set-num' });
    const hours = num(policy.hours, 1, 168);
    const idle = num(policy.idle_minutes, 0, 1440);
    const https = toggle({ checked: policy.https_only, disabled: !source.secure });
    const allow = h('textarea', { class: 'mono', rows: 3, value: policy.allow, spellcheck: 'false', maxlength: 6000,
      placeholder: '每行一个 IP 或 CIDR 网段，留空允许所有来源' });
    const form = h('form', { onsubmit: (e) => {
      e.preventDefault();
      confirm('configure', '保存访问策略', '保存后其他设备将退出。请确认白名单包含当前访问 IP。', {
        hours: Number(hours.value), idle_minutes: Number(idle.value), https_only: https.checked, allow: allow.value,
      });
    } },
    setting('登录有效期', hours, '1–168 小时，到期需重新登录。', '小时'),
    setting('空闲自动退出', idle, '0 表示关闭。终端输出和监控刷新不算操作。', '分钟'),
    setting('仅允许 HTTPS', https, source.secure ? '适用于网页登录和外部 MCP。' : '请先通过 HTTPS 访问再开启。'),
    h('div', { class: 'set-block' }, field('网页访问 IP 白名单', allow, '只限制网页和管理接口，最多 128 项。'),
      h('div', { class: 'set-row' }, button('加入当前 IP', () => {
        const ips = allow.value.trim().split(/[\s,，]+/).filter(Boolean);
        allow.value = [...new Set([...ips, source.ip])].join('\n');
      }), h('button', { type: 'submit', class: 'primary' }, '保存访问策略'))));
    mount(page, h('div', { class: 'set-block security-source' }, transport(source.secure), ' · ', source.proxy ? '反向代理' : '直连', ' · 当前 IP ', h('code', null, source.ip)),
      msg,
      setting('双因素认证 (TOTP)', totp
        ? button('关闭', () => confirm('disable', '关闭双因素认证', '验证器和剩余恢复码将失效，其他设备将退出。'), 'danger')
        : button('绑定验证器', () => confirm('setup', '绑定验证器', '请先验证当前密码。绑定成功后，其他设备将退出。')),
      totp ? `已开启，剩余 ${remaining} 个一次性恢复码。` : '登录和修改安全设置时额外验证动态码。'),
      form,
      setting('紧急锁定', button('锁定', () => confirm('lock', '确认紧急锁定', '所有设备将退出，暂停登录、MCP 和 Agent 接口。停止群发派发与回报，已开始的任务可能仍在运行。只能在服务器本机执行 kshell unlock 解锁。'), 'danger'),
        '退出所有设备并暂停访问，需本机命令解锁。'));
  }
  await refresh();
  return page;
}

const events = {
  login: '登录成功', failure: '验证失败', limited: '多次失败，已限流', recovery: '使用恢复码',
  password: '修改密码', logout: '退出登录', revoke: '撤销设备', others: '退出其他设备', all: '退出全部设备',
  enable: '绑定验证器', disable: '关闭双因素认证', configure: '修改访问策略',
  lock: '紧急锁定', unlock: '本机解锁', 'reset-access': '重置访问限制', 'reset-2fa': '重置双因素认证',
};

export async function devicesPage(signal) {
  const page = h('div');
  const msg = h('div', { role: 'status' });
  const refresh = async () => {
    const { sessions, events: history } = await get('security', signal);
    const exit = (title, body) => confirmDialog({ title, message: '将断开对应浏览器的 SSH 和 Agent 连接，后台任务继续运行。',
      confirmText: '确认退出', danger: true, run: async () => {
        if (!body) return logout();
        await post('security/revoke', body);
        if (body.scope === 'all') await logout();
        else await refresh();
      } });
    mount(page, msg, h('div', { class: 'set-block' },
      h('div', { class: 'set-row' }, button('刷新', () => refresh().catch((err) => mount(msg, errorBox(err)))),
        sessions.length > 1 && button('退出其他设备', () => exit('退出其他设备', { scope: 'others' })),
        button('全部退出', () => exit('退出所有设备', { scope: 'all' }), 'danger'))),
      sessions.map((s) => setting([s.device, s.current && h('span', { class: 'security-ok' }, ' · 当前设备')],
        button('退出', () => exit(`退出 ${s.device} · ${s.ip}`, s.current ? null : { id: s.id })),
        [transport(s.secure), ` · ${s.ip} · 登录于 ${when(s.created)}`, h('br'), `上次活动 ${when(s.last_seen)}`])),
      h('div', { class: 'set-block' }, h('h4', null, '安全记录'), hint('显示最近 100 条。新登录和连续验证失败会在页面内提醒。')),
      history.map((e) => h('div', { class: 'security-event' },
        h('span', { class: ['failure', 'limited', 'recovery', 'lock'].includes(e.kind) ? 'security-warn' : '' }, events[e.kind] || e.kind),
        hint([e.ip, e.device].filter(Boolean).join(' · ')), hint(when(e.at)))));
  };
  await refresh();
  return page;
}
