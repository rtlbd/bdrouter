<script setup lang="ts">
import type { Query, Schemas } from '@bdrouter/api-client/admin';
import { reactive, ref } from 'vue';
import ChoiceField from '../components/ChoiceField.vue';
import FilterForm from '../components/FilterForm.vue';
import ListTable from '../components/ListTable.vue';
import ProblemNote from '../components/ProblemNote.vue';
import TextField from '../components/TextField.vue';
import { useAction, useIntention } from '../lib/action';
import { providerKinds, providerStatuses } from '../lib/contract';
import { formatTime } from '../lib/format';
import { useFilters, useList } from '../lib/list';
import { href } from '../lib/router';
import { api, may, Refusal, send } from '../lib/session';

const filters = useFilters<Query<'/admin/v1/providers'>>([
  { name: 'status', label: 'Status', choices: providerStatuses },
]);
const list = useList((page) =>
  send(api.GET('/admin/v1/providers', { params: { query: { ...filters.query(), ...page } } })),
);

const empty = { slug: '', display_name: '', gateway_provider_name: '', again: '', kind: '' };
const form = reactive({ ...empty });
const created = ref<Schemas['Provider']>();
const intention = useIntention();

const create = useAction(async () => {
  created.value = undefined;
  const { again, kind, ...texts } = form;
  if (again !== texts.gateway_provider_name) {
    throw new Refusal({
      code: 'differs',
      title: 'Nothing was sent.',
      detail: 'The two names of the provider in the gateway differ. The name cannot be corrected later.',
    });
  }
  const body = { ...texts, kind: kind as Schemas['ProviderKind'] };
  created.value = await send(
    api.POST('/admin/v1/providers', { params: { header: intention.header(body) }, body }),
  );
  intention.done();
  Object.assign(form, empty);
  await list.reload();
});
</script>

<template>
  <h1 tabindex="-1">
    Providers
  </h1>
  <FilterForm
    :fields="filters.fields"
    :values="filters.values"
    @apply="(values) => { filters.set(values); void list.reload(); }"
  />
  <ListTable
    v-slot="{ row }"
    :list="list"
    caption="Providers"
    :columns="['Slug', 'Name', 'Name in the gateway', 'Kind', 'Status', 'Created']"
  >
    <td><a :href="href(`providers/${row.id}`)">{{ row.slug }}</a></td>
    <td>{{ row.display_name }}</td>
    <td>{{ row.gateway_provider_name }}</td>
    <td>{{ row.kind }}</td>
    <td>{{ row.status }}</td>
    <td class="time">
      {{ formatTime(row.created_at) }}
    </td>
  </ListTable>

  <template v-if="may('catalog.edit')">
    <h2>New provider</h2>
    <form @submit.prevent="create.start">
      <p>
        Describes a provider that the configuration of the gateway declares. Nothing here changes the
        gateway, and the key of a provider never belongs here.
      </p>
      <TextField
        v-model="form.slug"
        label="Slug"
        hint="Public, and fixed for good: small letters, digits, - and _."
        required
        pattern="[a-z0-9][a-z0-9_\-]{0,63}"
        :maxlength="64"
      />
      <TextField
        v-model="form.display_name"
        label="Name"
        hint="Public."
        required
        :maxlength="100"
      />
      <TextField
        v-model="form.gateway_provider_name"
        label="Name in the gateway"
        hint="Exactly as in the configuration of the gateway. It stays: another provider of the gateway is another provider here."
        required
        pattern="[a-z0-9][a-z0-9_\-]{0,63}"
        :maxlength="64"
      />
      <TextField
        v-model="form.again"
        label="Name in the gateway, once more"
        required
        :maxlength="64"
      />
      <ChoiceField
        v-model="form.kind"
        label="Kind"
        :choices="providerKinds"
        hint="builtin: the gateway knows the provider by itself. custom: by its configuration."
      />
      <ProblemNote :refusal="create.refusal" />
      <p
        v-if="created"
        role="status"
      >
        <a :href="href(`providers/${created.id}`)">{{ created.slug }}</a> was created.
      </p>
      <button
        type="submit"
        :aria-busy="create.busy"
      >
        Create the provider
      </button>
    </form>
  </template>
</template>
