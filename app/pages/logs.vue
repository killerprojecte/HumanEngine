<script setup lang="ts">
import type { components } from '~/types/api'
import { readableLog, diagnosticLines, type ReadableLog } from '../../src/diagnostics/format'
type Log = components['schemas']['Log']
type Diagnostic = components['schemas']['Diagnostic']
const { t, locale } = useI18n(),
  { client } = useApi()
const logMessage = (log: Log) => readableLog(log as ReadableLog, locale.value)
const errorLines = (log: Log) => diagnosticLines(log as ReadableLog, locale.value)
const errorFrames = (log: Log) => {
  const diagnostic = log as ReadableLog
  return [
    ...new Set([
      ...(diagnostic.rootCause?.stackFrames ?? []),
      ...(log.stackFrames ?? []),
      ...(diagnostic.causes ?? []).flatMap((cause) => cause.stackFrames ?? []),
    ]),
  ]
}
const delivery = ref<components['schemas']['LogDelivery']>()
const deliveryIssues = computed(() => {
  const status = delivery.value
  if (!status) return []
  const issues: string[] = []
  if (status.initializationFailed) issues.push(t('logDeliveryInitFailed'))
  if (status.shutdownComplete === false) issues.push(t('logDeliveryShutdownIncomplete'))
  for (const [count, label] of [
    [status.unserializableRecords, 'logDeliveryUnserializable'],
    [status.closedRejectedRecords, 'logDeliveryClosedRejected'],
    [status.memory.oversizedRecords, 'logDeliveryMemoryOversized'],
  ] as const) {
    if (count) issues.push(t(label, { count }))
  }
  for (const [sink, label] of [
    [status.file, 'logDeliveryFileSink'],
    [status.stdout, 'logDeliveryStdoutSink'],
  ] as const) {
    if (sink?.state === 'degraded') {
      issues.push(
        t('logDeliverySinkIssue', {
          sink: t(label),
          reason: sink.lastFailure ?? t('logDeliveryUnknownReason'),
          rejected: sink.rejectedRecords,
          failed: sink.failedRecords,
          unconfirmed: sink.unconfirmedRecords,
        }),
      )
    }
  }
  return issues
})
const latest = ref<Log[]>([])
const lastFetched = ref(''),
  logError = ref('')
const roleLabel = (role: string) =>
  ['planner', 'replyer', 'thinker', 'learning', 'vision', 'embedding'].includes(role)
    ? t('mcRole' + role[0]!.toUpperCase() + role.slice(1))
    : role
const newCount = computed(() => {
  const shownIds = new Set(logs.value.map((log) => log.id))
  return latest.value.filter((log) => !shownIds.has(log.id)).length
})
const logs = ref<Log[]>([]),
  diagnostics = ref<Diagnostic[]>([])
const busy = ref(false),
  live = ref(true),
  following = ref(true),
  error = ref('')
const search = ref(''),
  level = ref('all'),
  moduleFilter = ref('*'),
  traceFilter = ref('*'),
  statusFilter = ref('*')
const traceOptions = computed(() => [
  { label: t('flowAllTraces'), value: '*' },
  ...[
    ...new Set(logs.value.map((log) => log.traceId).filter((id): id is string => Boolean(id))),
  ].map((value) => ({ label: value, value })),
])
const statusOptions = computed(() => [
  { label: t('flowAllStatuses'), value: '*' },
  ...['started', 'completed', 'skipped', 'failed', 'cancelled', 'cancel_requested', 'partial'].map(
    (value) => ({
      label: t('flowStatus.' + value),
      value,
    }),
  ),
])
const consolePanel = ref<HTMLElement>(),
  expanded = ref(new Set<string>())
