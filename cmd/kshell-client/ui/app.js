const $ = (id) => document.getElementById(id);
let filled = false;
let gone = false;

async function call(path, body) {
  const res = await fetch(`api/${path}`, body === undefined ? {} : {
    method: 'POST', headers: { 'Content-Type': 'application/json', 'X-Requested-With': 'kshell-client' }, body: JSON.stringify(body),
  });
  const data = await res.json().catch(() => ({}));
  if (!res.ok) throw Object.assign(new Error(data.error || `出错了（${res.status}）`), { status: res.status });
  return data;
}

function head(cls, state, detail) {
  $('dot').className = `dot ${cls}`;
  if ($('state').textContent !== state) $('state').textContent = state;
  $('detail').textContent = detail;
}

function fail(err) {
  $('error').hidden = !err;
  $('error').textContent = err ? err.message : '';
}

function showProxy() {
  $('proxy').hidden = $('kind').value === 'none';
  $('paddr').required = !$('proxy').hidden;
}

function portRow(p) {
  const li = document.createElement('li');
  const code = document.createElement('code');
  const to = document.createElement('span');
  const copy = document.createElement('button');
  code.textContent = p.addr;
  to.textContent = p.to && `→ ${p.to}`;
  copy.type = 'button';
  copy.textContent = '复制';
  copy.addEventListener('click', async () => {
    await navigator.clipboard.writeText(p.addr);
    copy.textContent = '已复制';
  });
  li.append(code, to, copy);
  return li;
}

let shown = '';
function show(s) {
  const { status } = s;
  if (!filled) {
    filled = true;
    $('url').value = s.url;
    $('lan').checked = s.lan;
    $('kind').value = s.proxy.kind || 'none';
    $('paddr').value = s.proxy.addr;
    $('puser').value = s.proxy.user;
    showProxy();
  }
  if (!$('auto').disabled) $('auto').checked = s.autostart;
  $('token').required = !s.has_token;
  if (s.has_token) $('token').placeholder = '已保存，不改就留空';
  $('ppass').placeholder = s.has_password ? '已保存，不改就留空' : '';
  if (!s.running) head('', '没有连接', `版本 ${s.version}`);
  else if (status.online) head('on', '已连上面板', s.url);
  else head('wait', '正在连接…', status.err);
  $('stop').hidden = !s.running;
  $('go').textContent = s.running ? '保存并重新连接' : '连接';
  const ports = status.ports || [];
  $('ports-box').hidden = !status.online;
  $('no-ports').hidden = ports.length > 0;
  const key = JSON.stringify(ports);
  if (key !== shown) {
    shown = key;
    $('ports').replaceChildren(...ports.map(portRow));
  }
  const text = (s.log || []).join('\n');
  const log = $('log');
  if (log.textContent !== text) {
    const end = log.scrollTop + log.clientHeight >= log.scrollHeight - 4;
    log.textContent = text;
    if (end) log.scrollTop = log.scrollHeight;
  }
}

async function refresh() {
  if (gone) return;
  try {
    show(await call('state'));
  } catch (err) {
    head('', err.status ? err.message : '程序已经退出', err.status ? '' : '要用的时候再打开一次 kshell-client');
    $('form').hidden = $('ports-box').hidden = $('auto').parentElement.hidden = true;
  }
}

async function act(path, body) {
  $('go').disabled = $('stop').disabled = true;
  fail(null);
  try {
    await call(path, body);
    $('token').value = $('ppass').value = '';
  } catch (err) {
    fail(err);
  }
  $('go').disabled = $('stop').disabled = false;
  await refresh();
}

$('kind').addEventListener('change', showProxy);
$('token').addEventListener('paste', (e) => {
  const text = e.clipboardData.getData('text');
  const token = text.match(/KSlink-[a-z2-7]+-[0-9a-f]+/);
  if (!token) return;
  e.preventDefault();
  $('token').value = token[0];
  const url = text.match(/https?:\/\/\S+(?=\s+KSlink-)/);
  if (url) $('url').value = url[0];
  if (/\s-lan\s/.test(text)) $('lan').checked = true;
});
$('form').addEventListener('submit', (e) => {
  e.preventDefault();
  act('connect', {
    url: $('url').value, token: $('token').value, lan: $('lan').checked,
    proxy: { kind: $('kind').value, addr: $('paddr').value, user: $('puser').value, password: $('ppass').value },
  });
});
$('auto').addEventListener('change', async () => {
  $('auto').disabled = true;
  fail(null);
  try {
    await call('autostart', { on: $('auto').checked });
  } catch (err) {
    fail(err);
  }
  $('auto').disabled = false;
  await refresh();
});
$('stop').addEventListener('click', () => act('disconnect', {}));
$('quit').addEventListener('click', async () => {
  await call('quit', {}).catch(() => {});
  gone = true;
  head('', '已退出', '可以关掉这个窗口了');
  $('form').hidden = $('ports-box').hidden = $('quit').hidden = $('auto').parentElement.hidden = true;
});
await refresh();
setInterval(refresh, 1500);
document.addEventListener('visibilitychange', () => { if (!document.hidden) refresh(); });
