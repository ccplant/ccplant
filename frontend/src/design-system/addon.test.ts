import { describe, expect, it } from 'vitest'
import { ADDON_DESIGN_SYSTEM_VERSION, getAddonAppearance } from './addon'

describe('addon design-system appearance', () => {
  it('exports only allowlisted semantic tokens and the color scheme', () => {
    document.documentElement.classList.add('dark')
    document.documentElement.style.setProperty('--cc-color-text', '#edf5f5')
    document.documentElement.style.setProperty('--cc-color-accent', '#176b73')

    expect(getAddonAppearance()).toEqual({
      version: ADDON_DESIGN_SYSTEM_VERSION,
      color_scheme: 'dark',
      tokens: { '--cc-color-text': '#edf5f5', '--cc-color-accent': '#176b73' },
    })
    expect(Object.keys(getAddonAppearance().tokens).every(name => name.startsWith('--cc-'))).toBe(true)
    document.documentElement.classList.remove('dark')
    document.documentElement.style.removeProperty('--cc-color-text')
    document.documentElement.style.removeProperty('--cc-color-accent')
  })
})
