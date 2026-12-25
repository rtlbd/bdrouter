<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { ref } from 'vue';
import { useAction, useIntention } from '../lib/action';
import { formatTime } from '../lib/format';
import type { Version } from '../lib/prices';
import { startOf } from '../lib/prices';
import { href } from '../lib/router';
import ProblemNote from './ProblemNote.vue';
import ReasonField from './ReasonField.vue';
import TextField from './TextField.vue';

/** Requests a new version of a price or a rate. The values are in the slot. */
const { most, planned, values, send } = defineProps<{
  /** How far ahead a version can begin. */
  most: string;
  /** The planned version that the new one would replace. */
  planned: Version | undefined;
  /** What the slot holds, without the beginning and the reason. */
  values: () => object;
  send: (
    more: { effective_from: string | null; reason: string },
    header: { 'Idempotency-Key': string },
  ) => Promise<Schemas['Approval']>;
}>();
const emit = defineEmits<{ requested: [] }>();

const start = ref('');
const reason = ref('');
const approvalId = ref('');
const intention = useIntention();

const request = useAction(async () => {
  approvalId.value = '';
  const more = { effective_from: startOf(start.value), reason: reason.value };
  const approval = await send(more, intention.header({ ...values(), ...more }));
  intention.done();
  approvalId.value = approval.id;
  start.value = '';
  reason.value = '';
  emit('requested');
});
</script>

<template>
  <form @submit.prevent="request.start">
    <p>
      Nothing changes until the request is approved. Requests of customers that run at that time keep their price.
    </p>
    <slot />
    <TextField
      v-model="start"
      type="datetime-local"
      label="Begins (UTC, optional)"
      :hint="`Empty: with the approval. Otherwise at most ${most} from now.`"
    />
    <p
      v-if="planned"
      class="notice"
    >
      A version is planned for {{ formatTime(planned.effective_from) }}. The new one takes its place, which needs a
      second person.
    </p>
    <ReasonField
      v-model="reason"
      label="Reason for the request"
    />
    <ProblemNote :refusal="request.refusal" />
    <p
      v-if="approvalId"
      role="status"
    >
      <a :href="href(`approvals/${approvalId}`)">The approval request</a> was created.
    </p>
    <button
      type="submit"
      :aria-busy="request.busy"
    >
      Request the change
    </button>
  </form>
</template>
