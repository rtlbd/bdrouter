<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import FactList from '../components/FactList.vue';
import LimitsForm from '../components/LimitsForm.vue';
import ProblemNote from '../components/ProblemNote.vue';
import StatusForm from '../components/StatusForm.vue';
import ThingLink from '../components/ThingLink.vue';
import { formatLimit, formatMicros, formatTime } from '../lib/format';
import { useItem } from '../lib/list';
import { linkTo } from '../lib/links';
import { href } from '../lib/router';
import { api, may, send } from '../lib/session';

const { id } = defineProps<{ id: string }>();

const { value: org, action: loading } = useItem(() =>
  send(api.GET('/admin/v1/orgs/{org_id}', { params: { path: { org_id: id } } })),
);

async function changeStatus(body: Schemas['SetStatusRequest']) {
  const changed = await send(
    api.PUT('/admin/v1/orgs/{org_id}/status', { params: { path: { org_id: id } }, body }),
  );
  if (org.value) {
    org.value = { ...org.value, ...changed };
  }
}
</script>

<template>
  <h1 tabindex="-1">
    Organization
  </h1>
  <ProblemNote :refusal="loading.refusal" />
  <template v-if="org">
    <FactList
      :facts="[
        { name: 'Name', value: org.name },
        { name: 'Slug', value: org.slug },
        { name: 'Type', value: org.type },
        { name: 'Status', value: org.status },
        { name: 'Country', value: org.country },
        { name: 'Billing email', value: org.billing_email },
        { name: 'Created', value: formatTime(org.created_at) },
        { name: 'Changed', value: formatTime(org.updated_at) },
        { name: 'Id', value: org.id },
      ]"
    />
    <p>
      <a
        v-if="may('requests.view')"
        :href="href('requests', { org_id: id })"
      >Requests</a>
      <template v-if="may('audit.view')">
        · <a :href="href('audit-logs', { org_id: id })">Audit log</a>
      </template>
    </p>

    <h2>Members</h2>
    <ul>
      <li
        v-for="member in org.members"
        :key="member.user_id"
      >
        <ThingLink
          :id="member.user_id"
          type="user"
          :name="member.email"
        />
        {{ member.display_name }} ({{ member.role }}, since {{ formatTime(member.created_at) }})
      </li>
    </ul>

    <h2>Wallet</h2>
    <FactList
      v-if="org.wallet"
      :facts="[
        { name: 'Balance', value: formatMicros(org.wallet.balance_micros, org.wallet.currency) },
        { name: 'Reserved', value: formatMicros(org.wallet.reserved_micros, org.wallet.currency) },
        { name: 'Available', value: formatMicros(org.wallet.available_micros, org.wallet.currency) },
        { name: 'Status', value: org.wallet.status },
        { name: 'Id', value: org.wallet.id, link: linkTo('wallet', org.wallet.id) },
      ]"
    />
    <p v-else>
      {{ may('wallets.view') ? 'There is no wallet.' : 'Your role does not include wallets.' }}
    </p>

    <h2>Limits</h2>
    <FactList
      :facts="[
        { name: 'Requests per minute', value: formatLimit(org.limits.rpm_limit) },
        { name: 'Tokens per minute', value: formatLimit(org.limits.tpm_limit) },
        { name: 'Concurrent requests', value: formatLimit(org.limits.max_concurrent_requests) },
        { name: 'Changed', value: formatTime(org.limits.updated_at) },
      ]"
    />
    <LimitsForm
      v-if="may('org_limits.request') && org.status !== 'closed'"
      :org-id="id"
      :limits="org.limits"
    />

    <template v-if="may('orgs.suspend') && org.status !== 'closed'">
      <h2>{{ org.status === 'active' ? 'Suspend' : 'Reactivate' }}</h2>
      <StatusForm
        what="the organization"
        :status="org.status"
        effect="The inference API follows within 30 seconds: it refuses the requests of a suspended organization. The wallet stays as it is."
        :change="changeStatus"
      />
    </template>
  </template>
</template>
