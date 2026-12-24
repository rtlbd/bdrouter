<script setup lang="ts">
import type { Query } from '@bdrouter/api-client/admin';
import FilterForm from '../components/FilterForm.vue';
import ListTable from '../components/ListTable.vue';
import { userStatuses } from '../lib/contract';
import { formatTime, yesNo } from '../lib/format';
import { useFilters, useList } from '../lib/list';
import { href } from '../lib/router';
import { api, send } from '../lib/session';

const filters = useFilters<Query<'/admin/v1/users'>>([
  { name: 'email', label: 'Whole email address', personal: true },
  { name: 'status', label: 'Status', choices: userStatuses },
]);
// The rows are personal data and reading them is audited, so nothing is read before a search.
const list = useList(
  (page) => send(api.GET('/admin/v1/users', { params: { query: { ...filters.query(), ...page } } })),
  Object.keys(filters.values).length === 0,
);
</script>

<template>
  <h1 tabindex="-1">
    Users
  </h1>
  <p>The list has personal data of customers. Every search is recorded in the audit log.</p>
  <FilterForm
    :fields="filters.fields"
    :values="filters.values"
    submit="Search"
    @apply="(values) => { filters.set(values); void list.reload(); }"
  />
  <ListTable
    v-slot="{ row }"
    :list="list"
    caption="Users"
    :columns="['Email address', 'Name', 'Status', 'Verified', 'Second factor', 'Last sign-in', 'Created']"
  >
    <td><a :href="href(`users/${row.id}`)">{{ row.email }}</a></td>
    <td>{{ row.display_name ?? '—' }}</td>
    <td>{{ row.status }}</td>
    <td>{{ yesNo(row.email_verified_at !== null) }}</td>
    <td>{{ yesNo(row.mfa_enabled) }}</td>
    <td class="time">
      {{ formatTime(row.last_login_at) }}
    </td>
    <td class="time">
      {{ formatTime(row.created_at) }}
    </td>
  </ListTable>
</template>
