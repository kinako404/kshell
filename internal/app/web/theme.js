// Runs before the page is drawn, so that it does not flash in the wrong
// theme. data-theme on <html> is what style.css goes by.
(() => {
  const dark = matchMedia('(prefers-color-scheme: dark)');
  let choice = 'system';
  try {
    choice = JSON.parse(localStorage.getItem('kshell.prefs')).theme;
  } catch {
    // not set yet
  }
  const apply = () => {
    const theme = choice === 'dark' || choice === 'light' ? choice : dark.matches ? 'dark' : 'light';
    if (document.documentElement.dataset.theme === theme) return;
    document.documentElement.dataset.theme = theme;
    window.dispatchEvent(new Event('themechange'));
  };
  window.setTheme = (next) => {
    choice = next;
    apply();
  };
  dark.addEventListener('change', apply);
  apply();
})();
