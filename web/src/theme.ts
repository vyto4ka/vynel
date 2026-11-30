// Panel theme. The colors are tokens in styles.css: «miku» is the default set on :root, the
// others are Catppuccin palettes (Mocha, Macchiato, Frappé, Latte) applied via data-theme.
// «custom» keeps the Miku neutrals and derives every accent token from two colors the admin picks.
// The choice is client-side only, like the interface mode and language.
export type Theme = 'miku' | 'mocha' | 'macchiato' | 'frappe' | 'latte' | 'custom'
export type CustomColors = { primary: string; secondary: string }

export const themes: { id: Exclude<Theme, 'custom'>; name: string; base: string }[] = [
  { id: 'miku', name: 'Miku', base: '#1e2125' },
  { id: 'mocha', name: 'Mocha', base: '#1e1e2e' },
  { id: 'macchiato', name: 'Macchiato', base: '#24273a' },
  { id: 'frappe', name: 'Frappé', base: '#303446' },
  { id: 'latte', name: 'Latte', base: '#eff1f5' },
]

export const defaultCustom: CustomColors = { primary: '#48d1c7', secondary: '#f04a9d' }

const key = 'vynel.theme'
const customKey = 'vynel.theme.custom'
const hex = /^#[0-9a-f]{6}$/i

export function loadTheme(): Theme {
  try {
    const saved = localStorage.getItem(key)
    return saved === 'custom' || themes.some((x) => x.id === saved) ? (saved as Theme) : 'miku'
  } catch {
    return 'miku'
  }
}

export function loadCustom(): CustomColors {
  try {
    const saved = JSON.parse(localStorage.getItem(customKey) ?? '{}')
    return {
      primary: hex.test(saved?.primary) ? saved.primary : defaultCustom.primary,
      secondary: hex.test(saved?.secondary) ? saved.secondary : defaultCustom.secondary,
    }
  } catch {
    return defaultCustom
  }
}

export function saveCustom(colors: CustomColors) {
  try { localStorage.setItem(customKey, JSON.stringify(colors)) } catch { /* приватный режим */ }
}

// onColor picks black or white text for a filled accent: whichever contrasts more (WCAG luminance,
// the crossover sits at ≈0.18).
export function onColor(color: string): string {
  const lin = (i: number) => {
    const c = parseInt(color.slice(i, i + 2), 16) / 255
    return c <= 0.04045 ? c / 12.92 : ((c + 0.055) / 1.055) ** 2.4
  }
  const l = 0.2126 * lin(1) + 0.7152 * lin(3) + 0.0722 * lin(5)
  return l > 0.18 ? '#101214' : '#ffffff'
}

// applyTheme sets the palette on <html> and keeps meta theme-color in sync with the theme's base,
// so the browser UI (tab, mobile address bar) follows the theme without a reload.
export function applyTheme(theme: Theme) {
  const root = document.documentElement
  root.dataset.theme = theme
  try { localStorage.setItem(key, theme) } catch { /* приватный режим */ }
  const custom = theme === 'custom' ? loadCustom() : null
  for (const [name, value] of [
    ['--custom-primary', custom?.primary],
    ['--custom-secondary', custom?.secondary],
    ['--custom-on-primary', custom && onColor(custom.primary)],
    ['--custom-on-secondary', custom && onColor(custom.secondary)],
  ] as const) {
    if (value) root.style.setProperty(name, value)
    else root.style.removeProperty(name)
  }
  const base = themes.find((x) => x.id === (custom ? 'miku' : theme))?.base
  if (base) document.querySelector('meta[name="theme-color"]')?.setAttribute('content', base)
}
