// Phone navigation is owned by one module-level ref: the topbar button opens it
// and the sidebar drawer closes it, without a dedicated Pinia store. This
// mirrors use-copy.js, where language is also shared as a module singleton.
import { ref } from 'vue'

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
