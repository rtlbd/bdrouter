<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { computed, ref } from 'vue';
import ProblemNote from '../components/ProblemNote.vue';
import { useAction, useIntention } from '../lib/action';
import { api, asRefusal, confirmFactor, logout, send } from '../lib/session';

const enrolment = ref<Schemas['TotpEnrollment']>();
const secretIsGone = ref(false);
const code = ref('');
const intention = useIntention();

const readable = computed(() => enrolment.value?.secret.match(/.{1,4}/g)?.join(' ') ?? '');

const enroll = useAction(async () => {
  try {
    enrolment.value = await send(
      api.POST('/admin/v1/auth/mfa/totp/enroll', { params: { header: intention.header() } }),
    );
    secretIsGone.value = false;
    intention.done();
  } catch (error) {
    if (asRefusal(error).code !== 'idempotency_replay') {
      throw error;
    }
    // The first answer was lost, and the secret with it. A new one replaces it.
    secretIsGone.value = true;
    intention.done();
  }
});

const confirm = useAction(async () => {
  const entered = code.value.trim();
  code.value = '';
  await confirmFactor(entered);
});
const cancel = useAction(logout);
</script>

<template>
  <h1 tabindex="-1">
    Set up the second factor
  </h1>
  <p>
    Every staff account needs an authenticator app. The sign-in has to be completed within
    10 minutes.
  </p>
  <p
    v-if="secretIsGone"
    class="notice"
    role="status"
  >
    A secret was created, but its answer was lost. Create a new one, which replaces it.
  </p>
  <template v-if="enrolment">
    <ol>
      <li>
        <p>Add an account with this secret to the app: time-based, 6 digits. It is shown only now.</p>
        <pre>{{ readable }}</pre>
        <details>
          <summary>The same as an address, for apps that take one</summary>
          <pre>{{ enrolment.otpauth_uri }}</pre>
        </details>
      </li>
      <li>Enter the code that the app shows.</li>
    </ol>
    <form @submit.prevent="confirm.start">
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
      <ProblemNote :refusal="confirm.refusal" />
      <button
        type="submit"
        :aria-busy="confirm.busy"
      >
        Confirm and sign in
      </button>
    </form>
  </template>
  <ProblemNote :refusal="enroll.refusal ?? cancel.refusal" />
  <div class="buttons">
    <button
      type="button"
      :class="{ quiet: enrolment }"
      :aria-busy="enroll.busy"
      @click="enroll.start"
    >
      {{ enrolment ? 'Create another secret' : 'Create the secret' }}
    </button>
    <button
      type="button"
      class="quiet"
      @click="cancel.start"
    >
      Cancel
    </button>
  </div>
</template>
