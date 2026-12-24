export const ADDON_DESIGN_SYSTEM_VERSION = 1 as const

export type AddonAppearance = {
  version: typeof ADDON_DESIGN_SYSTEM_VERSION
  color_scheme: 'light' | 'dark'
  tokens: Record<string, string>
}

const addonTokenNames = [
  '--cc-color-canvas', '--cc-color-surface', '--cc-color-surface-subtle',
  '--cc-color-text', '--cc-color-text-muted', '--cc-color-border',
  '--cc-color-border-strong', '--cc-color-accent', '--cc-color-accent-hover',
  '--cc-color-accent-soft', '--cc-color-on-accent', '--cc-color-info',
  '--cc-color-success', '--cc-color-warning', '--cc-color-danger',
  '--cc-radius-control', '--cc-radius-surface', '--cc-focus-ring',
] as const

/** Build a non-sensitive, allowlisted theme snapshot for a cross-origin addon. */
export function getAddonAppearance(root: HTMLElement = document.documentElement): AddonAppearance {
  const styles = getComputedStyle(root)
  const followsDarkPreference = !root.classList.contains('light')
    && typeof window.matchMedia === 'function'
    && window.matchMedia('(prefers-color-scheme: dark)').matches
  return {
    version: ADDON_DESIGN_SYSTEM_VERSION,
    color_scheme: root.classList.contains('dark') || followsDarkPreference ? 'dark' : 'light',
    tokens: Object.fromEntries(addonTokenNames.map(name => [name, styles.getPropertyValue(name).trim()]).filter(([, value]) => value)),
  }
}
