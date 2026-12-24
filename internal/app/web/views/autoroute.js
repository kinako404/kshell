import { h, mount, errorBox } from '../lib/dom.js';
import { get, put, post, isAbort } from '../lib/api.js';
import { openWindow } from '../lib/window.js';
import { proxiesView, proxyAddr, PROXIES_WINDOW, PROXY_KINDS } from './proxies.js';

// 傻瓜跳板 in the settings: which way to go for servers in which country or
// continent. Every change is stored at once.

const SOURCES = ['ip.sb', 'country.is'];
const CONTINENTS = { AS: '亚洲', EU: '欧洲', NA: '北美洲', SA: '南美洲', AF: '非洲', OC: '大洋洲', AN: '南极洲' };
const COMMON = ['CN', 'HK', 'TW', 'JP', 'KR', 'SG', 'US', 'GB', 'DE', 'FR', 'NL', 'RU', 'CA', 'AU'];
const COUNTRIES = ('AD AE AF AG AI AL AM AO AQ AR AS AT AU AW AX AZ BA BB BD BE BF BG BH BI BJ BL BM BN BO BQ BR BS BT BW BY BZ CA CC CD CF CG CH CI CK CL CM CN CO CR CU CV CW CX CY CZ '
  + 'DE DJ DK DM DO DZ EC EE EG EH ER ES ET FI FJ FK FM FO FR GA GB GD GE GF GG GH GI GL GM GN GP GQ GR GT GU GW GY HK HN HR HT HU ID IE IL IM IN IO IQ IR IS IT JE JM JO JP '
  + 'KE KG KH KI KM KN KP KR KW KY KZ LA LB LC LI LK LR LS LT LU LV LY MA MC MD ME MF MG MH MK ML MM MN MO MP MQ MR MS MT MU MV MW MX MY MZ NA NC NE NF NG NI NL NO NP NR NU NZ OM '
  + 'PA PE PF PG PH PK PL PM PR PS PT PW PY QA RE RO RS RU RW SA SB SC SD SE SG SH SI SK SL SM SN SO SR SS ST SV SX SY SZ TC TD TG TH TJ TK TL TM TN TO TR TT TV TW TZ '
  + 'UA UG US UY UZ VA VC VE VG VI VN VU WF WS XK YE YT ZA ZM ZW').split(' ');
const SHORT = { HK: '香港', MO: '澳门', TW: '台湾' };

const names = new Intl.DisplayNames(['zh-CN'], { type: 'region' });
export const countryName = (code) => SHORT[code] || (code ? names.of(code) : '');

const byName = COUNTRIES.map((c) => [c, countryName(c)]).sort((a, b) => a[1].localeCompare(b[1], 'zh'));

function regionSelect(current, onchange) {
  const opt = (kind, code, text) => h('option', { value: `${kind}:${code}`, selected: `${kind}:${code}` === current }, text);
  return h('select', { 'aria-label': '国家 / 大洲', onchange },
    current ? null : h('option', { value: '' }, '选择国家 / 大洲'),
    h('optgroup', { label: '大洲' }, Object.entries(CONTINENTS).map(([c, text]) => opt('continent', c, text))),
    h('optgroup', { label: '常用' }, COMMON.map((c) => opt('country', c, countryName(c)))),
    h('optgroup', { label: '全部国家 / 地区' }, byName.filter(([c]) => !COMMON.includes(c)).map(([c, text]) => opt('country', c, text))));
}

