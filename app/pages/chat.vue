<script setup lang="ts">
import ChatMemberDrawer from '~/components/ChatMemberDrawer.vue'
import ChatReplyTrace from '~/components/ChatReplyTrace.vue'
import ScenePolicyPopover from '~/components/ScenePolicyPopover.vue'
import TurnInspectorDrawer from '~/components/TurnInspectorDrawer.vue'
import type { components } from '~/types/api'
import { humanName, mediaLabelKey } from '~/utils/chatIdentity'
import { historyReasonKey } from '~/utils/chatMedia'
type Message = components['schemas']['Message'] & {
  senderDisplayName?: string
  senderAvatarUrl?: string
  senderPlatformId?: string
}
type Scene = components['schemas']['Scene'] & { avatarUrl?: string }
type HistorySource = 'local' | 'remote'
const historySources = ['local', 'remote'] as const
const { t, locale } = useI18n(),
  { client } = useApi()
const mode = ref<'simulation' | 'real'>('simulation')
const session = ref(''),
  draft = ref(''),
  submitted = ref('')
const operation = ref<'idle' | 'creating' | 'sending' | 'reading' | 'ending'>('idle')
const uncertain = ref(false),
  simulationError = ref(''),
  simulationMessages = ref<Message[]>([])
const scenes = ref<Scene[]>([]),
  sceneId = ref(''),
  search = ref('')
const history = shallowRef<Message[]>([]),
  historyLoading = ref(false),
  historyError = ref(''),
  coverage = ref(''),
  historyReason = ref(''),
  historyAt = ref(''),
  olderLoading = ref(false),
  olderError = ref(false),
  historyCursors = ref<Partial<Record<HistorySource, string>>>({})
const hasOlder = computed(() => historySources.some((source) => !!historyCursors.value[source]))
const seenCursors = { local: new Set<string>(), remote: new Set<string>() }
const transcript = ref<HTMLElement>(),
  following = ref(true),
  resetOpen = ref(false),
  discardOpen = ref(false)
let leaveResolve: ((value: boolean) => void) | undefined
let disposed = false,
  historyGeneration = 0,
  historyRenderGeneration = 0,
  operationGeneration = 0,
  sendController: AbortController | undefined,
  historyController: AbortController | undefined,
  olderController: AbortController | undefined,
  previousScrollTop = 0
const controller = new AbortController()
const busy = computed(() => operation.value !== 'idle')
const resetBlocked = computed(() => ['creating', 'reading', 'ending'].includes(operation.value))
const selectedScene = computed(() => scenes.value.find((s) => s.id === sceneId.value))
const mobileList = ref(true),
  scenesLoading = ref(true),
  scenesError = ref('')
const identityMessage = ref<Message>(),
  identityOpen = ref(false)
const route = useRoute()
const traceModal = ref<InstanceType<typeof ChatReplyTrace> | null>(null)
const waterfallDrawer = ref<InstanceType<typeof TurnInspectorDrawer> | null>(null)
const highlightedMessageId = ref('')
const autoSync = ref(false)
const remoteRelationPreview = ref<{ forMessageId: string; sender: string; status: string; turnId?: string } | null>(null)
let highlightTimer: ReturnType<typeof setTimeout> | undefined
let autoSyncTimer: ReturnType<typeof setInterval> | undefined

function pulseHighlight(id: string) {
  highlightedMessageId.value = id
  clearTimeout(highlightTimer)
  highlightTimer = setTimeout(() => {
    if (highlightedMessageId.value === id) highlightedMessageId.value = ''
  }, 2600)
}

async function jumpToMessage(targetId: string, sourceMessageId?: string) {
  if (!targetId) return
  remoteRelationPreview.value = null
  const el = transcript.value?.querySelector<HTMLElement>(`[data-message-id="${CSS.escape(targetId)}"]`)
  if (el) {
    following.value = false
    el.scrollIntoView({ behavior: 'smooth', block: 'center' })
    pulseHighlight(targetId)
    return
  }
  if (mode.value === 'real' && sceneId.value) {
    try {
      const res = await client.GET('/api/messages/relations', {
        params: { query: { sceneId: sceneId.value, messageId: targetId } },
      })
      if (res.data?.item && sourceMessageId) {
        remoteRelationPreview.value = {
          forMessageId: sourceMessageId,
          sender: res.data.item.senderDisplayName || (res.data.item.senderId === 'bot' ? t('cfBot') : res.data.item.senderId),
          status: res.data.item.status,
          turnId: res.data.turnId,
        }
      }
    } catch {
      // Ignore best-effort lookup failure
    }
  }
}

function onSceneUpdated(updated: Scene) {
  scenes.value = scenes.value.map((s) => (s.id === updated.id ? { ...s, ...updated } : s))
}
const simulationUnread = ref(0)
const lastMessages = ref<Record<string, Message | undefined>>({})
const sceneName = (scene: Scene) =>
  humanName(scene.name) ||
  t(scene.kind === 'group' ? 'cwUnnamedGroup' : 'cwUnnamedPrivate', {
    number: scenes.value.findIndex((item) => item.id === scene.id) + 1,
  })
