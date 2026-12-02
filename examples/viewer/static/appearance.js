// Shared by browser hosts. Applying a palette changes CSS only.
export const themeOptions = [
  ['system', 'System'],
  ['yak-light', 'Yak Light'],
  ['yak-dark', 'Yak Dark'],
  ['github-light', 'GitHub Light'],
  ['latte', 'Catppuccin Latte'],
  ['nord', 'Nord'],
  ['mocha', 'Catppuccin Mocha'],
  ['violet-black', 'Violet Black'],
];

export function normalizeTheme(value) {
  return themeOptions.some(([id]) => id === value) ? value : 'system';
}

export function effectivePalette(preference, dark) {
  const theme = normalizeTheme(preference);
  return theme === 'system' ? (dark ? 'nord' : 'github-light') : theme;
}

export function applyTheme(preference, dark, root = document.documentElement) {
  const palette = effectivePalette(preference, dark);
  root.dataset.palette = palette;
  return palette;
}

export function watchTheme({ preference = 'system', root = document.documentElement,
  media = matchMedia('(prefers-color-scheme: dark)'), onChange } = {}) {
  let current = normalizeTheme(preference);
  function update() {
    const palette = applyTheme(current, media.matches, root);
    onChange?.(current, palette);
  }
  function systemChanged() { if (current === 'system') update(); }
  media.addEventListener('change', systemChanged);
  update();
  return {
    get: () => current,
    set(value) { current = normalizeTheme(value); update(); },
    dispose() { media.removeEventListener('change', systemChanged); },
  };
}
