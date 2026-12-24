<script setup lang="ts">
import { computed, ref, useId } from 'vue';
import { useAction } from '../lib/action';
import ProblemNote from './ProblemNote.vue';

/** Suspends something that is active, and the other way round. A reason is recorded. */
const { status, change } = defineProps<{
  what: string;
  status: string;
  effect: string;
  change: (body: { status: 'active' | 'suspended'; reason: string }) => Promise<void>;
}>();

const id = useId();
const reason = ref('');
const target = computed(() => (status === 'active' ? 'suspended' : 'active'));

const action = useAction(async () => {
  await change({ status: target.value, reason: reason.value });
  reason.value = '';
});
</script>

<template>
  <form @submit.prevent="action.start">
    <p>{{ effect }}</p>
    <label :for="id">Reason for the status</label>
    <textarea
      :id="id"
      v-model="reason"
      name="reason"
      required
      maxlength="1000"
      rows="2"
      :aria-describedby="id + 'hint'"
    />
    <p
      :id="id + 'hint'"
      class="hint"
    >
      It is recorded for good. Write no secret and no needless personal data.
    </p>
    <ProblemNote :refusal="action.refusal" />
    <button
      type="submit"
      :class="{ danger: target === 'suspended' }"
      :aria-busy="action.busy"
    >
      {{ target === 'suspended' ? 'Suspend' : 'Reactivate' }} {{ what }}
    </button>
  </form>
</template>
