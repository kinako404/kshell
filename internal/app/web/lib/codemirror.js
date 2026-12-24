import { h } from './dom.js';

// CodeMirror set up to feel like Notepad++: its shortcuts, line operations
// and bookmarks. Everything takes the loaded module cm (see loadCM).

let loading = null;

export function loadCM() {
  if (!loading) {
    loading = import('../vendor/codemirror/index.js');
    loading.catch(() => { loading = null; });
  }
  return loading;
}

const PHRASES = {
  Find: '查找', Replace: '替换为', next: '下一个', previous: '上一个', all: '全部选中', 'match case': '区分大小写', 'by word': '全词匹配', regexp: '正则表达式',
  replace: '替换', 'replace all': '全部替换', close: '关闭', 'current match': '当前匹配', 'replaced $ matches': '替换了 $ 处', 'replaced match on line $': '替换了第 $ 行的匹配',
  'on line': '在行', 'Go to line': '跳转到行', go: '跳转', 'Folded lines': '折叠了', 'Unfolded lines': '展开了', to: '到', 'folded code': '折叠的代码', unfold: '展开',
  'Fold line': '折叠', 'Unfold line': '展开', 'Selection deleted': '已删除选中内容', Completions: '补全',
  '$ unchanged lines': '$ 行没有改动',
};

// lineOp makes a command that passes the selected lines (all lines when
// nothing is selected) through fn(lines) => lines.
function lineOp(cm, fn) {
  return (view) => {
    const { doc, selection: { main } } = view.state;
    let from = 0;
    let to = doc.length;
    if (!main.empty) {
      from = doc.lineAt(main.from).from;
      const last = doc.lineAt(main.to);
      to = main.to === last.from ? last.from - 1 : last.to;
    }
    const old = doc.sliceString(from, to).split('\n');
    // the empty line after a final newline stays last
    const tail = main.empty && old.length > 1 && old[old.length - 1] === '' ? [old.pop()] : [];
    const next = [...fn(old), ...tail];
    if (next.join('\n') !== [...old, ...tail].join('\n')) view.dispatch({ changes: { from, to, insert: cm.Text.of(next) }, userEvent: 'input' });
    return true;
  };
}

function caseOp(cm, fn) {
  return (view) => {
    view.dispatch(view.state.changeByRange((r) => {
      const text = fn(view.state.sliceDoc(r.from, r.to));
      return { changes: { from: r.from, to: r.to, insert: text }, range: cm.EditorSelection.range(r.from, r.from + text.length) };
    }), { userEvent: 'input' });
    return true;
  };
}

function bookmarks(cm) {
  const toggle = cm.StateEffect.define();
  const mark = new (class extends cm.GutterMarker {
    toDOM() {
      return h('span', { class: 'ed-mark' });
    }
  })();
  const field = cm.StateField.define({
    create: () => cm.RangeSet.empty,
    update(set, tr) {
      let next = set.map(tr.changes);
      for (const e of tr.effects) {
        if (!e.is(toggle)) continue;
        const line = tr.state.doc.lineAt(e.value);
        let on = false;
        next.between(line.from, line.to, () => { on = true; });
        next = next.update(on ? { filterFrom: line.from, filterTo: line.to, filter: () => false } : { add: [mark.range(line.from)] });
      }
      return next;
    },
  });
  const flip = (view, pos) => {
    view.dispatch({ effects: toggle.of(pos) });
    return true;
  };
  const jump = (dir) => (view) => {
    const { doc, selection: { main } } = view.state;
    const at = doc.lineAt(main.head).number;
    const lines = [];
    view.state.field(field).between(0, doc.length, (from) => { lines.push(doc.lineAt(from).number); });
    if (!lines.length) return true;
    const to = dir > 0 ? lines.find((n) => n > at) || lines[0] : lines.findLast((n) => n < at) || lines[lines.length - 1];
    view.dispatch({ selection: { anchor: doc.line(to).from }, effects: cm.EditorView.scrollIntoView(doc.line(to).from, { y: 'center' }) });
    return true;
  };
  return {
    extension: [field, cm.gutter({
      class: 'ed-marks',
      markers: (view) => view.state.field(field),
      initialSpacer: () => mark,
      domEventHandlers: { mousedown: (view, line) => flip(view, line.from) },
    })],
    toggle: (view) => flip(view, view.state.selection.main.head),
    next: jump(1),
    prev: jump(-1),
  };
}