const senderName = (message: Message) =>
  message.senderId === 'simulation-user'
    ? t('you')
    : humanName(message.senderDisplayName) ||
      t(message.senderId === 'bot' ? 'cfBot' : 'cwUnknownMember')
const messagePreview = (message?: Message) =>
  !message
    ? t('cwHistoryPreview')
    : message.status !== 'available'
      ? t('unavailableMessage')
      : message.parts
          .map((part) =>
            part.type === 'text'
              ? part.text
              : part.type === 'mention'
                ? t('cwMention')
                : part.type === 'redbag'
                  ? '🧧 ' +
                    (part.recipientIds !== undefined ? t('cwExclusiveRedbag') + ' · ' : '') +
                    (part.description ?? '')
                  : t('media'),
          )
          .join(' ')
const filteredScenes = computed(() =>
  scenes.value.filter((scene) =>
    sceneName(scene).toLowerCase().includes(search.value.trim().toLowerCase()),
  ),
)
const groupedScenes = computed(() =>
  ['group', 'private'].map((kind) => ({
    kind,
    items: filteredScenes.value.filter((scene) => scene.kind === kind),
  })),
)
function selectSimulation() {
  mode.value = 'simulation'
  simulationUnread.value = 0
  mobileList.value = false
}
function showIdentity(message: Message) {
  identityMessage.value = message
  identityOpen.value = true
}
// References resolve against all loaded rows, even when the source is not mounted.
const references = computed(() => {
  const senders = new Map<string, Message>()
  const messages = new Map<string, Message>()
  for (const message of shown.value) {
    if (!senders.has(message.senderId)) senders.set(message.senderId, message)
    if (!messages.has(message.id)) messages.set(message.id, message)
  }
  return { senders, messages }
})
function mentionName(userId: string | undefined) {
  return (
    humanName(
      userId === undefined ? undefined : references.value.senders.get(userId)?.senderDisplayName,
    ) || t('cwUnknownMember')
  )
}
function replyName(id: string) {
  const original = references.value.messages.get(id)
  return original
    ? senderName(original) + '：' + messagePreview(original).slice(0, 80)
    : t('cwOriginalUnavailable')
}
async function loadScenes() {
  if (disposed) return
  scenesLoading.value = true
  scenesError.value = ''
  try {
    const result = await client.GET('/api/scenes', { signal: controller.signal })
    if (disposed) return
    if (!result.data || result.error) throw new Error('Unavailable')
    scenes.value = result.data
    const qScene = typeof route.query.sceneId === 'string' ? route.query.sceneId.trim() : ''
    if (qScene && result.data.some((s) => s.id === qScene)) {
      selectScene(qScene)
    }
  } catch {
    if (!disposed) scenesError.value = t('networkError')
  } finally {
    if (!disposed) scenesLoading.value = false
  }
}
const shown = computed(() =>
  mode.value === 'simulation' ? simulationMessages.value : history.value,
)
const needsDiscard = computed(
  () =>
    !!draft.value.trim() ||
    !!submitted.value ||
    simulationMessages.value.length > 0 ||
    operation.value === 'sending',
)
const timeFormat = computed(
  () => new Intl.DateTimeFormat(locale.value, { hour: '2-digit', minute: '2-digit' }),
)
function time(value: string) {
  const date = new Date(value)
  return Number.isNaN(date.getTime()) ? date.toString() : timeFormat.value.format(date)
}
async function bottom() {
  await nextTick()
  if (transcript.value) transcript.value.scrollTop = transcript.value.scrollHeight
}
function follow() {
  following.value = true
  void bottom()
}
function scroll() {
  const p = transcript.value
  if (!p) return
  const movingUp = p.scrollTop < previousScrollTop
  previousScrollTop = p.scrollTop
  if (p.scrollHeight - p.scrollTop - p.clientHeight > 100) following.value = false
  if (movingUp && p.scrollTop <= 120 && !olderError.value) void loadOlderHistory()
}
async function createSession() {
  const r = await client.POST('/api/simulations')
  if (!r.data) throw new Error(r.error?.error ?? t('networkError'))
  if (disposed) {
    void client
      .DELETE('/api/simulations/{id}', { params: { path: { id: r.data.id } } })
      .catch(() => {})
    return
  }
  session.value = r.data.id
}
async function initialize() {
  if (busy.value || session.value) return
  operation.value = 'creating'
  simulationError.value = ''
  try {
    await createSession()
  } catch {
    if (!disposed) simulationError.value = t('cfCreateFailed')
  } finally {
    if (!disposed) operation.value = 'idle'
  }
}
async function reset() {
  if (!resetOpen.value || resetBlocked.value) return
  const version = ++operationGeneration
  sendController?.abort()
  sendController = undefined
  operation.value = 'ending'
  simulationError.value = ''
  try {
    if (session.value) {
      const result = await client.DELETE('/api/simulations/{id}', {
        params: { path: { id: session.value } },
        signal: controller.signal,
      })
      if (!result.data || result.error) throw new Error('Session end unconfirmed')
    }
    if (disposed || version !== operationGeneration) return
    session.value = ''
    simulationMessages.value = []
    submitted.value = ''
    draft.value = ''
    uncertain.value = false
    resetOpen.value = false
    operation.value = 'creating'
    await createSession()
    following.value = true
  } catch {
    if (!disposed && version === operationGeneration) {
      uncertain.value = !!session.value
      simulationError.value = t(session.value ? 'cfEndFailed' : 'cfCreateFailed')
    }
  } finally {
    if (!disposed && version === operationGeneration) operation.value = 'idle'
  }
}
async function reconcile() {
  if (busy.value || !session.value) return
  operation.value = 'reading'
  simulationError.value = ''
  try {
    const r = await client.GET('/api/simulations/{id}', {
      params: { path: { id: session.value } },
      signal: controller.signal,
    })
    if (disposed) return
    if (!r.data || r.error) throw new Error('Read failed')
    simulationMessages.value = r.data
  } catch {
    if (!disposed) simulationError.value = t('networkError')
  } finally {
    if (!disposed) operation.value = 'idle'
  }
}
async function send() {
  if (
    busy.value ||
    uncertain.value ||
    !session.value ||
    mode.value !== 'simulation' ||
    !draft.value.trim()
  )
    return
  const version = ++operationGeneration
  const requestController = new AbortController()
  sendController = requestController
  const value = draft.value
  draft.value = ''
  submitted.value = value
  operation.value = 'sending'
  simulationError.value = ''
  following.value = true
  void bottom()
  try {
    const r = await client.POST('/api/simulations/{id}/messages', {
      params: { path: { id: session.value } },
      body: { text: value },
      signal: AbortSignal.any([controller.signal, requestController.signal]),
    })
    if (disposed || version !== operationGeneration) return
    if (r.data && !r.error) {
      simulationMessages.value = r.data
      if (mode.value !== 'simulation') simulationUnread.value++
      submitted.value = ''
    } else {
      uncertain.value = true
      simulationError.value = t('cfUnknownSend')
    }
  } catch {
    if (!disposed && version === operationGeneration) {
      uncertain.value = true
      simulationError.value = t('cfUnknownSend')
    }
  } finally {
    if (!disposed && version === operationGeneration) {
      operation.value = 'idle'
      sendController = undefined
    }
  }
}
async function replaceHistory(items: Message[], version: number) {
  const revision = ++historyRenderGeneration
  const pane = transcript.value
  const top = pane?.getBoundingClientRect().top ?? 0
  const anchor = !following.value
    ? Array.from(pane?.querySelectorAll<HTMLElement>('[data-chat-message]') ?? []).find(
        (element) => element.getBoundingClientRect().bottom > top,
      )
    : undefined
  const offset = anchor?.getBoundingClientRect().top ?? 0
  history.value = items
  const qMsg = typeof route.query.messageId === 'string' ? route.query.messageId.trim() : ''
  if (qMsg && items.some((m) => m.id === qMsg)) {
    await nextTick()
    const targetEl = transcript.value?.querySelector<HTMLElement>(`[data-message-id="${CSS.escape(qMsg)}"]`)
    if (targetEl) {
      following.value = false
      targetEl.scrollIntoView({ behavior: 'smooth', block: 'center' })
      pulseHighlight(qMsg)
      return
    }
  }
  if (!anchor || !pane) return
  await nextTick()
  if (
    !disposed &&
    version === historyGeneration &&
    revision === historyRenderGeneration &&
    !following.value &&
    pane === transcript.value &&
    pane.contains(anchor)
  )
    pane.scrollTop += anchor.getBoundingClientRect().top - offset
}
function resetOlderHistory() {
  olderController?.abort()
  olderLoading.value = false
  olderError.value = false
  historyCursors.value = {}
  for (const source of historySources) seenCursors[source].clear()
}
async function loadOlderHistory() {
  if (
    mode.value !== 'real' ||
    !sceneId.value ||
    historyLoading.value ||
    olderLoading.value ||
    !hasOlder.value
  )
    return
  const id = sceneId.value
  const version = historyGeneration
  const requestController = new AbortController()
  olderController = requestController
  olderLoading.value = true
  olderError.value = false
  const current = () =>
    !disposed && mode.value === 'real' && sceneId.value === id && version === historyGeneration
  try {
    await Promise.all(
      historySources.map(async (source) => {
        const cursor = historyCursors.value[source]
        if (!cursor) return
        try {
          const result = await client.GET('/api/scenes/{id}/history', {
            params: { path: { id }, query: { source, cursor } },
            signal: requestController.signal,
          })
          if (!current()) return
          if (!result.data || result.error) throw new Error('Unavailable')
          if (
            result.data.coverage === 'unavailable' &&
            !['history_pagination_unsupported', 'history_cursor_invalid'].includes(
              result.data.reason ?? '',
            )
          )
            throw new Error('Unavailable')
          seenCursors[source].add(cursor)
          const next = result.data.nextCursor
          historyCursors.value[source] = next && !seenCursors[source].has(next) ? next : undefined
          const items = result.data.items
          if (!items.length) return
          following.value = false
          // Existing rows beat an overlapping platform page; current local rows
          // (including recall placeholders) take precedence over platform history.
          const merged = new Map<string, Message>()
          const ordered = source === 'local' ? [history.value, items] : [items, history.value]
          for (const rows of ordered) for (const row of rows) merged.set(row.id, row)
          await replaceHistory(
            [...merged.values()].sort((a, b) => a.sentAt.localeCompare(b.sentAt)),
            version,
          )
        } catch {
          if (current()) olderError.value = true
        }
      }),
    )
  } finally {
    if (current()) {
      olderLoading.value = false
      olderController = undefined
    }
  }
}
async function preview(localFirst = false) {
  if (!sceneId.value || mode.value !== 'real') return
  historyController?.abort()
  resetOlderHistory()
  const requestController = new AbortController()
  historyController = requestController
  const id = sceneId.value
  const version = ++historyGeneration
  const current = () => !disposed && version === historyGeneration
  historyLoading.value = true
  historyError.value = ''
  let remoteUsable = false
  // Run independently: a slow platform must not hold already-retained messages off screen.
  void (async () => {
    try {
      const local = await client.GET('/api/scenes/{id}/history', {
        params: { path: { id }, query: { source: 'local' } },
        signal: requestController.signal,
      })
      if (!current() || !local.data || local.error) return
      historyCursors.value.local = local.data.nextCursor
      if (!localFirst || remoteUsable) return
      void replaceHistory(local.data.items, version)
      lastMessages.value[id] = local.data.items.at(-1)
      coverage.value = local.data.coverage
      historyReason.value = local.data.reason ?? ''
      historyAt.value = new Date().toISOString()
    } catch {
      // The independent platform request remains the authority for refresh errors.
    }
  })()
  try {
    const r = await client.GET('/api/scenes/{id}/history', {
      params: { path: { id } },
      signal: requestController.signal,
    })
    if (!current()) return
    if (!r.data || r.error) {
      historyError.value = t('cwHistoryRefreshFailed')
      return
    }
    if (r.data.coverage === 'unavailable' && !r.data.items.length) {
      historyError.value = t('cwHistoryRefreshFailed')
      if (!historyAt.value) {
        coverage.value = 'unavailable'
        historyReason.value = r.data.reason ?? ''
      }
      return
    }
    remoteUsable = true
    historyCursors.value.remote = r.data.coverage === 'unavailable' ? undefined : r.data.nextCursor
    void replaceHistory(r.data.items, version)
    lastMessages.value[id] = r.data.items.at(-1)
    coverage.value = r.data.coverage
    historyReason.value = r.data.reason ?? ''
    historyAt.value = new Date().toISOString()
  } catch {
    if (current()) historyError.value = t('cwHistoryRefreshFailed')
  } finally {
    if (current()) historyLoading.value = false
  }
}
function selectScene(id: string) {
  sceneId.value = id
  mode.value = 'real'
  mobileList.value = false
}
watch([mode, sceneId], () => {
  historyController?.abort()
  ++historyGeneration
  historyLoading.value = false
  resetOlderHistory()
  previousScrollTop = 0
  following.value = true
  if (mode.value === 'real') {
    history.value = []
    coverage.value = ''
    historyReason.value = ''
    historyAt.value = ''
    historyError.value = ''
    void preview(true)
  }
  void bottom()
})
watch([shown, submitted], () => {
  if (following.value) void bottom()
})
function settleLeave(discard: boolean) {
  const resolve = leaveResolve
  leaveResolve = undefined
  discardOpen.value = false
  resolve?.(discard)
}
onBeforeRouteLeave(() => {
  if (!needsDiscard.value) return true
  leaveResolve?.(false)
  discardOpen.value = true
  return new Promise<boolean>((resolve) => {
    leaveResolve = resolve
  })
})
function beforeUnload(event: BeforeUnloadEvent) {
  if (needsDiscard.value) {
    event.preventDefault()
    event.returnValue = ''
  }
}
onMounted(() => {
  window.addEventListener('beforeunload', beforeUnload)
  autoSyncTimer = setInterval(() => {
    if (autoSync.value && mode.value === 'real' && sceneId.value && !historyLoading.value && !document.hidden) {
      void preview()
    }
  }, 5000)
  void initialize()
  void loadScenes()
})
onBeforeUnmount(() => {
  disposed = true
  clearTimeout(highlightTimer)
  if (autoSyncTimer) clearInterval(autoSyncTimer)
  ++operationGeneration
  sendController?.abort()
  ++historyGeneration
  historyController?.abort()
  olderController?.abort()
  controller.abort()
  leaveResolve?.(false)
  window.removeEventListener('beforeunload', beforeUnload)
  if (session.value)
    void client
      .DELETE('/api/simulations/{id}', { params: { path: { id: session.value } } })
      .catch(() => {})
})
</script>
<template>
  <div class="flex flex-1 min-h-0 flex-col overflow-hidden">
    <div class="flex flex-1 min-h-0 overflow-hidden">
      <aside
        class="conversation-sidebar shrink-0 flex-col border-e border-default bg-default"
        :class="mobileList ? 'flex w-full md:w-72' : 'hidden md:flex md:w-72'"
        :aria-label="t('cwConversations')"
      >
        <div class="px-5 pt-5 pb-4 space-y-4">
          <div class="flex items-center justify-between">
            <h1 class="page-heading">{{ t('cwConversations') }}</h1>
            <UBadge color="neutral" variant="subtle" class="tabular">{{
              scenes.length + 1
            }}</UBadge>
          </div>
          <UInput
            v-model="search"
            icon="i-lucide-search"
            class="w-full"
            :placeholder="t('cwSearch')"
            :aria-label="t('cwSearch')"
          />
        </div>
        <div class="px-3 pb-3 border-b border-default">
          <button
            class="conversation-row"
            :class="{ 'conversation-selected': mode === 'simulation' }"
            :aria-pressed="mode === 'simulation'"
            @click="selectSimulation"
          >
            <span class="simulation-avatar"><UIcon name="i-lucide-sparkles" class="size-5" /></span>
            <span class="min-w-0 flex-1"
              ><span class="flex items-center gap-2"
                ><span class="font-medium truncate">{{ t('cwSimulation') }}</span
                ><span
                  v-if="simulationUnread"
                  class="unread-badge"
                  :aria-label="t('cwUnread', { count: simulationUnread })"
                  >{{ simulationUnread }}</span
                ></span
              ><span class="block mt-1 text-xs text-muted truncate">{{
                submitted ? t('thinking') : t('cwSimulationPreview')
              }}</span></span
            >
          </button>
        </div>
        <div class="flex-1 min-h-0 overflow-y-auto px-3 py-3">
          <p v-if="scenesLoading" role="status" class="px-3 py-6 text-sm text-muted">
            {{ t('uxLoading') }}
          </p>
          <div v-if="scenesError" role="alert" class="p-3 text-sm text-error">
            {{ scenesError
            }}<UButton class="mt-2" size="sm" variant="outline" @click="loadScenes">{{
              t('refresh')
            }}</UButton>
          </div>
          <template v-for="group in groupedScenes" :key="group.kind">
            <h2 class="workspace-section-label pt-3 pb-2">
              {{ t(group.kind === 'group' ? 'cfGroup' : 'cfPrivate') }}
              <span class="ml-1 opacity-60">{{ group.items.length }}</span>
            </h2>
            <button
              v-for="scene in group.items"
              :key="scene.id"
              class="conversation-row"
              :class="{ 'conversation-selected': mode === 'real' && scene.id === sceneId }"
              :aria-pressed="mode === 'real' && scene.id === sceneId"
              @click="selectScene(scene.id)"
            >
              <ChatAvatar
                :name="sceneName(scene)"
                :identity="scene.id"
                :src="scene.avatarUrl"
                :group="scene.kind === 'group'"
              />
              <span class="min-w-0 flex-1"
                ><span class="block font-medium truncate">{{ sceneName(scene) }}</span
                ><span class="block mt-1 text-xs text-muted truncate">{{
                  messagePreview(lastMessages[scene.id])
                }}</span></span
              >
            </button>
          </template>
          <p
            v-if="!scenesLoading && !scenesError && !filteredScenes.length"
            class="px-3 py-6 text-sm text-muted"
          >
            {{ t(search ? 'uxNoScenesMatch' : 'emptyScenes') }}
          </p>
        </div>
        <p class="p-4 border-t border-default text-[11px] leading-5 text-muted flex gap-2">
          <UIcon name="i-lucide-shield-check" class="size-4 shrink-0 mt-0.5" />{{
            t('cwSidebarSafety')
          }}
        </p>
      </aside>
      <section
        class="flex-1 min-h-0 min-w-0 flex-col"
        :class="mobileList ? 'hidden md:flex' : 'flex'"
      >
        <header
          class="shrink-0 px-4 sm:px-6 py-3 bg-default border-b border-default flex flex-wrap items-center justify-between gap-3"
        >
          <UButton
            class="md:hidden shrink-0"
            color="neutral"
            variant="ghost"
            icon="i-lucide-arrow-left"
            :aria-label="t('cwBack')"
            @click="mobileList = true"
          />
          <span v-if="mode === 'simulation'" class="simulation-avatar"
            ><UIcon name="i-lucide-sparkles" class="size-5"
          /></span>
          <ChatAvatar
            v-else-if="selectedScene"
            :name="sceneName(selectedScene)"
            :identity="selectedScene.id"
            :src="selectedScene.avatarUrl"
            :group="selectedScene.kind === 'group'"
          />
          <div class="min-w-0 flex-1">
            <h2 class="panel-heading break-words">
              {{
                mode === 'simulation'
                  ? t('cwSimulation')
                  : selectedScene
                    ? sceneName(selectedScene)
                    : t('selectScene')
              }}
            </h2>
            <p class="text-sm text-muted mt-1">
              {{ t(mode === 'simulation' ? 'cwSimulationSafety' : 'cwReadOnly') }}
            </p>
          </div>
          <UButton
            v-if="mode === 'simulation'"
            class="shrink-0 whitespace-nowrap"
            color="neutral"
            variant="outline"
            :disabled="resetBlocked"
            @click="resetOpen = true"
            >{{ t('cfNewSession') }}</UButton
          >
          <div v-else class="flex items-center gap-1.5 shrink-0">
            <ScenePolicyPopover
              v-if="selectedScene"
              :scene="selectedScene"
              @updated="onSceneUpdated"
            />
            <UButton
              color="neutral"
              :variant="autoSync ? 'soft' : 'ghost'"
              size="sm"
              :icon="autoSync ? 'i-lucide-radio' : 'i-lucide-pause-circle'"
              :aria-pressed="autoSync"
              :disabled="!sceneId"
              @click="autoSync = !autoSync"
            >
              <span class="hidden lg:inline">{{ t(autoSync ? 'cwAutoSyncOn' : 'cwAutoSyncOff') }}</span>
            </UButton>
            <UButton
              class="shrink-0 whitespace-nowrap"
              color="neutral"
              variant="outline"
              :loading="historyLoading"
              :disabled="!sceneId || historyLoading"
              @click="preview()"
              >{{ t('refresh') }}</UButton
            >
          </div>
        </header>
        <div v-if="mode === 'simulation'" class="shrink-0 px-4 sm:px-6 pt-3 space-y-2">
          <UAlert v-if="simulationError" color="error" :title="simulationError" />
          <UAlert
            v-if="uncertain"
            color="warning"
            variant="subtle"
            :ui="{
              root: 'bg-amber-50 dark:bg-amber-950/50 ring-amber-200 dark:ring-amber-800',
              title: 'text-amber-950 dark:text-amber-100',
              description: 'text-amber-900 dark:text-amber-200',
              icon: 'text-amber-700 dark:text-amber-300',
            }"
            :title="t('cfUnknownTitle')"
            :description="t('cfRecoveryHelp')"
          />
          <div v-if="uncertain" class="flex gap-2">
            <UButton variant="outline" :disabled="busy" @click="reconcile">{{
              t('cfReadSession')
            }}</UButton>
          </div>
          <UButton v-if="!session && !busy" variant="outline" @click="initialize">{{
            t('cfStart')
          }}</UButton>
          <p
            v-if="operation === 'creating' || operation === 'ending' || operation === 'reading'"
            role="status"
            class="text-sm text-muted"
          >
            {{ t('cfWorking') }}
          </p>
        </div>
        <div v-else class="shrink-0 px-4 sm:px-6 pt-3 space-y-2">
          <UAlert v-if="historyError" color="error" :title="historyError" />
          <UAlert
            v-else-if="coverage === 'unavailable' && historyAt"
            color="warning"
            variant="subtle"
            :title="t('cwHistoryLocalFallback')"
          />
          <p v-if="historyLoading" role="status" class="text-xs text-muted">
            {{ t('cwHistoryRefreshing') }}
          </p>
          <p v-if="historyAt" class="text-xs text-muted">
            {{
              t(
                historyError
                  ? 'cfStaleAt'
                  : coverage === 'unavailable'
                    ? 'cwHistoryLocalFetchedAt'
                    : 'cfFetchedAt',
                { time: time(historyAt) },
              )
            }}
            <template v-if="coverage !== 'unavailable'"> · {{ t(coverage) }} </template>
          </p>
          <p
            v-if="historyReason && (!historyAt || coverage !== 'unavailable')"
            class="text-sm text-muted break-words"
          >
            {{ t(historyReasonKey(historyReason)) }}
          </p>
        </div>
        <div
          ref="transcript"
          data-chat-viewport
          class="flex-1 min-h-0 overflow-y-auto p-4 sm:p-6 bg-muted [overflow-anchor:none]"
          tabindex="0"
          :aria-label="t('cfTranscript')"
          @scroll.passive="scroll"
        >
          <p
            v-if="!shown.length && (mode === 'real' || !submitted)"
            class="py-10 text-center text-sm text-muted"
          >
            {{
              mode === 'simulation'
                ? t('cfEmptySimulation')
                : !sceneId
                  ? t('selectScene')
                  : historyLoading
                    ? t('uxLoading')
                    : coverage === 'unavailable' || historyError
                      ? t('cfHistoryUnavailable')
                      : t('cfEmptyHistory')
            }}
          </p>
          <div class="max-w-4xl mx-auto space-y-5">
            <div
              v-if="mode === 'real' && (hasOlder || olderLoading)"
              class="flex min-h-11 flex-wrap items-center justify-center gap-2 [overflow-anchor:none]"
            >
              <span v-if="olderError" role="alert" class="text-xs text-error">
                {{ t('cwOlderHistoryFailed') }}
              </span>
              <UButton
                color="neutral"
                variant="ghost"
                size="sm"
                class="min-h-11"
                :disabled="historyLoading || olderLoading"
                :loading="olderLoading"
                @click="loadOlderHistory"
                >{{
                  t(
                    olderLoading
                      ? 'cwOlderHistoryLoading'
                      : olderError
                        ? 'cwRetryOlderHistory'
                        : 'cwLoadOlderHistory',
                  )
                }}</UButton
              >
            </div>
            <ChatWindow
              v-if="shown.length"
              :key="mode === 'real' ? 'real:' + sceneId : 'simulation:' + session"
              v-slot="{ message, index: messageIndex }"
              :viewport="transcript"
              :has-header="mode === 'real' && (hasOlder || olderLoading)"
              :items="shown"
              :following="following"
            >
              <article
                data-chat-message
                :data-message-id="message.id"
                :aria-posinset="messageIndex + 1"
                :aria-setsize="shown.length"
                class="group flex items-start gap-3 rounded-2xl transition-colors duration-300"
                :class="{
                  'flex-row-reverse':
                    mode === 'simulation' && message.senderId === 'simulation-user',
                  'ring-2 ring-primary/60 bg-primary/5 p-1.5 -m-1.5':
                    highlightedMessageId === message.id,
                }"
              >
                <button
                  class="shrink-0 rounded-xl focus-visible:outline-2 focus-visible:outline-primary"
                  :aria-label="t('cwIdentity', { name: senderName(message) })"
                  @click="showIdentity(message)"
                >
                  <ChatAvatar
                    :name="senderName(message)"
                    :identity="message.senderId"
                    :src="message.senderAvatarUrl"
                  />
                </button>
                <div
                  class="min-w-0 max-w-[85%]"
                  :class="{
                    'text-right': mode === 'simulation' && message.senderId === 'simulation-user',
                  }"
                >
                  <div
                    class="flex flex-wrap items-baseline gap-x-3 gap-y-1 mb-1.5 text-xs text-muted"
                    :class="{
                      'justify-end':
                        mode === 'simulation' && message.senderId === 'simulation-user',
                    }"
                  >
                    <button
                      class="font-medium text-default hover:text-primary break-words"
                      @click="showIdentity(message)"
                    >
                      {{ senderName(message) }}</button
                    ><time :datetime="message.sentAt">{{ time(message.sentAt) }}</time>
                    <UButton
                      v-if="mode === 'real'"
                      type="button"
                      color="neutral"
                      variant="ghost"
                      size="xs"
                      class="min-h-11 sm:min-h-0"
                      icon="i-lucide-history"
                      :label="t('replyTrace.open')"
                      @click="traceModal?.inspect(message, $event.currentTarget as HTMLElement)"
                    />
                  </div>
                  <div
                    class="message-bubble text-left rounded-2xl px-4 py-3 text-sm leading-6 border border-default"
                    :class="
                      mode === 'simulation' && message.senderId === 'simulation-user'
                        ? 'bg-primary/10 rounded-tr-sm'
                        : 'bg-default rounded-tl-sm'
                    "
                  >
                    <div v-if="message.replyToId" class="mb-2 space-y-1">
                      <button
                        type="button"
                        class="block w-full cursor-pointer border-l-2 border-primary pl-2 text-left text-xs text-muted hover:text-primary break-words transition-colors"
                        @click="jumpToMessage(message.replyToId, message.id)"
                      >
                        {{ t('replyTo') }} {{ replyName(message.replyToId) }}
                      </button>
                      <div
                        v-if="remoteRelationPreview && remoteRelationPreview.forMessageId === message.id"
                        class="flex flex-wrap items-center justify-between gap-2 rounded bg-muted/70 px-2.5 py-1.5 text-[11px] text-muted"
                      >
                        <span>
                          {{ remoteRelationPreview.sender }} ·
                          {{ remoteRelationPreview.status === 'recalled' ? t('tiRecalled') : t('cwOutOfWindowQuote') }}
                        </span>
                        <button
                          v-if="remoteRelationPreview.turnId"
                          type="button"
                          class="text-primary hover:underline cursor-pointer"
                          @click="waterfallDrawer?.inspectTurn(remoteRelationPreview.turnId!, sceneId)"
                        >
                          {{ t('tiOpenWaterfall') }}
                        </button>
                      </div>
                    </div>
                    <p v-if="message.status !== 'available'" class="italic text-muted">
                      {{ t('unavailableMessage') }}
                    </p>
                    <template v-else
                      ><template v-for="(part, index) in message.parts" :key="index"
                        ><span
                          v-if="part.type === 'text'"
                          class="whitespace-pre-wrap break-words"
                          >{{ part.text }}</span
                        ><span v-else-if="part.type === 'mention'" class="text-primary break-words">
                          @{{ mentionName(part.userId) }} </span
                        ><ChatImage
                          v-else-if="
                            part.type === 'media' &&
                            (part.mediaUrl || part.mediaType?.startsWith('image/'))
                          "
                          :media-url="part.mediaUrl"
                          :media-kind="part.mediaKind"
                        /><span v-else-if="part.type === 'redbag'" class="break-words"
                          >🧧 {{ part.description }}
                          <span v-if="part.recipientIds !== undefined" class="text-muted text-xs">
                            {{ t('cwExclusiveRedbag') }} ·
                            {{
                              part.recipientIds.length
                                ? part.recipientIds
                                    .map((id) => (id === 'bot' ? t('cfBot') : mentionName(id)))
                                    .join('、')
                                : t('cwUnknownMember')
                            }}
                          </span> </span
                        ><span v-else class="text-muted break-words"
                          >[{{ t(mediaLabelKey(part)) }}]</span
                        ></template
                      ></template
                    >
                  </div>
                </div>
              </article>
            </ChatWindow>
            <div
              v-if="mode === 'simulation' && submitted"
              class="border border-warning/40 rounded-lg p-4"
            >
              <p class="text-xs text-muted mb-2">
                {{ t(uncertain ? 'cfSubmittedUnknown' : 'cfSubmitted') }}
              </p>
              <p class="whitespace-pre-wrap break-words text-sm">{{ submitted }}</p>
            </div>
            <p
              v-if="mode === 'simulation' && operation === 'sending'"
              role="status"
              class="text-sm text-muted"
            >
              {{ t('thinking') }}
            </p>
          </div>
        </div>
        <div v-if="!following" class="shrink-0 flex justify-center border-t border-default py-2">
          <UButton size="sm" variant="ghost" @click="follow">{{ t('cfFollow') }}</UButton>
        </div>
        <form
          v-if="mode === 'simulation'"
          class="shrink-0 bg-default border-t border-default p-4 sm:px-6"
          @submit.prevent="send"
        >
          <div class="max-w-4xl mx-auto">
            <UTextarea
              v-model="draft"
              class="w-full"
              :rows="2"
              :maxlength="12000"
              :disabled="busy || uncertain || !session"
              :aria-label="t('chatPlaceholder')"
              :placeholder="t('chatPlaceholder')"
              @keydown.ctrl.enter.prevent="send"
            />
            <div class="flex justify-between items-center gap-3 mt-2">
              <span class="text-xs text-muted">{{ t('uxSendShortcut') }}</span
              ><UButton
                type="submit"
                :loading="operation === 'sending'"
                :disabled="busy || uncertain || !session || !draft.trim()"
                >{{ t('send') }}</UButton
              >
            </div>
          </div>
        </form>
        <div
          v-if="mode === 'real'"
          class="shrink-0 border-t border-default px-6 py-5 text-sm text-muted flex items-center justify-center gap-2"
        >
          <UIcon name="i-lucide-lock-keyhole" class="size-4" />{{ t('cwReadOnlyComposer') }}
        </div>
      </section>
    </div>
    <ChatReplyTrace
      ref="traceModal"
      :active-scene-id="mode === 'real' ? sceneId : ''"
      @open-waterfall="(tid, sid) => waterfallDrawer?.inspectTurn(tid, sid)"
    />
    <TurnInspectorDrawer ref="waterfallDrawer" />
    <ChatMemberDrawer
      v-model:open="identityOpen"
      :scene-id="mode === 'real' ? sceneId : ''"
      :mode="mode"
      :sender-id="identityMessage?.senderId ?? ''"
      :display-name="identityMessage ? senderName(identityMessage) : ''"
      :avatar-url="identityMessage?.senderAvatarUrl"
      :platform-id="identityMessage?.senderPlatformId"
    />
    <UModal
      :open="resetOpen"
      :dismissible="!resetBlocked"
      :title="t('cfNewSession')"
      :description="t('cfResetHelp')"
      @update:open="
        (value) => {
          if (!resetBlocked) resetOpen = value
        }
      "
      ><template #body
        ><UAlert v-if="simulationError" color="error" :title="simulationError" /></template
      ><template #footer
        ><div class="flex justify-end gap-2 w-full">
          <UButton
            color="neutral"
            variant="outline"
            :disabled="resetBlocked"
            @click="resetOpen = false"
            >{{ t('cancel') }}</UButton
          ><UButton :loading="resetBlocked" :disabled="resetBlocked || !resetOpen" @click="reset">{{
            t('cfNewSession')
          }}</UButton>
        </div></template
      ></UModal
    >
    <UModal
      :open="discardOpen"
      :title="t('cfLeaveTitle')"
      :description="t('cfLeaveHelp')"
      @update:open="
        (value) => {
          if (!value) settleLeave(false)
        }
      "
      ><template #footer
        ><div class="flex justify-end gap-2 w-full">
          <UButton color="neutral" variant="outline" @click="settleLeave(false)">{{
            t('cancel')
          }}</UButton
          ><UButton color="warning" @click="settleLeave(true)">{{ t('cfLeave') }}</UButton>
        </div></template
      ></UModal
    >
  </div>
