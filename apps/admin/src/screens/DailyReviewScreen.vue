<script setup lang="ts">
import type { Query, Schemas } from '@bdrouter/api-client/admin';
import ListTable from '../components/ListTable.vue';
import ThingLink from '../components/ThingLink.vue';
import { serverNow } from '../lib/clock';
import { formatMicros, formatTime } from '../lib/format';
import { readAll, useList } from '../lib/list';
import { href } from '../lib/router';
import { api, isMe, send } from '../lib/session';
import { showSetting } from '../lib/settings';

const day = 86_400_000;
const start = Math.floor(serverNow() / day) * day; // the day in UTC, as for the daily cap
const today = new Date(start).toISOString();

/**
 * The list has no filter by time. It is ordered by the time of the request, and a request can be
 * decided for 720 hours at most: 30 days back nothing can have been decided today.
 */
const oldest = start - 31 * day;
const isToday = (time: string | null) => time !== null && Date.parse(time) >= start;

const approvals = (query: Query<'/admin/v1/approvals'>, concerns: (a: Schemas['Approval']) => boolean) =>
  useList(async () => {
    const rows = await readAll(
      (page) => send(api.GET('/admin/v1/approvals', { params: { query: { ...query, ...page } } })),
      (last) => Date.parse(last.created_at) < oldest,
    );
    return { data: rows.filter(concerns), next_cursor: null };
  });

const alone = approvals({ single_operator: true }, (a) => isToday(a.decided_at));
const raises = approvals({ kind: 'setting_change' }, (a) => isToday(a.created_at) || isToday(a.decided_at));
const settings = useList((page) =>
  send(
    api.GET('/admin/v1/audit-logs', {
      params: { query: { action: 'system_setting.updated', from: today, ...page } },
    }),
  ),
);
</script>

<template>
  <h1 tabindex="-1">
    Daily review
  </h1>
  <p>Since {{ formatTime(today) }}: what one person did alone, and what changed the limits of that.</p>

  <h2>Requested and approved by one person</h2>
  <ListTable
    v-slot="{ row }"
    :list="alone"
    caption="Approved today by the person who had requested it"
    :columns="['Approved', 'Kind', 'Concerns', 'Amount', 'By', 'Reason']"
  >
    <td class="time">
      <a :href="href(`approvals/${row.id}`)">{{ formatTime(row.decided_at) }}</a>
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
    <td>
      <ThingLink
        :id="row.decided_by"
        type="staff_user"
      />
      {{ isMe(row.decided_by) ? '(you)' : '' }}
    </td>
    <td>{{ row.reason }}</td>
  </ListTable>
  <p><a :href="href('approvals', { single_operator: 'true' })">Those of all days</a></p>

  <h2>Requests to raise a guard</h2>
  <ListTable
    v-slot="{ row }"
    :list="raises"
    caption="Settings that need a second person, requested or decided today"
    :columns="['Requested', 'Setting', 'Before', 'Requested value', 'Status', 'Requested by', 'Decided by', 'Reason']"
  >
    <td class="time">
      <a :href="href(`approvals/${row.id}`)">{{ formatTime(row.created_at) }}</a>
    </td>
    <td>{{ row.payload.key }}</td>
    <td class="number">
      {{ showSetting(row.payload.key, row.payload.before) }}
    </td>
    <td class="number">
      {{ showSetting(row.payload.key, row.payload.value) }}
    </td>
    <td>{{ row.status }}</td>
    <td>
      <ThingLink
        :id="row.requested_by"
        type="staff_user"
      />
    </td>
    <td>
      <ThingLink
        :id="row.decided_by"
        type="staff_user"
      />
    </td>
    <td>{{ row.reason }}</td>
  </ListTable>
  <p><a :href="href('approvals', { kind: 'setting_change' })">Those of all days</a></p>

  <h2>Changed settings</h2>
  <ListTable
    v-slot="{ row }"
    :list="settings"
    caption="Settings that one person changed today"
    :columns="['Time', 'Setting', 'By', 'Before', 'After', 'Reason']"
  >
    <td class="time">
      {{ formatTime(row.created_at) }}
    </td>
    <td>
      <ThingLink
        :id="row.target_id"
        type="system_setting"
      />
    </td>
    <td>
      <ThingLink
        :id="row.actor_id"
        type="staff_user"
      />
      {{ isMe(row.actor_id) ? '(you)' : '' }}
    </td>
    <td class="number">
      {{ showSetting(row.target_id, row.before?.value) }}
    </td>
    <td class="number">
      {{ showSetting(row.target_id, row.after?.value) }}
    </td>
    <td>{{ row.after?.reason }}</td>
  </ListTable>
  <p><a :href="href('audit-logs', { action: 'system_setting.updated' })">Those of all days</a></p>
</template>