// indentFold folds a line together with the deeper indented lines below it,
// for languages (shell, ini, plain text…) that do not say what folds.
function indentFold(cm) {
  const depth = (s) => (s.trim() ? cm.countColumn(/^\s*/.exec(s)[0], 4) : -1);
  return cm.foldService.of((state, from) => {
    const line = state.doc.lineAt(from);
    const base = depth(line.text);
    if (base < 0) return null;
    let end = null;
    for (let n = line.number + 1; n <= state.doc.lines; n++) {
      const next = state.doc.line(n);
      const d = depth(next.text);
      if (d < 0) continue;
      if (d <= base) break;
      end = next;
    }
    return end ? { from: line.to, to: end.to } : null;
  });
}

// languageExt is what the language compartment holds for support (null for
// plain text).
export function languageExt(cm, support) {
  return [support || [], !support || support.language instanceof cm.StreamLanguage ? indentFold(cm) : []];
}

function theme(cm) {
  const t = cm.tags;
  const v = (name) => `var(--ed-${name})`;
  return [
    cm.EditorView.theme({
      '&': { height: '100%', color: 'var(--text)', backgroundColor: v('bg'), fontSize: 'var(--ed-size, 13px)' },
      '&.cm-focused': { outline: 'none' },
      '.cm-scroller': { fontFamily: 'ui-monospace, SFMono-Regular, Menlo, Consolas, "Noto Sans Mono CJK SC", monospace', lineHeight: '1.45', fontVariantLigatures: 'none' },
      '.cm-gutters': { backgroundColor: 'var(--code-bg)', color: 'var(--muted)', borderRight: '1px solid var(--border)' },
      '.cm-activeLine': { backgroundColor: v('line') },
      '.cm-activeLineGutter': { backgroundColor: v('line'), color: 'var(--text)' },
      '.cm-cursor': { borderLeftColor: 'var(--text)', borderLeftWidth: '2px' },
      '&.cm-focused > .cm-scroller > .cm-selectionLayer .cm-selectionBackground, .cm-selectionBackground': { background: v('sel') },
      '.cm-selectionMatch': { backgroundColor: v('match') },
      '.cm-searchMatch': { backgroundColor: v('find') },
      '.cm-searchMatch-selected': { backgroundColor: v('found') },
      '&.cm-focused .cm-matchingBracket': { backgroundColor: v('match'), outline: '1px solid var(--accent)' },
      '.cm-foldPlaceholder': { backgroundColor: 'var(--code-bg)', border: '1px solid var(--border)', color: 'var(--muted)' },
      '.cm-panels': { backgroundColor: 'var(--code-bg)', color: 'var(--text)', borderColor: 'var(--border)' },
      '.cm-tooltip': { backgroundColor: 'var(--panel)', border: '1px solid var(--border)' },
      '.cm-tooltip-autocomplete ul li[aria-selected]': { backgroundColor: 'var(--accent)', color: 'var(--accent-text)' },
    }),
    cm.syntaxHighlighting(cm.HighlightStyle.define([
      { tag: [t.keyword, t.operatorKeyword, t.modifier, t.controlKeyword], color: v('keyword') },
      { tag: [t.string, t.special(t.string), t.regexp, t.inserted], color: v('string') },
      { tag: [t.comment, t.meta], color: v('comment') },
      { tag: [t.number, t.bool, t.null, t.atom], color: v('number') },
      { tag: [t.function(t.variableName), t.function(t.propertyName), t.standard(t.variableName)], color: v('func') },
      { tag: [t.typeName, t.className, t.tagName, t.namespace], color: v('type') },
      { tag: [t.propertyName, t.attributeName, t.definition(t.variableName), t.special(t.variableName)], color: v('name') },
      { tag: t.heading, color: v('keyword'), fontWeight: 'bold' },
      { tag: [t.link, t.url], color: v('func'), textDecoration: 'underline' },
      { tag: t.emphasis, fontStyle: 'italic' },
      { tag: t.strong, fontWeight: 'bold' },
      { tag: [t.deleted, t.invalid], color: 'var(--danger)' },
    ])),
  ];
}

