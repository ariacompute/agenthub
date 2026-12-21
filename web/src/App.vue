<script setup>
import { computed, onMounted, onUnmounted, watch } from 'vue'
import { RouterView, useRoute } from 'vue-router'
import Sidebar from './components/Sidebar.vue'
import Topbar from './components/Topbar.vue'
import { useHubStore } from './lib/store.js'
import { useAuthStore } from './lib/auth-store.js'
import { setLang, useLang } from './lib/use-copy.js'
import { isRTL } from './lib/languages.js'

const store = useHubStore()
const auth = useAuthStore()
const lang = useLang()
const route = useRoute()

// The login screen is standalone: an anonymous visitor has no sidebar to look
// at and no account to show.
const isLogin = computed(() => route.name === 'login')
const HEALTH_POLL_MS = 60_000
let healthTimer = null

// Mirror the resolved language onto <html lang|dir> so RTL (Arabic) layouts flip.
watch(
  lang,
  (value) => {
    document.documentElement.lang = value
    document.documentElement.dir = isRTL(value) ? 'rtl' : 'ltr'
  },
  { immediate: true },
)

onMounted(async () => {
  setLang(lang.value)
  // Who the caller is decides what the rest of the console may show, so it is
  // resolved first; the router guard then redirects an anonymous visit.
  await Promise.all([auth.loadMe(), store.refreshHealth()])
  // The boot prefetch is the whole catalogue: the views that need everything
  // (topology, playground, grants) get it before it is ever paged.
  await Promise.all([store.refreshAllResources(), store.refreshTasks()])
  setInterval(() => store.pollTasks(), 5000)
  // Runtime versions change when agent-cloud is upgraded; refresh them
  // slowly without making the health probe a dependence of the whole shell.
  healthTimer = setInterval(() => store.pollHealth(), HEALTH_POLL_MS)
})

onUnmounted(() => {
  if (healthTimer !== null) clearInterval(healthTimer)
})
</script>

<template>
  <RouterView v-if="isLogin" />
  <div v-else class="shell">
    <Sidebar />
    <div class="main">
      <Topbar />
      <main class="content">
        <RouterView />
      </main>
    </div>
  </div>
</template>
