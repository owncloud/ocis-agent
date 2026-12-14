<template>
  <details :open="open" @toggle="onToggle">
    <summary v-text="summary" />
    <slot v-if="open" />
  </details>
</template>

<script setup lang="ts">
import { ref } from 'vue'

// LazyDetails is a <details> whose body exists only while it is open, so
// a folded preview of 500 items costs nothing until the reader opens it.
defineProps<{ summary: string }>()
const open = ref(false)
const onToggle = (e: Event) => {
  open.value = (e.target as HTMLDetailsElement).open
}
</script>
