<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { computed, ref, shallowRef } from 'vue';
import FactList from '../components/FactList.vue';
import PriceChange from '../components/PriceChange.vue';
import ProblemNote from '../components/ProblemNote.vue';
import { useAction } from '../lib/action';
import { formatLimit, formatMicros, formatTime } from '../lib/format';
import { useItem } from '../lib/list';
import { linkTo } from '../lib/links';
import { href } from '../lib/router';
import { api, asRefusal, isMe, may, send } from '../lib/session';
import { showSetting } from '../lib/settings';

const { id } = defineProps<{ id: string }>();
const params = { path: { id } };

/** What applies now, next to what a pending request asks for. */
const present = shallowRef<Schemas['OrganizationLimits']>();
/** What a price concerns. The request has only its id. */
const subjectName = ref<string>();

async function nameOf({ subject_type: type, subject_id: subject }: Schemas['Approval']): Promise<string | undefined> {
  if (subject === null || !may('catalog.view')) {
    return undefined;
  }
  const path = { id: subject };
  try {
    if (type === 'model') {
      return (await send(api.GET('/admin/v1/models/{id}', { params: { path } }))).slug;
    }
    if (type === 'provider_model') {
      const model = await send(api.GET('/admin/v1/provider-models/{id}', { params: { path } }));
      return `${model.provider_slug} ${model.upstream_model_id}`;
    }
  } catch (error) {
    asRefusal(error); // the request is shown with the id instead
  }
  return undefined;
}

const { value: approval, action: loading, set, renew } = useItem<Schemas['ApprovalDetail']>(async () => {
  const found = await send(api.GET('/admin/v1/approvals/{id}', { params }));
  if (found.kind === 'org_limit_change' && found.status === 'pending' && found.subject_id !== null) {
    present.value = await send(
      api.GET('/admin/v1/orgs/{org_id}/limits', { params: { path: { org_id: found.subject_id } } }),
    );
  }
  if (found.kind === 'price_change') {
    subjectName.value = await nameOf(found);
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

/** Which permission a kind needs, beside the one for every decision. Without an entry nobody can decide it yet. */
const permissions: Partial<Record<Schemas['ApprovalKind'], Record<'request' | 'approve', Schemas['Permission']>>> = {
  org_limit_change: { request: 'org_limits.request', approve: 'org_limits.approve' },
  price_change: { request: 'prices.request', approve: 'prices.approve' },
  fx_change: { request: 'prices.request', approve: 'prices.approve' },
  setting_change: { request: 'settings.edit', approve: 'settings.approve' },
};
const needed = computed(() =>
  approval.value?.status === 'pending' ? permissions[approval.value.kind] : undefined,
);
const mine = computed(() => isMe(approval.value?.requested_by ?? null));
const mayDecide = computed(() => needed.value !== undefined && may('approvals.decide') && may(needed.value.approve));
const mayCancel = computed(
  () => needed.value !== undefined && mine.value && may('approvals.withdraw') && may(needed.value.request),
);
/** The API refuses the requester then in any case, also as the only staff user. */
const needsAnother = computed(
  () => mine.value && (approval.value?.kind === 'setting_change' || approval.value?.review?.beyond_guard_rail === true),
);
const mayApprove = computed(() => mayDecide.value && !needsAnother.value);
const mayReject = computed(() => mayDecide.value && !mine.value);
const isPrice = computed(
  () =>
    (approval.value?.kind === 'price_change' || approval.value?.kind === 'fx_change') && 'new' in approval.value.payload,
);

/** What the change concerns, also when it has no id: the exchange rate or a setting. */
const concerns = computed(() => {
  const { kind, payload, subject_type: type = '', subject_id: subject = null } = approval.value ?? {};
  if (kind === 'setting_change') {
    return { value: String(payload?.key), link: linkTo('system_setting', String(payload?.key)) };
  }
  if (kind === 'fx_change') {
    return { value: 'the exchange rate', link: may('prices.view') ? href('fx-rates') : undefined };
  }
  return { value: subjectName.value ?? subject, link: linkTo(type, subject) };
});

const note = ref('');
const reason = ref('');

/**
 * After a refusal the request is read again: somebody else may have decided it, or this very decision may
 * have been carried out although its answer was lost.
 */
async function decide(decision: () => Promise<Schemas['ApprovalDetail']>) {
  for (const action of [approve, reject, cancel]) {
    action.refusal = undefined;
  }
  try {
    set(await decision());
  } catch (error) {
    await renew();
    throw error;
  }
}
const approve = useAction(() => {
  const text = note.value.trim();
  const body = text === '' ? {} : { note: text };
  return decide(() => send(api.POST('/admin/v1/approvals/{id}/approve', { params, body })));
});
const reject = useAction(() =>
  decide(() => send(api.POST('/admin/v1/approvals/{id}/reject', { params, body: { reason: reason.value } }))),
);
const cancel = useAction(() => decide(() => send(api.POST('/admin/v1/approvals/{id}/cancel', { params }))));

/** A refusal whose form is gone, because the request turned out to be decided or to need somebody else. */
const lastRefusal = computed(
  () =>
    (mayApprove.value ? undefined : approve.refusal) ??
    (mayReject.value ? undefined : reject.refusal) ??
    (mayCancel.value ? undefined : cancel.refusal),
);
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
        { name: `Concerns (${approval.subject_type})`, value: concerns.value, link: concerns.link },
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

    <ProblemNote :refusal="lastRefusal" />
    <h2>The change</h2>
    <div
      v-if="approval.kind === 'org_limit_change'"
      class="scroll"
    >
      <table>
        <thead>
          <tr>
            <th scope="col">
              Limit
            </th>
            <th
              v-if="needed && present"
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
            <td v-if="needed && present">
              {{ formatLimit(present[limit.name]) }}
            </td>
            <td>{{ requested(limit.name) }}</td>
          </tr>
        </tbody>
      </table>
    </div>
    <PriceChange
      v-else-if="isPrice"
      :approval="approval"
    />
    <div
      v-else-if="approval.kind === 'setting_change'"
      class="scroll"
    >
      <table>
        <thead>
          <tr>
            <th scope="col">
              Setting
            </th>
            <th scope="col">
              At the request
            </th>
            <th scope="col">
              Requested
            </th>
          </tr>
        </thead>
        <tbody>
          <tr>
            <td>{{ concerns.value }}</td>
            <td>{{ showSetting(approval.payload.key, approval.payload.before) }}</td>
            <td>{{ showSetting(approval.payload.key, approval.payload.value) }}</td>
          </tr>
        </tbody>
      </table>
    </div>
    <pre v-else>{{ JSON.stringify(approval.payload, null, 2) }}</pre>

    <template v-if="mayDecide">
      <h2>Approve</h2>
      <p v-if="!mayApprove">
        <strong>This is your own request, and it needs a second person.</strong> You cannot approve it.
      </p>
      <form
        v-else
        @submit.prevent="approve.start"
      >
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
      <template v-if="mayReject">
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
    <template v-if="mayCancel">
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
