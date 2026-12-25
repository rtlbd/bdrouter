<script setup lang="ts">
import type { Query, Schemas } from '@bdrouter/api-client/admin';
import { ref } from 'vue';
import FilterForm from '../components/FilterForm.vue';
import ListTable from '../components/ListTable.vue';
import ProblemNote from '../components/ProblemNote.vue';
import ShownOnce from '../components/ShownOnce.vue';
import { useAction, useIntention } from '../lib/action';
import { staffRoles, staffStatuses } from '../lib/contract';
import { formatTime, yesNo } from '../lib/format';
import { useFilters, useList } from '../lib/list';
import { href } from '../lib/router';
import { api, asRefusal, send } from '../lib/session';

const filters = useFilters<Query<'/admin/v1/staff'>>([
  { name: 'role', label: 'Role', choices: staffRoles },
  { name: 'status', label: 'Status', choices: staffStatuses },
]);
const list = useList((page) =>
  send(api.GET('/admin/v1/staff', { params: { query: { ...filters.query(), ...page } } })),
);

const email = ref('');
const role = ref<Schemas['StaffRole']>('readonly');
const created = ref<Schemas['StaffUserWithPassword']>();
/** The id of an account whose first password was lost with the first answer. */
const withoutPassword = ref('');
const intention = useIntention();

const create = useAction(async () => {
  created.value = undefined;
  withoutPassword.value = '';
  const body = { email: email.value.trim(), role: role.value };
  try {
    created.value = await send(
      api.POST('/admin/v1/staff', { params: { header: intention.header(body) }, body }),
    );
  } catch (error) {
    const refusal = asRefusal(error);
    if (refusal.code !== 'idempotency_replay') {
      throw error;
    }
    withoutPassword.value = refusal.resourceId;
  }
  intention.done();
  email.value = '';
  await list.reload();
});
</script>

<template>
  <h1 tabindex="-1">
    Staff
  </h1>
  <FilterForm
    :fields="filters.fields"
    :values="filters.values"
    @apply="(values) => { filters.set(values); void list.reload(); }"
  />
  <ListTable
    v-slot="{ row }"
    :list="list"
    caption="Staff users"
    :columns="['Email address', 'Role', 'Status', 'Second factor', 'Last sign-in', 'Created']"
  >
    <td><a :href="href(`staff/${row.id}`)">{{ row.email }}</a></td>
    <td>{{ row.role }}</td>
    <td>{{ row.status }}</td>
    <td>{{ yesNo(row.totp_confirmed) }}</td>
    <td class="time">
      {{ formatTime(row.last_login_at) }}
    </td>
    <td class="time">
      {{ formatTime(row.created_at) }}
    </td>
  </ListTable>

  <h2>New staff user</h2>
  <ShownOnce
    v-if="created"
    :name="`The first password of ${created.email}`"
    :secret="created.initial_password"
    @stored="created = undefined"
  />
  <p
    v-if="withoutPassword"
    class="notice"
    role="status"
  >
    <a :href="href(`staff/${withoutPassword}`)">The account</a> was created, but the answer with its first password
    was lost. An operator can set another one with <code>bdrouter staff reset-password</code>.
  </p>
  <form @submit.prevent="create.start">
    <p>
      The account gets a generated password, which you hand over. For 7 days it takes no part in
      approvals.
    </p>
    <label for="email">Email address</label>
    <input
      id="email"
      v-model="email"
      type="email"
      autocomplete="off"
      required
      maxlength="254"
    >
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
    <ProblemNote :refusal="create.refusal" />
    <button
      type="submit"
      :aria-busy="create.busy"
    >
      Create the account
    </button>
  </form>
</template>
