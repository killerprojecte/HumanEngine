<script setup lang="ts">
import type { components } from '~/types/api'

type SocialState = components['schemas']['SocialSceneState']
type Memory = components['schemas']['Memory']

const props = defineProps<{
  open: boolean
  sceneId: string
  mode: 'simulation' | 'real'
  senderId: string
  displayName: string
  avatarUrl?: string
  platformId?: string
}>()

const emit = defineEmits<{
  'update:open': [value: boolean]
}>()

const { t } = useI18n()
const { client } = useApi()

const loading = ref(false)
const socialBond = ref<SocialState['people'][number]>()
const memberLoops = ref<SocialState['openLoops']>([])
const memberMemories = ref<Memory[]>([])
let controller: AbortController | undefined

const isRealMember = computed(
  () =>
    props.mode === 'real' &&
    Boolean(props.sceneId) &&
    Boolean(props.senderId) &&
    props.senderId !== 'bot' &&
    props.senderId !== 'simulation-user',
)

async function loadProfile() {
  controller?.abort()
  socialBond.value = undefined
  memberLoops.value = []
  memberMemories.value = []
  if (!props.open || !isRealMember.value) return
  const req = new AbortController()
  controller = req
  loading.value = true
  try {
    const [socialRes, memRes] = await Promise.all([
      client
        .GET('/api/social-state', {
          params: { query: { sceneId: props.sceneId } },
          signal: req.signal,
        })
        .catch(() => undefined),
      client
        .GET('/api/memories/page', {
          params: {
            query: {
              page: 1,
              limit: 6,
              scene: `scene:${props.sceneId}`,
              person: props.senderId,
              kind: 'all',
              status: 'active',
              q: '',
            },
          },
          signal: req.signal,
        })
        .catch(() => undefined),
    ])
    if (req.signal.aborted) return
    if (socialRes?.data) {
      socialBond.value = socialRes.data.people.find((p) => p.personId === props.senderId)
      memberLoops.value = socialRes.data.openLoops.filter((l) => l.speakerId === props.senderId)
    }
    if (memRes?.data) {
      memberMemories.value = memRes.data.items
    }
  } finally {
    if (!req.signal.aborted) loading.value = false
  }
}

watch(
  () => [props.open, props.sceneId, props.senderId] as const,
  () => {
    void loadProfile()
  },
)

onBeforeUnmount(() => controller?.abort())
</script>