// commands are the editor's own operations, by name, for menus and keys.
export function commands(cm, marks) {
  const cmp = (a, b) => a.localeCompare(b, 'zh', { numeric: true });
  return {
    undo: cm.undo,
    redo: cm.redo,
    selectAll: cm.selectAll,
    duplicate: cm.copyLineDown,
    deleteLine: cm.deleteLine,
    moveUp: cm.moveLineUp,
    moveDown: cm.moveLineDown,
    join: lineOp(cm, (l) => [l.map((s, i) => (i ? s.trim() : s.trimEnd())).filter((s, i) => !i || s).join(' ')]),
    sortUp: lineOp(cm, (l) => [...l].sort(cmp)),
    sortDown: lineOp(cm, (l) => [...l].sort((a, b) => cmp(b, a))),
    unique: lineOp(cm, (l) => [...new Set(l)]),
    dropEmpty: lineOp(cm, (l) => l.filter((s) => s.trim())),
    trim: lineOp(cm, (l) => l.map((s) => s.replace(/[ \t]+$/, ''))),
    tabsToSpaces: lineOp(cm, (l) => l.map((s) => s.replace(/^[\t ]+/, (w) => ' '.repeat(cm.countColumn(w, 4))))),
    spacesToTabs: lineOp(cm, (l) => l.map((s) => s.replace(/^[\t ]+/, (w) => {
      const n = cm.countColumn(w, 4);
      return '\t'.repeat(Math.floor(n / 4)) + ' '.repeat(n % 4);
    }))),
    comment: cm.toggleComment,
    blockComment: cm.toggleBlockComment,
    upper: caseOp(cm, (s) => s.toUpperCase()),
    lower: caseOp(cm, (s) => s.toLowerCase()),
    find: cm.openSearchPanel,
    replace: (view) => {
      cm.openSearchPanel(view);
      const box = view.dom.querySelector('.cm-search input[name=replace]');
      if (box) box.select();
      return true;
    },
    findNext: cm.findNext,
    findPrev: cm.findPrevious,
    addNext: cm.selectNextOccurrence,
    gotoLine: cm.gotoLine,
    bracket: cm.cursorMatchingBracket,
    mark: marks.toggle,
    markNext: marks.next,
    markPrev: marks.prev,
    foldAll: cm.foldAll,
    unfoldAll: cm.unfoldAll,
  };
}

// KEYS maps command names to their Notepad++ shortcuts.
export const KEYS = {
  undo: 'Mod-z', redo: 'Mod-y', selectAll: 'Mod-a', duplicate: 'Mod-d', deleteLine: 'Mod-l', moveUp: 'Mod-Shift-ArrowUp', moveDown: 'Mod-Shift-ArrowDown', join: 'Mod-j',
  comment: 'Mod-q', blockComment: 'Mod-Shift-q', upper: 'Mod-Shift-u', lower: 'Mod-u', find: 'Mod-f', replace: 'Mod-h', findNext: 'F3', findPrev: 'Shift-F3',
  addNext: 'Mod-Alt-d', gotoLine: 'Mod-g', bracket: 'Mod-b', mark: 'Mod-F2', markNext: 'F2', markPrev: 'Shift-F2', foldAll: 'Alt-0', unfoldAll: 'Alt-Shift-0',
};

