<script setup lang="ts">
import type { Query } from '@bdrouter/api-client/admin';
import FilterForm from '../components/FilterForm.vue';
import ListTable from '../components/ListTable.vue';
import ThingLink from '../components/ThingLink.vue';
import { walletStatuses } from '../lib/contract';
import { formatMicros } from '../lib/format';
import { useFilters, useList } from '../lib/list';
import { href } from '../lib/router';
import { api, send } from '../lib/session';

const filters = useFilters<Query<'/admin/v1/wallets'>>([
  { name: 'org_id', label: 'Organization id' },
  { name: 'status', label: 'Status', choices: walletStatuses },
  { name: 'negative', label: 'Balance below zero', choices: ['true', 'false'] },
]);
const list = useList((page) =>
  send(api.GET('/admin/v1/wallets', { params: { query: { ...filters.query(), ...page } } })),
);
</script>

<template>
  <h1 tabindex="-1">
    Wallets
  </h1>
  <FilterForm
    :fields="filters.fields"
    :values="filters.values"
    @apply="(values) => { filters.set(values); void list.reload(); }"
  />
  <ListTable
    v-slot="{ row }"
    :list="list"
    caption="Wallets"
    :columns="['Wallet', 'Organization', 'Status', 'Balance', 'Reserved', 'Available']"
  >
    <td><a :href="href(`wallets/${row.id}`)">{{ row.id }}</a></td>
    <td>
      <ThingLink
        :id="row.org_id"
        type="organization"
      />
    </td>
    <td>{{ row.status }}</td>
    <td class="number">
      {{ formatMicros(row.balance_micros, row.currency) }}
    </td>
    <td class="number">
      {{ formatMicros(row.reserved_micros, row.currency) }}
    </td>
    <td class="number">
      {{ formatMicros(row.available_micros, row.currency) }}
    </td>
  </ListTable>
</template>
