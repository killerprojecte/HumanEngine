<script setup lang="ts">
defineProps<{ title: string; description?: string }>()
</script>

<template>
  <header class="workspace-page-header">
    <div class="min-w-0">
      <div class="flex flex-wrap items-baseline gap-x-3 gap-y-1">
        <h1 class="page-heading">{{ title }}</h1>
        <slot name="meta" />
      </div>
      <p v-if="description" class="workspace-page-description">{{ description }}</p>
    </div>
    <div v-if="$slots.actions" class="workspace-page-actions">
      <slot name="actions" />
    </div>
  </header>
</template>
