<script setup lang="ts">
import type { paths } from '~/types/api'

type Trace = paths['/api/reply-trace']['get']['responses'][200]['content']['application/json']
type MessageKey = { sceneId: string; id: string }
const props = defineProps<{ activeSceneId: string }>()
const emit = defineEmits<{ openWaterfall: [turnId: string, sceneId: string] }>()
const { t, te, n, d } = useI18n()
const { client } = useApi()
const open = ref(false)
const message = shallowRef<MessageKey>()
const result = shallowRef<Trace>()
const state = ref<'loading' | 'found' | 'missing' | 'failed'>('loading')
const countKeys = [
  'sentSegments',
  'failedSegments',
  'unknownSegments',
  'cancelledSegments',
] as const
let request: AbortController | undefined
let opener: HTMLElement | undefined

function label(section: 'stage' | 'status' | 'participationAction', value: string) {
  const key = `replyTrace.${section}.${value}`
  return te(key) ? t(key) : value
}

async function load() {
  if (!message.value) return
  request?.abort()
  const controller = new AbortController()
  request = controller
  state.value = 'loading'
  result.value = undefined
  try {
    const { data, response } = await client.GET('/api/reply-trace', {
      params: { query: { sceneId: message.value.sceneId, messageId: message.value.id } },
      signal: controller.signal,
      cache: 'no-store',
    })
    if (controller.signal.aborted) return
    result.value = data
    state.value = data ? 'found' : response.status === 404 ? 'missing' : 'failed'
  } catch {
    if (!controller.signal.aborted) state.value = 'failed'
  }
}

function inspect(key: MessageKey, button: HTMLElement) {
  message.value = { sceneId: key.sceneId, id: key.id }
  opener = button
  open.value = true
  void load()
}
function restoreFocus() {
  if (open.value) return
  if (opener?.isConnected) opener.focus({ preventScroll: true })
  opener = undefined
}
watch(
  () => props.activeSceneId,
  () => {
    open.value = false
  },
  { flush: 'sync' },
)
watch(
  open,
  (visible) => {
    if (!visible) request?.abort()
  },
  { flush: 'sync' },
)
onBeforeUnmount(() => request?.abort())
defineExpose({ inspect })
</script>

