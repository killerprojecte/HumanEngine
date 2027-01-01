<script setup lang="ts">
import EntityChip from '~/components/EntityChip.vue'
import TurnInspectorDrawer from '~/components/TurnInspectorDrawer.vue'
import type { components } from '~/types/api'
import { localizedError, presentationCatalog } from '~/utils/diagnostics/flow-catalog'
import { readableLog, diagnosticLines, type ReadableLog } from '~/utils/diagnostics/format'
type Log = components['schemas']['Log']
type Diagnostic = components['schemas']['Diagnostic'] | components['schemas']['DiagnosticSummary']
const { t, locale } = useI18n(),
  { client } = useApi()
const logMessage = (log: Log) => {
  if (!log.summary) return readableLog(log as ReadableLog, locale.value)
  if (log.outcomeSummary && log.turnId) return t('lgTurnOutcome')
  if (log.code === 'model.failed')
    return t(log.operation === 'read_sse' ? 'lgModelStreamFailed' : 'lgModelRequestFailed')
  if (log.module.startsWith('plugin:') && log.rootCause) return t('lgPluginOperationFailed')
  if (log.code === 'publication.failed') return t('lgHttpPublicationFailed')
  if (log.code === 'contextual_learning_failed') return t('lgContextualLearningFailed')
  return log.summary
}
const errorLines = (log: Log) => {
  if (log.outcomeSummary) return []
  const lines = diagnosticLines(log as ReadableLog, locale.value)
  const code = log.rootCause?.errorCode
  if (!log.summary || !code) return lines
  const known = localizedError(code, locale.value)
  const unknown = localizedError(undefined, locale.value)
  if (known.summary !== unknown.summary) return lines
  // A structured but untranslated failure is not an unclassified error.
  const { words } = presentationCatalog(locale.value)
  return [
    `${words.root}: ${code}`,
    ...lines.slice(1).filter((line) => !line.startsWith(`${words.advice}:`)),
  ]
}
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
const warningUI = {
  root: 'bg-amber-50 dark:bg-amber-950/50 ring-amber-200 dark:ring-amber-800',
  title: 'text-amber-950 dark:text-amber-100',
  description: 'text-amber-900 dark:text-amber-200',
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
const lastFetched = ref(''),
  logError = ref(''),
  diagnosticError = ref(''),
  deliveryError = ref('')
const roleLabel = (role: string) =>
  ['planner', 'priority-planner', 'replyer', 'thinker', 'learning', 'vision', 'embedding'].includes(
    role,
  )
    ? t(
        role === 'priority-planner'
          ? 'mcRolePriorityPlanner'
          : 'mcRole' + role[0]!.toUpperCase() + role.slice(1),
      )
    : role
const logs = shallowRef<Log[]>([]),
  diagnostics = shallowRef<Diagnostic[]>([])
const busy = ref(false),
  live = ref(true)
const route = useRoute()
const search = ref(''),
  level = ref('all'),
  moduleFilter = ref('*'),
  traceFilter = ref('*'),
  statusFilter = ref('*'),
  sceneFilter = ref('')
const waterfallDrawer = ref<InstanceType<typeof TurnInspectorDrawer> | null>(null)
const latestSeq = ref(0),
  earliestSeq = ref(0),
  hasOlderArchive = ref(false),
  loadingOlder = ref(false),
  eventStreamMode = ref<'unknown' | 'events' | 'legacy'>('unknown')
const correlationIds = (log: Log) =>
  [
    log.turnId,
    log.traceId,
    log.parentTraceId,
    log.batchId,
    log.requestId,
    ...(log.linkedTraceIds ?? []),
  ].filter((id): id is string => Boolean(id))
const traceOptions = computed(() => [
  { label: t('lgAllCorrelations'), value: '*' },
  ...[...new Set(logs.value.flatMap(correlationIds))].map((value) => ({ label: value, value })),
])
function focusCorrelation(id: string) {
  traceFilter.value = id
  search.value = ''
  level.value = 'all'
  moduleFilter.value = '*'
  statusFilter.value = '*'
}
const statusOptions = computed(() => [
  { label: t('flowAllStatuses'), value: '*' },
  ...[
    'queued',
    'started',
    'completed',
    'skipped',
    'failed',
    'cancelled',
    'cancel_requested',
    'partial',
  ].map((value) => ({
    label: t('flowStatus.' + value),
    value,
  })),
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
      (!sceneFilter.value || log.sceneId === sceneFilter.value) &&
      (traceFilter.value === '*' || correlationIds(log).includes(traceFilter.value)) &&
      (statusFilter.value === '*' || log.status === statusFilter.value) &&
      (!query ||
        [
          log.at,
          log.level,
          log.module,
          log.code,
          logMessage(log),
          log.summary,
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
          log.rootCause?.errorCode,
          log.rootCause?.systemCode,
          log.rootCause?.httpStatus,
          log.rootCause?.errorMessage,
        ]
          .filter(Boolean)
          .join(' ')
          .toLowerCase()
          .includes(query)),
  )
})
let timer: ReturnType<typeof setTimeout> | undefined
let controller: AbortController | undefined
const openedDiagnostics = shallowRef(new Set<string>())
let diagnosticController: AbortController | undefined

