// Persistence belongs to the viewer origin. Embedded clients supply their own storage.
import { normalizeTheme, themeOptions, watchTheme } from './appearance.js';

const key = 'yak-color-theme';
const legacyKey = 'yak-viewer-theme';

function readPreference() {
  try {
    const stored = localStorage.getItem(key);
    if (stored !== null) return normalizeTheme(stored);
    const legacy = localStorage.getItem(legacyKey);
    let theme;
    if (legacy === '"light"' || legacy === 'light') theme = 'yak-light';
    if (legacy === '"dark"' || legacy === 'dark') theme = 'yak-dark';
    if (theme) {
      try { localStorage.setItem(key, theme); localStorage.removeItem(legacyKey); } catch { /* read-only storage */ }
      return theme;
    }
  } catch { /* private or unavailable storage */ }
  return 'system';
}

export function installAppearance(select) {
  for (const [value, label] of themeOptions) select.add(new Option(label, value));
  const controller = watchTheme({ preference: readPreference(), onChange: preference => { select.value = preference; } });
  select.addEventListener('change', () => {
    controller.set(select.value);
    try { localStorage.setItem(key, controller.get()); } catch { /* keep the choice for this page */ }
  });
  window.addEventListener('storage', event => {
    if (event.key === null || event.key === key) controller.set(readPreference());
  });
}