const modules = computed(() => [
  { label: t('uxLogAllModules'), value: '*' },
  ...[...new Set(logs.value.map((log) => log.module))]
    .sort()
    .map((value) => ({ label: value, value })),
])
const levels = computed(() => [
  { label: t('uxLogAllLevels'), value: 'all' },
  ...['info', 'warn', 'error'].map((value) => ({ label: value.toUpperCase(), value })),
])
const filtered = computed(() => {
  const query = search.value.trim().toLowerCase()
  return logs.value.filter(
    (log) =>
      (level.value === 'all' || log.level === level.value) &&
      (moduleFilter.value === '*' || log.module === moduleFilter.value) &&
      (traceFilter.value === '*' ||
        log.traceId === traceFilter.value ||
        log.parentTraceId === traceFilter.value ||
        log.linkedTraceIds?.includes(traceFilter.value)) &&
      (statusFilter.value === '*' || log.status === statusFilter.value) &&
      (!query ||
        [
          log.at,
          log.level,
          log.module,
          log.code,
          logMessage(log),
          log.traceId,
          log.batchId,
          log.reason,
          log.stage,
          log.status,
          log.operation,
          log.phase,
          log.errorType,
          (log as ReadableLog).causeCode,
          (log as ReadableLog).failureCode,
          log.requestId,
          log.systemCode,
          log.httpStatus,
          log.sceneId,
          log.turnId,
          log.modelId,
          log.providerId,
        ]
          .filter(Boolean)
          .join(' ')
          .toLowerCase()
          .includes(query)),
  )
})
let timer: ReturnType<typeof setTimeout> | undefined
let controller: AbortController | undefined
let generation = 0,
  disposed = false
async function jumpToLatest() {
  live.value = true
  following.value = true
  logs.value = latest.value
  await nextTick()
  if (consolePanel.value) consolePanel.value.scrollTop = consolePanel.value.scrollHeight
}
function onScroll() {
  const panel = consolePanel.value
  if (panel && panel.scrollHeight - panel.scrollTop - panel.clientHeight > 100) {
    following.value = false
    live.value = false
  }
}
async function refresh(force = false) {
  if (busy.value || disposed) return
  clearTimeout(timer)
  const current = ++generation
  controller = new AbortController()
  busy.value = true
  const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(10000)])
  try {
    const [result, detail, health] = await Promise.all([
      client.GET('/api/logs', { signal }),
      client.GET('/api/diagnostics', { signal }),
      client.GET('/api/logs/status', { signal }),
    ])
    if (disposed || current !== generation) return
    error.value = ''
    delivery.value = health.data
    if (!health.data) error.value = health.error?.error ?? t('networkError')
    if (result.data) {
      lastFetched.value = new Date().toISOString()
      logError.value = ''
      // The API returns newest first. Keep one bounded snapshot, oldest at the top.
      latest.value = result.data.slice(0, 500).reverse()
      if (live.value || force) logs.value = latest.value
      expanded.value = new Set(
        [...expanded.value].filter((id) => logs.value.some((log) => log.id === id)),
      )
    } else {
      logError.value = result.error?.error ?? t('networkError')
      error.value = logError.value
    }
    // Never retain old model I/O when the server clears it or verification fails.
    diagnostics.value = detail.data?.slice(0, 20) ?? []
    if (!detail.data) error.value ||= detail.error?.error ?? t('networkError')
    if (following.value) await jumpToLatest()
  } catch {
    if (current === generation && !disposed) {
      error.value = t('networkError')
      logError.value = error.value
      diagnostics.value = []
    }
  } finally {
    if (current === generation) {
      busy.value = false
      controller = undefined
      if (!disposed) timer = setTimeout(() => void refresh(), 2500)
    }
  }
}
function toggleLive() {
  if (live.value) {
    live.value = false
    following.value = false
  } else void jumpToLatest()
}
function toggleContext(id: string) {
  const next = new Set(expanded.value)
  if (next.has(id)) next.delete(id)
  else next.add(id)
  expanded.value = next
}
function context(log: Log) {
  return Object.fromEntries(
    Object.entries({
      id: log.id,
      code: log.code,
      traceId: log.traceId,
      spanId: log.spanId,
      parentSpanId: log.parentSpanId,
      parentTraceId: log.parentTraceId,
      linkedTraceIds: log.linkedTraceIds,
      batchId: log.batchId,
      stage: log.stage,
      status: log.status,
      reason: log.reason,
      nextStep: log.nextStep,
      counts: log.counts,
      ruleIds: log.ruleIds,
      role: log.role,
      apiModel: log.apiModel,
      toolName: log.toolName,
      outputKind: log.outputKind,
      operation: log.operation,
      phase: log.phase,
      errorType: log.errorType,
      causeCode: (log as ReadableLog).causeCode,
      failureCode: (log as ReadableLog).failureCode,
      errorCode: (log as ReadableLog).errorCode,
      errorMessage: (log as ReadableLog).errorMessage,
      adviceCode: (log as ReadableLog).adviceCode,
      errorContext: (log as ReadableLog).errorContext,
      rootCause: (log as ReadableLog).rootCause,
      stackFrames: log.stackFrames,
      causes: log.causes,
      requestId: log.requestId,
      systemCode: log.systemCode,
      httpStatus: log.httpStatus,
      sceneId: log.sceneId,
      turnId: log.turnId,
      modelId: log.modelId,
      providerId: log.providerId,
      durationMs: log.durationMs,
    }).filter(([, value]) => value !== undefined),
  )
}
const timestamp = (at: string) =>
  new Date(at).toLocaleString(locale.value, {
    month: '2-digit',
    day: '2-digit',
    hour: '2-digit',
    minute: '2-digit',
    second: '2-digit',
    hour12: false,
  })
