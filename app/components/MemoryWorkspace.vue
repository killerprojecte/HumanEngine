<script setup lang="ts">
import type { components } from '~/types/api'
import { memoryViewRequest } from '~/utils/memoryViewRequest'
type RecordView = {
  content: string
  kind: string
  epistemicKind?: string
  status: string
  learnedAt: string
  occurredAt?: string
  validFrom?: string
  validUntil?: string
  sources: Array<{ sceneId: string; messageId: string; senderId: string }>
}
type PlanView = {
  sourceMessageIds: string[]
  terms?: {
    title: string
    conditions: string[]
    polarity: string
    modality: string
    temporalScope: string
    timeQualification?: string
    occurredAt?: string
    validFrom?: string
    validUntil?: string
    participantIds: string[]
  }
  confirmation: string
  lifecycle: string
  recordedAt?: string
  confirmedParticipantIds: string[]
  missingParticipantIds: string[]
  completedParticipantIds: string[]
  cancelledParticipantIds: string[]
}
type Selection = {
  ref: {
    kind: 'assertion' | 'commitment'
    id: string
    version: number
    deletionEpoch: number
    mutationVersion?: number
  }
  dependencyKey: string
}
type Access = Selection & {
  state: string
  reviewDue: boolean
  pinned: boolean
  pinIntent: boolean
  pinRevision: number
  pinStatus: string
  policyCoverage: string
  contextSelectedCount: number
  lastSelectedAt: number | null
  protection: string | null
}
type Entry = {
  kind: 'assertion' | 'commitment' | 'reported_experience' | 'shared_plan_declaration'
  record?: RecordView
  view?: PlanView
  accessibility?: Access
}
type PinPolicy = {
  selection: Selection
  policyRevision: number
  pinned: boolean
  terminal: boolean
}
const props = defineProps<{
  scenes: components['schemas']['Scene'][]
  sceneId?: string
  personId?: string
}>()
const { t, locale } = useI18n(),
  { authenticated, authenticatedFetch } = useApi()
const selectedScene = ref(''),
  includeCold = ref(false),
  view = ref<'episodes' | 'working'>('episodes'),
  working = ref<Entry[]>([]),
  episodes = ref<Entry[]>([]),
  policies = ref<PinPolicy[]>([]),
  loadingView = ref<'episodes' | 'working'>(),
  mutationBusy = ref(false),
  error = ref(''),
  workingState = ref<'disabled' | 'ready' | 'unavailable'>(),
  episodesState = ref<'disabled' | 'ready' | 'unavailable'>(),
  workingLimited = ref(false),
  episodesLimited = ref(false),
  omittedCold = ref(0)
const scene = computed(() => props.sceneId ?? selectedScene.value),
  scenes = computed(() => props.scenes.filter((s) => ['group', 'private'].includes(s.kind)))
const isWorking = computed(() => view.value === 'working')
const busy = computed(
  () => loadingView.value === view.value || (isWorking.value && mutationBusy.value),
)
const cards = computed(() => (isWorking.value ? working.value : episodes.value))
const state = computed(() => (isWorking.value ? workingState.value : episodesState.value))
const views = computed(() => [
  { label: t('mxEpisodesView'), value: 'episodes', icon: 'i-lucide-messages-square' },
  { label: t('mxWorkingView'), value: 'working', icon: 'i-lucide-book-open-check' },
])
const sceneOptions = computed(() =>
  scenes.value.map((item) => ({
    label: item.name || t('mpUnnamedScene'),
    value: item.id,
  })),
)
let reading: AbortController | undefined
let mutating: AbortController | undefined
const date = (value?: string | number | null) =>
  value !== undefined && value !== null && Number.isFinite(new Date(value).getTime())
    ? new Date(value).toLocaleString(locale.value)
    : t('mpUnknownTime')