</template>

<style scoped>
.conversation-row {
  display: flex;
  width: 100%;
  align-items: center;
  gap: var(--he-space-lg);
  padding: var(--he-space-md);
  text-align: left;
  border-radius: calc(var(--ui-radius) * 2);
  font-size: 14px;
  cursor: pointer;
  transition: background-color 200ms;
}
.conversation-row:hover {
  background: var(--ui-bg-elevated);
}
.conversation-row:focus-visible {
  outline: 2px solid var(--ui-primary);
  outline-offset: -2px;
}
.conversation-selected,
.conversation-selected:hover {
  background: color-mix(in srgb, var(--ui-primary) 10%, var(--ui-bg));
}
.simulation-avatar {
  display: flex;
  align-items: center;
  justify-content: center;
  flex: 0 0 auto;
  width: 38px;
  height: 38px;
  color: var(--ui-primary);
  background: color-mix(in srgb, var(--ui-primary) 13%, var(--ui-bg));
  border-radius: calc(var(--ui-radius) * 2);
}
.unread-badge {
  background: var(--ui-primary);
  color: var(--ui-text-inverted);
  border-radius: 999px;
  min-width: 18px;
  padding: 1px 5px;
  font-size: 10px;
  text-align: center;
}
.message-bubble {
  overflow-wrap: anywhere;
}
</style>
