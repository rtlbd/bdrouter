<script setup lang="ts">
import type { Query, Schemas } from '@bdrouter/api-client/admin';
import { computed, reactive, ref } from 'vue';
import ChoiceField from '../components/ChoiceField.vue';
import FilterForm from '../components/FilterForm.vue';
import ProblemNote from '../components/ProblemNote.vue';
import RouteTable from '../components/RouteTable.vue';
import { useAction, useIntention } from '../lib/action';
import { routeStatuses } from '../lib/contract';
import { readAll, useFilters, useItem, useList } from '../lib/list';
import { href, route as address } from '../lib/router';
import { api, may, send } from '../lib/session';

const filters = useFilters<Query<'/admin/v1/routes'>>([
  { name: 'model_id', label: 'Model id' },
  { name: 'provider_model_id', label: 'Provider model id' },
  { name: 'status', label: 'Status', choices: routeStatuses },
]);
const list = useList((page) =>
  send(api.GET('/admin/v1/routes', { params: { query: { ...filters.query(), ...page } } })),
);

const { value: catalog, action: reading } = useItem(async () => {
  if (!may('catalog.edit')) {
    return { models: [], providerModels: [] };
  }
  const [models, providerModels] = await Promise.all([
    readAll((page) => send(api.GET('/admin/v1/models', { params: { query: page } }))),
    readAll((page) => send(api.GET('/admin/v1/provider-models', { params: { query: page } }))),
  ]);
  return { models, providerModels };
});

const { query } = address.value;
const form = reactive({
  model_id: query.get('model_id') ?? '',
  provider_model_id: query.get('provider_model_id') ?? '',
});
const chosen = computed(() => catalog.value?.models.find((model) => model.id === form.model_id));
const models = computed(() => (catalog.value?.models ?? []).map(({ id, slug }) => ({ value: id, text: slug })));
const providerModels = computed(() =>
  (catalog.value?.providerModels ?? [])
    .filter((pm) => chosen.value === undefined || pm.modality === chosen.value.modality)
    .map((pm) => ({ value: pm.id, text: `${pm.provider_slug} ${pm.upstream_model_id}` })),
);

const created = ref<Schemas['Route']>();
const intention = useIntention();

const create = useAction(async () => {
  created.value = undefined;
  const body = { ...form };
  created.value = await send(api.POST('/admin/v1/routes', { params: { header: intention.header(body) }, body }));
  intention.done();
  form.provider_model_id = '';
  await list.reload();
});
</script>

<template>
  <h1 tabindex="-1">
    Routes
  </h1>
  <FilterForm
    :fields="filters.fields"
    :values="filters.values"
    @apply="(values) => { filters.set(values); void list.reload(); }"
  />
  <RouteTable :list="list" />

  <template v-if="may('catalog.edit')">
    <h2>New route</h2>
    <form @submit.prevent="create.start">
      <p>
        Serves a model with a model of a provider, through the managed profile of the gateway. The target never
        changes: another target is another route.
      </p>
      <p class="notice">
        Make the route before the price of its model is requested. A model that has a price already needs that price
        requested again, also unchanged, and approved by two people, before the new route can start.
      </p>
      <ProblemNote :refusal="reading.refusal" />
      <ChoiceField
        v-model="form.model_id"
        label="Model"
        :choices="models"
      />
      <ChoiceField
        v-model="form.provider_model_id"
        label="Provider model"
        :choices="providerModels"
        :hint="chosen ? `Those of the modality ${chosen.modality}.` : ''"
      />
      <ProblemNote :refusal="create.refusal" />
      <p
        v-if="created"
        role="status"
      >
        <a :href="href(`routes/${created.id}`)">The route</a> was created. It is disabled until somebody probes and
        activates it.
      </p>
      <button
        type="submit"
        :aria-busy="create.busy"
      >
        Create the route
      </button>
    </form>
  </template>
</template>