function cancelRead() {
  reading?.abort()
  reading = undefined
  loadingView.value = undefined
}
function clearWorking() {
  working.value = []
  policies.value = []
  workingState.value = undefined
  workingLimited.value = false
  omittedCold.value = 0
  error.value = ''
}
function clear() {
  cancelRead()
  mutating?.abort()
  mutating = undefined
  mutationBusy.value = false
  clearWorking()
  episodes.value = []
  episodesState.value = undefined
  episodesLimited.value = false
}
type EpisodesResult = {
  enabled: boolean
  items: Entry[]
  coverage: { status: string }
}
type WorkingResult = {
  enabled: boolean
  items: Entry[]
  policies?: { items: PinPolicy[]; coverage: string }
  omittedCold: number
  coverage: string
}
async function load() {
  cancelRead()
  if (!authenticated.value || !scene.value) return
  const target = view.value
  if (target === 'working') {
    clearWorking()
  } else {
    episodes.value = []
    episodesState.value = undefined
    episodesLimited.value = false
  }
  const controller = new AbortController()
  reading = controller
  loadingView.value = target
  const base = new URLSearchParams({
    sceneId: scene.value,
    ...(props.personId ? { personId: props.personId } : {}),
  })
  try {
    if (target === 'working') {
      const ws = await memoryViewRequest<WorkingResult>(
        authenticatedFetch,
        `/api/memory-working-set?${base}&includeCold=${includeCold.value}`,
        controller,
      )
      if (reading !== controller || !authenticated.value) return
      working.value = ws.items
      policies.value = ws.policies?.items ?? []
      workingState.value = ws.enabled ? 'ready' : 'disabled'
      omittedCold.value = ws.omittedCold
      workingLimited.value = ws.coverage === 'limited' || ws.policies?.coverage === 'limited'
    } else {
      const ep = await memoryViewRequest<EpisodesResult>(
        authenticatedFetch,
        `/api/memory-episodes?${base}`,
        controller,
      )
      if (reading !== controller || !authenticated.value) return
      episodesLimited.value = ep.coverage.status === 'limited'
      episodes.value = ep.items
      episodesState.value = ep.enabled ? 'ready' : 'disabled'
    }
  } catch {
    if (reading !== controller || !authenticated.value) return
    if (target === 'working') workingState.value = 'unavailable'
    else episodesState.value = 'unavailable'
  } finally {
    if (reading === controller) {
      reading = undefined
      loadingView.value = undefined
    }
  }
}
async function mutateWorking(url: string, payload: object) {
  const controller = new AbortController()
  mutating = controller
  mutationBusy.value = true
  error.value = ''
  try {
    const response = await authenticatedFetch(url, {
      method: 'POST',
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload),
      signal: controller.signal,
    })
    if (!response.ok) throw Error('request')
    if (mutating !== controller || !authenticated.value) return
    clearWorking()
    if (isWorking.value) await load()
  } catch {
    if (mutating === controller && authenticated.value) error.value = t('wwMutationError')
  } finally {
    if (mutating === controller) {
      mutating = undefined
      mutationBusy.value = false
    }
  }
}
async function pin(selection: Selection, expectedRevision: number, pinned: boolean) {
  if (
    busy.value ||
    !authenticated.value ||
    !window.confirm(t(pinned ? 'wwPinConfirm' : 'wwUnpinConfirm'))
  )
    return
  await mutateWorking('/api/memory-working-set/pin', {
    sceneId: scene.value,
    selection,
    expectedRevision,
    pinned,
  })
}
async function rebuild() {
  if (busy.value || !authenticated.value) return
  await mutateWorking('/api/memory-working-set/rebuild', {
    sceneId: scene.value,
    ...(props.personId ? { personId: props.personId } : {}),
  })
}
watch(
  [scene, () => props.personId, authenticated],
  () => {
    clear()
    void load()
  },
  { immediate: true },
)
watch(view, () => {
  cancelRead()
  if (!state.value) void load()
})
watch(includeCold, () => {
  clearWorking()
  if (isWorking.value) void load()
})
watch(scenes, (rows) => {
  if (selectedScene.value && !rows.some((s) => s.id === selectedScene.value))
    selectedScene.value = ''
})
onBeforeUnmount(clear)
</script>
<template>
  <section class="surface min-w-0 space-y-4 p-4" aria-labelledby="memory-evidence-title">
    <header class="space-y-1">
      <h2 id="memory-evidence-title" class="text-sm font-semibold text-highlighted">
        {{ t('mxEvidence') }}
      </h2>
      <p class="text-sm text-muted">{{ t('mxEvidenceHelp') }}</p>
    </header>
    <div class="flex flex-wrap items-end gap-2.5">
      <UFormField v-if="!props.sceneId" :label="t('mpScene')" class="w-full sm:w-auto">
        <USelect
          v-model="selectedScene"
          :items="sceneOptions"
          :placeholder="t('mpChooseScene')"
          :disabled="!authenticated"
          class="w-full min-h-11 sm:min-h-0 sm:min-w-52"
        />
      </UFormField>
      <UButton
        variant="outline"
        color="neutral"
        icon="i-lucide-refresh-cw"
        :disabled="busy || !scene || !authenticated"
        class="min-h-11 sm:min-h-0"
        @click="load"
        >{{ t('refresh') }}</UButton
      >
    </div>
    <p v-if="!authenticated" class="text-sm text-muted">{{ t('mpSignIn') }}</p>
    <p v-else-if="!scene" class="text-sm text-muted">{{ t('mxEvidenceChoose') }}</p>
    <template v-else>
      <UTabs
        v-model="view"
        :items="views"
        :content="false"
        variant="link"
        :ui="{ list: 'flex-wrap', trigger: 'min-h-10 sm:min-h-0' }"
        :aria-label="t('mxEvidence')"
      />
      <p class="text-xs leading-5 text-muted">
        {{ t(isWorking ? 'wwHelp' : 'mxEpisodesHelp') }}
      </p>
      <div v-if="isWorking" class="flex flex-wrap items-center gap-2.5">
        <UCheckbox v-model="includeCold" :disabled="!authenticated" :label="t('wwIncludeCold')" />
        <UDropdownMenu
          :items="[
            {
              label: t('wwRefreshCandidates'),
              icon: 'i-lucide-list-restart',
              disabled: busy || !scene || !authenticated,
              onSelect: rebuild,
            },
          ]"
        >
          <UButton
            variant="ghost"
            color="neutral"
            icon="i-lucide-ellipsis"
            :aria-label="t('mcActions')"
            :disabled="busy || !scene || !authenticated"
          />
        </UDropdownMenu>
      </div>
      <div v-if="busy" role="status" class="space-y-2">
        <span class="sr-only">{{ t('uxLoading') }}</span>
        <USkeleton aria-hidden="true" class="h-16 w-full" />
      </div>
      <UAlert
        v-if="isWorking && error"
        role="alert"
        color="error"
        variant="subtle"
        :ui="{ title: 'text-highlighted' }"
        :title="error"
      />
      <UAlert
        v-if="!busy && state === 'unavailable'"
        role="alert"
        color="error"
        variant="subtle"
        :ui="{ title: 'text-highlighted' }"
        :title="t(isWorking ? 'mxWorkingUnavailable' : 'mxEpisodesUnavailable')"
      />
      <p v-else-if="!busy && state === 'disabled'" class="text-sm text-muted">
        {{ t(isWorking ? 'wwWorkingDisabled' : 'wwEpisodesDisabled') }}
      </p>
      <p v-else-if="!busy && state === 'ready' && !cards.length" class="text-sm text-muted">
        {{ t('wwEmpty') }}
      </p>
      <p v-if="isWorking && (workingLimited || omittedCold)" class="text-sm text-muted">
        {{ t('wwLimited', { count: omittedCold }) }}
      </p>
      <p v-else-if="!isWorking && episodesLimited" class="text-sm text-muted">
        {{ t('mxEpisodesLimited') }}
      </p>
      <article
        v-for="(entry, index) in cards"
        :key="index"
        class="min-w-0 rounded border border-default p-3 space-y-2"
      >
        <p class="font-medium">{{ t('wwKind_' + entry.kind) }}</p>
        <template v-if="entry.accessibility"
          ><div class="flex flex-wrap gap-2 text-xs">
            <span>{{ t('wwState_' + entry.accessibility.state) }}</span
            ><span v-if="entry.accessibility.reviewDue">{{ t('wwReviewDue') }}</span
            ><span>{{ t('wwPin_' + entry.accessibility.pinStatus) }}</span
            ><span v-if="entry.accessibility.policyCoverage === 'unknown'">{{
              t('wwPolicyUnknown')
            }}</span>
          </div>
          <p class="text-xs text-muted">
            {{ t('wwSelected', { count: entry.accessibility.contextSelectedCount }) }} ·
            {{ date(entry.accessibility.lastSelectedAt) }}
          </p>
          <p v-if="entry.accessibility.protection" class="text-xs text-muted">
            {{ t('wwProtected') }}
          </p>
          <UButton
            variant="outline"
            :disabled="busy || !authenticated || entry.accessibility.pinStatus === 'terminal'"
            @click="
              pin(
                { ref: entry.accessibility.ref, dependencyKey: entry.accessibility.dependencyKey },
                entry.accessibility.pinRevision,
                !entry.accessibility.pinIntent,
              )
            "
            >{{ t(entry.accessibility.pinIntent ? 'wwUnpin' : 'wwPin') }}</UButton
          ></template
        >
        <template v-if="entry.record"
          ><p class="whitespace-pre-wrap break-words">{{ entry.record.content }}</p>
          <p class="text-xs">
            {{ t('mpEpistemic_' + (entry.record.epistemicKind || 'unknown')) }} ·
            {{ t('memoryStatus_' + entry.record.status) }}
          </p>
          <dl class="grid sm:grid-cols-2 gap-2 text-xs">
            <div>
              <dt>{{ t('mpOccurred') }}</dt>
              <dd>{{ date(entry.record.occurredAt) }}</dd>
            </div>
            <div>
              <dt>{{ t('mpLearnedTime') }}</dt>
              <dd>{{ date(entry.record.learnedAt) }}</dd>
            </div>
            <div>
              <dt>{{ t('mpValidFrom') }}</dt>
              <dd>{{ date(entry.record.validFrom) }}</dd>
            </div>
            <div>
              <dt>{{ t('mpValidUntil') }}</dt>
              <dd>{{ date(entry.record.validUntil) }}</dd>
            </div>
          </dl>
          <details class="text-xs">
            <summary
              class="w-fit cursor-pointer rounded py-2 focus-visible:outline-2 focus-visible:outline-primary"
            >
              {{ t('mpSourceDetails') }} · {{ entry.record.sources.length }}
            </summary>
            <p>{{ t('cmSourceUnavailable') }}</p>
            <p v-for="source in entry.record.sources" :key="source.messageId" class="break-all">
              {{ source.messageId }}
            </p>
          </details></template
        >
        <template v-if="entry.view"
          ><p class="font-medium">{{ entry.view.terms?.title || t('cmTermsUnavailable') }}</p>
          <p class="text-xs">
            {{ t('cmConfirmation_' + entry.view.confirmation) }} ·
            {{ t('cmLifecycle_' + entry.view.lifecycle) }}
          </p>
          <template v-if="entry.view.terms"
            ><p>
              {{ t('cmPolarity_' + entry.view.terms.polarity) }} ·
              {{ t('mrModality_' + entry.view.terms.modality) }} ·
              {{ t('mrTemporal_' + entry.view.terms.temporalScope) }}
            </p>
            <ul class="list-disc pl-5">
              <li
                v-for="(condition, n) in entry.view.terms.conditions"
                :key="n"
                class="whitespace-pre-wrap"
              >
                {{ condition }}
              </li>
            </ul>
            <p v-if="!entry.view.terms.conditions.length">{{ t('cmNoConditions') }}</p>
            <p>
              {{ t('cmTimeQualification') }}:
              {{ entry.view.terms.timeQualification || t('mpUnknownTime') }}
            </p>
            <p class="text-xs">
              {{ t('mpOccurred') }}: {{ date(entry.view.terms.occurredAt) }} ·
              {{ t('mpValidFrom') }}: {{ date(entry.view.terms.validFrom) }} ·
              {{ t('mpValidUntil') }}:
              {{ date(entry.view.terms.validUntil) }}
            </p>
            <details class="text-xs">
              <summary>{{ t('wwParticipantDeclarations') }}</summary>
              <p>{{ t('cmSourceUnavailable') }}</p>
              <p v-for="sourceId in entry.view.sourceMessageIds" :key="sourceId" class="break-all">
                {{ sourceId }}
              </p>
              <p v-for="(person, n) in entry.view.terms.participantIds" :key="person">
                {{ t('mpUnnamed', { number: n + 1 }) }} ·
                {{
                  t(
                    entry.view.confirmedParticipantIds.includes(person)
                      ? 'cmPersonConfirmed'
                      : 'cmPersonMissing',
                  )
                }}<span v-if="entry.view.completedParticipantIds.includes(person)">
                  · {{ t('cmPersonCompleted') }}</span
                ><span v-if="entry.view.cancelledParticipantIds.includes(person)">
                  · {{ t('cmPersonCancelled') }}</span
                >
              </p>
            </details></template
          >
          <p class="text-xs">{{ t('cmRecorded') }}: {{ date(entry.view.recordedAt) }}</p>
          <p class="text-xs text-muted">{{ t('wwPlanDeclaration') }}</p></template
        >
      </article>
      <section v-if="isWorking && policies.length" class="border-t border-default pt-3 space-y-2">
        <h3>{{ t('wwStoredPins') }}</h3>
        <p class="text-xs text-muted">{{ t('wwStoredPinsHelp') }}</p>
        <div
          v-for="policy in policies"
          :key="policy.selection.ref.kind + policy.selection.ref.id"
          class="text-sm"
        >
          <span>{{
            t(
              policy.terminal
                ? 'wwPinTerminal'
                : policy.pinned
                  ? 'wwPinIntentUnchecked'
                  : 'wwPinReleased',
            )
          }}</span>
          <details class="text-xs">
            <summary>{{ t('wwEntityReference') }}</summary>
            <p class="break-all">{{ policy.selection.ref.id }}</p>
          </details>
          <UButton
            v-if="policy.pinned && !policy.terminal"
            variant="outline"
            :disabled="busy || !authenticated"
            @click="pin(policy.selection, policy.policyRevision, false)"
            >{{ t('wwUnpin') }}</UButton
          >
        </div>
      </section>
    </template>
  </section>
</template>
