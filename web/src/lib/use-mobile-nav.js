// Phone navigation is owned by one module-level ref: the topbar button opens it
// and the sidebar drawer closes it, without a dedicated Pinia store. This
// mirrors use-copy.js, where language is also shared as a module singleton.
import { onBeforeUnmount, ref } from 'vue'

const open = ref(false)

/** Shared drawer state plus the three operations callers need. */
export function useMobileNav() {
  return {
    open,
    openMenu: () => { open.value = true },
    closeMenu: () => { open.value = false },
    toggleMenu: () => { open.value = !open.value },
  }
}

// The drawer state lives on this module, so it outlives any one component.
// The route-change watcher that closes it is a pre-flush watcher on Sidebar,
// and when the whole shell is torn down (logout) the parent re-renders and
// unmounts Sidebar before that watcher can run — leaving `open` stuck true and
// leaking an open drawer into the next login. An unmount hook always runs, so
// resetting here is the reliable place to close the drawer on teardown.
export function resetMobileNavOnUnmount() {
  onBeforeUnmount(() => { open.value = false })
}

// A phone drawer must not survive a rotation into the desktop breakpoint: at
// desktop width the hamburger is display:none, so a lingering drawer/backdrop
// has no visible control left to close it. Watching the media query and
// closing on entry to desktop keeps the state in step with the layout. The
// query is passed in so this is testable without a DOM or window.matchMedia.
// Returns the unregister function for the caller to run on unmount.
export function watchMobileNavBreakpoint(query) {
  const onChange = (event) => { if (event.matches) open.value = false }
  query.addEventListener('change', onChange)
  if (query.matches) open.value = false
  return () => query.removeEventListener('change', onChange)
}