function projectDiagnostic(row: Diagnostic): Diagnostic {
  if (openedDiagnostics.value.has(row.id)) return row
  return { id: row.id, at: row.at, role: row.role, modelId: row.modelId }
}

async function readDiagnostics(active: () => boolean) {
  diagnosticController?.abort()
  const request = new AbortController()
  diagnosticController = request
  const result = await client
    .GET('/api/diagnostics', {
      signal: AbortSignal.any([request.signal, AbortSignal.timeout(10000)]),
      params: { query: { view: 'summary', detail: [...openedDiagnostics.value] } },
    })
    .catch(() => undefined)
  if (request.signal.aborted || disposed || !active()) return
  // Never retain old model I/O when the server clears it, verification
  // fails, or the panel closes while its details are in flight.
  const rows = result?.data?.slice(0, 20) ?? []
  const visible = new Set(rows.map((row) => row.id))
  openedDiagnostics.value = new Set([...openedDiagnostics.value].filter((id) => visible.has(id)))
  diagnostics.value = rows.map(projectDiagnostic)
  diagnosticError.value =
    result?.data === undefined ? (result?.error?.error ?? t('networkError')) : ''
}

function toggleDiagnostic(id: string, event: Event) {
  if (disposed) return
  const open = (event.currentTarget as HTMLDetailsElement).open
  const next = new Set(openedDiagnostics.value)
  if (open) next.add(id)
  else next.delete(id)
  openedDiagnostics.value = next
  if (open) void readDiagnostics(() => true)
  else diagnostics.value = diagnostics.value.map(projectDiagnostic)
}

let generation = 0,
  disposed = false