watch([search, level, moduleFilter, traceFilter, statusFilter], () => {
  if (following.value) void jumpToLatest()
})
onMounted(() => void refresh())
onBeforeUnmount(() => {
  disposed = true
  ++generation
  clearTimeout(timer)
  controller?.abort()
  diagnostics.value = []
})
</script>
<template>
  <div class="space-y-4">
    <WorkspacePageHeader :title="t('logs')" :description="t('logsHelp')" />
    <UAlert v-if="error" color="error" :title="error" />
    <UAlert v-if="deliveryIssues.length" color="warning" :title="t('logDeliveryDegraded')">
      <template #description>
        <p>{{ t('logDeliveryDegradedHelp') }}</p>
        <ul class="mt-1 list-disc ps-4">
          <li v-for="issue in deliveryIssues" :key="issue">{{ issue }}</li>
        </ul>
      </template>
    </UAlert>
    <p class="text-sm text-muted">{{ t('flowHelp') }}</p>
    <section class="surface overflow-hidden" :aria-label="t('uxLogConsole')">
      <div class="flex flex-wrap items-center gap-2 bg-default px-3 py-3 border-b border-default">
        <UInput
          v-model="search"
          icon="i-lucide-search"
          :placeholder="t('uxLogSearch')"
          :aria-label="t('uxLogSearch')"
          class="w-full sm:w-72"
        />
        <USelect v-model="level" :items="levels" :aria-label="t('uxLogAllLevels')" class="w-36" />
        <USelect
          v-model="moduleFilter"
          :items="modules"
          :aria-label="t('uxLogAllModules')"
          class="w-44"
        />
        <USelect
          v-model="traceFilter"
          :items="traceOptions"
          :aria-label="t('flowAllTraces')"
          class="w-full sm:w-64"
        />
        <USelect
          v-model="statusFilter"
          :items="statusOptions"
          :aria-label="t('flowAllStatuses')"
          class="w-40"
        />
        <div class="flex-1" />
        <div class="flex gap-2">
          <UButton
            :icon="live ? 'i-lucide-pause' : 'i-lucide-play'"
            color="neutral"
            variant="outline"
            @click="toggleLive"
            >{{ t(live ? 'uxLogPause' : 'uxLogResume') }}</UButton
          ><UButton
            icon="i-lucide-refresh-cw"
            variant="soft"
            :loading="busy"
            :disabled="busy"
            @click="refresh(true)"
            >{{ t('lgRefreshView') }}</UButton
          >
        </div>
        <span class="text-xs text-muted tabular-nums"
          >{{ filtered.length }} / {{ logs.length }}</span
        >
      </div>
      <div
        class="flex flex-wrap items-center justify-between gap-x-4 gap-y-2 bg-slate-900 px-4 py-3 text-xs text-slate-400 border-b border-slate-700"
      >
        <div class="flex flex-wrap gap-x-4 gap-y-2">
          <span>{{ t(live ? 'lgFollowing' : 'lgPaused') }}</span
          ><span :class="logError ? 'text-rose-300' : 'text-slate-400'">{{
            logError
              ? t('lgFetchFailed')
              : lastFetched
                ? t('lgUpdated', { time: timestamp(lastFetched) })
                : t(busy ? 'uxLoading' : 'lgNotFetched')
          }}</span
          ><span>{{ t('uxLogBounded') }}</span>
        </div>
        <button
          v-if="!following"
          class="inline-flex items-center gap-1 text-indigo-300 hover:text-indigo-200"
          @click="jumpToLatest"
        >
          <UIcon name="i-lucide-arrow-down-to-line" class="size-3.5" />{{ t('uxLogFollow')
          }}<span v-if="newCount" class="ml-1 rounded bg-indigo-400/15 px-1.5 text-indigo-200">{{
            t('uxLogNewCount', { count: newCount })
          }}</span></button
        ><span v-else class="text-slate-400">{{ t('uxLogFollowing') }}</span>
      </div>
      <div
        ref="consolePanel"
        tabindex="0"
        :aria-label="t('uxLogConsole')"
        class="workspace-console h-[min(62vh,640px)] min-h-72 overflow-auto px-3 py-2 font-mono text-xs leading-[22px]"
        @scroll.passive="onScroll"
      >
        <p v-if="!filtered.length" class="console-muted px-2 py-8 text-center">
          {{
            t(
              !lastFetched
                ? busy
                  ? 'uxLoading'
                  : 'lgNotFetched'
                : logs.length
                  ? 'uxLogNoMatches'
                  : 'emptyLogs',
            )
          }}
        </p>
        <div v-for="log in filtered" :key="log.id" class="console-divider border-b last:border-0">
          <button
            class="log-row w-full cursor-pointer text-left items-start rounded-sm px-1"
            :aria-expanded="expanded.has(log.id)"
            :aria-label="t('uxLogContext') + ': ' + log.code"
            @click="toggleContext(log.id)"
          >
            <UIcon
              :name="expanded.has(log.id) ? 'i-lucide-chevron-down' : 'i-lucide-chevron-right'"
              class="log-chevron console-muted mt-1.5 size-3"
            />
            <time
              :datetime="log.at"
              class="log-time console-muted tabular-nums whitespace-nowrap"
              >{{ timestamp(log.at) }}</time
            >
            <span
              class="log-level font-semibold uppercase"
              :class="
                log.level === 'error'
                  ? 'text-rose-400'
                  : log.level === 'warn'
                    ? 'text-amber-300'
                    : 'text-cyan-300'
              "
              >{{ log.level }}</span
            >
            <span class="log-module min-w-0 break-all text-violet-300">[{{ log.module }}]</span
            ><span class="log-code min-w-0 break-words font-sans text-sm"
              ><span>{{ logMessage(log) }}</span
              ><span v-if="log.traceId" class="block text-xs text-slate-500 font-mono"
                >{{ t('flowTrace') }} {{ log.traceId.slice(-12)
                }}<template v-if="log.turnId">
                  · {{ t('flowTurn') }} {{ log.turnId.slice(-8) }}</template
                ><template v-if="log.batchId">
                  · {{ t('flowBatch') }} {{ log.batchId.slice(-8) }}</template
                ></span
              ></span
            ><span
              v-if="log.durationMs !== undefined"
              class="log-duration text-right text-slate-500"
              >{{ log.durationMs }} ms</span
            >
          </button>
          <section
            v-if="expanded.has(log.id) && errorLines(log).length"
            class="ml-6 my-3 rounded border border-rose-900/50 bg-slate-900 p-3 font-sans"
            :aria-label="t('lgRootCauseTitle')"
          >
            <h3 class="mb-2 text-sm font-semibold text-rose-200">{{ t('lgRootCauseTitle') }}</h3>
            <ul class="space-y-1 text-sm text-slate-200 break-words">
              <li v-for="(line, index) in errorLines(log)" :key="index">{{ line }}</li>
            </ul>
            <details class="mt-3 text-xs text-slate-400">
              <summary class="cursor-pointer">{{ t('lgStackFrames') }}</summary>
              <pre v-if="errorFrames(log).length" class="mt-2 whitespace-pre-wrap break-all">{{
                errorFrames(log).join('\n')
              }}</pre>
              <p v-else class="mt-2">{{ t('lgNoStackFrames') }}</p>
            </details>
          </section>
          <pre
            v-if="expanded.has(log.id)"
            class="ml-6 my-2 border-l border-slate-700 pl-3 whitespace-pre-wrap break-all text-slate-400 leading-5"
            >{{ JSON.stringify(context(log), null, 2) }}</pre>
        </div>
      </div>
    </section>
    <section class="rounded-lg border border-default bg-default p-5">
      <div class="flex flex-wrap items-center justify-between gap-3 mb-3">
        <h2 class="font-semibold">{{ t('visibleDiagnostics') }}</h2>
        <NuxtLink to="/settings#diagnostics" class="text-sm text-primary hover:underline">{{
          t('lgCaptureSettings')
        }}</NuxtLink>
      </div>
      <p class="text-muted text-sm mb-4">{{ t('visibleDiagnosticsHelp') }}</p>
      <p v-if="!diagnostics.length" class="text-sm text-muted">{{ t('lgNoDiagnostics') }}</p>
      <details
        v-for="entry in diagnostics"
        :key="entry.id"
        class="border-t border-default py-3 first:border-0"
      >
        <summary class="cursor-pointer text-sm">
          {{ roleLabel(entry.role) }} · {{ entry.modelId }} ·
          {{ new Date(entry.at).toLocaleString(locale) }}
        </summary>
        <h3 class="mt-3 font-medium text-sm">{{ t('modelInput') }}</h3>
        <pre
          class="text-xs whitespace-pre-wrap break-all bg-muted p-3 rounded-md max-h-80 overflow-auto"
          >{{ entry.input }}</pre>
        <h3 class="mt-3 font-medium text-sm">{{ t('modelOutput') }}</h3>
        <pre
          class="text-xs whitespace-pre-wrap break-all bg-muted p-3 rounded-md max-h-80 overflow-auto"
          >{{ entry.output }}</pre>
      </details>
    </section>
  </div>
