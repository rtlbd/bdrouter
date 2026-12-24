<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { reactive, ref } from 'vue';
import { useAction, useIntention } from '../lib/action';
import { href } from '../lib/router';
import { api, send } from '../lib/session';
import ProblemNote from './ProblemNote.vue';

/** Requests other limits for an organization. Somebody has to approve the request. */
const { orgId, limits } = defineProps<{ orgId: string; limits: Schemas['OrganizationLimits'] }>();

/** An empty field is '' for v-model.number, and the default of the platform. */
type Entered = number | '';

const entered = reactive({
  rpm_limit: (limits.rpm_limit ?? '') as Entered,
  tpm_limit: (limits.tpm_limit ?? '') as Entered,
  max_concurrent_requests: (limits.max_concurrent_requests ?? '') as Entered,
  reason: '',
});
const fields = [
  { name: 'rpm_limit', label: 'Requests per minute' },
  { name: 'tpm_limit', label: 'Tokens per minute' },
  { name: 'max_concurrent_requests', label: 'Concurrent requests' },
] as const;

const orDefault = (value: Entered) => (value === '' ? null : value);
const approvalId = ref('');
const intention = useIntention();

const request = useAction(async () => {
  approvalId.value = '';
  const body = {
    rpm_limit: orDefault(entered.rpm_limit),
    tpm_limit: orDefault(entered.tpm_limit),
    max_concurrent_requests: orDefault(entered.max_concurrent_requests),
    reason: entered.reason,
  };
  const approval = await send(
    api.PUT('/admin/v1/orgs/{org_id}/limits', {
      params: { path: { org_id: orgId }, header: intention.header(body) },
      body,
    }),
  );
  intention.done();
  approvalId.value = approval.id;
  entered.reason = '';
});
</script>

<template>
  <h3>Request other limits</h3>
  <form @submit.prevent="request.start">
    <p>The limits change when the request is approved. An empty field stands for the platform default.</p>
    <template
      v-for="field in fields"
      :key="field.name"
    >
      <label :for="field.name">{{ field.label }}</label>
      <input
        :id="field.name"
        v-model.number="entered[field.name]"
        type="number"
        min="1"
        max="2147483647"
        step="1"
      >
    </template>
    <label for="limits-reason">Reason for the limits</label>
    <textarea
      id="limits-reason"
      v-model="entered.reason"
      required
      maxlength="1000"
      rows="2"
      aria-describedby="limits-hint"
    />
    <p
      id="limits-hint"
      class="hint"
    >
      It is recorded for good. Write no secret and no needless personal data.
    </p>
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
      Request the limits
    </button>
  </form>
</template>
