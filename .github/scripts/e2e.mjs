// 登录 kshell，打开一个 SSH 终端执行命令，再打开 omp。
// 用法：URL=... PASSWORD=... node e2e.mjs create|check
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
if (process.argv[2] === 'create') {
  await api('POST', 'hosts', { name: 'demo', host: '127.0.0.1', port: Number(SSH_PORT), user: SSH_USER, auth: 'password', password: SSH_PASSWORD, direct: true, agent: true });
}
const { hosts } = await api('GET', 'hosts');
if (hosts.length !== 1 || !hosts[0].agent) throw new Error('服务器列表不对：' + JSON.stringify(hosts));
await open(`term/${hosts[0].id}/ws`, { name: 'SSH 终端', send: 'echo $((40+2))-$USER\r', want: new RegExp(`42-${SSH_USER}`) });
await open(`agent/${hosts[0].id}/ws`, { name: 'omp', want: /omp|π|Welcome|provider/i });
