<script setup lang="ts">
import type { Refusal } from '../lib/session';

defineProps<{ refusal: Refusal | undefined }>();
</script>

<template>
  <div
    v-if="refusal"
    class="problem"
    role="alert"
  >
    <p><strong>{{ refusal.message }}</strong> {{ refusal.detail }}</p>
    <ul v-if="refusal.errors.length > 0">
      <li
        v-for="error in refusal.errors"
        :key="error.field + error.message"
      >
        <code v-if="error.field">{{ error.field }}</code> {{ error.message }}
      </li>
    </ul>
    <p v-if="refusal.retryAfter > 0">
      Try again in {{ refusal.retryAfter }} s.
    </p>
    <p
      v-if="refusal.requestId"
      class="hint"
    >
      Request id: <code>{{ refusal.requestId }}</code>
    </p>
  </div>
</template>