</template>

<style scoped>
.workspace-console {
  background: var(--he-color-background);
  color: var(--he-color-foreground);
}
.workspace-console:focus-visible,
.log-row:focus-visible {
  outline: 2px solid var(--he-color-ring);
  outline-offset: -2px;
}
.console-muted {
  color: var(--he-color-muted-foreground);
}
.console-divider {
  border-color: var(--he-color-border);
}
.log-row:hover {
  background: var(--he-color-muted);
}
.log-row {
  display: grid;
  grid-template-columns: 12px 148px 44px 130px minmax(0, 1fr) 64px;
  gap: 8px;
  min-height: 24px;
}
.log-chevron {
  grid-column: 1;
}
.log-time {
  grid-column: 2;
}
.log-level {
  grid-column: 3;
}
.log-module {
  grid-column: 4;
}
.log-code {
  grid-column: 5;
}
.log-duration {
  grid-column: 6;
}
@media (pointer: coarse) {
  .log-row {
    min-height: 44px;
  }
}
@media (max-width: 767px) {
  .log-row {
    grid-template-columns: 12px minmax(0, 1fr) 48px;
    gap: 2px 8px;
    padding-top: 6px;
    padding-bottom: 6px;
  }
  .log-chevron {
    grid-column: 1;
    grid-row: 1;
  }
  .log-time {
    grid-column: 2;
    grid-row: 1;
  }
  .log-level {
    grid-column: 3;
    grid-row: 1;
  }
  .log-module {
    grid-column: 2;
    grid-row: 2;
  }
  .log-duration {
    grid-column: 3;
    grid-row: 2;
  }
  .log-code {
    grid-column: 2 / 4;
    grid-row: 3;
  }
}
</style>
