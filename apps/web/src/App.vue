<script setup lang="ts">
defineProps<{
  /** Origin of the Management API, or an empty string for the origin of this page. */
  apiBaseUrl: string;
}>();
</script>

<template>
  <main>
    <h1>BDRouter Console</h1>
    <p>This is a development skeleton. It has no features yet.</p>
    <p>The customer console and the public model catalog will be built here.</p>
    <dl>
      <dt>Management API</dt>
      <dd>{{ apiBaseUrl || 'Same origin as this page' }}</dd>
    </dl>
    <p>This address is a setting. The page does not contact the API.</p>
  </main>
</template>

<style scoped>
main {
  max-width: 36rem;
  margin: 0 auto;
  padding: 3rem 1.5rem;
}

dt {
  font-weight: 600;
}

dd {
  margin: 0;
  overflow-wrap: anywhere;
}
</style>
