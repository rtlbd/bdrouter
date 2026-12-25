<script setup lang="ts">
import type { Query, Schemas } from '@bdrouter/api-client/admin';
import { computed, reactive } from 'vue';
import FilterForm from '../components/FilterForm.vue';
import ListTable from '../components/ListTable.vue';
import ProblemNote from '../components/ProblemNote.vue';
import RequestVersion from '../components/RequestVersion.vue';
import TextField from '../components/TextField.vue';
import VersionCells from '../components/VersionCells.vue';
import WithdrawPlan from '../components/WithdrawPlan.vue';
import { useNow } from '../lib/clock';
import { formatAge, formatBps, formatDecimal } from '../lib/format';
import { useFilters, useItem, useList } from '../lib/list';
import { usePresent, useWithdrawal } from '../lib/prices';
import { api, may, send } from '../lib/session';

const filters = useFilters<Query<'/admin/v1/fx-rates'>>([
  { name: 'at', label: 'In force at', time: true },
  { name: 'approval_request_id', label: 'Approval id' },
]);
const read = (query: Query<'/admin/v1/fx-rates'>) => send(api.GET('/admin/v1/fx-rates', { params: { query } }));
const list = useList((page) => read({ ...filters.query(), ...page }));

/** The one pair of currencies that there is. */
const pair = { base_currency: 'USD', quote_currency: 'BDT' } as const;
const present = usePresent(() => read({ ...pair, limit: 200 }));
void present.read('USD BDT');

/** Not every role may read the settings. */
const { value: limit, action: readingLimit } = useItem(async () =>
  may('settings.view')
    ? await send(api.GET('/admin/v1/system-settings/{key}', { params: { path: { key: 'fx_max_age' } } }))
    : undefined,
);
const now = useNow();
const age = computed(() => (present.inForce ? now.value - Date.parse(present.inForce.effective_from) : 0));
const tooOld = computed(() => typeof limit.value?.value === 'number' && age.value > limit.value.value * 3_600_000);

const form = reactive({ mid_rate: '', spread_bps: '' as number | '', source: '' });
const values = () => ({
  ...pair,
  mid_rate: form.mid_rate.trim(),
  spread_bps: form.spread_bps as number, // an empty field is '', which the API refuses: it is not 0
  source: form.source,
});

function fill(from: Schemas['FxRate']) {
  Object.assign(form, { mid_rate: from.mid_rate, spread_bps: from.spread_bps, source: from.source });
}

const { plan: withdrawing, outcome, open: openWithdrawal, close: closeWithdrawal } = useWithdrawal<Schemas['FxRate']>();
async function changed() {
  await Promise.all([list.reload(), present.read('USD BDT')]);
}
</script>

<template>
  <h1
    ref="heading"
    tabindex="-1"
  >
    Exchange rates
  </h1>
  <ProblemNote :refusal="present.refusal ?? readingLimit.refusal" />
  <p
    v-if="present.inForce"
    :class="{ notice: tooOld }"
  >
    <template v-if="tooOld">
      <strong>The rate is too old. Requests of customers are refused with 503 until a new one is approved.</strong><br>
    </template>
    1 USD is {{ formatDecimal(present.inForce.rate, 'BDT') }} for customers. This rate is
    <strong>{{ formatAge(age) }}</strong> old. Requests of customers are refused when it is older than
    {{ typeof limit?.value === 'number' ? formatAge(limit.value * 3_600_000) : 'the setting fx_max_age' }}. An equal
    rate can be requested again.
  </p>
  <p
    v-else-if="present.of"
    class="notice"
  >
    <strong>No rate is in force. Requests of customers are refused with 503 until one is approved.</strong>
  </p>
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
        await send(api.POST('/admin/v1/fx-rates/{id}/withdraw', { params: { path: { id: withdrawing.id }, header }, body }));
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
  <ListTable
    v-slot="{ row }"
    :list="list"
    caption="Versions of the exchange rate"
    :columns="['Currencies', 'Market rate', 'Spread', 'Rate for customers', 'Source', 'Status', 'Begins', 'Ends', 'Approval']"
  >
    <td>{{ row.base_currency }} to {{ row.quote_currency }}</td>
    <td class="number">
      {{ formatDecimal(row.mid_rate) }}
    </td>
    <td class="number">
      {{ formatBps(row.spread_bps) }}
    </td>
    <td class="number">
      {{ formatDecimal(row.rate) }}
    </td>
    <td>{{ row.source }}</td>
    <VersionCells
      :version="row"
      :locked="withdrawing !== undefined"
      @withdraw="openWithdrawal(row)"
    />
  </ListTable>

  <template v-if="may('prices.request')">
    <h2>Request an exchange rate</h2>
    <RequestVersion
      most="24 hours"
      :planned="present.planned"
      :values="values"
      :send="(more, header) => send(api.POST('/admin/v1/fx-rates', { params: { header }, body: { ...values(), ...more } }))"
      @requested="changed"
    >
      <button
        v-if="present.inForce"
        type="button"
        class="quiet"
        @click="fill(present.inForce)"
      >
        Fill in the values in force
      </button>
      <TextField
        v-model="form.mid_rate"
        label="Market rate, BDT for 1 USD"
        required
        pattern="[0-9]{1,10}(\.[0-9]{1,10})?"
      />
      <TextField
        v-model="form.spread_bps"
        label="Spread, in hundredths of a percent"
        type="number"
        required
        :min="0"
        :max="5000"
        :hint="`What is added to the market rate.${form.spread_bps === '' ? '' : ` That is ${formatBps(form.spread_bps)}.`}`"
      />
      <TextField
        v-model="form.source"
        label="Source"
        hint="Where the market rate comes from."
        required
        :maxlength="200"
      />
    </RequestVersion>
  </template>
</template>
