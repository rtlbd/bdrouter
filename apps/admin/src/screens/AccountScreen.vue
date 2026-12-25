<script setup lang="ts">
import { ref } from 'vue';
import FactList from '../components/FactList.vue';
import ListTable from '../components/ListTable.vue';
import ProblemNote from '../components/ProblemNote.vue';
import ShownOnce from '../components/ShownOnce.vue';
import { useAction, useIntention } from '../lib/action';
import { formatTime } from '../lib/format';
import { useList } from '../lib/list';
import { api, asRefusal, dismissNotice, type Me, send, signedOutHere } from '../lib/session';

defineProps<{ me: Me; notice: string }>();

// Password

const current = ref('');
const next = ref('');
const repeated = ref('');
const outcome = ref('');

const changePassword = useAction(async () => {
  outcome.value = '';
  if (next.value !== repeated.value) {
    outcome.value = 'The two new passwords differ. Nothing was changed.';
    return;
  }
  await send(
    api.POST('/admin/v1/auth/password/change', {
      body: { current_password: current.value, new_password: next.value },
    }),
  );
  current.value = next.value = repeated.value = '';
  outcome.value = 'The password is changed, and every other session is signed out.';
  await sessions.reload();
});

// Recovery codes

const password = ref('');
const code = ref('');
const codes = ref<string[]>([]);
const codesAreGone = ref(false);
const intention = useIntention();

const createCodes = useAction(async () => {
  codesAreGone.value = false;
  const entered = code.value.trim();
  const body = { current_password: password.value, ...(entered === '' ? {} : { code: entered }) };
  try {
    const answer = await send(
      api.POST('/admin/v1/auth/mfa/recovery-codes', { params: { header: intention.header(body) }, body }),
    );
    codes.value = answer.recovery_codes;
    dismissNotice();
  } catch (error) {
    if (asRefusal(error).code !== 'idempotency_replay') {
      throw error;
    }
    codesAreGone.value = true;
  }
  intention.done();
  password.value = code.value = '';
});

// Sessions

const sessions = useList((page) => send(api.GET('/admin/v1/auth/sessions', { params: { query: page } })));

const revoke = useAction(async (id: string, isCurrent: boolean) => {
  await send(api.DELETE('/admin/v1/auth/sessions/{id}', { params: { path: { id } } }));
  if (isCurrent) {
    signedOutHere();
  } else {
    await sessions.reload();
  }
});
</script>

<template>
  <h1 tabindex="-1">
    Your account
  </h1>
  <p
    v-if="notice"
    class="notice"
    role="status"
  >
    {{ notice }}
  </p>
  <FactList
    :facts="[
      { name: 'Email address', value: me.email },
      { name: 'Role', value: me.role },
      { name: 'Last sign-in', value: formatTime(me.last_login_at) },
      { name: 'Permissions', value: me.permissions.join(', ') },
    ]"
  />

  <h2>Recovery codes</h2>
  <ShownOnce
    v-if="codes.length > 0"
    name="The set of recovery codes"
    :secret="codes.join('\n')"
    @stored="codes = []"
  />
  <form
    v-else
    @submit.prevent="createCodes.start"
  >
    <p>
      Each code replaces the authenticator app once. A new set makes the previous one invalid.
    </p>
    <p
      v-if="codesAreGone"
      class="notice"
      role="status"
    >
      A set was created, but its answer was lost. Create another one, which replaces it.
    </p>
    <label for="codes-password">Password</label>
    <input
      id="codes-password"
      v-model="password"
      type="password"
      autocomplete="current-password"
      required
      maxlength="128"
    >
    <label for="codes-code">Code of the authenticator app</label>
    <input
      id="codes-code"
      v-model="code"
      inputmode="numeric"
      autocomplete="one-time-code"
      pattern="[0-9]{6}"
      title="6 digits"
      aria-describedby="codes-hint"
    >
    <p
      id="codes-hint"
      class="hint"
    >
      Only needed when you signed in more than 10 minutes ago.
    </p>
    <ProblemNote :refusal="createCodes.refusal" />
    <button
      type="submit"
      :aria-busy="createCodes.busy"
    >
      Create recovery codes
    </button>
  </form>

  <h2>Password</h2>
  <form @submit.prevent="changePassword.start">
    <input
      type="text"
      :value="me.email"
      autocomplete="username"
      hidden
      readonly
    >
    <label for="current">Current password</label>
    <input
      id="current"
      v-model="current"
      type="password"
      autocomplete="current-password"
      required
      maxlength="128"
    >
    <label for="next">New password</label>
    <input
      id="next"
      v-model="next"
      type="password"
      autocomplete="new-password"
      required
      minlength="12"
      maxlength="128"
      aria-describedby="next-hint"
    >
    <p
      id="next-hint"
      class="hint"
    >
      From 12 to 128 characters.
    </p>
    <label for="repeated">New password again</label>
    <input
      id="repeated"
      v-model="repeated"
      type="password"
      autocomplete="new-password"
      required
      maxlength="128"
    >
    <ProblemNote :refusal="changePassword.refusal" />
    <p role="status">
      {{ outcome }}
    </p>
    <button
      type="submit"
      :aria-busy="changePassword.busy"
    >
      Change the password
    </button>
  </form>

  <h2>Sessions</h2>
  <ProblemNote :refusal="revoke.refusal" />
  <ListTable
    v-slot="{ row }"
    :list="sessions"
    caption="Your active sessions"
    :columns="['Signed in', 'Last seen', 'Ends', 'Address', 'Browser', 'Action']"
  >
    <td class="time">
      {{ formatTime(row.created_at) }}
    </td>
    <td class="time">
      {{ formatTime(row.last_seen_at) }}
    </td>
    <td class="time">
      {{ formatTime(row.expires_at) }}
    </td>
    <td>{{ row.ip ?? '—' }}</td>
    <td>{{ row.user_agent ?? '—' }}</td>
    <td>
      <button
        type="button"
        class="quiet"
        :aria-busy="revoke.busy"
        @click="revoke.start(row.id, row.current)"
      >
        {{ row.current ? 'Sign out (this session)' : 'Revoke' }}
      </button>
    </td>
  </ListTable>
</template>
