<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import FactList from '../components/FactList.vue';
import ProblemNote from '../components/ProblemNote.vue';
import StatusForm from '../components/StatusForm.vue';
import ThingLink from '../components/ThingLink.vue';
import { formatTime, yesNo } from '../lib/format';
import { useItem } from '../lib/list';
import { api, may, send } from '../lib/session';

const { id } = defineProps<{ id: string }>();

const { value: user, action: loading } = useItem(() =>
  send(api.GET('/admin/v1/users/{id}', { params: { path: { id } } })),
);

async function changeStatus(body: Schemas['SetStatusRequest']) {
  const changed = await send(
    api.PUT('/admin/v1/users/{id}/status', { params: { path: { id } }, body }),
  );
  if (user.value) {
    user.value = { ...user.value, ...changed };
  }
}
</script>

<template>
  <h1 tabindex="-1">
    User
  </h1>
  <ProblemNote :refusal="loading.refusal" />
  <template v-if="user">
    <FactList
      :facts="[
        { name: 'Email address', value: user.email },
        { name: 'Verified', value: formatTime(user.email_verified_at) },
        { name: 'Name', value: user.display_name },
        { name: 'Status', value: user.status },
        { name: 'Second factor', value: yesNo(user.mfa_enabled) },
        { name: 'Last sign-in', value: formatTime(user.last_login_at) },
        { name: 'Created', value: formatTime(user.created_at) },
        { name: 'Id', value: user.id },
      ]"
    />
    <h2>Organizations</h2>
    <ul>
      <li
        v-for="org in user.organizations"
        :key="org.id"
      >
        <ThingLink
          :id="org.id"
          type="organization"
          :name="org.name"
        />
        ({{ org.role }}, {{ org.type }}, {{ org.status }})
      </li>
    </ul>
    <template v-if="may('users.disable') && user.status !== 'deleted'">
      <h2>{{ user.status === 'active' ? 'Suspend' : 'Reactivate' }}</h2>
      <StatusForm
        what="the user"
        :status="user.status"
        effect="Suspending signs the user out everywhere. The API keys belong to the organization and keep working; suspending the organization stops them."
        :change="changeStatus"
      />
    </template>
  </template>
</template>
