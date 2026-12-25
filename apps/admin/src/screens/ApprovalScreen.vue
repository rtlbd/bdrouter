<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { computed, ref, shallowRef } from 'vue';
import FactList from '../components/FactList.vue';
import ProblemNote from '../components/ProblemNote.vue';
import { useAction } from '../lib/action';
import { formatLimit, formatMicros, formatTime } from '../lib/format';
import { useItem } from '../lib/list';
import { linkTo } from '../lib/links';
import { api, isMe, may, send } from '../lib/session';

const { id } = defineProps<{ id: string }>();
const params = { path: { id } };

/** What applies now, next to what a pending request asks for. */
const present = shallowRef<Schemas['OrganizationLimits']>();

const { value: approval, action: loading } = useItem(async () => {
  const found = await send(api.GET('/admin/v1/approvals/{id}', { params }));
  if (found.kind === 'org_limit_change' && found.status === 'pending' && found.subject_id !== null) {
    present.value = await send(
      api.GET('/admin/v1/orgs/{org_id}/limits', { params: { path: { org_id: found.subject_id } } }),
    );
  }
  return found;
});

const limits = [
  { name: 'rpm_limit', label: 'Requests per minute' },
  { name: 'tpm_limit', label: 'Tokens per minute' },
  { name: 'max_concurrent_requests', label: 'Concurrent requests' },
] as const;

/** The payload is the exact change. A value that is not a limit is shown as it is. */
function requested(name: string): string {
  const value = approval.value?.payload[name];
  return value === null || typeof value === 'number' ? formatLimit(value) : JSON.stringify(value) ?? 'missing';
}

const mine = computed(() => isMe(approval.value?.requested_by ?? null));
const open = computed(
  () => approval.value?.status === 'pending' && approval.value.kind === 'org_limit_change',
);

const note = ref('');
const reason = ref('');

const approve = useAction(async () => {
  const text = note.value.trim();
  approval.value = await send(
    api.POST('/admin/v1/approvals/{id}/approve', { params, body: text === '' ? {} : { note: text } }),
  );
});
const reject = useAction(async () => {
  approval.value = await send(
    api.POST('/admin/v1/approvals/{id}/reject', { params, body: { reason: reason.value } }),
  );
});
const cancel = useAction(async () => {
  approval.value = await send(api.POST('/admin/v1/approvals/{id}/cancel', { params }));
});
</script>

<template>
  <h1 tabindex="-1">
    Approval request
  </h1>
  <ProblemNote :refusal="loading.refusal" />
  <template v-if="approval">
    <FactList
      :facts="[
        { name: 'Kind', value: approval.kind },
        { name: 'Status', value: approval.status },
        { name: `Concerns (${approval.subject_type})`, value: approval.subject_id, link: linkTo(approval.subject_type, approval.subject_id) },
        { name: 'Amount', value: formatMicros(approval.amount_micros, approval.currency) },
        { name: 'Reason', value: approval.reason },
        { name: 'Requested by', value: mine ? 'you' : approval.requested_by, link: linkTo('staff_user', approval.requested_by) },
        { name: 'Requested', value: formatTime(approval.created_at) },
        { name: 'Decided by', value: approval.decided_by, link: linkTo('staff_user', approval.decided_by) },
        { name: 'Decided', value: formatTime(approval.decided_at) },
        { name: 'Requested and approved by one person', value: approval.single_operator ? 'yes' : 'no' },
        { name: 'Id', value: approval.id },
      ]"
    />

    <h2>The change</h2>
    <table v-if="approval.kind === 'org_limit_change'">
      <thead>
        <tr>
          <th scope="col">
            Limit
          </th>
          <th
            v-if="open && present"
            scope="col"
          >
            Now
          </th>
          <th scope="col">
            Requested
          </th>
        </tr>
      </thead>
      <tbody>
        <tr
          v-for="limit in limits"
          :key="limit.name"
        >
          <td>{{ limit.label }}</td>
          <td v-if="open && present">
            {{ formatLimit(present[limit.name]) }}
          </td>
          <td>{{ requested(limit.name) }}</td>
        </tr>
      </tbody>
    </table>
    <pre v-else>{{ JSON.stringify(approval.payload, null, 2) }}</pre>

    <template v-if="open && may('org_limits.approve')">
      <h2>Approve</h2>
      <form @submit.prevent="approve.start">
        <p v-if="mine">
          This is your own request. You can approve it only while you are the only active staff
          user and nobody was disabled in the last 7 days. It is then marked for the daily review.
        </p>
        <label for="note">Note (optional)</label>
        <textarea
          id="note"
          v-model="note"
          maxlength="1000"
          rows="2"
        />
        <p class="hint">
          It is recorded for good. Write no secret and no needless personal data.
        </p>
        <ProblemNote :refusal="approve.refusal" />
        <button
          type="submit"
          :aria-busy="approve.busy"
        >
          Approve and apply the change
        </button>
      </form>
      <template v-if="!mine">
        <h2>Reject</h2>
        <form @submit.prevent="reject.start">
          <label for="reason">Reason</label>
          <textarea
            id="reason"
            v-model="reason"
            required
            maxlength="1000"
            rows="2"
          />
          <p class="hint">
            It is recorded for good. Write no secret and no needless personal data.
          </p>
          <ProblemNote :refusal="reject.refusal" />
          <button
            type="submit"
            class="danger"
            :aria-busy="reject.busy"
          >
            Reject the request
          </button>
        </form>
      </template>
    </template>
    <template v-if="open && mine && may('org_limits.request')">
      <h2>Cancel</h2>
      <form @submit.prevent="cancel.start">
        <ProblemNote :refusal="cancel.refusal" />
        <button
          type="submit"
          class="danger"
          :aria-busy="cancel.busy"
        >
          Cancel your request
        </button>
      </form>
    </template>
  </template>
</template>
