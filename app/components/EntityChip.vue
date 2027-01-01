<script setup lang="ts">
import { shortEntityId } from '~/composables/useEntityResolver'

const props = defineProps<{
  kind: 'scene' | 'person' | 'turn' | 'message' | 'batch'
  id: string
  sceneId?: string
  to?: string
  clickable?: boolean
}>()

const emit = defineEmits<{
  select: [id: string]
}>()

const { t } = useI18n()
const { sceneLabel, personLabel, messageSummary } = useEntityResolver()

const iconName = computed(() => {
  switch (props.kind) {
    case 'scene':
      return 'i-lucide-messages-square'
    case 'person':
      return 'i-lucide-user-round'
    case 'turn':
      return 'i-lucide-git-branch'
    case 'message':
      return 'i-lucide-message-square-quote'
    case 'batch':
      return 'i-lucide-layers'
  }
})

const displayLabel = computed(() => {
  if (!props.id) return ''
  if (props.kind === 'scene') return sceneLabel(props.id)
  if (props.kind === 'person') return personLabel(props.sceneId, props.id, t('cfBot'))
  if (props.kind === 'message') {
    const m = messageSummary(props.sceneId, props.id)
    if (m?.senderDisplayName) return `${m.senderDisplayName} · #${shortEntityId(props.id, 6, 4)}`
    return `#${shortEntityId(props.id, 6, 4)}`
  }
  return shortEntityId(props.id, 8, 4)
})

const statusTone = computed(() => {
  if (props.kind === 'message') {
    const m = messageSummary(props.sceneId, props.id)
    if (m?.status === 'recalled') return 'text-warning border-warning/40 bg-warning/10'
  }
  return 'text-default border-default bg-elevated/70 hover:bg-elevated'
})
</script>

<template>
  <NuxtLink
    v-if="to"
    :to="to"
    :title="id"
    class="inline-flex max-w-full items-center gap-1.5 rounded-md border px-2 py-0.5 text-xs font-medium transition-colors focus-visible:outline-2 focus-visible:outline-primary"
    :class="statusTone"
  >
    <UIcon :name="iconName" class="size-3.5 shrink-0 opacity-75" />
    <span class="truncate">{{ displayLabel }}</span>
  </NuxtLink>
  <button
    v-else-if="clickable"
    type="button"
    :title="id"
    class="inline-flex max-w-full cursor-pointer items-center gap-1.5 rounded-md border px-2 py-0.5 text-xs font-medium transition-colors focus-visible:outline-2 focus-visible:outline-primary"
    :class="statusTone"
    @click="emit('select', id)"
  >
    <UIcon :name="iconName" class="size-3.5 shrink-0 opacity-75" />
    <span class="truncate">{{ displayLabel }}</span>
  </button>
  <span
    v-else
    :title="id"
    class="inline-flex max-w-full items-center gap-1.5 rounded-md border px-2 py-0.5 text-xs font-medium"
    :class="statusTone"
  >
    <UIcon :name="iconName" class="size-3.5 shrink-0 opacity-75" />
    <span class="truncate">{{ displayLabel }}</span>
  </span>
</template>
