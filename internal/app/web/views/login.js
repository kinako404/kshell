import { h, mount, field, errorBox } from '../lib/dom.js';
import { currentSession, login, loadSession } from '../lib/api.js';
import { go } from '../lib/router.js';

function afterLogin(next) {
  return next && next.startsWith('#/') && !next.startsWith('#/login') ? next : '#/';
}

export function codeInput(binding = false) {
  return h('input', {
    name: 'code', type: 'text', required: true, autocomplete: 'one-time-code', spellcheck: 'false',
    autocapitalize: 'off', maxlength: binding ? 6 : 32, inputmode: binding ? 'numeric' : 'text',
    pattern: binding ? '[0-9]{6}' : null, placeholder: binding ? '6 位数字' : '6 位动态码或一次性恢复码',
  });
}

export function loginView(ctx) {
  const back = afterLogin(ctx.query.get('next'));
  const s = currentSession();
  if (s.logged_in) {
    go(back);
    return;
  }
  const title = h('h1', null, '登录 kshell');
  const blocked = s.locked ? '已紧急锁定。在服务器本机执行 kshell unlock（带上同样的 -data）后刷新。'
    : s.restricted ? '当前 IP 或连接方式不符合访问策略，请从允许的网络通过 HTTPS 访问。'
      : s.password_set === false ? '还没有设置密码：在运行 kshell 的机器上执行 kshell passwd（带上同样的 -data）。' : '';
  if (blocked) {
    ctx.show(h('div', { class: 'card login' }, title, errorBox({ message: blocked }),
      h('button', { type: 'button', onclick: () => location.reload() }, '刷新状态')));
    return;
  }
  const password = h('input', { type: 'password', name: 'password', autocomplete: 'current-password', required: true });
  const code = s.totp ? codeInput() : null;
  const msg = h('div');
  const submit = h('button', { type: 'submit', class: 'primary' }, '登录');
  const form = h('form', {
    class: 'card login',
    onsubmit: async (e) => {
      e.preventDefault();
      if (submit.disabled) return;
      submit.disabled = true;
      mount(msg);
      try {
        await login(password.value, code?.value.trim());
        go(back);
      } catch (err) {
        form.reset();
        mount(msg, errorBox(err));
        password.focus();
        const fresh = await loadSession().catch(() => null);
        if (fresh && !ctx.signal.aborted && (fresh.totp !== s.totp || fresh.locked || fresh.restricted)) loginView(ctx);
      } finally {
        submit.disabled = false;
      }
    },
  }, title,
  !s.secure && h('p', { class: 'security-warn' }, '当前使用 HTTP，密码和验证码将明文传输。建议通过 HTTPS 登录。'),
  Boolean(s.drafts) && h('p', { class: 'hint' }, '未保存的文件暂存在此标签页内存中，重新登录后打开原文件即可恢复。刷新或关闭标签页会清除草稿。'),
  s.logoutFailed && errorBox({ message: '连接中断，服务器未确认退出。请重新连接后在登录设备中撤销会话。' }),
  field('密码', password), code && field('验证码或恢复码', code), msg, submit);
  ctx.show(form);
  password.focus();
}
