<script setup lang="ts">
import { ref } from 'vue';
import { useAction } from '../lib/action';
import ProblemNote from './ProblemNote.vue';
import ReasonField from './ReasonField.vue';

/** A change with a reason. Its fields are in the slot. */
const { run, minlength = 1 } = defineProps<{
  label: string;
  button: string;
  danger?: boolean;
  minlength?: number;
  run: (reason: string) => Promise<void>;
}>();

const reason = ref('');
const action = useAction(() => run(reason.value));
</script>

<template>
  <form @submit.prevent="action.start">
    <slot />
    <ReasonField
      v-model="reason"
      :label="label"
      :minlength="minlength"
    />
    <ProblemNote :refusal="action.refusal" />
    <button
      type="submit"
      :class="{ danger }"
      :aria-busy="action.busy"
    >
      {{ button }}
    </button>
  </form>
</template>
