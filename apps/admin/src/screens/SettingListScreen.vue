<script setup lang="ts">
import ListTable from '../components/ListTable.vue';
import ThingLink from '../components/ThingLink.vue';
import { formatTime } from '../lib/format';
import { useList } from '../lib/list';
import { href } from '../lib/router';
import { api, send } from '../lib/session';
import { aboutSetting, formatSetting } from '../lib/settings';

const list = useList(async () => {
  const { data } = await send(api.GET('/admin/v1/system-settings'));
  return { data: data.map((setting) => ({ ...setting, id: setting.key })), next_cursor: null };
});
</script>

<template>
  <h1 tabindex="-1">
    Settings
  </h1>
  <ListTable
    v-slot="{ row }"
    :list="list"
    caption="Settings of the platform"
    :columns="['Setting', 'Value', 'Meaning', 'Changed by', 'Changed']"
  >
    <td><a :href="href(`system-settings/${row.key}`)">{{ row.key }}</a></td>
    <td>
      {{ formatSetting(row.key, row.value) }}
      <span
        v-if="row.raise_needs_approval"
        class="hint"
      ><br>a higher value needs a second person</span>
    </td>
    <td>{{ aboutSetting(row.key).meaning }}</td>
    <td>
      <ThingLink
        v-if="row.updated_by"
        :id="row.updated_by"
        type="staff_user"
      />
      <template v-else>
        the installation
      </template>
    </td>
    <td class="time">
      {{ formatTime(row.updated_at) }}
    </td>
  </ListTable>
</template>