async function scrollToLatest() {
  await nextTick()
  if (live.value && consolePanel.value)
    consolePanel.value.scrollTop = consolePanel.value.scrollHeight
}
function pause() {
  live.value = false
  clearTimeout(timer)
}
function resume() {
  live.value = true
  void refresh()
  void scrollToLatest()
}
function onScroll() {
  const panel = consolePanel.value
  if (live.value && panel && panel.scrollHeight - panel.scrollTop - panel.clientHeight > 100)
    pause()
}
async function refresh(force = false) {
  if (busy.value || disposed || (!force && (!live.value || document.hidden))) return
  clearTimeout(timer)
  const current = ++generation
  controller = new AbortController()
  busy.value = true
  const signal = AbortSignal.any([controller.signal, AbortSignal.timeout(10000)])
  const active = () =>
    !disposed && current === generation && (force || (live.value && !document.hidden))
  async function read<T>(
    request: Promise<{ data?: T; error?: { error?: string } }>,
    apply: (data: T | undefined, failure: string) => void,
  ) {
    const result = await request.catch(() => undefined)
    if (active())
      apply(
        result?.data,
        result?.data === undefined ? (result?.error?.error ?? t('networkError')) : '',
      )
  }
  try {
    await Promise.all([
      (async () => {
        if (eventStreamMode.value !== 'legacy') {
          const evRes = await client
            .GET('/api/logs/events', {
              signal,
              params: {
                query:
                  latestSeq.value > 0 && !force
                    ? { afterSeq: latestSeq.value, limit: 150 }
                    : { limit: 150 },
              },
            })
            .catch(() => undefined)
          if (!active()) return
          if (evRes?.data) {
            eventStreamMode.value = 'events'
            logError.value = ''
            lastFetched.value = new Date().toISOString()
            const page = evRes.data
            if (latestSeq.value > 0 && !force) {
              if (page.items.length) {
                const existingIds = new Set(logs.value.map((l) => l.id))
                const appended = page.items
                  .map((r) => r.log as unknown as Log)
                  .filter((l) => !existingIds.has(l.id))
                if (appended.length) {
                  const combined = [...logs.value, ...appended]
                  logs.value = combined.length > 1000 ? combined.slice(combined.length - 1000) : combined
                  if (live.value) void scrollToLatest()
                }
                const maxInPage = page.items[page.items.length - 1]?.seq ?? latestSeq.value
                latestSeq.value = Math.max(latestSeq.value, maxInPage, page.latestSeq)
              }
            } else {
              // Initial DESC page -> reverse to chronological ASC
              const asc = [...page.items].reverse()
              logs.value = asc.map((r) => r.log as unknown as Log)
              latestSeq.value = page.latestSeq
              earliestSeq.value = asc[0]?.seq ?? 0
              hasOlderArchive.value = page.hasMore
              if (live.value) void scrollToLatest()
            }
            return
          }
          if (evRes?.response && [404, 501, 503].includes(evRes.response.status)) {
            eventStreamMode.value = 'legacy'
          }
        }
        await read(client.GET('/api/logs', { signal }), (items, failure) => {
          logError.value = failure
          if (!items) return
          lastFetched.value = new Date().toISOString()
          const previous = new Map(logs.value.map((log) => [log.id, log]))
          const next = items.reverse().map((log) => {
            const old = previous.get(log.id)
            return old && JSON.stringify(old) === JSON.stringify(log) ? old : log
          })
          if (next.length !== logs.value.length || next.some((row, i) => row !== logs.value[i])) {
            logs.value = next
            const visible = new Set(next.map((log) => log.id))
            expanded.value = new Set([...expanded.value].filter((id) => visible.has(id)))
          }
          if (live.value) void scrollToLatest()
        })
      })(),
      readDiagnostics(active),
      read(client.GET('/api/logs/status', { signal }), (status, failure) => {
        delivery.value = status
        deliveryError.value = failure
      }),
    ])
  } finally {
    if (current === generation) {
      busy.value = false
      controller = undefined
      if (!disposed && live.value && !document.hidden)
        timer = setTimeout(() => void refresh(), 2500)
    }
  }
}
function onVisibilityChange() {
  if (document.hidden) clearTimeout(timer)
  else void refresh()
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
      summary: log.summary,
      outcomeSummary: log.outcomeSummary,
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
      receiptState: log.receiptState,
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
const dateFormat = computed(
  () =>
    new Intl.DateTimeFormat(locale.value, {
      month: '2-digit',
      day: '2-digit',
      hour: '2-digit',
      minute: '2-digit',
      second: '2-digit',
      hour12: false,
    }),
)
function timestamp(at: string) {
  const date = new Date(at)
  return Number.isNaN(date.getTime()) ? date.toString() : dateFormat.value.format(date)
}
async function loadOlderArchive() {
  if (loadingOlder.value || !hasOlderArchive.value || earliestSeq.value <= 1) return
  loadingOlder.value = true
  pause()
  try {
    const res = await client.GET('/api/logs/events', {
      params: { query: { beforeSeq: earliestSeq.value, limit: 150 } },
    })
    if (res.data) {
      const olderAsc = [...res.data.items].reverse()
      const existing = new Set(logs.value.map((l) => l.id))
      const prepended = olderAsc
        .map((r) => r.log as unknown as Log)
        .filter((l) => !existing.has(l.id))
      if (prepended.length) {
        logs.value = [...prepended, ...logs.value]
      }
      earliestSeq.value = olderAsc[0]?.seq ?? earliestSeq.value
      hasOlderArchive.value = res.data.hasMore
    }
  } finally {
    loadingOlder.value = false
  }
}

watch(
  () => [route.query.q, route.query.turnId, route.query.sceneId] as const,
  ([qVal, turnVal, sceneVal]) => {
    search.value = typeof qVal === 'string' ? qVal.trim() : ''
    sceneFilter.value = typeof sceneVal === 'string' ? sceneVal.trim() : ''
    if (typeof turnVal === 'string' && turnVal.trim()) {
      traceFilter.value = turnVal.trim()
    }
  },
  { immediate: true },
)
watch([search, level, moduleFilter, traceFilter, statusFilter], () => {
  if (live.value) void scrollToLatest()
})
onMounted(() => {
  document.addEventListener('visibilitychange', onVisibilityChange)
  void refresh()
})
onBeforeUnmount(() => {
  disposed = true
  document.removeEventListener('visibilitychange', onVisibilityChange)
  ++generation
  clearTimeout(timer)
  controller?.abort()
  diagnosticController?.abort()
  diagnostics.value = []
})
</script>
<template>
  <div class="space-y-4">
    <WorkspacePageHeader :title="t('logs')" :description="t('logsHelp')" />
    <UAlert v-if="logError" color="error" :title="t('lgFetchFailed')" :description="logError" />
    <UAlert
      v-if="deliveryError"
      color="warning"
      variant="subtle"
      :ui="warningUI"
      :title="t('lgDeliveryFetchFailed')"
      :description="deliveryError"
    />
    <UAlert
      v-if="deliveryIssues.length"
      color="warning"
      variant="subtle"
      :ui="warningUI"
      :title="t('logDeliveryDegraded')"
    >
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
          :aria-label="t('lgAllCorrelations')"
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
            @click="live ? pause() : resume()"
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
          ><span>{{ t(eventStreamMode === 'events' ? 'lgSqliteStream' : 'uxLogBounded') }}</span>
          <button
            v-if="hasOlderArchive && eventStreamMode === 'events'"
            type="button"
            class="text-indigo-300 hover:text-indigo-200 underline cursor-pointer"
            :disabled="loadingOlder"
            @click="loadOlderArchive"
          >
            {{ t(loadingOlder ? 'uxLoading' : 'lgLoadOlderArchive') }}
          </button>
          <button
            v-if="sceneFilter"
            type="button"
            class="inline-flex items-center gap-1 rounded bg-slate-800 px-2 py-0.5 text-cyan-200 hover:bg-slate-700 cursor-pointer"
            @click="sceneFilter = ''"
          >
            {{ t('scConversation') }}: {{ sceneFilter.slice(0, 12) }} ×
          </button>
        </div>
        <button
          v-if="!live"
          type="button"
          class="inline-flex items-center gap-1 text-indigo-300 hover:text-indigo-200"
          @click="resume"
        >
          <UIcon name="i-lucide-arrow-down-to-line" class="size-3.5" />{{
            t('uxLogFollow')
          }}</button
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
        <div
          v-for="log in filtered"
          :key="log.id"
          v-memo="[log, locale, expanded.has(log.id)]"
          class="console-divider border-b last:border-0"
        >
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
              ><span>{{ logMessage(log) }}</span>
              <span
                v-if="log.rootCause?.errorCode && log.summary"
                class="block text-xs text-rose-300 font-mono"
              >
                {{ log.rootCause.errorCode }}
              </span>
              <span
                v-if="correlationIds(log)[0]"
                class="block text-xs console-muted font-mono break-all"
              >
                {{
                  log.turnId
                    ? t('flowTurn')
                    : log.traceId
                      ? t('flowTrace')
                      : log.batchId
                        ? t('flowBatch')
                        : t('lgRequestId')
                }}
                {{ correlationIds(log)[0] }}
              </span></span
            ><span v-if="log.durationMs !== undefined" class="log-duration text-right console-muted"
              >{{ log.durationMs }} ms</span
            >
          </button>
          <div
            v-if="expanded.has(log.id) && (correlationIds(log)[0] || log.sceneId)"
            class="ml-6 my-2 flex flex-wrap items-center gap-2 font-sans"
          >
            <EntityChip
              v-if="log.sceneId"
              kind="scene"
              :id="log.sceneId"
              :to="`/chat?sceneId=${encodeURIComponent(log.sceneId)}`"
            />
            <EntityChip
              v-if="log.turnId"
              kind="turn"
              :id="log.turnId"
              clickable
              @select="waterfallDrawer?.inspectTurn(log.turnId!, log.sceneId)"
            />
            <UButton
              v-if="log.turnId"
              type="button"
              variant="soft"
              color="primary"
              size="sm"
              icon="i-lucide-git-branch"
              @click="waterfallDrawer?.inspectTurn(log.turnId!, log.sceneId)"
              >{{ t('tiOpenWaterfall') }}</UButton
            >
            <UButton
              v-if="correlationIds(log)[0]"
              type="button"
              variant="soft"
              color="neutral"
              size="sm"
              icon="i-lucide-list-filter"
              @click="focusCorrelation(correlationIds(log)[0]!)"
              >{{ t('lgFilterRelated') }}</UButton
            >
          </div>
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
            class="ml-6 my-2 border-l console-divider pl-3 whitespace-pre-wrap break-all console-muted leading-5"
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
      <UAlert
        v-if="diagnosticError"
        color="warning"
        variant="subtle"
        :ui="warningUI"
        :title="t('lgDiagnosticsFetchFailed')"
        :description="diagnosticError"
      />
      <p v-else-if="!diagnostics.length" class="text-sm text-muted">{{ t('lgNoDiagnostics') }}</p>
      <details
        v-for="entry in diagnostics"
        :key="entry.id"
        @toggle="toggleDiagnostic(entry.id, $event)"
        class="border-t border-default py-3 first:border-0"
      >
        <summary class="cursor-pointer text-sm">
          {{ roleLabel(entry.role) }} · {{ entry.modelId }} ·
          {{ new Date(entry.at).toLocaleString(locale) }}
        </summary>
        <template v-if="'input' in entry && openedDiagnostics.has(entry.id)">
          <h3 class="mt-3 font-medium text-sm">{{ t('modelInput') }}</h3>
          <pre
            class="text-xs whitespace-pre-wrap break-all bg-muted p-3 rounded-md max-h-80 overflow-auto"
            >{{ entry.input }}</pre>
          <h3 class="mt-3 font-medium text-sm">{{ t('modelOutput') }}</h3>
          <pre
            class="text-xs whitespace-pre-wrap break-all bg-muted p-3 rounded-md max-h-80 overflow-auto"
            >{{ entry.output }}</pre>
        </template>
        <UIcon
          v-else-if="openedDiagnostics.has(entry.id)"
          class="mt-3 size-4 animate-spin"
          name="i-lucide-loader-circle"
          role="status"
          :aria-label="t('uxLoading')"
        />
      </details>
    </section>
    <TurnInspectorDrawer ref="waterfallDrawer" />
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
