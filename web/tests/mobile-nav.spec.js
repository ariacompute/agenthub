import { beforeEach, describe, expect, it, vi } from 'vitest'
import { createRenderer, defineComponent } from 'vue'
import { resetMobileNavOnUnmount, useMobileNav, watchMobileNavBreakpoint } from '../src/lib/use-mobile-nav.js'

// The console has no jsdom; a hand-rolled renderer is enough to drive the
// component lifecycle hooks, which is what resetMobileNavOnUnmount owns.
const renderer = createRenderer({
  createElement: (tag) => ({ tag, children: [] }),
  createText: (text) => ({ text }),
  createComment: (text) => ({ text }),
  setText: () => {},
  setElementText: () => {},
  insert: () => {},
  remove: () => {},
  parentNode: () => null,
  nextSibling: () => null,
  patchProp: () => {},
})

function mountShellWithDrawer() {
  const Shell = defineComponent({
    setup() {
      resetMobileNavOnUnmount()
      return () => null
    },
  })
  const app = renderer.createApp(Shell)
  app.mount({ children: [] })
  return app
}

function fakeMediaQuery(matches = false) {
  const handlers = []
  return {
    matches,
    handlers,
    addEventListener: vi.fn((type, fn) => { if (type === 'change') handlers.push(fn) }),
    removeEventListener: vi.fn((type, fn) => {
      if (type !== 'change') return
      const i = handlers.indexOf(fn)
      if (i >= 0) handlers.splice(i, 1)
    }),
    emit: (value) => { for (const fn of [...handlers]) fn({ matches: value }) },
  }
}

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

describe('mobile navigation lifecycle', () => {
  beforeEach(() => {
    useMobileNav().closeMenu()
  })

  it('closes the drawer when the shell unmounts, so it is closed after a re-login', () => {
    const nav = useMobileNav()
    const first = mountShellWithDrawer()
    nav.openMenu()
    expect(nav.open.value).toBe(true)
    first.unmount()
    expect(nav.open.value).toBe(false)
    // A fresh shell (the next login) must not inherit an open drawer.
    const second = mountShellWithDrawer()
    expect(nav.open.value).toBe(false)
    second.unmount()
  })

  it('closes on entry to the desktop breakpoint and stays closed on return to phone', () => {
    const nav = useMobileNav()
    const query = fakeMediaQuery(false)
    const stop = watchMobileNavBreakpoint(query)
    nav.openMenu()
    expect(nav.open.value).toBe(true)
    query.emit(true) // rotated / resized into desktop width
    expect(nav.open.value).toBe(false)
    query.emit(false) // back to phone width: no auto-reopen
    expect(nav.open.value).toBe(false)
    stop()
  })

  it('closes immediately when mounted already at desktop width', () => {
    const nav = useMobileNav()
    nav.openMenu()
    const query = fakeMediaQuery(true)
    const stop = watchMobileNavBreakpoint(query)
    expect(nav.open.value).toBe(false)
    stop()
  })

  it('stops reacting to the breakpoint after the listener is removed', () => {
    const nav = useMobileNav()
    const query = fakeMediaQuery(false)
    const stop = watchMobileNavBreakpoint(query)
    stop()
    nav.openMenu()
    query.emit(true)
    expect(nav.open.value).toBe(true)
    nav.closeMenu()
  })
})
