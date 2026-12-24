<script setup lang="ts">
import type { Query } from '@bdrouter/api-client/admin';
import FilterForm from '../components/FilterForm.vue';
import ListTable from '../components/ListTable.vue';
import { organizationStatuses } from '../lib/contract';
import { formatTime } from '../lib/format';
import { useFilters, useList } from '../lib/list';
import { href } from '../lib/router';
import { api, send } from '../lib/session';

const filters = useFilters<Query<'/admin/v1/orgs'>>([
  { name: 'q', label: 'Part of the name or slug', personal: true }, // the name is that of a person
  { name: 'status', label: 'Status', choices: organizationStatuses },
]);
const list = useList((page) =>
  send(api.GET('/admin/v1/orgs', { params: { query: { ...filters.query(), ...page } } })),
);
</script>

<template>
  <h1 tabindex="-1">
    Organizations
  </h1>
  <FilterForm
    :fields="filters.fields"
    :values="filters.values"
    @apply="(values) => { filters.set(values); void list.reload(); }"
  />
  <ListTable
    v-slot="{ row }"
    :list="list"
    caption="Organizations"
    :columns="['Name', 'Slug', 'Status', 'Country', 'Created']"
  >
    <td><a :href="href(`orgs/${row.id}`)">{{ row.name }}</a></td>
    <td>{{ row.slug }}</td>
    <td>{{ row.status }}</td>
    <td>{{ row.country ?? '—' }}</td>
    <td class="time">
      {{ formatTime(row.created_at) }}
    </td>
  </ListTable>
</template>
