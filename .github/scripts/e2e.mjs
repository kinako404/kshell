// 登录 kshell，打开一个 SSH 终端执行命令，再打开 omp。
// 用法：URL=... PASSWORD=... node e2e.mjs create|check|security
const { URL: url, PASSWORD, SSH_PORT = '2222', SSH_USER = 'demo', SSH_PASSWORD = 'demo-pass-123' } = process.env;
const headers = { 'X-Requested-With': 'kshell', 'Content-Type': 'application/json' };

async function api(method, path, body) {
  const r = await fetch(`${url}/api/${path}`, { method, headers, body: body && JSON.stringify(body) });
  const text = await r.text();
  if (!r.ok) throw new Error(`${method} ${path}: ${r.status} ${text}`);
  if (r.headers.getSetCookie().length) headers.Cookie = r.headers.getSetCookie()[0].split(';')[0];
  return JSON.parse(text);
}

function open(path, { send, want, name }) {
  return new Promise((resolve, reject) => {
    const ws = new WebSocket(`${url.replace('http', 'ws')}/api/${path}?cols=120&rows=32`, { headers: { Cookie: headers.Cookie } });
    ws.binaryType = 'arraybuffer';
    let out = '';
    const done = (err) => {
      clearTimeout(timer);
      ws.close();
      if (err) return reject(new Error(`${name}: ${err}\n${JSON.stringify(out.slice(-1500))}`));
      console.log('ok', name);
      resolve();
    };
    const timer = setTimeout(() => done('60 秒内没等到'), 60000);
    ws.onerror = () => done('连接失败');
    ws.onmessage = ({ data }) => {
      if (typeof data === 'string') {
        const m = JSON.parse(data);
        if (m.type === 'exit') done(m.msg);
        if (m.type === 'ready' && send) ws.send(new TextEncoder().encode(send));
        return;
      }
      out += new TextDecoder().decode(data);
      if (want.test(out)) done();
    };
  });
}

await api('POST', 'login', { password: PASSWORD });
const first = headers.Cookie;
const firstDevice = (await api('GET', 'security')).sessions.find((x) => x.current);
if (!firstDevice) throw new Error('登录设备中缺少当前会话');
delete headers.Cookie;
await api('POST', 'login', { password: PASSWORD });
if (!(await api('GET', 'security')).sessions.some((d) => d.id === firstDevice.id && !d.current)) throw new Error('登录设备列表不完整');
await api('POST', 'security/revoke', { id: firstDevice.id });
const old = await fetch(`${url}/api/session`, { headers: { Cookie: first } });
if ((await old.json()).logged_in || !(await api('GET', 'session')).logged_in) throw new Error('撤销设备影响的会话不对');
console.log('ok 登录和撤销设备');
if (process.argv[2] === 'security') {
  const { policy, source } = await api('GET', 'security');
  if (!source.ip || !policy.hours) throw new Error('缺少访问来源或有效期');
  const r = await fetch(`${url}/api/security`, { method: 'POST', headers, body: JSON.stringify({
    action: 'configure', current: PASSWORD, policy: { ...policy, allow: '192.0.2.1/32 2001:db8::1/128' },
  }) });
  if (r.status !== 400 || (await r.json()).error.code !== 'BAD_POLICY') throw new Error('未阻止白名单自锁');
  console.log('ok 白名单自锁保护');
  process.exit(0);
}
if (process.argv[2] === 'create') {
  await api('POST', 'hosts', { name: 'demo', host: '127.0.0.1', port: Number(SSH_PORT), user: SSH_USER, auth: 'password', password: SSH_PASSWORD, direct: true, agent: true });
}
const { hosts } = await api('GET', 'hosts');
if (hosts.length !== 1 || !hosts[0].agent) throw new Error('服务器列表不对：' + JSON.stringify(hosts));
await open(`term/${hosts[0].id}/ws`, { name: 'SSH 终端', send: 'echo $((40+2))-$USER\r', want: new RegExp(`42-${SSH_USER}`) });
const files = `files/${hosts[0].id}`;
const dir = `${(await api('GET', `${files}/list`)).path}/e2e-move`;
await api('POST', `${files}/mkdir`, { path: dir });
await api('POST', `${files}/mkdir`, { path: `${dir}/to` });
await api('POST', `${files}/favs`, { path: `${dir}/to/` });
if ((await api('GET', `${files}/favs`)).favs.join() !== `${dir}/to`) throw new Error('收藏的文件夹不对');
if ((await api('DELETE', `${files}/favs?path=${encodeURIComponent(`${dir}/to`)}`)).favs.length) throw new Error('取消收藏没生效');
for (const name of ['a', 'b c']) await api('POST', `${files}/touch`, { path: `${dir}/${name}` });
await api('POST', `${files}/move`, { from: [`${dir}/a`, `${dir}/b c`], to: `${dir}/to` });
const moved = (await api('GET', `${files}/list?path=${encodeURIComponent(`${dir}/to`)}`)).entries.map((x) => x.name).sort();
if (moved.join() !== 'a,b c') throw new Error('移动文件的结果不对：' + moved);
const { job } = await api('POST', `${files}/move`, { from: [`${dir}/to`], to: '/dev/shm' });
let state = job ? 'running' : 'done';
for (let i = 0; i < 60 && ['running', 'finishing'].includes(state); i++) {
  await new Promise((ok) => setTimeout(ok, 500));
  state = (await api('GET', `${files}/moves`)).moves.find((x) => x.id === job).state;
}
if (state !== 'done') throw new Error('跨磁盘移动没有完成：' + state);
await api('DELETE', `${files}/file?recursive=1&path=${encodeURIComponent('/dev/shm/to')}`);
await api('DELETE', `${files}/file?recursive=1&path=${encodeURIComponent(dir)}`);
console.log('ok 移动文件');
await open(`agent/${hosts[0].id}/ws`, { name: 'omp', want: /omp|π|Welcome|provider/i });
