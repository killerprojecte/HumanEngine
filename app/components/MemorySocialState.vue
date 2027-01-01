<script setup lang="ts">
import type { components } from '~/types/api'

const props = defineProps<{ scenes: components['schemas']['Scene'][] }>()
const { authenticated, client } = useApi()
const { t, locale } = useI18n()

type SocialState = components['schemas']['SocialSceneState']
type PersonBond = SocialState['people'][number]

const sceneId = ref(''),
  state = ref<SocialState>(),
  loading = ref(false),
  mutating = ref(false),
  loadError = ref(''),
  actionError = ref(''),
  savedPersonId = ref(''),
  editingPerson = ref<PersonBond>(),
  editFamiliarity = ref(0),
  editWarmth = ref(0),
  editTone = ref('neutral')

const eligibleScenes = computed(() =>
  props.scenes.filter((scene) => ['group', 'private'].includes(scene.kind)),
)
const sceneOptions = computed(() =>
  eligibleScenes.value.map((scene) => ({
    label: scene.name || scene.platformSceneId || scene.id,
    value: scene.id,
  })),
)
const toneOptions = computed(() => [
  { label: t('ssTone_neutral'), value: 'neutral' },
  { label: t('ssTone_playful'), value: 'playful' },
  { label: t('ssTone_positive'), value: 'positive' },
  { label: t('ssTone_curious'), value: 'curious' },
  { label: t('ssTone_stressed'), value: 'stressed' },
])

let disposed = false,
  epoch = 0,
  controller: AbortController | undefined

function formatTime(value: string) {
  return Number.isFinite(Date.parse(value))
    ? new Date(value).toLocaleString(locale.value)
    : t('mpUnknownTime')
}

function toneLabel(tone: string) {
  const key = `ssTone_${tone}`
  return ['neutral', 'playful', 'positive', 'curious', 'stressed'].includes(tone) ? t(key) : tone
}

async function load() {
  const current = ++epoch
  controller?.abort()
  controller = new AbortController()
  loadError.value = ''
  actionError.value = ''
  if (disposed || !authenticated.value || !sceneId.value) {
    state.value = undefined
    loading.value = false
    return
  }
  loading.value = true
  try {
    const result = await client.GET('/api/social-state', {
      params: { query: { sceneId: sceneId.value } },
      signal: controller.signal,
    })
    if (!result.data) throw new Error(result.error?.error ?? t('networkError'))
    if (!disposed && current === epoch) state.value = result.data
  } catch (cause) {
    if (!disposed && current === epoch && !controller.signal.aborted) {
      loadError.value = cause instanceof Error ? cause.message : t('networkError')
    }
  } finally {
    if (!disposed && current === epoch) loading.value = false
  }
}

function beginEdit(person: PersonBond) {
  editingPerson.value = person
  editFamiliarity.value = Math.round(person.familiarity * 10) / 10
  editWarmth.value = Math.round(person.warmth * 10) / 10
  editTone.value = person.recentTone || 'neutral'
  actionError.value = ''
  savedPersonId.value = ''
}

async function savePerson() {
  const target = editingPerson.value
  if (!target || mutating.value || !sceneId.value) return
  if (
    !Number.isFinite(editFamiliarity.value) ||
    editFamiliarity.value < 0 ||
    editFamiliarity.value > 100 ||
    !Number.isFinite(editWarmth.value) ||
    editWarmth.value < -50 ||
    editWarmth.value > 50
  ) {
    actionError.value = t('ssInvalidBounds')
    return
  }
  mutating.value = true
  actionError.value = ''
  try {
    const result = await client.PUT('/api/social-state/person', {
      body: {
        sceneId: sceneId.value,
        personId: target.personId,
        familiarity: editFamiliarity.value,
        warmth: editWarmth.value,
        recentTone: editTone.value,
      },
    })
    if (!result.data) throw new Error(result.error?.error ?? t('networkError'))
    if (!disposed) {
      state.value = result.data
      savedPersonId.value = target.personId
      editingPerson.value = undefined
    }
  } catch (cause) {
    if (!disposed) actionError.value = cause instanceof Error ? cause.message : t('networkError')
  } finally {
    if (!disposed) mutating.value = false
  }
}

async function clearLoopOrAnchor(loopId?: string) {
  if (mutating.value || !sceneId.value) return
  mutating.value = true
  actionError.value = ''
  try {
    const result = await client.DELETE('/api/social-state/anchor', {
      params: {
        query: {
          sceneId: sceneId.value,
          ...(loopId ? { loopId } : {}),
        },
      },
    })
    if (!result.data) throw new Error(result.error?.error ?? t('networkError'))
    if (!disposed) state.value = result.data
  } catch (cause) {
    if (!disposed) actionError.value = cause instanceof Error ? cause.message : t('networkError')
  } finally {
    if (!disposed) mutating.value = false
  }
}

