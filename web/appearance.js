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

  document.addEventListener('DOMContentLoaded', () => {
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
      root.dataset.scheme = schemes.value;
      try {
        localStorage.setItem(storageKey, JSON.stringify({ mode: root.dataset.mode, scheme: schemes.value }));
      } catch {
        // The chosen appearance still applies for this page.
      }
    }

    toggle.addEventListener('change', applyAppearance);
    schemes.addEventListener('change', applyAppearance);
  });
})();
