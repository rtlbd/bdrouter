<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { ref, watch } from 'vue';
import FactList from '../components/FactList.vue';
import ProblemNote from '../components/ProblemNote.vue';
import { useAction } from '../lib/action';
import { staffRoles, staffStatuses } from '../lib/contract';
import { formatTime, yesNo } from '../lib/format';
import { useItem } from '../lib/list';
import { api, isMe, send } from '../lib/session';

const { id } = defineProps<{ id: string }>();

const { value: user, action: loading } = useItem(() =>
  send(api.GET('/admin/v1/staff/{id}', { params: { path: { id } } })),
);

const role = ref<Schemas['StaffRole']>('readonly');
const status = ref<Schemas['StaffStatus']>('active');
const outcome = ref('');

watch(user, (loaded) => {
  if (loaded) {
    role.value = loaded.role;
    status.value = loaded.status;
  }
});

const save = useAction(async () => {
  outcome.value = '';
  const body = {
    ...(role.value === user.value?.role ? {} : { role: role.value }),
    ...(status.value === user.value?.status ? {} : { status: status.value }),
  };
  if (Object.keys(body).length === 0) {
    outcome.value = 'There is nothing to change.';
    return;
  }
  user.value = await send(api.PATCH('/admin/v1/staff/{id}', { params: { path: { id } }, body }));
  outcome.value = 'The account is changed, and its sessions are signed out.';
});
</script>

<template>
  <h1 tabindex="-1">
    Staff user
  </h1>
  <ProblemNote :refusal="loading.refusal" />
  <template v-if="user">
    <FactList
      :facts="[
        { name: 'Email address', value: user.email + (isMe(user.id) ? ' (you)' : '') },
        { name: 'Role', value: user.role },
        { name: 'Status', value: user.status },
        { name: 'Second factor', value: yesNo(user.totp_confirmed) },
        { name: 'Last sign-in', value: formatTime(user.last_login_at) },
        { name: 'Created', value: formatTime(user.created_at) },
        { name: 'Changed', value: formatTime(user.updated_at) },
        { name: 'Id', value: user.id },
      ]"
    />
    <h2>Change the access</h2>
    <form @submit.prevent="save.start">
      <p>
        A change signs the staff user out everywhere, and the account takes no part in approvals for
        7 days. For 7 days after an account was disabled nobody approves an own request either.
      </p>
      <label for="role">Role</label>
      <select
        id="role"
        v-model="role"
      >
        <option
          v-for="choice in staffRoles"
          :key="choice"
        >
          {{ choice }}
        </option>
      </select>
      <label for="status">Status</label>
      <select
        id="status"
        v-model="status"
      >
        <option
          v-for="choice in staffStatuses"
          :key="choice"
        >
          {{ choice }}
        </option>
      </select>
      <ProblemNote :refusal="save.refusal" />
      <p role="status">
        {{ outcome }}
      </p>
      <button
        type="submit"
        :aria-busy="save.busy"
      >
        Save the changes
      </button>
    </form>
  </template>
</template>
