(() => {
  const storageKey = 'papermcdash.appearance';
  const root = document.documentElement;
  let mode = 'auto';
  let scheme = 'default';
  try {
    const saved = JSON.parse(localStorage.getItem(storageKey));
    if (saved?.mode === 'light' || saved?.mode === 'dark') mode = saved.mode;
    if (typeof saved?.scheme === 'string') scheme = saved.scheme;
  } catch {
    // Use defaults if storage is unavailable or the saved value is invalid.
  }
  root.dataset.mode = mode;
  root.dataset.scheme = scheme;
  const colors = document.createElement('meta');
  colors.name = 'color-scheme';
  colors.content = mode === 'auto' ? 'light dark' : mode;
  document.head.append(colors);

  document.addEventListener('readystatechange', () => {
    if (document.readyState !== 'interactive') return;
    const toggle = document.querySelector('.mode-toggle');
    if (!toggle) return;
    const modes = [...toggle.querySelectorAll('input')];
    const schemes = document.getElementById('color-scheme');
    schemes.value = scheme;
    if (!schemes.value) schemes.value = 'default';
    for (const input of modes) input.checked = input.value === mode;
    root.dataset.scheme = schemes.value;

    function applyAppearance() {
      root.dataset.mode = modes.find(input => input.checked).value;
      colors.content = root.dataset.mode === 'auto' ? 'light dark' : root.dataset.mode;
      root.dataset.scheme = schemes.value;
      document.dispatchEvent(new Event('appearancechange'));
      try {
        localStorage.setItem(storageKey, JSON.stringify({ mode: root.dataset.mode, scheme: schemes.value }));
      } catch {
        // The chosen appearance still applies for this page.
      }
    }

    toggle.addEventListener('change', applyAppearance);
    schemes.addEventListener('change', applyAppearance);
    matchMedia('(prefers-color-scheme: dark)').addEventListener('change', () => {
      if (root.dataset.mode === 'auto') document.dispatchEvent(new Event('appearancechange'));
    });
  });
})();
