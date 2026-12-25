<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { formatTime } from '../lib/format';
import type { List } from '../lib/list';
import { href } from '../lib/router';
import ListTable from './ListTable.vue';

defineProps<{ list: List<Schemas['Route']> }>();
</script>

<template>
  <ListTable
    v-slot="{ row }"
    :list="list"
    caption="Routes"
    :columns="['Route', 'Model', 'Provider model', 'Status', 'Last check', 'Open conditions']"
  >
    <td><a :href="href(`routes/${row.id}`)">open</a></td>
    <td><a :href="href(`models/${row.model_id}`)">{{ row.model_slug }}</a></td>
    <td>
      <a :href="href(`provider-models/${row.provider_model_id}`)">{{ row.provider_slug }} {{ row.upstream_model_id }}</a>
    </td>
    <td>{{ row.status }}</td>
    <td class="time">
      {{ row.last_probe_status ?? 'never' }}<br>{{ formatTime(row.last_probe_at) }}
    </td>
    <td class="number">
      {{ row.unmet.length }}
    </td>
  </ListTable>
</template>
