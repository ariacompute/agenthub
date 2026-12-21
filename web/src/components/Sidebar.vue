<script setup>
import { computed, nextTick, onMounted, onUnmounted, ref, watch } from 'vue'
import { RouterLink, useRoute } from 'vue-router'
import { useCopy } from '../lib/use-copy.js'
import { useHubStore } from '../lib/store.js'
import { useAuthStore } from '../lib/auth-store.js'
import { resetMobileNavOnUnmount, useMobileNav, watchMobileNavBreakpoint } from '../lib/use-mobile-nav.js'
import { useEscape } from '../lib/use-dismiss.js'
import { BookOpen, Boxes, ChevronLeft, ChevronRight, Cloud, Library, Network, ScrollText, Shield, Terminal, Workflow, X } from '@lucide/vue'
import BrandMark from './BrandMark.vue'

const route = useRoute()
const store = useHubStore()
const auth = useAuthStore()
const { t } = useCopy('shell')
const { t: auditT } = useCopy('audit')
const { open, closeMenu } = useMobileNav()

// Collapsing is a choice, not a breakpoint: it is remembered the same way the
// theme is, and the width lives on <html> so the sidebar, the main column and
// the topbar move together off one token.
const STORAGE_KEY = 'agenthub.sidebar'
const collapsed = ref(false)

function apply(next) {
  collapsed.value = next
  if (typeof document !== 'undefined') {
    document.documentElement.dataset.sidebar = next ? 'collapsed' : 'expanded'
    window.localStorage.setItem(STORAGE_KEY, next ? 'collapsed' : 'expanded')
  }
}

onMounted(() => {
  const stored = typeof window !== 'undefined' ? window.localStorage.getItem(STORAGE_KEY) : null
  apply(stored === 'collapsed')
})

const toggleLabel = computed(() => t(collapsed.value ? 'sidebarExpand' : 'sidebarCollapse'))
const toggleIcon = computed(() => (collapsed.value ? ChevronRight : ChevronLeft))

const items = computed(() => {
  const base = [
    { to: '/registry', label: t('navRegistry'), icon: Boxes },
    { to: '/trace', label: t('navTrace'), icon: Workflow },
    { to: '/topology', label: t('navTopology'), icon: Network },
  ]
  // The administration screen is only offered to accounts that can use it:
  // a link that answers 403 is worse than no link.
  // Registry governance is its own pair of screens: curating what is
  // discoverable and pulling from upstream registries are both operator jobs,
  // not everyday registry browsing.
  if (auth.can('registries:manage') || auth.can('registry:curate')) {
    base.push({ to: '/registries', label: t('navRegistries'), icon: Library })
  }
  if (auth.can('sources:manage')) {
    base.push({ to: '/sources', label: t('navSources'), icon: Cloud })
  }
  // The playground sits with the operator screens, right after the upstream
  // registries, and is gated on the same permission the route guard asks for.
  if (auth.can('tasks:write')) {
    base.push({ to: '/playground', label: t('navPlayground'), icon: Terminal })
  }
  // The audit trail is its own permission: an operator who may read every
  // account's calls is not necessarily allowed to administer users.
  if (auth.can('audit:read')) {
    base.push({ to: '/audit', label: auditT('title'), icon: ScrollText })
  }
  if (auth.can('users:manage') || auth.can('roles:manage') || auth.can('grants:manage') || auth.can('backups:manage')) {
    base.push({ to: '/admin', label: t('navAdmin'), icon: Shield })
  }
  // Documentation comes last and is never gated: it describes what the console
  // does, so any signed-in account may read it. Administration above appears and
  // disappears with its permissions; the docs entry must not follow it.
  base.push({ to: '/docs', label: t('navDocs'), icon: BookOpen })
  return base
})

// "version@commit", e.g. v0.2.0@1a2b3c4. The server stamps both at build time;
// the commit is trimmed here so a longer hash can never overflow the foot.
const build = computed(() => {
  const version = store.health?.version ?? ''
  const commit = String(store.health?.commit ?? '').slice(0, 7)
  return commit ? `${version}@${commit}` : version
})

// Divergence from the tag, e.g. "+2" and/or "dirty". Empty when the build sits
// exactly on a clean tag. Both halves are server-side enum-ish data, so they
// are rendered verbatim and never translated.
const buildNote = computed(() => store.health?.buildNote ?? '')

// Polled runtime versions, e.g. "agent 1.20.0 · dsh 0.2.2-rc.2". Like the hub
// stamp these are data, never translated; a missing value is simply left out.
// A stale cache (agent-cloud unreachable for more than two intervals) or a
// mixed fleet (successful targets disagree) is called out rather than silently
// passing off a single summary as the whole truth.
const runtimeVersionsStale = computed(() => Boolean(store.health?.runtimeVersions?.stale))
const runtimeVersionsMixed = computed(() => Boolean(store.health?.runtimeVersions?.mixed))
const componentVersions = computed(() => {
  const parts = []
  const agent = store.health?.agentVersion ?? ''
  const dsh = store.health?.dshVersion ?? ''
  if (agent) parts.push(`agent ${agent}`)
  if (dsh) parts.push(`dsh ${dsh}`)
  if (runtimeVersionsMixed.value) parts.push('mixed')
  if (runtimeVersionsStale.value) parts.push('stale')
  return parts.join(' · ')
})

