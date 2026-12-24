import { h } from '../lib/dom.js';
import { createTextEditor } from '../lib/texteditor.js';

// The text editor for one file in its own browser tab (“在新标签页打开”).

export async function editorView(ctx) {
  const path = ctx.query.get('path') || '';
  const ed = createTextEditor(Number(ctx.params.id), path, {
    signal: ctx.signal,
    onState: () => { document.title = `${ed.dirty() ? '● ' : ''}${ed.name} - ${path}`; },
  });
  document.title = `${ed.name} - ${path}`;
  const onLeave = (e) => {
    if (ed.dirty()) {
      e.preventDefault();
      e.returnValue = '';
    }
  };
  window.addEventListener('beforeunload', onLeave);
  document.addEventListener('keydown', ed.onKey);
  ctx.signal.addEventListener('abort', () => {
    window.removeEventListener('beforeunload', onLeave);
    document.removeEventListener('keydown', ed.onKey);
    ed.destroy();
  });
  ctx.show(h('div', { class: 'editor-page' }, ed.el));
  await ed.load();
  ed.focus();
}
