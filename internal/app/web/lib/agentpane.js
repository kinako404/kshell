import { h } from './dom.js';
import { del } from './api.js';
import { ask } from './dialog.js';
import { createConvoList, NEW } from './convolist.js';
import { touchTerm, termFont } from './termtouch.js';
import { touchMode } from './touch.js';

// The Agent page of a server's dock: first the conversations in that folder,
// then the omp of the one picked. omp runs on the kshell machine and is held
// by kshell like the shells are, so going back to the list, reloading or
// closing the page leaves it at work. After a reload the conversation last on
// screen comes back if it still runs.

const RETRY_MS = 3000;
const LAST_KEY = 'kshell.agentConvos';

function lastConvos() {
  try {
    return JSON.parse(localStorage.getItem(LAST_KEY)) || {};
  } catch {
    return {};
  }
}

// loadXterm / theme come from the shell view. onOpen runs when a conversation
// is put on screen.
export function createAgentPane(id, { loadXterm, theme, onOpen }) {
  const dot = h('span', { class: 'term-dot' });
  const note = h('span', { class: 'agent-note', role: 'status' });
  const back = h('button', { type: 'button', class: 'dock-btn', title: '回到对话列表，omp 继续跑', onclick: () => showList(true) }, '← 对话');
  const restart = h('button', { type: 'button', class: 'dock-btn', title: '重新启动 omp，接着这个对话', onclick: restartOmp }, '重启 omp');
  const box = h('div', { class: 'term-xterm' });
  const talk = h('div', { class: 'agent-talk', hidden: true },
    h('div', { class: 'agent-bar' }, back, dot, note, restart),
    h('div', { class: 'term-shell' }, box));
  const list = createConvoList(id, { onOpen: (c) => openConvo(c ? c.id : '', c ? c.title : '') });
  const el = h('div', { class: 'agent' }, list.el, talk);

  let started = false;
  let closed = false;
  let term = null;
  let fit = null;
  let ws = null;
  let convo = '';
  let title = '';
  let session = '';
  let wanted = false; // a conversation is on screen, or about to be
  let hiddenOpen = false; // picked while hidden: no size to tell yet, show() connects
  let muted = false;
  let again = false;
  let timer = 0;
  let follower = 0;

  function setState(state, text) {
    dot.className = `term-dot ${state}`;
    note.textContent = text;
    note.title = text;
    restart.disabled = !session;
  }

  function remember(cid) {
    localStorage.setItem(LAST_KEY, JSON.stringify({ ...lastConvos(), [id]: cid }));
  }

  const live = () => ws && ws.readyState === WebSocket.OPEN;
  const sendSize = () => { if (live()) ws.send(JSON.stringify({ type: 'resize', cols: term.cols, rows: term.rows })); };

  function fitNow() {
    if (!fit || !box.clientWidth || !box.clientHeight) return;
    fit.fit();
  }

  // follow keeps up with omp: it names a new conversation a little after the
  // first message, and /new or /resume in it move on to another one
  async function follow(dir) {
    if (document.hidden || !el.offsetParent) return;
    const of = session;
    const c = (await list.refresh()).find((x) => x.session === of);
    if (!c || session !== of) return;
    if (c.id !== convo) {
      convo = c.id;
      remember(convo);
    }
    title = c.title || NEW;
    setState('on', `${title} · ${dir}`);
  }

  function hangUp() {
    clearTimeout(timer);
    clearInterval(follower);
    const old = ws;
    ws = null;
    if (old) old.close();
  }

  function showList(focus) {
    wanted = false;
    hangUp();
    remember('');
    session = '';
    talk.hidden = true;
    list.el.hidden = false;
    list.follow(true);
    if (focus) list.focus();
  }

  // openConvo puts a conversation on screen, a new one for ''.
  async function openConvo(cid, name) {
    hangUp();
    onOpen();
    wanted = true;
    started = true;
    convo = cid;
    session = '';
    title = name || NEW;
    list.follow(false);
    list.el.hidden = true;
    talk.hidden = false;
    setState('wait', '正在打开 omp…');
    if (!term) {
      const [{ Terminal }, { FitAddon }] = await loadXterm();
      if (closed || !wanted) return;
      if (!term) build(Terminal, FitAddon);
    }
    term.reset();
    hiddenOpen = !box.clientWidth;
    if (hiddenOpen) return;
    fitNow();
    connect();
    if (!touchMode()) term.focus();
  }

  function build(Terminal, FitAddon) {
    term = new Terminal({
      cursorBlink: true, fontSize: termFont(13), scrollback: 10000, theme, allowProposedApi: false,
      fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, "Noto Sans Mono CJK SC", monospace',
    });
    fit = new FitAddon();
    term.loadAddon(fit);
    term.open(box);
    const send = (d) => {
      if (live()) ws.send(new TextEncoder().encode(d));
      else if (!ws && d === '\r') connect();
    };
    const touch = touchTerm(term, box, { send, refit: fitNow });
    term.onData((d) => { if (!muted) send(touch.filter(d)); });
    term.onResize(sendSize);
    ro.observe(box);
  }

  function connect() {
    hangUp();
    const u = new URL(`api/agent/${id}/ws`, location.href);
    u.protocol = u.protocol === 'https:' ? 'wss:' : 'ws:';
    u.search = new URLSearchParams({ cols: term.cols, rows: term.rows, convo, session });
    u.hash = '';
    setState('wait', '正在打开 omp…');
    const sock = new WebSocket(u);
    sock.binaryType = 'arraybuffer';
    ws = sock;
    let exit = null;
    let replay = false;
    sock.onmessage = (ev) => {
      if (ws !== sock) return;
      if (typeof ev.data !== 'string') {
        // the replay holds questions omp asked the terminal earlier; xterm
        // must not answer them a second time
        if (replay) {
          replay = false;
          muted = true;
          term.write(new Uint8Array(ev.data), () => { muted = false; });
        } else term.write(new Uint8Array(ev.data));
        return;
      }
      const m = JSON.parse(ev.data);
      if (m.type === 'ready') {
        session = m.session;
        convo = m.convo;
        remember(convo);
        replay = m.resumed;
        term.reset();
        setState('on', `${title} · ${m.dir}`);
        clearInterval(follower);
        follower = setInterval(() => follow(m.dir), 5000);
        if (box.clientWidth) sendSize();
      } else if (m.type === 'exit') {
        exit = m;
      }
    };
    sock.onclose = () => {
      if (ws !== sock || closed) return;
      ws = null;
      clearInterval(follower);
      if (!exit) {
        setState('wait', '和 kshell 的连接断开，正在重连…');
        timer = setTimeout(connect, RETRY_MS);
        return;
      }
      session = '';
      if (exit.msg === '对话已删除') {
        showList();
        return;
      }
      if (again) {
        again = false;
        connect();
        return;
      }
      setState('off', exit.msg);
      // leave whatever modes omp had on
      term.write(`\x1b[0m\x1b[?25h\x1b[?1l\x1b>\x1b[?1000l\x1b[?1002l\x1b[?1003l\x1b[?1006l\x1b[?2004l\r\n\x1b[33m[${exit.msg}，按回车重新打开这个对话]\x1b[0m\r\n`);
    };
  }

  async function restartOmp() {
    if (!session || !(await ask({ title: '重启 omp', message: '重启 omp？它正在做的事会被中断，对话会保留。', confirmText: '重启' }))) return;
    again = true;
    del(`term/sessions/${session}`).catch(() => { again = false; });
  }

  // show is called whenever the page comes on screen.
  async function show() {
    if (wanted) {
      if (!term) return;
      fitNow();
      if (hiddenOpen && box.clientWidth) {
        hiddenOpen = false;
        connect();
      } else sendSize(); // another tab or browser may have given omp its size meanwhile
      return;
    }
    if (started) return;
    started = true;
    list.follow(true);
    const last = lastConvos()[id];
    if (!last) return;
    const c = (await list.refresh()).find((x) => x.id === last);
    if (c && c.session && !wanted && !closed) openConvo(c.id, c.title);
  }

  const ro = new ResizeObserver(fitNow);

  return {
    el,
    show,
    open: (cid) => { if (!wanted || convo !== cid) openConvo(cid, ''); },
    dispose() {
      closed = true;
      hangUp();
      ro.disconnect();
      list.dispose();
      if (term) term.dispose();
      el.remove();
    },
  };
}