<template>
  <UModal
    v-model:open="open"
    :title="t('replyTrace.title')"
    :description="t('replyTrace.help')"
    :ui="{ content: 'sm:max-w-xl', title: 'text-base', description: 'pe-9', body: 'min-h-32' }"
    @after:leave="restoreFocus"
  >
    <template #body>
      <div v-if="state === 'loading'" role="status" class="space-y-3">
        <span class="sr-only">{{ t('uxLoading') }}</span>
        <USkeleton class="h-5 w-2/5" />
        <USkeleton class="h-12 w-full" />
        <USkeleton class="h-12 w-full" />
      </div>
      <UAlert
        v-else-if="state === 'missing'"
        color="neutral"
        variant="subtle"
        icon="i-lucide-history"
        :title="t('replyTrace.missing')"
        :description="t('replyTrace.missingHelp')"
      />
      <div v-else-if="state === 'failed'" class="space-y-3">
        <UAlert
          color="error"
          variant="subtle"
          icon="i-lucide-circle-alert"
          :title="t('replyTrace.failed')"
          :description="t('replyTrace.failedHelp')"
        />
        <UButton
          class="min-h-11"
          color="neutral"
          variant="outline"
          icon="i-lucide-rotate-cw"
          :label="t('replyTrace.retry')"
          @click="load"
        />
      </div>
      <div v-else-if="result" class="space-y-4 text-sm">
        <div class="rounded-lg border border-default bg-elevated/50 p-3 space-y-2">
          <div class="flex flex-wrap items-center gap-2">
            <UBadge
              :color="
                result.status === 'partial'
                  ? 'warning'
                  : result.status === 'failed'
                    ? 'error'
                    : 'neutral'
              "
              variant="subtle"
              class="text-default"
              >{{ label('status', result.status) }}</UBadge
            >
            <span v-if="result.failureCode" class="font-mono text-xs break-all">{{
              result.failureCode
            }}</span>
          </div>
          <p class="text-muted">
            {{ t('replyTrace.turnId') }} <code class="break-all">{{ result.turnId }}</code>
          </p>
          <dl v-if="result.counts" class="grid grid-cols-2 sm:grid-cols-4 gap-2">
            <div v-for="key in countKeys" :key="key">
              <dt class="text-xs text-muted">{{ t(`replyTrace.count.${key}`) }}</dt>
              <dd class="font-medium tabular-nums">{{ n(result.counts[key] ?? 0) }}</dd>
            </div>
          </dl>
        </div>
        <section aria-labelledby="reply-trace-decision" class="space-y-2">
          <h3 id="reply-trace-decision" class="font-semibold">
            {{ t('replyTrace.decision.title') }}
          </h3>
          <div
            v-if="result.participation || result.plan"
            class="space-y-3 rounded-lg border border-default bg-elevated/40 p-3"
          >
            <div v-if="result.participation">
              <h4 class="text-xs font-medium text-muted">
                {{ t('replyTrace.decision.participation') }}
              </h4>
              <p class="mt-1 flex flex-wrap items-baseline gap-x-2 gap-y-1">
                <span>{{ label('participationAction', result.participation.action) }}</span>
                <code class="text-xs text-muted break-all">{{
                  result.participation.reasonCode
                }}</code>
              </p>
            </div>
            <div v-if="result.plan">
              <h4 class="text-xs font-medium text-muted">
                {{ t('replyTrace.decision.strategy') }}
              </h4>
              <p class="mt-1 whitespace-pre-wrap wrap-anywhere">{{ result.plan.strategy }}</p>
              <details
                v-if="
                  result.plan.constraints?.length ||
                  result.plan.facts?.length ||
                  result.plan.expressionGoals?.length
                "
                class="mt-2 border-t border-default"
              >
                <summary
                  class="cursor-pointer rounded py-3 focus-visible:outline-2 focus-visible:outline-primary"
                >
                  {{ t('replyTrace.decision.supporting') }}
                </summary>
                <div class="space-y-3">
                  <div v-if="result.plan.constraints?.length">
                    <h5 class="text-xs font-medium text-muted">
                      {{ t('replyTrace.decision.constraints') }}
                    </h5>
                    <ul class="mt-1 list-disc space-y-1 ps-4">
                      <li
                        v-for="(constraint, index) in result.plan.constraints"
                        :key="index"
                        class="wrap-anywhere"
                      >
                        {{ constraint }}
                      </li>
                    </ul>
                  </div>
                  <div v-if="result.plan.facts?.length">
                    <h5 class="text-xs font-medium text-muted">
                      {{ t('replyTrace.decision.claims') }}
                    </h5>
                    <ul class="mt-1 list-disc space-y-2 ps-4">
                      <li
                        v-for="(fact, index) in result.plan.facts"
                        :key="index"
                        class="wrap-anywhere"
                      >
                        <p>{{ fact.text }}</p>
                        <code
                          v-if="fact.evidenceIds.length"
                          class="mt-1 block text-xs text-muted break-all"
                          >{{ fact.evidenceIds.join(', ') }}</code
                        >
                      </li>
                    </ul>
                  </div>
                  <div v-if="result.plan.expressionGoals?.length">
                    <h5 class="text-xs font-medium text-muted">
                      {{ t('replyTrace.decision.expressionGoals') }}
                    </h5>
                    <ul class="mt-1 list-disc space-y-1 ps-4">
                      <li
                        v-for="(goal, index) in result.plan.expressionGoals"
                        :key="index"
                        class="wrap-anywhere"
                      >
                        {{ goal }}
                      </li>
                    </ul>
                  </div>
                </div>
              </details>
            </div>
          </div>
          <p v-else class="text-sm text-muted">{{ t('replyTrace.decision.notRecorded') }}</p>
        </section>
        <div>
          <h3 class="mb-2 font-semibold">{{ t('replyTrace.steps') }}</h3>
          <ol
            v-if="result.steps?.length"
            class="divide-y divide-default rounded-lg border border-default"
          >
            <li v-for="(step, index) in result.steps" :key="index" class="px-3 py-2 space-y-1">
              <div class="flex flex-wrap items-center gap-x-3 gap-y-1">
                <span class="font-medium">{{ label('stage', step.stage) }}</span>
                <span class="text-muted">{{ label('status', step.status) }}</span>
                <span v-if="step.stage !== 'tool'" class="ml-auto text-xs text-muted tabular-nums"
                  >{{ n(step.durationMs) }} ms</span
                >
              </div>
              <div
                v-if="
                  step.modelId || step.tools?.length || step.results !== undefined || step.reason
                "
                class="flex flex-wrap gap-x-3 gap-y-1 text-xs text-muted"
              >
                <code v-if="step.modelId" class="break-all">{{ step.modelId }}</code>
                <code v-for="(tool, toolIndex) in step.tools" :key="toolIndex" class="break-all">{{
                  tool
                }}</code>
                <span v-if="step.results !== undefined">{{
                  t('replyTrace.matches', { count: n(step.results) })
                }}</span>
                <code v-if="step.reason" class="break-all">{{ step.reason }}</code>
              </div>
            </li>
          </ol>
          <p v-else class="text-muted">{{ t('replyTrace.noSteps') }}</p>
        </div>
        <div v-if="result.turnId" class="flex justify-end">
          <UButton
            size="xs"
            color="primary"
            variant="soft"
            icon="i-lucide-git-branch"
            @click="open = false; emit('openWaterfall', result.turnId, result.sceneId)"
          >
            {{ t('tiOpenWaterfall') }}
          </UButton>
        </div>
        <details class="rounded-lg border border-default px-3">
          <summary
            class="cursor-pointer rounded py-3 focus-visible:outline-2 focus-visible:outline-primary"
          >
            {{ t('replyTrace.references') }}
          </summary>
          <dl class="pb-3 space-y-2 text-xs break-all">
            <div>
              <dt class="text-muted">{{ t('replyTrace.reason') }}</dt>
              <dd class="font-mono">{{ result.reason }}</dd>
            </div>
            <div v-if="result.action">
              <dt class="text-muted">{{ t('replyTrace.action') }}</dt>
              <dd class="font-mono">{{ result.action }}</dd>
            </div>
            <div v-if="result.deliveryTool">
              <dt class="text-muted">{{ t('replyTrace.deliveryTool') }}</dt>
              <dd class="font-mono">{{ result.deliveryTool }}</dd>
            </div>
            <div v-if="result.targetMessageIds?.length">
              <dt class="text-muted">{{ t('replyTrace.targets') }}</dt>
              <dd class="font-mono">{{ result.targetMessageIds.join(', ') }}</dd>
            </div>
            <div v-if="result.contextMessageIds?.length">
              <dt class="text-muted">{{ t('replyTrace.context') }}</dt>
              <dd class="font-mono">{{ result.contextMessageIds.join(', ') }}</dd>
            </div>
            <div>
              <dt class="text-muted">{{ t('replyTrace.deliveries') }}</dt>
              <dd v-for="delivery in result.deliveries" :key="delivery.messageId" class="mt-1">
                <code>{{ delivery.messageId }}</code>
                <span class="ms-2">{{
                  d(delivery.sentAtMs, { dateStyle: 'short', timeStyle: 'medium' })
                }}</span>
                <span v-if="delivery.messageId === message?.id" class="ms-2 text-primary">{{
                  t('replyTrace.current')
                }}</span>
              </dd>
            </div>
          </dl>
        </details>
      </div>
    </template>
  </UModal>
</template>
