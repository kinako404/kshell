import { get, put } from './api.js';

// The settings every browser shares. They live on the server; the copy in
// localStorage is there at once when the page loads (theme.js reads it too).

const KEY = 'kshell.prefs';

export const prefs = { theme: 'system', confirm_close: true, reconnect: true, reconnect_min: 10, agent_terminal: true };

function take(next) {
  Object.assign(prefs, next);
  localStorage.setItem(KEY, JSON.stringify(prefs));
  window.setTheme(prefs.theme);
  window.dispatchEvent(new Event('prefschange'));
}

try {
  Object.assign(prefs, JSON.parse(localStorage.getItem(KEY)));
} catch {
  // the defaults do
}

export async function loadPrefs() {
  take(await get('settings/prefs'));
}

export async function setPrefs(change) {
  take(await put('settings/prefs', { ...prefs, ...change }));
}
