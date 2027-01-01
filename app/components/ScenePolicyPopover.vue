<script setup lang="ts">
import type { components } from '~/types/api'

type Scene = components['schemas']['Scene']
type SwitchField =
  | 'participationEnabled'
  | 'learningEnabled'
  | 'proactiveEnabled'
  | 'memoryReadEnabled'
  | 'personalizationEnabled'

const props = defineProps<{
  scene: Scene
}>()

const emit = defineEmits<{
  updated: [scene: Scene]
}>()

const { t } = useI18n()
const { client } = useApi()
const saving = ref(false)
const saveError = ref('')

async function toggleField(field: SwitchField, enabled: boolean) {
  if (saving.value) return
  if (field === 'proactiveEnabled' && props.scene.kind !== 'group') return
  saving.value = true
  saveError.value = ''
  try {
    const snap = await client.GET('/api/scenes')
    const latest = snap.data?.find((s) => s.id === props.scene.id)
    if (!latest) throw new Error(t('scSceneUnavailable'))
    const next = { ...latest, [field]: enabled }
    const res = await client.PUT('/api/scenes/{id}', {
      params: { path: { id: props.scene.id } },
      body: next,
    })
    if (!res.data) throw new Error(res.error?.error ?? t('networkError'))
    emit('updated', res.data)
  } catch (err) {
    saveError.value = err instanceof Error ? err.message : t('networkError')
  } finally {
    saving.value = false
  }
}
</script>

<template>
  <UPopover>
    <UButton
      color="neutral"
      variant="ghost"
      size="sm"
      icon="i-lucide-sliders-horizontal"
      :aria-label="t('spPolicyTitle')"
    >
      <span class="hidden sm:inline">{{ t('spPolicyButton') }}</span>
    </UButton>
    <template #content>
      <div class="w-72 p-4 space-y-3 text-xs">
        <div class="flex items-center justify-between border-b border-default pb-2">
          <span class="font-semibold text-sm text-default">{{ t('spPolicyTitle') }}</span>
          <div class="flex items-center gap-2">
            <NuxtLink
              :to="`/memories?sceneId=${encodeURIComponent(scene.id)}`"
              class="text-primary hover:underline"
              >{{ t('memories') }}</NuxtLink
            >
            <NuxtLink
              :to="`/logs?sceneId=${encodeURIComponent(scene.id)}`"
              class="text-primary hover:underline"
              >{{ t('logs') }}</NuxtLink
            >
          </div>
        </div>
        <div class="space-y-2.5">
          <USwitch
            :model-value="scene.participationEnabled"
            :disabled="saving"
            :label="t('scReplies')"
            @update:model-value="(v) => toggleField('participationEnabled', v)"
          />
          <USwitch
            :model-value="scene.learningEnabled"
            :disabled="saving"
            :label="t('scLearning')"
            @update:model-value="(v) => toggleField('learningEnabled', v)"
          />
          <USwitch
            v-if="scene.kind === 'group'"
            :model-value="scene.proactiveEnabled"
            :disabled="saving || !scene.participationEnabled"
            :label="t('scProactive')"
            @update:model-value="(v) => toggleField('proactiveEnabled', v)"
          />
          <USwitch
            :model-value="scene.memoryReadEnabled !== false"
            :disabled="saving"
            :label="t('scMemoryRead')"
            @update:model-value="(v) => toggleField('memoryReadEnabled', v)"
          />
          <USwitch
            :model-value="scene.personalizationEnabled !== false"
            :disabled="saving"
            :label="t('scPersonalization')"
            @update:model-value="(v) => toggleField('personalizationEnabled', v)"
          />
        </div>
        <p v-if="saveError" class="text-error">{{ saveError }}</p>
      </div>
    </template>
  </UPopover>
</template>
