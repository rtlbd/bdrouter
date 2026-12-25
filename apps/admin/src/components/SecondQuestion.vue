<script setup lang="ts">
import { onMounted, useTemplateRef } from 'vue';

/**
 * Asks once more before a change with a wide effect. The question is in the slot, and so is the refusal.
 * While the change runs nobody can go back: it is sent already, and its answer has to be seen.
 */
defineProps<{ yes: string; busy: boolean }>();
const emit = defineEmits<{ yes: []; no: [] }>();

const section = useTemplateRef('section');
onMounted(() => section.value?.focus());
</script>

<template>
  <section
    ref="section"
    tabindex="-1"
    class="question"
    role="alertdialog"
    aria-label="Second question"
  >
    <slot />
    <div class="buttons">
      <button
        type="button"
        class="danger"
        :aria-busy="busy"
        @click="emit('yes')"
      >
        {{ yes }}
      </button>
      <button
        type="button"
        class="quiet"
        :disabled="busy"
        @click="emit('no')"
      >
        Go back
      </button>
    </div>
  </section>
</template>
