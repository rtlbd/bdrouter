<script setup lang="ts">
import ThingLink from './ThingLink.vue';

/** What a change has stopped, by its answer. */
defineProps<{ routes: string[] }>();
</script>

<template>
  <div
    v-if="routes.length > 0"
    class="notice"
    role="status"
  >
    <p>The change stopped {{ routes.length === 1 ? 'this route' : 'these routes' }}:</p>
    <ul>
      <li
        v-for="route in routes"
        :key="route"
      >
        <ThingLink
          :id="route"
          type="model_route"
        />
      </li>
    </ul>
  </div>
</template>