export function autoRouteSection(signal) {
  let route = { enabled: false, source: SOURCES[0], default_proxy: 0, rules: [] };
  let proxies = [];
  // rules being added, with no region chosen yet, are only on this page
  let drafts = [];
  const msg = h('div');
  const box = h('div');
  const result = h('div', { class: 'route-result' });

  const proxySelect = (current, onchange, label) => h('select', { 'aria-label': label, onchange },
    h('option', { value: '0' }, '直出'),
    proxies.map((p) => h('option', { value: String(p.id), selected: p.id === current }, `${p.name}（${PROXY_KINDS[p.kind]} ${proxyAddr(p)}）`)));

  async function save(next) {
    try {
      route = await put('autoroute', next);
      mount(msg);
      mount(result);
    } catch (err) {
      mount(msg, errorBox(err));
    }
    render();
  }

  function ruleRow(rule, set, remove) {
    const changed = () => {
      const [kind, code = ''] = region.value.split(':');
      set({ kind, code, proxy_id: Number(via.value) });
    };
    const region = regionSelect(rule.code ? `${rule.kind}:${rule.code}` : '', changed);
    const via = proxySelect(rule.proxy_id, changed, '走哪条');
    return h('div', { class: 'route-row' }, region, via,
      h('button', { type: 'button', class: 'small', 'aria-label': '删除这条规则', title: '删除这条规则', onclick: remove }, '×'));
  }

  function render() {
    const on = h('input', { type: 'checkbox', checked: route.enabled, onchange: () => save({ ...route, enabled: on.checked }) });
    const other = proxySelect(route.default_proxy, () => save({ ...route, default_proxy: Number(other.value) }), '默认走哪条');
    mount(box,
      h('label', { class: 'set-row' }, on, '开启：按服务器所在地区自动选择线路'),
      h('div', { class: 'set-row set-sub', role: 'radiogroup', 'aria-label': 'IP 库' }, h('span', { class: 'set-name' }, 'IP 库'),
        SOURCES.map((s) => h('label', { class: 'set-choice' },
          h('input', { type: 'radio', name: 'geo-source', value: s, checked: s === route.source, onchange: () => save({ ...route, source: s }) }), s))),
      h('div', { class: route.enabled ? 'route-rules' : 'route-rules off' },
        h('div', { class: 'route-row' }, h('span', { class: 'route-default' }, '默认'), other, h('span')),
        route.rules.map((r, i) => ruleRow(r,
          (next) => save({ ...route, rules: route.rules.map((x, k) => (k === i ? next : x)) }),
          () => save({ ...route, rules: route.rules.filter((x, k) => k !== i) }))),
        drafts.map((r, i) => ruleRow(r,
          (next) => {
            if (next.code) {
              drafts = drafts.filter((x, k) => k !== i);
              save({ ...route, rules: [...route.rules, next] });
            } else drafts[i] = next;
          },
          () => {
            drafts = drafts.filter((x, k) => k !== i);
            render();
          })),
        h('div', { class: 'route-tools' },
          h('button', { type: 'button', class: 'small', onclick: () => { drafts.push({ kind: 'country', code: '', proxy_id: 0 }); render(); } }, '+ 添加规则'),
          h('button', { type: 'button', class: 'link small', onclick: () => openWindow('代理', proxiesView, PROXIES_WINDOW) }, '添加或管理代理…'))));
  }

  async function load() {
    try {
      const [a, p] = await Promise.all([get('autoroute', signal), get('proxies', signal)]);
      route = a;
      proxies = p.proxies;
      mount(msg);
      render();
    } catch (err) {
      if (!isAbort(err)) mount(msg, errorBox(err));
    }
  }

  const host = h('input', { placeholder: 'IP 或域名', required: true, autocomplete: 'off', spellcheck: 'false', 'aria-label': '要测试的 IP 或域名' });
  const go = h('button', { type: 'submit', class: 'small' }, '看走哪条');
  const tester = h('form', {
    class: 'route-row route-test',
    onsubmit: async (e) => {
      e.preventDefault();
      go.disabled = true;
      try {
        const r = await post('autoroute/test', { host: host.value }, signal);
        const why = {
          private: '内网地址，始终直出',
          country: `匹配“${countryName(r.country)}”`,
          continent: `${countryName(r.country)}，匹配“${CONTINENTS[r.continent]}”`,
          default: r.note ? `${r.note}，走默认` : `${countryName(r.country)}，没有对应的规则，走默认`,
        }[r.match];
        mount(result, h('span', { class: 'strong' }, r.proxy || '直出'), h('span', { class: 'hint' }, `　${r.ip}${r.ip ? '　' : ''}${why}`));
      } catch (err) {
        if (!isAbort(err)) mount(result, errorBox(err));
      } finally {
        go.disabled = false;
      }
    },
  }, host, go);

  load();
  window.addEventListener('proxieschange', load, { signal });
  return h('section', { class: 'set-group' }, h('h3', null, '傻瓜跳板'), box, msg, tester, result,
    h('p', { class: 'hint route-note' }, '用于跳板方式是“自动”的服务器。每次连接时先在本地解析出 IP，再用选定的 IP 库查地区（结果保留 7 天，换库后重新查）。国家优先于大洲；内网地址始终直出。'));
}
