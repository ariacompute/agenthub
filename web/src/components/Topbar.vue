<script setup>
import { computed } from 'vue'
import { useRouter } from 'vue-router'
import { useHubStore } from '../lib/store.js'
import { useAuthStore } from '../lib/auth-store.js'
import { useCopy } from '../lib/use-copy.js'
import { useMobileNav } from '../lib/use-mobile-nav.js'
import { LogOut, Menu, X } from '@lucide/vue'
import LanguageSwitcher from './LanguageSwitcher.vue'
import ThemeToggle from './ThemeToggle.vue'

const store = useHubStore()
const auth = useAuthStore()
const router = useRouter()
const { t } = useCopy('shell')
const account = useCopy('auth')
const { open, toggleMenu } = useMobileNav()

const mode = computed(() => store.health?.mode ?? 'mock')
const version = computed(() => store.health?.version ?? '')
const authMode = computed(() => store.health?.auth ?? '')
const menuLabel = computed(() => t(open.value ? 'navMenuClose' : 'navMenuOpen'))

async function signOut() {
  await auth.logout()
  router.replace({ name: 'login' })
}
</script>

<template>
  <header class="topbar">
    <button
      class="btn btn-ghost menu-toggle"
      type="button"
      aria-controls="mobile-nav"
      :aria-expanded="open"
      :aria-label="menuLabel"
      :title="menuLabel"
      @click="toggleMenu"
    >
      <X v-if="open" :size="18" />
      <Menu v-else :size="18" />
    </button>
    <span class="chip status-chip"><strong>{{ mode }}</strong></span>
    <!-- config.Version carries the tag verbatim, prefix included; the sidebar
         foot shows the fuller "version@commit". -->
    <span class="chip status-chip">{{ version }}</span>
    <span class="chip status-chip">auth: <strong>{{ authMode }}</strong></span>
    <div class="spacer"></div>
    <template v-if="auth.signedIn">
      <span class="chip account">
        <strong>{{ auth.user.email }}</strong>
        <span v-if="auth.isOwner" class="chip owner-badge">{{ account.t('ownerBadge') }}</span>
      </span>
      <button class="btn btn-ghost logout-btn" type="button" :aria-label="account.t('actionLogout')" @click="signOut">
        <LogOut :size="14" />
        <span class="logout-label">{{ account.t('actionLogout') }}</span>
      </button>
    </template>
    <LanguageSwitcher />
    <ThemeToggle />
  </header>
</template>

<style scoped>
.account {
  max-width: 280px;
}

.account strong {
  overflow: hidden;
  text-overflow: ellipsis;
  white-space: nowrap;
}

.btn {
  min-width: 0;
}

/* The toggle only exists on phone widths; the desktop rail keeps its own
   collapse control. A 44px square keeps it reachable with a thumb. */
.menu-toggle {
  display: none;
  padding: 0;
  inline-size: 44px;
  block-size: 44px;
  flex: none;
  align-items: center;
  justify-content: center;
}

.owner-badge {
  flex: none;
}

@media (max-width: 767px) {
  .menu-toggle {
    display: flex;
  }

  .status-chip,
  .owner-badge,
  .logout-label {
    display: none;
  }

  .account {
    max-width: 9rem;
  }

  .logout-btn {
    padding: 0;
    inline-size: 44px;
    block-size: 44px;
    display: grid;
    place-items: center;
    flex: none;
  }
}
</style>
