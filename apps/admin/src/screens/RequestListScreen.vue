<script setup lang="ts">
import type { Query } from '@bdrouter/api-client/admin';
import { ref } from 'vue';
import FilterForm from '../components/FilterForm.vue';
import ListTable from '../components/ListTable.vue';
import { requestOutcomes, requestStatuses } from '../lib/contract';
import { formatCount, formatMicros, formatTime } from '../lib/format';
import { useFilters, useList } from '../lib/list';
import { href, navigate } from '../lib/router';
import { api, send } from '../lib/session';

const requestId = ref('');

const filters = useFilters<Query<'/admin/v1/requests'>>([
  { name: 'org_id', label: 'Organization id' },
  { name: 'api_key_id', label: 'API key id' },
  { name: 'model_id', label: 'Model id' },
  { name: 'provider_model_id', label: 'Provider model id' },
  { name: 'attempt_id', label: 'Attempt id' },
  { name: 'status', label: 'Status', choices: requestStatuses },
  { name: 'outcome', label: 'Outcome', choices: requestOutcomes },
  { name: 'error_code', label: 'Error code' },
  { name: 'from', label: 'From', time: true },
  { name: 'to', label: 'Until', time: true },
]);
const list = useList((page) =>
  send(api.GET('/admin/v1/requests', { params: { query: { ...filters.query(), ...page } } })),
);
</script>

<template>
  <h1 tabindex="-1">
    Requests
  </h1>
  <p>
    Only requests for which money was held. Prompts and answers are not stored. A search by
    organization, API key or attempt is recorded in the audit log.
  </p>
  <form
    class="filters"
    aria-label="Open one request"
    @submit.prevent="navigate(`requests/${encodeURIComponent(requestId.trim())}`)"
  >
    <div>
      <label for="request-id">Request id</label>
      <input
        id="request-id"
        v-model="requestId"
        required
        autocomplete="off"
        spellcheck="false"
      >
    </div>
    <div class="buttons">
      <button type="submit">
        Open the request
      </button>
    </div>
  </form>
  <FilterForm
    :fields="filters.fields"
    :values="filters.values"
    @apply="(values) => { filters.set(values); void list.reload(); }"
  />
  <ListTable
    v-slot="{ row }"
    :list="list"
    caption="Inference requests"
    :columns="['Started', 'Request', 'Model', 'Status', 'Outcome', 'HTTP', 'Error', 'Tokens', 'Charge']"
  >
    <td class="time">
      {{ formatTime(row.started_at) }}
    </td>
    <td><a :href="href(`requests/${row.id}`)">{{ row.id }}</a></td>
    <td>{{ row.model }}</td>
    <td>{{ row.status }}</td>
    <td>{{ row.outcome ?? '—' }}</td>
    <td>{{ row.http_status ?? '—' }}</td>
    <td>{{ row.error_code ?? '—' }}</td>
    <td class="number">
      {{ formatCount(row.total_tokens) }}
    </td>
    <td class="number">
      {{ formatMicros(row.charge_micros, row.currency) }}
    </td>
  </ListTable>
</template>
