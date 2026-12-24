import { h, mount, errorBox, loading, empty, table, field } from '../lib/dom.js';
import { get, post, del, isAbort } from '../lib/api.js';
import { fmtTime } from '../lib/format.js';
import { openDialog, confirmDialog, copyText } from '../lib/dialog.js';

// SSH private keys: import one or generate a new one, copy the public half.

export const KEYS_WINDOW = { id: 'keys', icon: '🔑', width: 900, height: 440 };

export async function keysView(ctx) {
  ctx.show(loading());
  const msg = h('div');
  const box = h('div', { class: 'card' });

  async function reload() {
    try {
      render((await get('keys', ctx.signal)).keys);
      mount(msg);
    } catch (err) {
      if (!isAbort(err)) mount(msg, errorBox(err));
    }
  }

  async function copyPublic(k) {
    try {
      await copyText(k.public);
      mount(msg, h('div', { class: 'notice' }, `已复制“${k.name}”的公钥，加到服务器的 ~/.ssh/authorized_keys 里就能用它登录。`));
    } catch (err) {
      mount(msg, errorBox(err));
    }
  }

  function render(keys) {
    mount(box, keys.length ? table([
      { title: '名称', class: 'strong', cell: (k) => k.name },
      { title: '指纹', class: 'mono', cell: (k) => `${k.public.split(' ')[0]} ${k.fingerprint}` },
      { title: '添加时间', class: 'nowrap', cell: (k) => fmtTime(k.created) },
      { title: '', class: 'num', cell: (k) => [
        h('button', { type: 'button', class: 'small', onclick: () => copyPublic(k) }, '复制公钥'), ' ',
        h('button', { type: 'button', class: 'small danger', onclick: () => remove(k) }, '删除')] },
    ], keys) : empty('还没有密钥。'));
  }

  function remove(k) {
    confirmDialog({
      title: '删除密钥',
      message: h('p', null, `删除“${k.name}”？私钥删掉后不能恢复。`),
      confirmText: '删除',
      danger: true,
      run: async () => {
        await del(`keys/${k.id}`);
        await reload();
      },
    });
  }

  function add(generate) {
    const d = openDialog({ title: generate ? '生成密钥（ed25519）' : '导入私钥', icon: '🔑', wide: true });
    const name = h('input', { required: true, maxlength: '60', autocomplete: 'off' });
    const content = h('textarea', { class: 'mono', rows: '9', spellcheck: 'false', required: true, placeholder: '-----BEGIN OPENSSH PRIVATE KEY-----' });
    const file = h('input', { type: 'file' });
    file.addEventListener('change', async () => {
      if (!file.files.length) return;
      content.value = await file.files[0].text();
      if (!name.value) name.value = file.files[0].name;
    });
    const pass = h('input', { type: 'password', autocomplete: 'new-password' });
    const err = h('div');
    const ok = h('button', { type: 'submit', class: 'primary' }, generate ? '生成' : '导入');
    mount(d.body, h('form', {
      onsubmit: async (e) => {
        e.preventDefault();
        ok.disabled = true;
        try {
          await post('keys', { name: name.value, content: content.value, passphrase: pass.value, generate });
          d.close();
          await reload();
        } catch (e2) {
          ok.disabled = false;
          mount(err, errorBox(e2));
        }
      },
    },
    field('名称', name),
    generate ? null : [field('私钥文件', file), field('或者粘贴内容', content), field('私钥的密码', pass, '没有就留空')],
    err,
    h('div', { class: 'toolbar end' }, h('button', { type: 'button', onclick: d.close }, '取消'), ok)));
    name.focus();
  }

  await reload();
  ctx.show(
    h('div', { class: 'toolbar end-top' },
      h('button', { type: 'button', onclick: () => add(true) }, '生成新密钥'),
      h('button', { type: 'button', class: 'primary', onclick: () => add(false) }, '导入私钥')),
    msg, box);
}