// Full text for the tooltip and the phone drawer, where a longer label fits.
const buildLabel = computed(() => [build.value, buildNote.value, componentVersions.value].filter(Boolean).join(' · '))

// The phone drawer shares Escape handling with every other overlay in the
// console, closes on navigation, and locks the page behind it. Focus moves to
// the close button so a keyboard or screen reader lands inside the dialog.
const closeButton = ref(null)
let previousOverflow = ''
let stopBreakpointWatch = null

useEscape(open, closeMenu)
watch(() => route.fullPath, closeMenu)
// A route watcher cannot close the drawer on logout: the parent unmounts this
// component before the watcher runs. The unmount hook can, and the breakpoint
// watch keeps a rotated-to-desktop drawer from stranding its backdrop.
resetMobileNavOnUnmount()
onMounted(() => {
  if (typeof window !== 'undefined' && window.matchMedia) {
    stopBreakpointWatch = watchMobileNavBreakpoint(window.matchMedia('(min-width: 768px)'))
  }
})

watch(open, async (value) => {
  if (typeof document === 'undefined') return
  if (value) {
    previousOverflow = document.body.style.overflow
    document.body.style.overflow = 'hidden'
    await nextTick()
    closeButton.value?.focus()
  } else {
    document.body.style.overflow = previousOverflow
  }
})

onUnmounted(() => {
  stopBreakpointWatch?.()
  if (typeof document !== 'undefined') document.body.style.overflow = previousOverflow
})
</script>

<template>
  <aside class="sidebar">
    <div class="brand">
      <div class="brand-mark" aria-hidden="true">
        <BrandMark :size="30" />
      </div>
      <div>
        <div class="brand-name">AgentHub</div>
        <div class="brand-tagline">{{ t('brandTagline') }}</div>
      </div>
    </div>

    <nav class="nav">
      <RouterLink
        v-for="item in items"
        :key="item.to"
        :to="item.to"
        class="nav-item"
        :class="{ active: route.path === item.to }"
        :aria-label="item.label"
        :title="item.label"
      >
        <component :is="item.icon" :size="16" />
        <span>{{ item.label }}</span>
      </RouterLink>
    </nav>

    <div class="sidebar-foot">
      <!-- One fact per line: the hub stamp, the polled companion versions, and
           the tag divergence note. Inline companion versions overflowed the
           default 236px rail and were ellipsized away. -->
      <span v-if="build" class="sidebar-build" :title="buildLabel">{{ build }}</span>
      <span
        v-if="componentVersions"
        class="sidebar-build-components"
        :class="{ 'is-stale': runtimeVersionsStale }"
        :title="buildLabel"
      >{{ componentVersions }}</span>
      <span v-if="buildNote" class="sidebar-build sidebar-build-note" :title="buildLabel">{{ buildNote }}</span>
    </div>

    <!-- The collapse control is a small zoom arrow pinned to the sidebar's
         edge instead of a labelled button: it scales the rail and never reads
         as a destination. The label still drives the tooltip and aria-label. -->
    <button
      class="sidebar-toggle"
      type="button"
      :aria-expanded="!collapsed"
      :aria-label="toggleLabel"
      :title="toggleLabel"
      @click="apply(!collapsed)"
    >
      <component :is="toggleIcon" :size="16" />
    </button>
  </aside>

  <!-- Phone navigation: the same permission-filtered items, in a drawer that
       slides in from the inline-start edge. Teleported so the fixed backdrop
       is never clipped by the shell's stacking context. -->
  <Teleport to="body">
    <div v-if="open" class="drawer-backdrop mobile-nav-backdrop" @click.self="closeMenu">
      <nav id="mobile-nav" class="drawer mobile-nav" role="dialog" aria-modal="true" aria-label="AgentHub">
        <div class="mobile-nav-head">
          <div class="brand">
            <div class="brand-mark" aria-hidden="true">
              <BrandMark :size="30" />
            </div>
            <div>
              <div class="brand-name">AgentHub</div>
              <div class="brand-tagline">{{ t('brandTagline') }}</div>
            </div>
          </div>
          <button
            ref="closeButton"
            class="btn btn-ghost mobile-nav-close"
            type="button"
            :aria-label="t('navMenuClose')"
            :title="t('navMenuClose')"
            @click="closeMenu"
          >
            <X :size="18" />
          </button>
        </div>

        <div class="nav mobile-nav-list">
          <RouterLink
            v-for="item in items"
            :key="item.to"
            class="nav-item"
            :to="item.to"
            :class="{ active: route.path === item.to }"
            :aria-label="item.label"
            @click="closeMenu"
          >
            <component :is="item.icon" :size="16" />
            <span>{{ item.label }}</span>
          </RouterLink>
        </div>

        <div v-if="build" class="sidebar-foot mobile-nav-foot">
          <span class="sidebar-build" :title="buildLabel">{{ buildLabel }}</span>
        </div>
      </nav>
    </div>
  </Teleport>
</template>
