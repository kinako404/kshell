import { h, mount } from './dom.js';
import { openWindow } from './window.js';

// Picture and video viewer for files on a server. ←/→ step through the
// pictures and videos of the folder, Esc closes.

const IMAGE = ['png', 'jpg', 'jpeg', 'gif', 'webp', 'bmp', 'avif'];
const VIDEO = ['mp4', 'webm', 'mov', 'm4v', 'mkv', 'ogv'];

export function mediaKind(name) {
  const ext = (name.match(/\.([^.]+)$/) || [])[1];
  if (!ext) return '';
  const e = ext.toLowerCase();
  if (IMAGE.includes(e)) return 'image';
  if (VIDEO.includes(e)) return 'video';
  return '';
}

// openViewer shows items[index]; rawURL(path, download) builds file URLs.
export function openViewer(dir, items, index, rawURL) {
  if (!items.length) return;
  const stage = h('div', { class: 'viewer-stage' });
  const count = h('span', { class: 'hint' });
  const dl = h('a', { class: 'button small' }, '下载');
  let i = index;
  const full = (name) => (dir === '/' ? '' : dir) + '/' + name;

  const win = openWindow(items[i].name, (w) => {
    w.show(h('div', { class: 'win-tools' },
      items.length > 1 ? h('button', { type: 'button', class: 'small', onclick: () => step(-1), title: '上一个（←）' }, '‹') : null,
      items.length > 1 ? h('button', { type: 'button', class: 'small', onclick: () => step(1), title: '下一个（→）' }, '›') : null,
      count, h('span', { class: 'spacer' }), dl), stage);
  }, { id: 'viewer', key: null, icon: '🖼️', width: 1000, height: 720, cls: 'flush' });

  function show() {
    const e = items[i];
    const src = rawURL(full(e.name), false);
    win.setTitle(e.name);
    count.textContent = `${i + 1} / ${items.length}`;
    dl.href = rawURL(full(e.name), true);
    dl.setAttribute('download', e.name);
    mount(stage, mediaKind(e.name) === 'video'
      ? h('video', { src, controls: true, autoplay: true, playsinline: true, preload: 'metadata' })
      : h('img', { src, alt: e.name }));
  }
  function step(n) {
    i = (i + n + items.length) % items.length;
    show();
  }
  win.el.addEventListener('keydown', (e) => {
    if (e.target.closest('.win-icon, video')) return;
    if (e.key === 'ArrowLeft') step(-1);
    else if (e.key === 'ArrowRight') step(1);
  });
  show();
}
