<script setup lang="ts">
import type { components } from '~/types/api'

const props = defineProps<{ configBusy: boolean }>()
const { t } = useI18n()
const { authenticated, client } = useApi()

type Config = components['schemas']['RerankerConfig']
type ProbeReport = components['schemas']['RerankerProbeReport']

const loading = ref(true),
  saving = ref(false),
  probing = ref(false),
  loadError = ref(''),
  saveError = ref(''),
  saved = ref(false),
  apiKeyInput = ref(''),
  clearApiKey = ref(false),
  probeReport = ref<ProbeReport>(),
  draft = ref<Config>({
    enabled: false,
    endpoint: '',
    model: 'BAAI/bge-reranker-v2-m3',
    topN: 12,
    timeoutMs: 2500,
    scoreWeight: 0.65,
    apiKeyConfigured: false,
  })

let disposed = false
let reader: AbortController | undefined

const locked = computed(() => loading.value || saving.value || probing.value || props.configBusy)

async function load() {
  if (disposed || !authenticated.value) return
  reader?.abort()
  const controller = (reader = new AbortController())
  loading.value = true
  loadError.value = ''
  try {
    const result = await client.GET('/api/settings/reranker', { signal: controller.signal })
    if (!result.data) throw new Error(result.error?.error ?? t('networkError'))
    if (!disposed) {
      draft.value = { ...result.data }
      apiKeyInput.value = ''
      clearApiKey.value = false
    }
  } catch (cause) {
    if (!disposed && !controller.signal.aborted) {
      loadError.value = cause instanceof Error ? cause.message : t('networkError')
    }
  } finally {
    if (reader === controller) reader = undefined
    if (!disposed) loading.value = false
  }
}

function validateDraft(): string {
  const d = draft.value
  if (!Number.isInteger(d.topN) || d.topN < 1 || d.topN > 32) return t('rrInvalidTopN')
  if (!Number.isInteger(d.timeoutMs) || d.timeoutMs < 200 || d.timeoutMs > 15000)
    return t('rrInvalidTimeout')
  if (!Number.isFinite(d.scoreWeight) || d.scoreWeight < 0 || d.scoreWeight > 1)
    return t('rrInvalidWeight')
  if (d.enabled && (!d.endpoint.trim() || !d.model.trim())) return t('rrRequiredWhenEnabled')
  return ''
}

async function save() {
  if (locked.value) return
  const validation = validateDraft()
  if (validation) {
    saveError.value = validation
    saved.value = false
    return
  }
  saving.value = true
  saveError.value = ''
  saved.value = false
  try {
    const trimmedKey = apiKeyInput.value.trim()
    const result = await client.PUT('/api/settings/reranker', {
      body: {
        enabled: draft.value.enabled,
        endpoint: draft.value.endpoint.trim(),
        model: draft.value.model.trim(),
        topN: draft.value.topN,
        timeoutMs: draft.value.timeoutMs,
        scoreWeight: draft.value.scoreWeight,
        ...(trimmedKey && !clearApiKey.value ? { apiKey: trimmedKey } : {}),
        ...(clearApiKey.value ? { clearApiKey: true } : {}),
      },
    })
    if (!result.data) throw new Error(result.error?.error ?? t('networkError'))
    if (!disposed) {
      draft.value = { ...result.data }
      apiKeyInput.value = ''
      clearApiKey.value = false
      saved.value = true
    }
  } catch (cause) {
    if (!disposed) saveError.value = cause instanceof Error ? cause.message : t('networkError')
  } finally {
    if (!disposed) saving.value = false
  }
}

async function probe() {
  if (locked.value) return
  if (!draft.value.endpoint.trim() || !draft.value.model.trim()) {
    saveError.value = t('rrRequiredWhenEnabled')
    return
  }
  probing.value = true
  saveError.value = ''
  probeReport.value = undefined
  try {
    const trimmedKey = apiKeyInput.value.trim()
    const result = await client.POST('/api/settings/reranker/probe', {
      body: {
        endpoint: draft.value.endpoint.trim(),
        model: draft.value.model.trim(),
        timeoutMs: draft.value.timeoutMs,
        ...(trimmedKey ? { apiKey: trimmedKey } : {}),
      },
    })
    if (!result.data) throw new Error(result.error?.error ?? t('networkError'))
    if (!disposed) probeReport.value = result.data
  } catch (cause) {
    if (!disposed) saveError.value = cause instanceof Error ? cause.message : t('networkError')
  } finally {
    if (!disposed) probing.value = false
  }
}

watch(
  authenticated,
  (ok) => {
    if (ok) void load()
  },
  { immediate: true },
)

onBeforeUnmount(() => {
  disposed = true
  reader?.abort()
})
</script>

