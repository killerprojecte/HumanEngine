<script setup lang="ts">
import type { components } from '~/types/api'
import { shortEntityId } from '~/composables/useEntityResolver'

type Waterfall = components['schemas']['TurnInspectorResponse']

const { t, te, locale } = useI18n()
const { client } = useApi()
const { personLabel } = useEntityResolver()

const open = ref(false)
const state = ref<'idle' | 'loading' | 'found' | 'missing' | 'failed'>('idle')
const data = shallowRef<Waterfall>()
const queryTarget = ref<{ turnId?: string; sceneId?: string; messageId?: string }>({})
let controller: AbortController | undefined

const maxStepDuration = computed(() => {
  const steps = data.value?.trace?.steps ?? []
  let max = 1
  for (const s of steps) if (s.durationMs > max) max = s.durationMs
  return max
})

const totalTokens = computed(() => {
  let input = 0
  let output = 0
  let cache = 0
  for (const c of data.value?.modelCalls ?? []) {
    input += c.inputTokens ?? 0
    output += c.outputTokens ?? 0
    cache += c.cacheReadInputTokens ?? 0
  }
  return { input, output, cache }
})

function stageLabel(stage: string) {
  const key = `replyTrace.stage.${stage}`
  return te(key) ? t(key) : stage
}

function statusLabel(status: string) {
  const key = `replyTrace.status.${status}`
  return te(key) ? t(key) : status
}

function formatTime(msOrIso: number | string) {
  const d = typeof msOrIso === 'number' ? new Date(msOrIso) : new Date(msOrIso)
  if (Number.isNaN(d.getTime())) return String(msOrIso)
  return d.toLocaleTimeString(locale.value, {
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false,
  })
}

async function load() {
  const q = queryTarget.value
  if (!q.turnId && !(q.sceneId && q.messageId)) return
  controller?.abort()
  const req = new AbortController()
  controller = req
  state.value = 'loading'
  data.value = undefined
  try {
    const res = await client.GET('/api/turn-inspector', {
      params: {
        query: {
          ...(q.turnId ? { turnId: q.turnId } : {}),
          ...(q.sceneId ? { sceneId: q.sceneId } : {}),
          ...(q.messageId ? { messageId: q.messageId } : {}),
        },
      },
      signal: req.signal,
    })
    if (req.signal.aborted) return
    if (res.data) {
      data.value = res.data
      state.value = 'found'
    } else {
      state.value = res.response.status === 404 ? 'missing' : 'failed'
    }
  } catch {
    if (!req.signal.aborted) state.value = 'failed'
  }
}

function inspectTurn(turnId: string, sceneId?: string) {
  if (!turnId) return
  queryTarget.value = { turnId, ...(sceneId ? { sceneId } : {}) }
  open.value = true
  void load()
}

function inspectMessage(sceneId: string, messageId: string) {
  if (!sceneId || !messageId) return
  queryTarget.value = { sceneId, messageId }
  open.value = true
  void load()
}

watch(open, (isOpen) => {
  if (!isOpen) controller?.abort()
})

onBeforeUnmount(() => controller?.abort())

defineExpose({ inspectTurn, inspectMessage })
</script>

