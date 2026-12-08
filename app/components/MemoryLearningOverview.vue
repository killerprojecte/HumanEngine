<script setup lang="ts">
import type { components } from '~/types/api'

const { t, locale } = useI18n()
const { client, authenticated } = useApi()
const status = shallowRef<components['schemas']['LearningStatus']>()
const updatedAt = ref<Date>()
const busy = ref(false)
const failed = ref(false)

let current: AbortController | undefined
const counts = ['queued', 'active', 'retrying', 'paused'] as const
const totals = ['accepted', 'completed', 'failed', 'overflow', 'retried'] as const
const time = computed(() => updatedAt.value?.toLocaleTimeString(locale.value))
const formatter = computed(() => new Intl.NumberFormat(locale.value))

async function refresh() {
  current?.abort()
  status.value = undefined
  updatedAt.value = undefined
  failed.value = false
  busy.value = false
  if (!authenticated.value) return

  const request = new AbortController()
  current = request
  busy.value = true
  try {
    const result = await client.GET('/api/learning/status', { signal: request.signal })
    if (request.signal.aborted) return
    if (!result.data) throw new Error('learning_status_unavailable')
    status.value = result.data
    updatedAt.value = new Date()
  } catch {
    if (!request.signal.aborted) failed.value = true
  } finally {
    if (current === request) {
      current = undefined
      busy.value = false
    }
  }
}

watch(authenticated, () => void refresh(), { immediate: true })
onBeforeUnmount(() => {
  current?.abort()
  current = undefined
})
</script>

<template>
  <section
    class="surface min-w-0"
    :aria-label="t('stLearningStatus')"
    aria-labelledby="memory-learning-title"
  >
    <header class="flex flex-wrap items-start justify-between gap-3 border-b border-default p-4">
      <div class="min-w-0 space-y-1">
        <h2 id="memory-learning-title" class="text-sm font-semibold text-highlighted">
          {{ t('stLearningStatus') }}
        </h2>
        <p class="text-sm text-muted">{{ t('mxLearningOverview') }}</p>
      </div>
      <UButton
        icon="i-lucide-refresh-cw"
        color="neutral"
        variant="outline"
        class="min-h-11 sm:min-h-0"
        :disabled="busy || !authenticated"
        @click="refresh"
      >
        {{ t('refresh') }}
      </UButton>
    </header>

    <div class="space-y-4 p-4">
      <p v-if="!authenticated" class="text-sm text-muted">{{ t('mpSignIn') }}</p>
      <div v-else-if="busy" role="status" class="grid grid-cols-2 gap-4 sm:grid-cols-4">
        <span class="sr-only">{{ t('uxLoading') }}</span>
        <USkeleton v-for="key in counts" :key="key" aria-hidden="true" class="h-12 w-full" />
      </div>
      <UAlert
        v-else-if="failed"
        role="alert"
        color="error"
        variant="subtle"
        icon="i-lucide-circle-alert"
        :ui="{ title: 'text-highlighted', icon: 'text-highlighted' }"
        :title="t('mxLearningUnavailable')"
      />
      <template v-else-if="status">
        <p role="status" class="text-xs text-muted">{{ t('mxLearningSnapshot', { time }) }}</p>
        <dl class="grid grid-cols-2 gap-4 sm:grid-cols-4">
          <div v-for="key in counts" :key="key" class="min-w-0 border-s border-default ps-3">
            <dt class="text-xs text-muted">{{ t(`stLearning_${key}`) }}</dt>
            <dd class="mt-1 break-words font-mono text-lg tabular-nums text-highlighted">
              {{ formatter.format(status[key]) }}
            </dd>
          </div>
        </dl>
        <UAlert
          v-if="status.failures.length"
          color="warning"
          variant="subtle"
          icon="i-lucide-circle-alert"
          :ui="{ title: 'text-highlighted', icon: 'text-highlighted' }"
          :title="t('mxLearningFailures', { count: status.failures.length })"
        />
        <p v-else-if="!counts.some((key) => status![key])" class="text-sm text-muted">
          {{ t('mxLearningIdle') }}
        </p>
        <details class="border-t border-default pt-2 text-sm">
          <summary
            class="w-fit cursor-pointer rounded py-2 text-highlighted focus-visible:outline-2 focus-visible:outline-primary"
          >
            {{ t('mxLearningTotals') }}
          </summary>
          <dl class="mt-2 grid grid-cols-2 gap-3 sm:grid-cols-3">
            <div v-for="key in totals" :key="key" class="min-w-0">
              <dt class="text-xs text-muted">{{ t(`stLearning_${key}`) }}</dt>
              <dd class="font-mono text-sm tabular-nums text-highlighted">
                {{ formatter.format(status[key]) }}
              </dd>
            </div>
          </dl>
        </details>
        <p class="text-xs leading-5 text-muted">{{ t('stLearningStatusHelp') }}</p>
      </template>
      <details v-if="authenticated" class="border-t border-default pt-2 text-sm">
        <summary
          class="w-fit cursor-pointer rounded py-2 text-highlighted focus-visible:outline-2 focus-visible:outline-primary"
        >
          {{ t('mxLearningAdmissionTitle') }}
        </summary>
        <p class="mt-1 text-xs leading-5 text-muted">{{ t('mxLearningAdmissionHelp') }}</p>
        <UButton
          :to="{ path: '/logs', query: { q: 'low_information' } }"
          variant="link"
          color="neutral"
          class="min-h-11 px-0 sm:min-h-0"
          trailing-icon="i-lucide-arrow-right"
        >
          {{ t('mxLearningAdmissionLogs') }}
        </UButton>
      </details>
      <UButton
        v-if="authenticated"
        to="/settings#learning-status"
        trailing-icon="i-lucide-arrow-right"
        color="neutral"
        variant="link"
        class="min-h-11 px-0 sm:min-h-0"
      >
        {{ t('mxLearningManage') }}
      </UButton>
    </div>
  </section>
</template>
