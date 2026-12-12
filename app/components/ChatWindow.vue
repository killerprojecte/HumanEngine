<script setup lang="ts" generic="T extends { id: string }">
import { defaultRangeExtractor, useVirtualizer, type Range } from '@tanstack/vue-virtual'

const props = defineProps<{
  items: T[]
  viewport?: HTMLElement
  following: boolean
  hasHeader: boolean
}>()
const focused = ref<string>()
const list = ref<HTMLElement>()
const inset = ref(0)

// Keep the keyboard target and its neighbours mounted across scrolls and
// overlay focus transfers. Tabbing can then advance into the next window.
const focusedIndex = computed(() =>
  focused.value === undefined ? -1 : props.items.findIndex((item) => item.id === focused.value),
)
const virtualizer = useVirtualizer<HTMLElement, HTMLElement>(
  computed(() => {
    const items = props.items
    const current = focusedIndex.value
    return {
      getScrollElement: () => props.viewport ?? null,
      count: items.length,
      estimateSize: () => 104,
      getItemKey: (index: number) => items[index]!.id,
      overscan: 4,
      gap: 20,
      scrollMargin: inset.value,
      anchorTo: 'end' as const,
      rangeExtractor(range: Range) {
        const indices = defaultRangeExtractor(range)
        if (current < 0) return indices
        const keep = new Set(indices)
        for (let i = Math.max(0, current - 1); i <= Math.min(items.length - 1, current + 1); i++)
          keep.add(i)
        return [...keep].sort((a, b) => a - b)
      },
    }
  }),
)
const height = computed(() => virtualizer.value.getTotalSize())
const rows = computed(() =>
  virtualizer.value.getVirtualItems().map((row) => ({
    index: row.index,
    item: props.items[row.index]!,
    top: row.start - inset.value,
  })),
)
function measure(node: unknown) {
  virtualizer.value.measureElement(node as HTMLElement | null)
}
function updateInset() {
  const pane = props.viewport
  if (!list.value || !pane || !pane.clientHeight) return
  const previous = inset.value
  inset.value =
    list.value.getBoundingClientRect().top - pane.getBoundingClientRect().top + pane.scrollTop
  // The older-page action disappears once the last cursor is consumed.
  if (previous && !props.following) pane.scrollTop += inset.value - previous
}
watch([() => props.viewport, () => props.hasHeader], updateInset, { flush: 'post' })
onMounted(updateInset)
watch(
  height,
  () => {
    const pane = props.viewport
    if (props.following && pane) pane.scrollTop = pane.scrollHeight
  },
  { flush: 'post' },
)
</script>
<template>
  <div
    ref="list"
    class="relative"
    :style="{ height: height + 'px' }"
    :data-chat-count="items.length"
  >
    <div
      v-for="row in rows"
      :key="row.item.id"
      :ref="measure"
      :data-index="row.index"
      class="absolute top-0 inset-x-0"
      :style="{ transform: 'translateY(' + row.top + 'px)' }"
      @focusin="focused = row.item.id"
    >
      <slot :message="row.item" :index="row.index" />
    </div>
  </div>
</template>