<template>
  <UModal
    v-model:open="open"
    :title="t('tiTitle')"
    :description="data?.turnId ? `${t('flowTurn')} ${shortEntityId(data.turnId, 12, 6)}` : t('tiDescription')"
    :ui="{
      content: 'max-w-3xl max-h-[calc(100dvh-2.5rem)]',
      header: 'p-4 sm:p-5 shrink-0',
      body: 'p-4 sm:p-5 min-h-0 overflow-y-auto',
    }"
  >
    <template #body>
      <div v-if="state === 'loading'" role="status" class="space-y-3 py-4">
        <p class="text-sm text-muted">{{ t('uxLoading') }}</p>
        <USkeleton class="h-16 w-full" />
        <USkeleton class="h-28 w-full" />
        <USkeleton class="h-24 w-full" />
      </div>

      <UAlert
        v-else-if="state === 'missing'"
        color="neutral"
        variant="subtle"
        icon="i-lucide-clock"
        :title="t('tiMissingTitle')"
        :description="t('tiMissingHelp')"
      />

      <UAlert
        v-else-if="state === 'failed'"
        color="error"
        variant="subtle"
        icon="i-lucide-circle-alert"
        :title="t('replyTrace.failed')"
      >
        <template #actions>
          <UButton size="xs" color="error" variant="soft" @click="load">{{
            t('replyTrace.retry')
          }}</UButton>
        </template>
      </UAlert>

      <div v-else-if="data" class="space-y-5 text-sm">
        <!-- 1. Summary Header Bar -->
        <div class="flex flex-wrap items-center justify-between gap-2 rounded-lg border border-default bg-muted/40 p-3">
          <div class="flex flex-wrap items-center gap-2">
            <EntityChip
              v-if="data.sceneId"
              kind="scene"
              :id="data.sceneId"
              :to="`/chat?sceneId=${encodeURIComponent(data.sceneId)}`"
            />
            <UBadge
              v-if="data.trace?.status"
              :color="data.trace.status === 'replied' || data.trace.status === 'sent' ? 'success' : data.trace.status === 'failed' ? 'error' : 'warning'"
              variant="subtle"
            >
              {{ statusLabel(data.trace.status) }}
            </UBadge>
            <UBadge v-if="data.trace?.participation" color="neutral" variant="outline">
              {{ data.trace.participation.action }} · {{ data.trace.participation.reasonCode }}
            </UBadge>
          </div>
          <div class="flex flex-wrap items-center gap-2 text-xs">
            <NuxtLink
              v-if="data.turnId"
              :to="`/logs?turnId=${encodeURIComponent(data.turnId)}`"
              class="inline-flex items-center gap-1 text-primary hover:underline"
              @click="open = false"
            >
              <UIcon name="i-lucide-scroll-text" class="size-3.5" />{{ t('tiViewLogs') }}
            </NuxtLink>
            <NuxtLink
              v-if="data.turnId"
              :to="`/model-calls?turnId=${encodeURIComponent(data.turnId)}`"
              class="inline-flex items-center gap-1 text-primary hover:underline"
              @click="open = false"
            >
              <UIcon name="i-lucide-gauge" class="size-3.5" />{{ t('tiViewModelCalls') }}
            </NuxtLink>
          </div>
        </div>

        <!-- Planner Strategy -->
        <div v-if="data.trace?.plan?.strategy" class="rounded-lg border border-default p-3.5 space-y-2">
          <p class="text-xs font-medium text-muted">{{ t('replyTrace.decision.strategy') }}</p>
          <p class="leading-6 break-words">{{ data.trace.plan.strategy }}</p>
        </div>

        <!-- 2. Message Topology -->
        <section v-if="data.messages.length" class="space-y-2">
          <h3 class="text-xs font-semibold uppercase tracking-wide text-muted">
            {{ t('tiMessagesSection') }} ({{ data.messages.length }})
          </h3>
          <div class="divide-y divide-default rounded-lg border border-default">
            <div
              v-for="msg in data.messages"
              :key="msg.messageId"
              class="flex flex-wrap items-center justify-between gap-2 px-3 py-2 text-xs"
            >
              <div class="flex flex-wrap items-center gap-2 min-w-0">
                <UBadge
                  size="sm"
                  :color="msg.direction === 'outbound' ? 'primary' : 'neutral'"
                  variant="subtle"
                >
                  {{ msg.direction === 'outbound' ? t('tiOutboundBot') : t('tiInboundTarget') }}
                </UBadge>
                <span class="font-medium">
                  {{ msg.senderDisplayName || personLabel(msg.sceneId, msg.senderId, t('cfBot')) }}
                </span>
                <code class="text-muted">#{{ shortEntityId(msg.messageId, 6, 4) }}</code>
                <UBadge v-if="msg.status === 'recalled'" size="sm" color="warning" variant="subtle">
                  {{ t('tiRecalled') }}
                </UBadge>
              </div>
              <div class="flex items-center gap-3">
                <span v-if="msg.sentAtMs > 0" class="text-muted tabular-nums">{{
                  formatTime(msg.sentAtMs)
                }}</span>
                <NuxtLink
                  :to="`/chat?sceneId=${encodeURIComponent(msg.sceneId)}&messageId=${encodeURIComponent(msg.messageId)}`"
                  class="inline-flex items-center gap-1 text-primary hover:underline"
                  @click="open = false"
                >
                  {{ t('tiLocateInChat') }}
                  <UIcon name="i-lucide-arrow-up-right" class="size-3.5" />
                </NuxtLink>
              </div>
            </div>
          </div>
        </section>

        <!-- 3. Step Latency Bars -->
        <section v-if="data.trace?.steps?.length" class="space-y-2">
          <h3 class="text-xs font-semibold uppercase tracking-wide text-muted">
            {{ t('tiStepsSection') }}
          </h3>
          <div class="space-y-2 rounded-lg border border-default p-3">
            <div v-for="(step, idx) in data.trace.steps" :key="idx" class="space-y-1">
              <div class="flex items-center justify-between text-xs">
                <span class="font-medium">
                  {{ stageLabel(step.stage) }}
                  <span v-if="step.modelId" class="text-muted font-mono ms-1.5">{{
                    step.modelId
                  }}</span>
                </span>
                <span class="tabular-nums text-muted"
                  >{{ statusLabel(step.status) }} · {{ step.durationMs }} ms</span
                >
              </div>
              <div class="h-1.5 w-full overflow-hidden rounded-full bg-muted">
                <div
                  class="h-full rounded-full transition-all"
                  :class="step.status === 'failed' ? 'bg-error' : 'bg-primary'"
                  :style="{
                    width: `${Math.max(4, Math.min(100, Math.round((step.durationMs / maxStepDuration) * 100)))}%`,
                  }"
                />
              </div>
            </div>
          </div>
        </section>

        <!-- 4. Correlated Model Calls -->
        <section v-if="data.modelCalls.length" class="space-y-2">
          <div class="flex flex-wrap items-center justify-between gap-2">
            <h3 class="text-xs font-semibold uppercase tracking-wide text-muted">
              {{ t('tiModelCallsSection') }} ({{ data.modelCalls.length }})
            </h3>
            <span class="text-xs text-muted tabular-nums">
              In {{ totalTokens.input }} · Cache {{ totalTokens.cache }} · Out {{ totalTokens.output }}
            </span>
          </div>
          <div class="overflow-x-auto rounded-lg border border-default">
            <table class="w-full text-xs whitespace-nowrap">
              <thead class="bg-muted/60 text-muted text-left">
                <tr>
                  <th class="px-3 py-2 font-medium">{{ t('mcallsRole') }}</th>
                  <th class="px-3 py-2 font-medium">{{ t('mcallsModel') }}</th>
                  <th class="px-3 py-2 font-medium">{{ t('mcallsInput') }} / {{ t('mcallsOutput') }}</th>
                  <th class="px-3 py-2 font-medium">{{ t('mcallsFirstToken') }}</th>
                  <th class="px-3 py-2 font-medium text-right">{{ t('mcallsDuration') }}</th>
                </tr>
              </thead>
              <tbody class="divide-y divide-default">
                <tr v-for="mc in data.modelCalls" :key="mc.id">
                  <td class="px-3 py-2 font-medium">{{ mc.role }}</td>
                  <td class="px-3 py-2 font-mono">{{ mc.modelId }}</td>
                  <td class="px-3 py-2 tabular-nums">
                    {{ mc.inputTokens ?? '—' }} / {{ mc.outputTokens ?? '—' }}
                    <span v-if="mc.cacheReadInputTokens" class="text-muted"
                      >({{ mc.cacheReadInputTokens }} cache)</span
                    >
                  </td>
                  <td class="px-3 py-2 tabular-nums">
                    {{ mc.firstTokenMs != null ? `${Math.round(mc.firstTokenMs)} ms` : '—' }}
                  </td>
                  <td class="px-3 py-2 tabular-nums text-right">
                    <span :class="mc.status === 'failed' ? 'text-error font-medium' : ''">
                      {{ Math.round(mc.durationMs) }} ms
                    </span>
                  </td>
                </tr>
              </tbody>
            </table>
          </div>
        </section>

        <!-- 5. Correlated Structured Events -->
        <section v-if="data.events.length" class="space-y-2">
          <h3 class="text-xs font-semibold uppercase tracking-wide text-muted">
            {{ t('tiEventsSection') }} ({{ data.events.length }})
          </h3>
          <div class="divide-y divide-default rounded-lg border border-default max-h-60 overflow-y-auto">
            <div
              v-for="ev in data.events"
              :key="ev.seq"
              class="flex items-start gap-2.5 px-3 py-2 text-xs"
            >
              <span class="font-mono text-muted tabular-nums shrink-0">{{ formatTime(ev.at) }}</span>
              <span
                class="font-semibold uppercase shrink-0"
                :class="
                  ev.level === 'error'
                    ? 'text-error'
                    : ev.level === 'warn'
                      ? 'text-warning'
                      : 'text-primary'
                "
              >
                {{ ev.level }}
              </span>
              <span class="font-mono text-muted shrink-0">[{{ ev.module }}]</span>
              <span class="min-w-0 break-words">{{ ev.summary || ev.code }}</span>
            </div>
          </div>
        </section>
      </div>
    </template>
  </UModal>
</template>