watch(
  eligibleScenes,
  (list) => {
    if (!list.length) {
      sceneId.value = ''
      return
    }
    if (!list.some((item) => item.id === sceneId.value)) {
      sceneId.value = list[0]!.id
    }
  },
  { immediate: true },
)

watch([sceneId, authenticated], () => void load(), { immediate: true })

onBeforeUnmount(() => {
  disposed = true
  controller?.abort()
})
</script>

<template>
  <section class="space-y-4 pt-3" aria-labelledby="social-state-heading">
    <div class="flex flex-wrap items-end justify-between gap-3">
      <div class="space-y-1 min-w-0">
        <h2 id="social-state-heading" class="text-sm font-semibold">
          {{ t('ssTitle') }}
        </h2>
        <p class="text-xs leading-5 text-muted max-w-3xl">
          {{ t('ssHelp') }}
        </p>
      </div>
      <div class="flex flex-wrap items-end gap-2">
        <UFormField v-if="sceneOptions.length" :label="t('scConversation')">
          <USelect
            v-model="sceneId"
            :items="sceneOptions"
            :aria-label="t('scConversation')"
            class="min-w-48"
          />
        </UFormField>
        <UButton
          variant="outline"
          color="neutral"
          icon="i-lucide-refresh-cw"
          class="min-h-11 sm:min-h-9 cursor-pointer"
          :loading="loading"
          :disabled="!sceneId || mutating"
          @click="load"
        >
          {{ t('refresh') }}
        </UButton>
      </div>
    </div>

    <div v-if="!eligibleScenes.length" class="rounded-xl border border-default p-6 text-center">
      <p class="text-sm text-muted">{{ t('ssNoScenes') }}</p>
    </div>

    <div v-else-if="loading && !state" class="space-y-3" role="status">
      <USkeleton class="h-24 w-full" />
      <USkeleton class="h-32 w-full" />
    </div>

    <UAlert
      v-else-if="loadError"
      color="error"
      variant="subtle"
      icon="i-lucide-circle-alert"
      :title="t('ssUnavailable')"
      :description="loadError"
    />

    <template v-else-if="state">
      <UAlert v-if="actionError" color="error" variant="subtle" :title="actionError" />

      <div class="grid grid-cols-1 lg:grid-cols-2 gap-4">
        <article class="rounded-xl border border-default bg-default p-4 space-y-3">
          <div class="flex items-start justify-between gap-2">
            <div>
              <h3 class="text-sm font-medium">{{ t('ssAnchorTitle') }}</h3>
              <p class="text-xs text-muted mt-0.5">{{ t('ssAnchorHelp') }}</p>
            </div>
            <UButton
              v-if="state.episodeAnchor || state.openLoops.length"
              variant="ghost"
              color="neutral"
              size="xs"
              icon="i-lucide-eraser"
              class="min-h-11 sm:min-h-8 cursor-pointer"
              :loading="mutating"
              :disabled="mutating"
              @click="clearLoopOrAnchor()"
            >
              {{ t('ssClearAnchor') }}
            </UButton>
          </div>
          <div v-if="state.episodeAnchor" class="space-y-2 text-sm">
            <p class="break-words leading-6">{{ state.episodeAnchor.summary }}</p>
            <div v-if="state.episodeAnchor.keyTopics.length" class="flex flex-wrap gap-1.5">
              <UBadge
                v-for="topic in state.episodeAnchor.keyTopics"
                :key="topic"
                color="neutral"
                variant="subtle"
              >
                {{ topic }}
              </UBadge>
            </div>
            <p class="text-xs text-muted tabular-nums">
              {{ formatTime(state.episodeAnchor.updatedAt) }}
            </p>
          </div>
          <p v-else class="text-xs text-muted py-2">
            {{ t('ssAnchorEmpty') }}
          </p>
        </article>

        <article class="rounded-xl border border-default bg-default p-4 space-y-3">
          <div>
            <h3 class="text-sm font-medium">{{ t('ssLoopsTitle') }}</h3>
            <p class="text-xs text-muted mt-0.5">{{ t('ssLoopsHelp') }}</p>
          </div>
          <ul v-if="state.openLoops.length" class="divide-y divide-default text-sm">
            <li
              v-for="loop in state.openLoops"
              :key="loop.id"
              class="py-2.5 first:pt-0 last:pb-0 flex items-start justify-between gap-3"
            >
              <div class="min-w-0 space-y-1">
                <p class="break-words">{{ loop.summary }}</p>
                <p class="text-xs text-muted tabular-nums">
                  <span v-if="loop.speakerId" class="font-mono break-all">{{ loop.speakerId }} · </span>
                  {{ formatTime(loop.createdAt) }}
                </p>
              </div>
              <UButton
                variant="ghost"
                color="neutral"
                size="xs"
                icon="i-lucide-x"
                class="shrink-0 min-h-11 sm:min-h-8 cursor-pointer"
                :aria-label="t('ssDismissLoop')"
                :disabled="mutating"
                @click="clearLoopOrAnchor(loop.id)"
              >
                {{ t('ssDismissLoop') }}
              </UButton>
            </li>
          </ul>
          <p v-else class="text-xs text-muted py-2">
            {{ t('ssLoopsEmpty') }}
          </p>
        </article>
      </div>

      <article class="rounded-xl border border-default bg-default overflow-hidden">
        <div class="p-4 border-b border-default">
          <h3 class="text-sm font-medium">{{ t('ssPeopleTitle') }}</h3>
          <p class="text-xs text-muted mt-0.5">{{ t('ssPeopleHelp') }}</p>
        </div>

        <p v-if="!state.people.length" class="p-6 text-center text-sm text-muted">
          {{ t('ssPeopleEmpty') }}
        </p>

        <div v-else class="overflow-x-auto" tabindex="0" :aria-label="t('ssPeopleTitle')">
          <table class="model-table w-full text-left text-sm min-w-[560px]">
            <thead>
              <tr>
                <th>{{ t('memoryPerson') }}</th>
                <th>{{ t('ssFamiliarity') }}</th>
                <th>{{ t('ssWarmth') }}</th>
                <th>{{ t('ssRecentTone') }}</th>
                <th>{{ t('ssInteractions') }}</th>
                <th class="text-right">{{ t('mcActions') }}</th>
              </tr>
            </thead>
            <tbody>
              <tr v-for="person in state.people" :key="person.personId">
                <td class="min-w-44">
                  <div class="font-medium break-words">
                    {{ person.displayName || person.personId }}
                  </div>
                  <div
                    v-if="person.displayName"
                    class="font-mono text-xs text-muted break-all mt-0.5"
                  >
                    {{ person.personId }}
                  </div>
                </td>
                <td class="tabular-nums">{{ person.familiarity.toFixed(1) }} / 100</td>
                <td class="tabular-nums">
                  {{ person.warmth > 0 ? `+${person.warmth.toFixed(1)}` : person.warmth.toFixed(1) }}
                </td>
                <td>
                  <UBadge color="neutral" variant="subtle">
                    {{ toneLabel(person.recentTone) }}
                  </UBadge>
                </td>
                <td class="tabular-nums text-xs text-muted">
                  <div>{{ person.interactionCount }}</div>
                  <div>{{ formatTime(person.lastInteractionAt) }}</div>
                </td>
                <td class="text-right">
                  <div class="inline-flex items-center gap-2 justify-end">
                    <span
                      v-if="savedPersonId === person.personId"
                      role="status"
                      class="text-xs text-muted"
                    >
                      {{ t('rrSavedStatus') }}
                    </span>
                    <UButton
                      variant="ghost"
                      color="neutral"
                      size="xs"
                      class="min-h-11 sm:min-h-8 cursor-pointer"
                      :disabled="mutating"
                      @click="beginEdit(person)"
                    >
                      {{ t('edit') }}
                    </UButton>
                  </div>
                </td>
              </tr>
            </tbody>
          </table>
        </div>
      </article>
    </template>

    <UModal
      :open="Boolean(editingPerson)"
      :title="t('ssEditPersonTitle')"
      :dismissible="!mutating"
      :close="!mutating"
      @update:open="(open: boolean) => !open && !mutating && (editingPerson = undefined)"
    >
      <template #body>
        <form v-if="editingPerson" class="space-y-4" @submit.prevent="savePerson">
          <p class="text-xs font-mono text-muted break-all">
            {{ editingPerson.displayName || editingPerson.personId }}
          </p>
          <div class="grid grid-cols-1 sm:grid-cols-2 gap-4">
            <UFormField :label="t('ssFamiliarity')" :help="t('ssFamiliarityHelp')">
              <UInput
                v-model.number="editFamiliarity"
                type="number"
                min="0"
                max="100"
                step="0.5"
                class="w-full tabular-nums"
              />
            </UFormField>
            <UFormField :label="t('ssWarmth')" :help="t('ssWarmthHelp')">
              <UInput
                v-model.number="editWarmth"
                type="number"
                min="-50"
                max="50"
                step="0.5"
                class="w-full tabular-nums"
              />
            </UFormField>
          </div>
          <UFormField :label="t('ssRecentTone')">
            <USelect v-model="editTone" :items="toneOptions" class="w-full" />
          </UFormField>
          <div class="flex justify-end gap-2 pt-2">
            <UButton
              type="button"
              variant="outline"
              color="neutral"
              class="min-h-11 sm:min-h-9 cursor-pointer"
              :disabled="mutating"
              @click="editingPerson = undefined"
            >
              {{ t('cancel') }}
            </UButton>
            <UButton
              type="submit"
              icon="i-lucide-save"
              class="min-h-11 sm:min-h-9 cursor-pointer"
              :loading="mutating"
              :disabled="mutating"
            >
              {{ t('save') }}
            </UButton>
          </div>
        </form>
      </template>
    </UModal>
  </section>
</template>
