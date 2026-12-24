<script setup lang="ts">
export interface Fact {
  name: string;
  value: string | null;
  /** The address of a screen of the console. */
  link?: string | undefined;
}

defineProps<{ facts: Fact[] }>();
</script>

<template>
  <dl>
    <template
      v-for="fact in facts"
      :key="fact.name"
    >
      <dt>{{ fact.name }}</dt>
      <dd>
        <a
          v-if="fact.link && fact.value"
          :href="fact.link"
        >{{ fact.value }}</a>
        <template v-else>
          {{ fact.value ?? '—' }}
        </template>
      </dd>
    </template>
  </dl>
</template>