<template>
  <section
    class="rounded-xl border border-default bg-default p-4 sm:p-5 space-y-4"
    aria-labelledby="reranker-heading"
  >
    <div class="flex flex-wrap items-start justify-between gap-3">
      <div class="min-w-0 space-y-1">
        <div class="flex flex-wrap items-center gap-2">
          <h2 id="reranker-heading" class="text-sm font-semibold">
            {{ t('rrTitle') }}
          </h2>
          <UBadge :color="draft.enabled ? 'primary' : 'neutral'" variant="subtle">
            {{ t(draft.enabled ? 'rrEnabledBadge' : 'rrDisabledBadge') }}
          </UBadge>
          <UBadge v-if="draft.apiKeyConfigured" color="neutral" variant="outline" icon="i-lucide-key-round">
            {{ t('rrKeyStored') }}
          </UBadge>
        </div>
        <p class="text-xs leading-5 text-muted max-w-3xl">
          {{ t('rrHelp') }}
        </p>
      </div>
      <UButton
        v-if="loadError"
        variant="outline"
        color="neutral"
        icon="i-lucide-refresh-cw"
        class="min-h-11 sm:min-h-9 cursor-pointer"
        :disabled="saving || probing"
        @click="load"
      >
        {{ t('refresh') }}
      </UButton>
    </div>

    <div v-if="loading" class="space-y-3" role="status" :aria-label="t('rrLoading')">
      <USkeleton class="h-10 w-full" />
      <div class="grid grid-cols-1 sm:grid-cols-3 gap-3">
        <USkeleton class="h-10 w-full" />
        <USkeleton class="h-10 w-full" />
        <USkeleton class="h-10 w-full" />
      </div>
    </div>

    <UAlert
      v-else-if="loadError"
      color="error"
      variant="subtle"
      icon="i-lucide-circle-alert"
      :title="t('rrUnavailable')"
      :description="loadError"
    />

    <form v-else class="space-y-4" @submit.prevent="save">
      <UAlert v-if="saveError" color="error" variant="subtle" :title="saveError" />
      <UAlert
        v-if="probeReport"
        :color="probeReport.ok ? 'success' : 'warning'"
        variant="subtle"
        :icon="probeReport.ok ? 'i-lucide-circle-check' : 'i-lucide-triangle-alert'"
        :title="
          probeReport.ok
            ? t('rrProbeOk', { latency: probeReport.latencyMs })
            : t('rrProbeFailed', {
                code: probeReport.errorCode ?? 'reranker_unreachable',
                latency: probeReport.latencyMs,
              })
        "
      />

      <fieldset :disabled="locked" class="space-y-4 min-w-0">
        <UCheckbox
          v-model="draft.enabled"
          :label="t('rrEnableLabel')"
          :description="t('rrEnableHelp')"
        />

        <div class="grid grid-cols-1 md:grid-cols-2 gap-4">
          <UFormField :label="t('rrEndpoint')" :help="t('rrEndpointHelp')">
            <UInput
              v-model="draft.endpoint"
              placeholder="https://api.siliconflow.cn/v1/rerank"
              class="w-full font-mono text-xs"
            />
          </UFormField>
          <UFormField :label="t('rrModel')" :help="t('rrModelHelp')">
            <UInput
              v-model="draft.model"
              placeholder="BAAI/bge-reranker-v2-m3"
              class="w-full font-mono text-xs"
            />
          </UFormField>
        </div>

        <div class="grid grid-cols-1 sm:grid-cols-3 gap-4">
          <UFormField :label="t('rrTopN')">
            <UInput
              v-model.number="draft.topN"
              type="number"
              min="1"
              max="32"
              step="1"
              class="w-full tabular-nums"
            />
          </UFormField>
          <UFormField :label="t('rrTimeoutMs')">
            <UInput
              v-model.number="draft.timeoutMs"
              type="number"
              min="200"
              max="15000"
              step="100"
              class="w-full tabular-nums"
            />
          </UFormField>
          <UFormField :label="t('rrScoreWeight')" :help="t('rrScoreWeightHelp')">
            <UInput
              v-model.number="draft.scoreWeight"
              type="number"
              min="0"
              max="1"
              step="0.05"
              class="w-full tabular-nums"
            />
          </UFormField>
        </div>

        <div class="grid grid-cols-1 md:grid-cols-[minmax(0,1fr)_auto] gap-3 items-end">
          <UFormField :label="t('rrApiKey')" :help="t('rrApiKeyHelp')">
            <UInput
              v-model="apiKeyInput"
              type="password"
              autocomplete="new-password"
              :disabled="clearApiKey"
              :placeholder="draft.apiKeyConfigured ? t('rrKeyReplacePlaceholder') : ''"
              class="w-full"
            />
          </UFormField>
          <UCheckbox
            v-if="draft.apiKeyConfigured"
            v-model="clearApiKey"
            :label="t('rrClearKey')"
            class="pb-2"
          />
        </div>
      </fieldset>

      <div class="flex flex-wrap items-center justify-between gap-3 pt-2 border-t border-default">
        <div class="flex flex-wrap items-center gap-2">
          <UButton
            type="submit"
            icon="i-lucide-save"
            class="min-h-11 sm:min-h-9 cursor-pointer"
            :loading="saving"
            :disabled="locked"
          >
            {{ t('save') }}
          </UButton>
          <UButton
            type="button"
            variant="outline"
            color="neutral"
            icon="i-lucide-activity"
            class="min-h-11 sm:min-h-9 cursor-pointer"
            :loading="probing"
            :disabled="locked"
            @click="probe"
          >
            {{ t('rrProbeButton') }}
          </UButton>
          <span v-if="saved && !saveError" role="status" class="text-xs text-muted">
            {{ t('rrSavedStatus') }}
          </span>
        </div>
        <p class="text-xs text-muted">
          {{ t('rrSafetyNote') }}
        </p>
      </div>
    </form>
  </section>
</template>
