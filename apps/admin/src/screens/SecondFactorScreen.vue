<script setup lang="ts">
import { ref } from 'vue';
import ProblemNote from '../components/ProblemNote.vue';
import { useAction } from '../lib/action';
import { completeLogin, logout } from '../lib/session';

const recovery = ref(false);
const code = ref('');

const action = useAction(async () => {
  const entered = code.value.trim();
  code.value = ''; // each code works once, and a wrong one is of no use
  await completeLogin(recovery.value ? { recovery_code: entered } : { code: entered });
});
const cancel = useAction(logout);

function change() {
  recovery.value = !recovery.value;
  code.value = '';
}
</script>

<template>
  <h1 tabindex="-1">
    Second factor
  </h1>
  <form @submit.prevent="action.start">
    <template v-if="recovery">
      <label for="code">Recovery code</label>
      <input
        id="code"
        v-model="code"
        autocomplete="off"
        spellcheck="false"
        required
        maxlength="64"
      >
    </template>
    <template v-else>
      <label for="code">Code of the authenticator app</label>
      <input
        id="code"
        v-model="code"
        inputmode="numeric"
        autocomplete="one-time-code"
        required
        pattern="[0-9]{6}"
        title="6 digits"
      >
    </template>
    <p class="hint">
      The sign-in has to be completed within 10 minutes.
    </p>
    <ProblemNote :refusal="action.refusal ?? cancel.refusal" />
    <div class="buttons">
      <button
        type="submit"
        :aria-busy="action.busy"
      >
        Sign in
      </button>
      <button
        type="button"
        class="quiet"
        @click="change"
      >
        {{ recovery ? 'Use the app' : 'Use a recovery code' }}
      </button>
      <button
        type="button"
        class="quiet"
        @click="cancel.start"
      >
        Cancel
      </button>
    </div>
  </form>
</template>
