import { h, mount } from './dom.js';

// Tags on servers. They are kept without the #, which is only how they are
// shown and how a search asks for them.

const same = (a, b) => a.toLowerCase() === b.toLowerCase();

export function parseTags(text) {
  const out = [];
  for (const t of text.split(/[\s#＃,，、]+/)) if (t && !out.some((x) => same(x, t))) out.push(t);
  return out;
}

export const showTags = (tags) => tags.map((t) => `#${t}`).join(' ');

// allTags lists the tags in use, the most used first.
export function allTags(hosts) {
  const n = new Map();
  for (const t of hosts.flatMap((x) => x.tags)) n.set(t, (n.get(t) || 0) + 1);
  const out = [];
  for (const [t] of [...n].sort((a, b) => b[1] - a[1] || a[0].localeCompare(b[0], 'zh', { numeric: true }))) if (!out.some((x) => same(x, t))) out.push(t);
  return out;
}

// tagChip is a button showing a tag, always in the same colour.
export function tagChip(tag, attrs) {
  const el = h('button', { type: 'button', class: 'tag', ...attrs }, `#${tag}`);
  let hue = 0;
  for (const c of tag.toLowerCase()) hue = (hue * 31 + c.codePointAt(0)) % 360;
  el.style.setProperty('--hue', String(hue));
  return el;
}

// tagInput is a text box for tags, with the ones already in use below it to
// switch on and off. It returns {input, picks, value()}.
export function tagInput(tags, hosts) {
  const known = allTags(hosts);
  const picks = h('div', { class: 'tag-picks', role: 'group', 'aria-label': '用过的标签' });
  const input = h('input', { value: showTags(tags), autocomplete: 'off', spellcheck: 'false', placeholder: '#香港 #CN2，用空格隔开', oninput: () => render() });
  const value = () => parseTags(input.value);
  function render() {
    const now = value();
    mount(picks, known.map((t) => {
      const on = now.some((x) => same(x, t));
      return tagChip(t, {
        'aria-pressed': String(on),
        onclick: () => {
          input.value = showTags(on ? value().filter((x) => !same(x, t)) : [...value(), t]);
          const at = known.indexOf(t);
          render();
          picks.children[at].focus();
        },
      });
    }));
  }
  render();
  picks.hidden = !known.length;
  return { input, picks, value };
}