<template>
  <UModal
    :open="open"
    :title="displayName || t('cwUnknownMember')"
    :description="t('cwIdentityHelp')"
    :ui="{
      content: 'max-w-lg max-h-[calc(100dvh-3rem)]',
      body: 'p-4 sm:p-5 overflow-y-auto',
    }"
    @update:open="emit('update:open', $event)"
  >
    <template #body>
      <div class="space-y-5 text-sm">
        <div class="flex items-center gap-3.5">
          <ChatAvatar :name="displayName" :identity="senderId" :src="avatarUrl" />
          <div class="min-w-0 flex-1">
            <p class="font-semibold text-base truncate">{{ displayName }}</p>
            <p v-if="platformId" class="text-xs text-muted break-all">
              {{ t('cwPlatformAccount') }}: {{ platformId }}
            </p>
          </div>
          <NuxtLink
            v-if="isRealMember"
            :to="`/memories?sceneId=${encodeURIComponent(sceneId)}&personId=${encodeURIComponent(senderId)}`"
            class="text-xs text-primary hover:underline shrink-0 inline-flex items-center gap-1"
            @click="emit('update:open', false)"
          >
            {{ t('cmViewAllMemories') }}
            <UIcon name="i-lucide-arrow-up-right" class="size-3.5" />
          </NuxtLink>
        </div>

        <template v-if="isRealMember">
          <div v-if="loading" class="space-y-2">
            <USkeleton class="h-20 w-full" />
            <USkeleton class="h-24 w-full" />
          </div>
          <template v-else>
            <!-- Interpersonal Bond Card -->
            <section class="rounded-lg border border-default bg-muted/30 p-3.5 space-y-3">
              <div class="flex items-center justify-between">
                <h3 class="text-xs font-semibold uppercase tracking-wide text-muted">
                  {{ t('ssPeopleTitle') }}
                </h3>
                <UBadge v-if="socialBond" size="sm" color="primary" variant="subtle">
                  {{ t(`ssTone_${socialBond.recentTone}`) }}
                </UBadge>
              </div>
              <div v-if="socialBond" class="grid grid-cols-3 gap-3 text-xs">
                <div>
                  <span class="text-muted block">{{ t('ssFamiliarity') }}</span>
                  <span class="font-semibold text-sm tabular-nums"
                    >{{ socialBond.familiarity.toFixed(1) }} / 100</span
                  >
                </div>
                <div>
                  <span class="text-muted block">{{ t('ssWarmth') }}</span>
                  <span class="font-semibold text-sm tabular-nums">{{
                    socialBond.warmth >= 0
                      ? `+${socialBond.warmth.toFixed(1)}`
                      : socialBond.warmth.toFixed(1)
                  }}</span>
                </div>
                <div>
                  <span class="text-muted block">{{ t('ssInteractions') }}</span>
                  <span class="font-semibold text-sm tabular-nums">{{
                    socialBond.interactionCount
                  }}</span>
                </div>
              </div>
              <p v-else class="text-xs text-muted">{{ t('ssPeopleEmpty') }}</p>
            </section>

            <!-- Unresolved Open Loops -->
            <section v-if="memberLoops.length" class="space-y-2">
              <h3 class="text-xs font-semibold uppercase tracking-wide text-muted">
                {{ t('ssLoopsTitle') }} ({{ memberLoops.length }})
              </h3>
              <ul class="space-y-1.5 text-xs">
                <li
                  v-for="loop in memberLoops"
                  :key="loop.id"
                  class="rounded-md border border-default px-3 py-2 break-words"
                >
                  {{ loop.summary }}
                </li>
              </ul>
            </section>

            <!-- Learned Member Memories -->
            <section class="space-y-2">
              <h3 class="text-xs font-semibold uppercase tracking-wide text-muted">
                {{ t('cmLearnedMemories') }} ({{ memberMemories.length }})
              </h3>
              <ul v-if="memberMemories.length" class="divide-y divide-default rounded-lg border border-default">
                <li
                  v-for="mem in memberMemories"
                  :key="mem.id"
                  class="px-3 py-2.5 text-xs space-y-1"
                >
                  <div class="flex items-center gap-2">
                    <UBadge size="sm" color="neutral" variant="subtle">{{
                      t(`memoryKind_${mem.kind}`)
                    }}</UBadge>
                    <span class="text-muted tabular-nums"
                      >{{ Math.round(mem.confidence * 100) }}%</span
                    >
                  </div>
                  <p class="leading-5 break-words text-default">{{ mem.content }}</p>
                </li>
              </ul>
              <p v-else class="text-xs text-muted">{{ t('cmNoMemberMemories') }}</p>
            </section>
          </template>
        </template>

        <details class="border-t border-default pt-3 text-xs">
          <summary class="cursor-pointer text-muted">{{ t('cwInternalIdentity') }}</summary>
          <dl class="space-y-2 mt-2">
            <div v-if="platformId">
              <dt class="text-muted">{{ t('cwPlatformAccount') }}</dt>
              <dd class="mt-0.5 break-all">{{ platformId }}</dd>
            </div>
            <div>
              <dt class="text-muted">{{ t('cwInternalIdentity') }}</dt>
              <dd class="font-mono mt-0.5 break-all">{{ senderId }}</dd>
            </div>
          </dl>
        </details>
      </div>
    </template>
  </UModal>
</template>
