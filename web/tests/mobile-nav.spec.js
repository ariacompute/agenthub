import { beforeEach, describe, expect, it } from 'vitest'
import { useMobileNav } from '../src/lib/use-mobile-nav.js'

describe('mobile navigation state', () => {
  beforeEach(() => {
    useMobileNav().closeMenu()
  })

  it('starts closed', () => {
    expect(useMobileNav().open.value).toBe(false)
  })

  it('opens, closes and toggles', () => {
    const nav = useMobileNav()
    nav.openMenu()
    expect(nav.open.value).toBe(true)
    nav.closeMenu()
    expect(nav.open.value).toBe(false)
    nav.toggleMenu()
    expect(nav.open.value).toBe(true)
    nav.toggleMenu()
    expect(nav.open.value).toBe(false)
  })

  it('is shared between the topbar and the sidebar', () => {
    const topbar = useMobileNav()
    const sidebar = useMobileNav()
    topbar.openMenu()
    expect(sidebar.open.value).toBe(true)
    sidebar.closeMenu()
    expect(topbar.open.value).toBe(false)
  })
})
