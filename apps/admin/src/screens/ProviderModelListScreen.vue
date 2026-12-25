<script setup lang="ts">
import type { Query, Schemas } from '@bdrouter/api-client/admin';
import { computed, reactive, ref } from 'vue';
import CapabilityFields from '../components/CapabilityFields.vue';
import ChoiceField from '../components/ChoiceField.vue';
import FilterForm from '../components/FilterForm.vue';
import LimitFields from '../components/LimitFields.vue';
import ListTable from '../components/ListTable.vue';
import ProblemNote from '../components/ProblemNote.vue';
import TextField from '../components/TextField.vue';
import { useAction, useIntention } from '../lib/action';
import { capabilitiesOf, entered } from '../lib/capabilities';
import { modalities, providerModelStatuses } from '../lib/contract';
import { formatCount, yesNo } from '../lib/format';
import { enteredLimits, limitsOf } from '../lib/limits';
import { readAll, useFilters, useItem, useList } from '../lib/list';
import { href, route } from '../lib/router';
import { api, may, send } from '../lib/session';

const filters = useFilters<Query<'/admin/v1/provider-models'>>([
  { name: 'provider_id', label: 'Provider id' },
  { name: 'modality', label: 'Modality', choices: modalities },
  { name: 'status', label: 'Status', choices: providerModelStatuses },
]);
const list = useList((page) =>
  send(api.GET('/admin/v1/provider-models', { params: { query: { ...filters.query(), ...page } } })),
);

const { value: providers, action: reading } = useItem(() =>
  may('catalog.edit')
    ? readAll((page) => send(api.GET('/admin/v1/providers', { params: { query: page } })))
    : Promise.resolve([]),
);
const choices = computed(() => (providers.value ?? []).map(({ id, slug }) => ({ value: id, text: slug })));

const empty = () => ({
  provider_id: route.value.query.get('provider_id') ?? '',
  upstream_model_id: '',
  limits: enteredLimits(),
  capabilities: entered(),
});
const form = reactive(empty());
const created = ref<Schemas['ProviderModel']>();
const intention = useIntention();

const create = useAction(async () => {
  created.value = undefined;
  const body = {
    provider_id: form.provider_id,
    upstream_model_id: form.upstream_model_id,
    ...limitsOf(form.limits),
    capabilities: capabilitiesOf(form.capabilities),
  };
  created.value = await send(
    api.POST('/admin/v1/provider-models', { params: { header: intention.header(body) }, body }),
  );
  intention.done();
  Object.assign(form, empty());
  await list.reload();
});
</script>

<template>
  <h1 tabindex="-1">
    Provider models
  </h1>
  <FilterForm
    :fields="filters.fields"
    :values="filters.values"
    @apply="(values) => { filters.set(values); void list.reload(); }"
  />
  <ListTable
    v-slot="{ row }"
    :list="list"
    caption="Provider models"
    :columns="['Model at the provider', 'Provider', 'Modality', 'Most output', 'Usage', 'Cap verified', 'Status']"
  >
    <td><a :href="href(`provider-models/${row.id}`)">{{ row.upstream_model_id }}</a></td>
    <td>{{ row.provider_slug }}</td>
    <td>{{ row.modality }}</td>
    <td class="number">
      {{ formatCount(row.max_output_tokens) }}
    </td>
    <td>{{ row.usage_reliability }}</td>
    <td>{{ yesNo(row.cap_verified) }}</td>
    <td>{{ row.status }}</td>
  </ListTable>

  <template v-if="may('catalog.edit')">
    <h2>New provider model</h2>
    <form @submit.prevent="create.start">
      <p>
        One model of one provider, with the facts that bound a request and its price. It starts as not
        verified.
      </p>
      <ProblemNote :refusal="reading.refusal" />
      <ChoiceField
        v-model="form.provider_id"
        label="Provider"
        :choices="choices"
      />
      <TextField
        v-model="form.upstream_model_id"
        label="Model at the provider"
        hint="Exactly the name that the provider uses. It cannot change later."
        required
        pattern="[!-~]+"
        :maxlength="200"
      />
      <LimitFields v-model="form.limits" />
      <CapabilityFields v-model="form.capabilities" />
      <ProblemNote :refusal="create.refusal" />
      <p
        v-if="created"
        role="status"
      >
        <a :href="href(`provider-models/${created.id}`)">{{ created.upstream_model_id }}</a> was created. It has to be
        verified before a route can use it.
      </p>
      <button
        type="submit"
        :aria-busy="create.busy"
      >
        Create the provider model
      </button>
    </form>
  </template>
</template>
