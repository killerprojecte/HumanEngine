<script setup lang="ts">
const { t, locale, setLocale } = useI18n()
const { client, authenticated, authReady, authMessage, restoreSession, loginSession, logoutSession } =
  useApi()
const runtimeHealth = ref<'healthy' | 'warning' | 'idle'>('idle')
let healthTimer: ReturnType<typeof setInterval> | undefined
async function checkRuntimeHealth() {
  if (!authenticated.value || document.hidden) return
  try {
    const res = await client.GET('/api/status')
    runtimeHealth.value = res.data ? 'healthy' : 'warning'
  } catch {
    runtimeHealth.value = 'warning'
  }
}
const route = useRoute()
const sidebarPreference = useCookie<boolean | null>('humanengine-sidebar-collapsed', {
  default: () => null,
  sameSite: 'lax',
})
const collapsed = ref(sidebarPreference.value ?? false)
function setCollapsed(value: boolean) {
  collapsed.value = value
  sidebarPreference.value = value
}
const logoutFailed = ref(false)
const secret = ref(''),
  error = ref(''),
  busy = ref(false)
const navigation = [
  {
    label: 'workspace',
    items: [
      ['overview', 'i-lucide-layout-dashboard', '/'],
      ['chat', 'i-lucide-message-circle', '/chat'],
      ['scenes', 'i-lucide-messages-square', '/scenes'],
    ],
  },
  {
    label: 'uxKnowledge',
    items: [
      ['memories', 'i-lucide-notebook-pen', '/memories'],
      ['rules', 'i-lucide-book-open', '/rules'],
      ['memes', 'i-lucide-images', '/memes'],
    ],
  },
  {
    label: 'uxSystem',
    items: [
      ['models', 'i-lucide-brain', '/models'],
      ['plugins', 'i-lucide-puzzle', '/plugins'],
      ['settings', 'i-lucide-sliders-horizontal', '/settings'],
      ['logs', 'i-lucide-scroll-text', '/logs'],
      ['mcallsTitle', 'i-lucide-gauge', '/model-calls'],
    ],
  },
] as const
const groups = computed(() =>
  navigation.map((group) => ({
    label: t(group.label),
    items: group.items.map(([label, icon, to]) => ({
      label: t(label),
      icon,
      to,
      'aria-label': t(label),
    })),
  })),
)
const currentPage = computed(
  () => groups.value.flatMap((group) => group.items).find((item) => item.to === route.path)?.label,
)
let authChannel: BroadcastChannel | undefined
function notifyAuthChange() {
  authChannel?.postMessage('changed')
}
async function login() {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    if (await loginSession(secret.value)) {
      logoutFailed.value = false
      notifyAuthChange()
    }
  } catch (cause) {
    error.value = t(
      cause instanceof Error && cause.message === 'invalid' ? 'authInvalid' : 'networkError',
    )
  } finally {
    secret.value = ''
    busy.value = false
  }
}
async function logout() {
  if (busy.value) return
  busy.value = true
  error.value = ''
  try {
    await logoutSession()
    logoutFailed.value = false
    notifyAuthChange()
  } catch {
    logoutFailed.value = true
    error.value = t('authLogoutFailed')
  } finally {
    busy.value = false
  }
}
function revalidate() {
  if (!busy.value && !logoutFailed.value) void restoreSession()
}
function onVisibility() {
  if (document.visibilityState === 'visible') revalidate()
}
onMounted(() => {
  if ('BroadcastChannel' in window) {
    authChannel = new BroadcastChannel('humanengine-auth')
    authChannel.onmessage = revalidate
  }
  window.addEventListener('pageshow', revalidate)
  window.addEventListener('focus', revalidate)
  document.addEventListener('visibilitychange', onVisibility)
  void restoreSession().then(() => void checkRuntimeHealth())
  healthTimer = setInterval(() => void checkRuntimeHealth(), 20000)
})
onBeforeUnmount(() => {
  if (healthTimer) clearInterval(healthTimer)
  authChannel?.close()
  window.removeEventListener('pageshow', revalidate)
  window.removeEventListener('focus', revalidate)
  document.removeEventListener('visibilitychange', onVisibility)
})
</script>
<template>
  <UApp>
    <div
      v-if="!authenticated || !authReady || busy"
      class="workspace-shell min-h-dvh grid place-items-center p-4 sm:p-6"
    >
      <UCard class="w-full max-w-md surface">
        <template #header
          ><div class="flex items-center gap-3">
            <UIcon name="i-lucide-sparkles" class="text-primary text-3xl" />
            <div>
              <h1 class="text-xl font-semibold">HumanEngine</h1>
              <p class="text-muted text-sm">{{ t('tagline') }}</p>
            </div>
          </div></template
        >
        <p v-if="!authReady" role="status">{{ t('authChecking') }}</p>
        <form v-else class="space-y-5" @submit.prevent="login">
          <UButton v-if="logoutFailed" :loading="busy" @click="logout">{{
            t('authRetryLogout')
          }}</UButton>
          <p class="text-sm text-muted">{{ t('loginHelp') }}</p>
          <UAlert
            v-if="authMessage"
            color="warning"
            :title="t(authMessage === 'expired' ? 'authExpired' : 'networkError')"
          />
          <UFormField :label="t('adminToken')"
            ><UInput
              v-model="secret"
              type="password"
              autocomplete="current-password"
              class="w-full"
              required /></UFormField
          ><UAlert v-if="error" color="error" :title="error" /><UButton
            type="submit"
            block
            :loading="busy"
            >{{ t('connect') }}</UButton
          >
        </form>
      </UCard>
    </div>
    <UDashboardGroup v-else unit="rem" :persistent="false" class="workspace-shell">
      <UDashboardSidebar
        :collapsed="collapsed"
        @update:collapsed="setCollapsed"
        collapsible
        class="workspace-nav bg-default"
        :default-size="13"
        :collapsed-size="4"
        :min-size="13"
        :max-size="13"
        :ui="{ body: 'px-2 py-3 gap-5', header: 'px-4', footer: 'px-4 py-4' }"
      >
        <template #header="{ collapsed: compact }">
          <NuxtLink
            to="/"
            :aria-label="t('overview')"
            class="flex items-center gap-2.5 min-w-0 font-semibold text-highlighted"
          >
            <span
              class="size-8 shrink-0 grid place-items-center rounded-lg bg-primary text-inverted"
              ><UIcon name="i-lucide-sparkles" class="size-[18px]"
            /></span>
            <span v-if="!compact" class="tracking-tight">HumanEngine</span>
          </NuxtLink>
        </template>
        <template #default="{ collapsed: compact }">
          <div v-for="group in groups" :key="group.label" class="space-y-1.5">
            <p v-if="!compact" class="workspace-section-label">{{ group.label }}</p>
            <UNavigationMenu
              :items="group.items"
              orientation="vertical"
              :collapsed="compact"
              tooltip
              class="w-full"
            />
          </div>
        </template>
        <template #footer="{ collapsed: compact }">
          <span v-if="!compact" class="text-xs text-muted flex items-center gap-2"
            ><UIcon name="i-lucide-user-round" class="size-4" />{{ t('singleRole') }}</span
          >
        </template>
      </UDashboardSidebar>
      <UDashboardPanel
        class="min-w-0 bg-muted"
        :ui="{
          body: route.path === '/chat' ? 'p-0 sm:p-0 gap-0 overflow-hidden' : 'p-4 md:p-6 gap-4',
        }"
      >
        <template #header>
          <UDashboardNavbar
            :as="{ title: 'span' }"
            :title="currentPage ?? t('workspace')"
            :toggle="false"
            class="workspace-navbar bg-default"
          >
            <template #leading
              ><UDashboardSidebarToggle class="lg:hidden" /><UDashboardSidebarCollapse
                class="hidden lg:flex"
            /></template>
            <template #right>
              <NuxtLink
                v-if="runtimeHealth !== 'idle'"
                to="/logs"
                class="hidden sm:inline-flex items-center gap-1.5 rounded-full border border-default px-2.5 py-1 text-xs text-muted hover:text-default transition-colors"
                :title="t(runtimeHealth === 'healthy' ? 'navRuntimeHealthy' : 'navRuntimeDegraded')"
              >
                <span
                  class="size-2 rounded-full"
                  :class="runtimeHealth === 'healthy' ? 'bg-emerald-500' : 'bg-amber-500'"
                />
                <span>{{ t(runtimeHealth === 'healthy' ? 'navRuntimeHealthy' : 'navRuntimeDegraded') }}</span>
              </NuxtLink>
              <USelect
                :model-value="locale"
                :items="[
                  { label: 'English', value: 'en' },
                  { label: t('localeSimplified'), value: 'zh-CN' },
                  { label: t('localeTraditional'), value: 'zh-TW' },
                ]"
                :aria-label="t('uxLanguage')"
                class="w-24 sm:w-32"
                size="sm"
                variant="ghost"
                @update:model-value="setLocale($event as 'en' | 'zh-CN' | 'zh-TW')"
              />
              <UColorModeButton size="sm" />
              <UTooltip :text="t('disconnect')"
                ><UButton
                  color="neutral"
                  variant="ghost"
                  icon="i-lucide-log-out"
                  :aria-label="t('disconnect')"
                  @click="logout"
              /></UTooltip>
            </template>
          </UDashboardNavbar>
        </template>
        <template #body><NuxtPage /></template>
      </UDashboardPanel>
    </UDashboardGroup>
  </UApp>
</template>
