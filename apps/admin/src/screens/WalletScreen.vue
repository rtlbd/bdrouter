<script setup lang="ts">
import type { Query } from '@bdrouter/api-client/admin';
import FactList from '../components/FactList.vue';
import FilterForm from '../components/FilterForm.vue';
import ListTable from '../components/ListTable.vue';
import ProblemNote from '../components/ProblemNote.vue';
import ThingLink from '../components/ThingLink.vue';
import { transactionTypes } from '../lib/contract';
import { formatCount, formatMicros, formatTime } from '../lib/format';
import { useFilters, useItem, useList } from '../lib/list';
import { linkTo } from '../lib/links';
import { api, send } from '../lib/session';

const { id } = defineProps<{ id: string }>();
const path = { wallet_id: id };

const { value: wallet, action: loading } = useItem(() =>
  send(api.GET('/admin/v1/wallets/{wallet_id}', { params: { path } })),
);

const filters = useFilters<Query<'/admin/v1/wallets/{wallet_id}/ledger'>>([
  { name: 'type', label: 'Type', choices: transactionTypes },
  { name: 'from', label: 'From', time: true },
  { name: 'to', label: 'Until', time: true },
]);
const ledger = useList((page) =>
  send(
    api.GET('/admin/v1/wallets/{wallet_id}/ledger', {
      params: { path, query: { ...filters.query(), ...page } },
    }),
  ),
);
</script>

<template>
  <h1 tabindex="-1">
    Wallet
  </h1>
  <ProblemNote :refusal="loading.refusal" />
  <template v-if="wallet">
    <FactList
      :facts="[
        { name: 'Organization', value: wallet.org_id, link: linkTo('organization', wallet.org_id) },
        { name: 'Status', value: wallet.status },
        { name: 'Balance', value: formatMicros(wallet.balance_micros, wallet.currency) },
        { name: 'Reserved', value: formatMicros(wallet.reserved_micros, wallet.currency) },
        { name: 'Available', value: formatMicros(wallet.available_micros, wallet.currency) },
        { name: 'Not refundable', value: formatMicros(wallet.non_refundable_micros, wallet.currency) },
        { name: 'Open holds', value: `${formatCount(wallet.open_holds_count)}, together ${formatMicros(wallet.open_holds_micros, wallet.currency)}` },
        { name: 'Low balance from', value: formatMicros(wallet.low_balance_threshold_micros, wallet.currency) },
        { name: 'Created', value: formatTime(wallet.created_at) },
        { name: 'Changed', value: formatTime(wallet.updated_at) },
        { name: 'Id', value: wallet.id },
      ]"
    />
    <p
      v-if="wallet.open_holds_micros !== wallet.reserved_micros"
      class="notice"
    >
      The open holds do not add up to the reserved amount. That is a fault, unless a request changed
      the wallet at this moment: load the page again.
    </p>
    <h2>Ledger</h2>
    <FilterForm
      :fields="filters.fields"
      :values="filters.values"
      @apply="(values) => { filters.set(values); void ledger.reload(); }"
    />
    <ListTable
      v-slot="{ row }"
      :list="ledger"
      caption="Entries on the account of this wallet"
      :columns="['Posted', 'Type', 'Direction', 'Amount', 'Balance after', 'Reference', 'Approval', 'Transaction']"
    >
      <td class="time">
        {{ formatTime(row.posted_at) }}
      </td>
      <td>{{ row.type }}</td>
      <td>{{ row.direction }}</td>
      <td class="number">
        {{ row.direction === 'debit' ? '-' : '+' }}{{ formatMicros(row.amount_micros, row.currency) }}
      </td>
      <td class="number">
        {{ formatMicros(row.wallet_balance_after_micros, row.currency) }}
      </td>
      <td>
        {{ row.reference_type }}<br>
        <ThingLink
          :id="row.reference_id"
          :type="row.reference_type"
        />
      </td>
      <td>
        <ThingLink
          :id="row.approval_request_id"
          type="approval_request"
        />
      </td>
      <td>
        {{ row.transaction_id }}
        <template v-if="row.reverses_transaction_id">
          <br>reverses {{ row.reverses_transaction_id }}
        </template>
      </td>
    </ListTable>
  </template>
</template>
