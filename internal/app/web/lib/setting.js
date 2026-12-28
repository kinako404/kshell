import { h } from './dom.js';

// The rows of the settings pages: what it is on the left with a line of
// explanation under it, the control on the right.

let ids = 0;

export const toggle = (attrs) => h('input', { type: 'checkbox', role: 'switch', class: 'switch', ...attrs });

// choice is a few radio buttons in one strip; options are [value, text].
// It returns the group's node and set(value).
export function choice(options, onchange) {
  const name = `choice-${++ids}`;
  const radios = options.map(([value]) => h('input', { type: 'radio', name, value, onchange: () => onchange(value) }));
  return {
    el: h('div', { class: 'seg', role: 'radiogroup' }, options.map(([, text], i) => h('label', null, radios[i], text))),
    set: (value) => { for (const r of radios) r.checked = r.value === value; },
  };
}

// setting is one row. unit goes behind the control.
export function setting(label, control, hint, unit) {
  const id = `set-${++ids}`;
  const group = control.getAttribute('role') === 'radiogroup';
  if (group) control.setAttribute('aria-labelledby', id);
  else control.id = id;
  if (hint) control.setAttribute('aria-describedby', `${id}-hint`);
  return h('div', { class: 'set-line' },
    h('div', { class: 'set-label' },
      control.tagName === 'BUTTON' ? h('span', null, label)
        : group ? h('span', { id }, label) : h('label', { for: id }, label),
      hint ? h('p', { class: 'hint', id: `${id}-hint` }, hint) : null),
    h('div', { class: 'set-ctl' }, control, unit ? h('span', null, unit) : null));
}
