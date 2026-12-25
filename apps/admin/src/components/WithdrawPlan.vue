<script setup lang="ts">
import { onMounted, ref, useTemplateRef } from 'vue';
import { useAction, useIntention } from '../lib/action';
import { formatTime } from '../lib/format';
import { lastWithdrawal, type Version } from '../lib/prices';
import ProblemNote from './ProblemNote.vue';
import ReasonField from './ReasonField.vue';

/** Takes back a version that has not begun. While that runs, the form stays until the answer is there. */
const { version, withdraw } = defineProps<{
  version: Version;
  withdraw: (body: { reason: string }, header: { 'Idempotency-Key': string }) => Promise<void>;
}>();
const emit = defineEmits<{ close: [withdrawn: boolean] }>();

const reason = ref('');
const intention = useIntention();
const heading = useTemplateRef('heading');
onMounted(() => heading.value?.focus()); // it opens above the button that was pressed

const action = useAction(async () => {
  const body = { reason: reason.value };
  await withdraw(body, intention.header({ id: version.id, ...body }));
  intention.done();
  emit('close', true);
});
</script>

<template>
  <section class="question">
    <h2
      ref="heading"
      tabindex="-1"
    >
      Withdraw the version planned for {{ formatTime(version.effective_from) }}
    </h2>
    <form @submit.prevent="action.start">
      <p>
        You can do this alone, until {{ formatTime(lastWithdrawal(version)) }}. The version in force goes on. A
        pending request that would replace the plan can no longer be applied.
      </p>
      <ReasonField
        v-model="reason"
        label="Reason for the withdrawal"
      />
      <ProblemNote :refusal="action.refusal" />
      <div class="buttons">
        <button
          type="submit"
          class="danger"
          :aria-busy="action.busy"
        >
          Withdraw the plan
        </button>
        <button
          type="button"
          class="quiet"
          :disabled="action.busy"
          @click="emit('close', false)"
        >
          Keep the plan
        </button>
      </div>
    </form>
  </section>
</template>
