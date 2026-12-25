<script setup lang="ts">
import type { Query, Schemas } from '@bdrouter/api-client/admin';
import { computed, ref, watch } from 'vue';
import AmountFields from '../components/AmountFields.vue';
import ChoiceField from '../components/ChoiceField.vue';
import FilterForm from '../components/FilterForm.vue';
import ListTable from '../components/ListTable.vue';
import ProblemNote from '../components/ProblemNote.vue';
import RequestVersion from '../components/RequestVersion.vue';
import TextField from '../components/TextField.vue';
import ThingLink from '../components/ThingLink.vue';
import VersionCells from '../components/VersionCells.vue';
import WithdrawPlan from '../components/WithdrawPlan.vue';
import { formatDecimal } from '../lib/format';
import { readAll, useFilters, useItem, useList } from '../lib/list';
import { amounts, amountsOf, amountTitles, enteredAmounts, usePresent, useWithdrawal } from '../lib/prices';
import { route } from '../lib/router';
import { api, may, send } from '../lib/session';

const filters = useFilters<Query<'/admin/v1/provider-prices'>>([
  { name: 'provider_model_id', label: 'Provider model id' },
  { name: 'at', label: 'In force at', time: true },
  { name: 'approval_request_id', label: 'Approval id' },
]);
const read = (query: Query<'/admin/v1/provider-prices'>) => send(api.GET('/admin/v1/provider-prices', { params: { query } }));
const list = useList((page) => read({ ...filters.query(), ...page }));

/** The versions have the id of the provider model only. */
const { value: models, action: reading } = useItem(() =>
  readAll((page) => send(api.GET('/admin/v1/provider-models', { params: { query: page } }))),
);
const nameOf = (model: Schemas['ProviderModel']) => `${model.provider_slug} ${model.upstream_model_id}`;
const names = computed(() => new Map((models.value ?? []).map((model) => [model.id, nameOf(model)])));
const choices = computed(() => (models.value ?? []).map((model) => ({ value: model.id, text: nameOf(model) })));

const subject = ref(route.value.query.get('provider_model_id') ?? '');
const form = ref(enteredAmounts());
const source = ref('');
const present = usePresent((id) => read({ provider_model_id: id, limit: 200 }));
watch(subject, (id) => may('prices.request') && present.read(id), { immediate: true });

const values = () => ({ provider_model_id: subject.value, ...amountsOf(form.value), source: source.value });

const { plan: withdrawing, outcome, open: openWithdrawal, close: closeWithdrawal } = useWithdrawal<Schemas['ProviderPrice']>();
async function changed() {
  await Promise.all([list.reload(), present.read(subject.value)]);
}
</script>

<template>
  <h1
    ref="heading"
    tabindex="-1"
  >
    Provider prices
  </h1>
  <p>What the providers charge BDRouter, in USD. Staff only.</p>
  <p
    ref="status"
    role="status"
    tabindex="-1"
  >
    {{ outcome }}
  </p>
  <WithdrawPlan
    v-if="withdrawing"
    :key="withdrawing.id"
    :version="withdrawing"
    :withdraw="async (body, header) => {
      if (withdrawing) {
        await send(api.POST('/admin/v1/provider-prices/{id}/withdraw', { params: { path: { id: withdrawing.id }, header }, body }));
        await changed();
      }
    }"
    @close="closeWithdrawal"
  />
  <FilterForm
    :fields="filters.fields"
    :values="filters.values"
    @apply="(values) => { filters.set(values); void list.reload(); }"
  />
  <ProblemNote :refusal="reading.refusal" />
  <ListTable
    v-slot="{ row }"
    :list="list"
    caption="Versions of the provider prices"
    :columns="['Provider model', ...amountTitles, 'Source', 'Status', 'Begins', 'Ends', 'Approval']"
  >
    <td>
      <ThingLink
        :id="row.provider_model_id"
        type="provider_model"
        :name="names.get(row.provider_model_id)"
      />
    </td>
    <td
      v-for="amount in amounts"
      :key="amount.name"
      class="number"
    >
      {{ formatDecimal(row[amount.name]) }}
    </td>
    <td>{{ row.source }}</td>
    <VersionCells
      :version="row"
      :locked="withdrawing !== undefined"
      @withdraw="openWithdrawal(row)"
    />
  </ListTable>

  <template v-if="may('prices.request')">
    <h2>Request a provider price</h2>
    <ProblemNote :refusal="present.refusal" />
    <RequestVersion
      most="90 days"
      :planned="present.planned"
      :values="values"
      :send="(more, header) => send(api.POST('/admin/v1/provider-prices', { params: { header }, body: { ...values(), ...more } }))"
      @requested="changed"
    >
      <ChoiceField
        v-model="subject"
        label="Provider model"
        :choices="choices"
      />
      <p v-if="present.of && !present.inForce">
        No price is in force. The first one needs a second person.
      </p>
      <button
        v-if="present.inForce"
        type="button"
        class="quiet"
        @click="form = enteredAmounts(present.inForce); source = present.inForce.source"
      >
        Fill in the values in force
      </button>
      <AmountFields v-model="form" />
      <TextField
        v-model="source"
        label="Source"
        hint="Where the numbers come from."
        required
        :maxlength="200"
      />
    </RequestVersion>
  </template>
</template>
