<script setup lang="ts" generic="T extends { id: string }">
import type { List } from '../lib/list';
import ProblemNote from './ProblemNote.vue';

defineProps<{ list: List<T>; caption: string; columns: string[] }>();
defineSlots<{ default(props: { row: T }): unknown }>();
</script>

<template>
  <ProblemNote :refusal="list.refusal" />
  <div
    v-if="list.rows.length > 0"
    class="scroll"
    role="region"
    :aria-label="caption"
    tabindex="0"
  >
    <table>
      <caption>{{ caption }}</caption>
      <thead>
        <tr>
          <th
            v-for="column in columns"
            :key="column"
            scope="col"
          >
            {{ column }}
          </th>
        </tr>
      </thead>
      <tbody>
        <tr
          v-for="row in list.rows"
          :key="row.id"
        >
          <slot :row="row" />
        </tr>
      </tbody>
    </table>
  </div>
  <p role="status">
    <template v-if="list.busy">
      Loading …
    </template>
    <template v-else-if="list.loaded && list.rows.length === 0">
      Nothing found.
    </template>
    <template v-else-if="list.loaded">
      {{ list.rows.length }} shown{{ list.more ? ', there are more.' : ', these are all.' }}
    </template>
  </p>
  <button
    v-if="list.more"
    type="button"
    :aria-busy="list.busy"
    @click="list.loadMore"
  >
    Show more
  </button>
</template>
