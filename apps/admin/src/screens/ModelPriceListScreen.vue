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
import { pricingModes } from '../lib/contract';
import { formatBps, formatDecimal } from '../lib/format';
import { readAll, useFilters, useItem, useList } from '../lib/list';
import { amounts, amountsOf, amountTitles, enteredAmounts, usePresent, useWithdrawal } from '../lib/prices';
import { href, route } from '../lib/router';
import { api, may, send } from '../lib/session';

const filters = useFilters<Query<'/admin/v1/model-prices'>>([
  { name: 'model_id', label: 'Model id' },
  { name: 'at', label: 'In force at', time: true },
  { name: 'approval_request_id', label: 'Approval id' },
]);
const read = (query: Query<'/admin/v1/model-prices'>) => send(api.GET('/admin/v1/model-prices', { params: { query } }));
const list = useList((page) => read({ ...filters.query(), ...page }));

/** The versions have the id of the model only. */
const { value: models, action: reading } = useItem(() =>
  readAll((page) => send(api.GET('/admin/v1/models', { params: { query: page } }))),
);
const names = computed(() => new Map((models.value ?? []).map(({ id, slug }) => [id, slug])));
const choices = computed(() => (models.value ?? []).map(({ id, slug }) => ({ value: id, text: slug })));

const subject = ref(route.value.query.get('model_id') ?? '');
const mode = ref('');
const markup = ref<number | ''>('');
const form = ref(enteredAmounts());
/** Whether the chosen model has a route, which has to come before the price. */
const hasRoute = ref<boolean>();
const present = usePresent(async (id) => {
  hasRoute.value = undefined;
  const [versions, routes] = await Promise.all([
    read({ model_id: id, limit: 200 }),
    send(api.GET('/admin/v1/routes', { params: { query: { model_id: id, limit: 1 } } })),
  ]);
  if (id === subject.value) {
    hasRoute.value = routes.data.length > 0;
  }
  return versions;
});
watch(subject, (id) => may('prices.request') && present.read(id), { immediate: true });

/** Only the fields of the chosen mode: the API refuses the others, and an empty mark-up, which is not 0. */
const values = () => ({
  model_id: subject.value,
  ...(mode.value === 'cost_plus'
    ? { pricing_mode: 'cost_plus' as const, markup_bps: markup.value as number }
    : { pricing_mode: 'fixed' as const, ...amountsOf(form.value) }),
});

function fill(from: Schemas['ModelPrice']) {
  mode.value = from.pricing_mode;
  markup.value = from.markup_bps ?? '';
  form.value = enteredAmounts(from);
}

const { plan: withdrawing, outcome, open: openWithdrawal, close: closeWithdrawal } = useWithdrawal<Schemas['ModelPrice']>();
async function changed() {
  await Promise.all([list.reload(), present.read(subject.value)]);
}
</script>

<template>
  <h1
    ref="heading"
    tabindex="-1"
  >
    List prices
  </h1>
  <p>What customers pay, in USD before the exchange rate.</p>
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
        await send(api.POST('/admin/v1/model-prices/{id}/withdraw', { params: { path: { id: withdrawing.id }, header }, body }));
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
    caption="Versions of the list prices"
    :columns="['Model', 'Mode', 'On top', ...amountTitles, 'Status', 'Begins', 'Ends', 'Approval']"
  >
    <td>
      <ThingLink
        :id="row.model_id"
        type="model"
        :name="names.get(row.model_id)"
      />
    </td>
    <td>{{ row.pricing_mode }}</td>
    <td class="number">
      {{ formatBps(row.markup_bps) }}
    </td>
    <td
      v-for="amount in amounts"
      :key="amount.name"
      class="number"
    >
      {{ formatDecimal(row[amount.name]) }}
    </td>
    <VersionCells
      :version="row"
      :locked="withdrawing !== undefined"
      @withdraw="openWithdrawal(row)"
    />
  </ListTable>

  <template v-if="may('prices.request')">
    <h2>Request a list price</h2>
    <ProblemNote :refusal="present.refusal" />
    <RequestVersion
      most="90 days"
      :planned="present.planned"
      :values="values"
      :send="(more, header) => send(api.POST('/admin/v1/model-prices', { params: { header }, body: { ...values(), ...more } }))"
      @requested="changed"
    >
      <ChoiceField
        v-model="subject"
        label="Model"
        :choices="choices"
      />
      <p
        v-if="hasRoute === false"
        class="notice"
      >
        This model has no route. <a :href="href('routes', { model_id: subject })">Make the route first</a>: a price
        counts only for the routes that existed when it was requested. Otherwise the route cannot start until two
        people have approved the price again.
      </p>
      <p v-if="present.of && !present.inForce">
        No price is in force. The first one needs a second person.
      </p>
      <button
        v-if="present.inForce"
        type="button"
        class="quiet"
        @click="fill(present.inForce)"
      >
        Fill in the values in force
      </button>
      <ChoiceField
        v-model="mode"
        label="Pricing mode"
        :choices="pricingModes"
        hint="fixed: the amounts are the list price. cost_plus: the provider price and a part on top, so it follows the provider price and the route."
      />
      <TextField
        v-if="mode === 'cost_plus'"
        v-model="markup"
        label="On top of the provider price, in hundredths of a percent"
        type="number"
        required
        :min="0"
        :max="100000"
        :hint="markup === '' ? '' : `That is ${formatBps(markup)}.`"
      />
      <AmountFields
        v-if="mode === 'fixed'"
        v-model="form"
      />
    </RequestVersion>
  </template>
</template>
