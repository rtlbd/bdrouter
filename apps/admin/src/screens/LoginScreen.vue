<script setup lang="ts">
import { ref } from 'vue';
import ProblemNote from '../components/ProblemNote.vue';
import { useAction } from '../lib/action';
import { login } from '../lib/session';

defineProps<{ notice: string }>();

const email = ref('');
const password = ref('');
const action = useAction(() => login({ email: email.value, password: password.value }));
</script>

<template>
  <h1 tabindex="-1">
    BDRouter Staff
  </h1>
  <p
    v-if="notice"
    class="notice"
    role="status"
  >
    {{ notice }}
  </p>
  <form @submit.prevent="action.start">
    <label for="email">Email address</label>
    <input
      id="email"
      v-model="email"
      type="email"
      autocomplete="username"
      required
      maxlength="254"
    >
    <label for="password">Password</label>
    <input
      id="password"
      v-model="password"
      type="password"
      autocomplete="current-password"
      required
      maxlength="128"
    >
    <ProblemNote :refusal="action.refusal" />
    <button
      type="submit"
      :aria-busy="action.busy"
    >
      Continue
    </button>
  </form>
  <p class="hint">
    A forgotten password is reset by an operator with <code>bdrouter staff reset-password</code>.
  </p>
</template>
