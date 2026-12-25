<script setup lang="ts">
import type { Query } from '@bdrouter/api-client/admin';
import FilterForm from '../components/FilterForm.vue';
import ListTable from '../components/ListTable.vue';
import ThingLink from '../components/ThingLink.vue';
import { actorTypes } from '../lib/contract';
import { formatTime } from '../lib/format';
import { useFilters, useList } from '../lib/list';
import { api, isMe, send } from '../lib/session';

const filters = useFilters<Query<'/admin/v1/audit-logs'>>([
  { name: 'actor_type', label: 'Kind of actor', choices: actorTypes },
  { name: 'actor_id', label: 'Actor id' },
  { name: 'org_id', label: 'Organization id' },
  { name: 'action', label: 'Action' },
  { name: 'target_type', label: 'Kind of target' },
  { name: 'target_id', label: 'Target id' },
  { name: 'from', label: 'From', time: true },
  { name: 'to', label: 'Until', time: true },
]);
const list = useList((page) =>
  send(api.GET('/admin/v1/audit-logs', { params: { query: { ...filters.query(), ...page } } })),
);

/** The things of the log are named like those of the console, except for the actors. */
const actorThing = { user: 'user', staff: 'staff_user', system: '' };

const json = (value: unknown) => JSON.stringify(value, null, 2);
</script>

<template>
  <h1 tabindex="-1">
    Audit log
  </h1>
  <FilterForm
    :fields="filters.fields"
    :values="filters.values"
    @apply="(values) => { filters.set(values); void list.reload(); }"
  />
  <ListTable
    v-slot="{ row }"
    :list="list"
    caption="Audit log"
    :columns="['No.', 'Time', 'Action', 'Actor', 'Target', 'Address', 'Details']"
  >
    <td class="number">
      {{ row.seq }}
    </td>
    <td class="time">
      {{ formatTime(row.created_at) }}
    </td>
    <td>{{ row.action }}</td>
    <td>
      {{ row.actor_type }}{{ isMe(row.actor_id) ? ' (you)' : '' }}<br>
      <ThingLink
        :id="row.actor_id"
        :type="actorThing[row.actor_type]"
      />
    </td>
    <td>
      {{ row.target_type }}<br>
      <ThingLink
        :id="row.target_id"
        :type="row.target_type"
      />
    </td>
    <td>{{ row.ip ?? '—' }}</td>
    <td>
      <details>
        <summary>Show</summary>
        <p v-if="row.org_id">
          Organization:
          <ThingLink
            :id="row.org_id"
            type="organization"
          />
        </p>
        <template v-if="row.before">
          <strong>Before</strong>
          <pre>{{ json(row.before) }}</pre>
        </template>
        <template v-if="row.after">
          <strong>After</strong>
          <pre>{{ json(row.after) }}</pre>
        </template>
        <strong>Browser</strong>
        <pre>{{ row.user_agent ?? '—' }}</pre>
        <strong>Hash chain</strong>
        <pre>{{ row.prev_hash }}
        {{ row.row_hash }}</pre>
      </details>
    </td>
  </ListTable>
</template>
