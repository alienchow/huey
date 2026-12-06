/**
 * Huey Finance Theme System (`theme.js`).
 * Manages `data-theme` on `<html>` and persists selection in `localStorage` (`huey_theme`).
 */

export const STORAGE_KEY_THEME = 'huey_theme';

export const THEMES = [
  {
    id: 'swiss',
    name: 'Zürich',
    subtitle: 'Sharp Swiss grid · obsidian & off-white',
    swatches: ['#F7F7F5', '#18181B', '#E12D1C', '#0F766E'],
    mascotSrc: 'assets/huey_swiss.png',
  },
  {
    id: 'classic',
    name: 'Nostalgia',
    subtitle: 'Beveled cerulean chrome & charcoal cards',
    swatches: ['#1B7FA6', '#3B464C', '#9BD64D', '#DFEEF5'],
    mascotSrc: 'assets/huey_classic.png',
  },
  {
    id: 'midnight',
    name: 'Midnight',
    subtitle: 'Sleek dark elevation & luminous accents',
    swatches: ['#0E1116', '#161B22', '#2563EB', '#34D399'],
    mascotSrc: 'assets/huey_midnight.png',
  },
  {
    id: 'forest',
    name: 'Forest',
    subtitle: 'Warm serif ivory ledger & deep pine',
    swatches: ['#F5F3EC', '#1E3A2F', '#1F6E4A', '#DDE5DD'],
    mascotSrc: 'assets/huey_forest.png',
  },
  {
    id: 'silicon_valley',
    name: 'Silicon Valley',
    subtitle: 'Sunlit California cream, highway blue & sandstone',
    swatches: ['#FAF7F2', '#F2EFE9', '#1A73E8', '#1E8E3E'],
    mascotSrc: 'assets/huey_silicon_valley.png',
  },
];

const VALID_THEME_IDS = new Set(THEMES.map((t) => t.id));
const THEME_MASCOT_MAP = new Map(THEMES.map((t) => [t.id, t.mascotSrc]));

export function normalizeThemeId(id) {
  const s = String(id || '').trim().toLowerCase();
  return VALID_THEME_IDS.has(s) ? s : 'swiss';
}

export function getTheme() {
  try {
    const attr = document.documentElement.getAttribute('data-theme');
    if (VALID_THEME_IDS.has(attr)) return attr;
    const saved = localStorage.getItem(STORAGE_KEY_THEME);
    if (VALID_THEME_IDS.has(saved)) return saved;
  } catch {
    // ignore storage errors
  }
  return 'swiss';
}

export function getMascotSrc(themeId = getTheme()) {
  const id = normalizeThemeId(themeId);
  return THEME_MASCOT_MAP.get(id) || 'assets/huey_swiss.png';
}

export function syncMascotImages(themeId = getTheme()) {
  const src = getMascotSrc(themeId);
  document.querySelectorAll('img[data-huey-mascot]').forEach((img) => {
    if (img.getAttribute('src') !== src) {
      img.setAttribute('src', src);
    }
  });
  const favicon = document.querySelector('link[rel="icon"]');
  if (favicon && favicon.getAttribute('href') !== src) {
    favicon.setAttribute('href', src);
  }
}

export function setTheme(id) {
  const next = normalizeThemeId(id);
  document.documentElement.setAttribute('data-theme', next);
  try {
    localStorage.setItem(STORAGE_KEY_THEME, next);
  } catch {
    // ignore storage errors
  }
  syncMascotImages(next);
  window.dispatchEvent(new CustomEvent('huey:theme-change', { detail: { theme: next } }));
  return next;
}

export function initTheme() {
  const current = getTheme();
  document.documentElement.setAttribute('data-theme', current);
  syncMascotImages(current);
  return current;
}