export const keyLabel = (name) => (KEYS[name] || '').replace('Mod', 'Ctrl').replace('ArrowUp', '↑').replace('ArrowDown', '↓').replace(/-(\w)$/, (m, c) => '-' + c.toUpperCase()).replaceAll('-', '+');

export function createState(cm, { text, crlf, onUpdate, compartments, prefs }) {
  const marks = bookmarks(cm);
  const cmds = commands(cm, marks);
  const { lang, wrap, space } = compartments;
  const indent = /^(\t| {2,8})\S/m.exec(text);
  const unit = !indent ? '    ' : indent[1] === '\t' ? '\t' : indent[1].length % 4 === 0 ? '    ' : '  ';
  const state = cm.EditorState.create({
    doc: text,
    extensions: [
      // without this a file with mixed line ends would lose its stray \r
      crlf ? [] : cm.EditorState.lineSeparator.of('\n'),
      cm.EditorState.phrases.of(PHRASES),
      cm.EditorState.tabSize.of(4),
      cm.EditorState.allowMultipleSelections.of(true),
      cm.EditorState.languageData.of(() => [{ autocomplete: cm.completeAnyWord }]),
      cm.indentUnit.of(unit),
      cm.Prec.highest(cm.keymap.of(Object.entries(KEYS).map(([name, key]) => ({ key, run: cmds[name], preventDefault: true })))),
      marks.extension,
      cm.lineNumbers(),
      cm.foldGutter({ openText: '⊟', closedText: '⊞' }),
      cm.highlightActiveLine(), cm.highlightActiveLineGutter(), cm.highlightSpecialChars(), cm.highlightSelectionMatches(),
      cm.history(), cm.drawSelection(), cm.dropCursor(), cm.rectangularSelection(), cm.crosshairCursor(),
      cm.indentOnInput(), cm.bracketMatching(), cm.closeBrackets(), cm.autocompletion(), cm.search({ top: false }),
      cm.keymap.of([...cm.closeBracketsKeymap, ...cm.completionKeymap, ...cm.searchKeymap, ...cm.historyKeymap, ...cm.foldKeymap, ...cm.defaultKeymap, cm.indentWithTab]),
      theme(cm),
      lang.of(languageExt(cm, null)), wrap.of(prefs.wrap ? cm.EditorView.lineWrapping : []), space.of(prefs.space ? cm.highlightWhitespace() : []),
      cm.EditorView.updateListener.of(onUpdate),
    ],
  });
  return { state, cmds };
}

// diffView shows two versions of a text side by side, read-only.
export function diffView(cm, parent, a, b, language) {
  const side = (doc) => ({ doc, extensions: [cm.lineNumbers(), cm.EditorState.readOnly.of(true), cm.EditorState.phrases.of(PHRASES), theme(cm), language || []] });
  return new cm.MergeView({ a: side(a), b: side(b), parent, collapseUnchanged: { margin: 3, minSize: 6 } });
}

const SHEBANG = [[/\b(ba|z|k|da)?sh\b/, 'Shell'], [/python/, 'Python'], [/node/, 'JavaScript'], [/perl/, 'Perl'], [/ruby/, 'Ruby'], [/php/, 'PHP']];

// guessLanguage picks a language by file name (looking through .bak and the
// like), then by the first line.
export function guessLanguage(cm, name, text) {
  const byName = (s) => cm.languages.find((l) => l.name === s) || null;
  const base = name.replace(/\.(bak|old|orig|save|backup|example|sample)([._-].*)?$/i, '').replace(/~$/, '');
  if (/^(\.bash.*|\.profile|\.zsh.*|\.env.*)$/.test(base)) return byName('Shell');
  const found = cm.LanguageDescription.matchFilename(cm.languages, base);
  if (found) return found;
  if (/\.(conf|cfg|cnf|service|timer|socket|mount|desktop|repo)$/i.test(base)) return byName('Properties files');
  const first = text.slice(0, 200).split('\n')[0];
  const hit = first.startsWith('#!') && SHEBANG.find(([re]) => re.test(first));
  return hit ? byName(hit[1]) : null;
}
