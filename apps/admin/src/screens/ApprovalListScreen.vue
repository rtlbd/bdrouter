<script setup lang="ts">
import type { Query } from '@bdrouter/api-client/admin';
import FilterForm from '../components/FilterForm.vue';
import ListTable from '../components/ListTable.vue';
import ThingLink from '../components/ThingLink.vue';
import { approvalKinds, approvalStatuses } from '../lib/contract';
import { formatMicros, formatTime } from '../lib/format';
import { useFilters, useList } from '../lib/list';
import { href } from '../lib/router';
import { api, isMe, send } from '../lib/session';

const filters = useFilters<Query<'/admin/v1/approvals'>>([
  { name: 'status', label: 'Status', choices: approvalStatuses },
  { name: 'kind', label: 'Kind', choices: approvalKinds },
  { name: 'requested_by', label: 'Requested by (staff id)' },
  { name: 'single_operator', label: 'Decided by one person', choices: ['true', 'false'] },
]);
const list = useList((page) =>
  send(api.GET('/admin/v1/approvals', { params: { query: { ...filters.query(), ...page } } })),
);
</script>

<template>
  <h1 tabindex="-1">
    Approvals
  </h1>
  <p>
    <a :href="href('approvals', { status: 'pending' })">Pending requests</a> ·
    <a :href="href('approvals', { single_operator: 'true' })">Requested and approved by one person</a>, for the daily
    review
  </p>
  <FilterForm
    :fields="filters.fields"
    :values="filters.values"
    @apply="(values) => { filters.set(values); void list.reload(); }"
  />
  <ListTable
    v-slot="{ row }"
    :list="list"
    caption="Approval requests"
    :columns="['Requested', 'Kind', 'Concerns', 'Amount', 'Status', 'One person', 'Requested by', 'Reason']"
  >
    <td class="time">
      <a :href="href(`approvals/${row.id}`)">{{ formatTime(row.created_at) }}</a>
    </td>
    <td>{{ row.kind }}</td>
    <td>
      {{ row.subject_type }}<br>
      <ThingLink
        :id="row.subject_id"
        :type="row.subject_type"
      />
    </td>
    <td class="number">
      {{ formatMicros(row.amount_micros, row.currency) }}
    </td>
    <td>{{ row.status }}</td>
    <td>{{ row.single_operator ? 'yes' : '' }}</td>
    <td>
      <template v-if="isMe(row.requested_by)">
        you
      </template>
      <ThingLink
        v-else
        :id="row.requested_by"
        type="staff_user"
      />
    </td>
    <td>{{ row.reason }}</td>
  </ListTable>
</template>
