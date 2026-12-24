<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import FactList, { type Fact } from '../components/FactList.vue';
import ProblemNote from '../components/ProblemNote.vue';
import { formatCount, formatMicros, formatTime, yesNo } from '../lib/format';
import { useItem } from '../lib/list';
import { linkTo } from '../lib/links';
import { api, send } from '../lib/session';

const { id } = defineProps<{ id: string }>();

const { value: request, action: loading } = useItem(() =>
  send(api.GET('/admin/v1/requests/{id}', { params: { path: { id } } })),
);

const usd = (amount: string | null) => (amount === null ? null : `${amount} USD`);
const text = (value: number | null) => (value === null ? null : String(value));
const ms = (value: number | null) => (value === null ? null : `${formatCount(value)} ms`);

const groups = (r: Schemas['InferenceRequest']): { title: string; facts: Fact[] }[] => [
  {
    title: 'What happened',
    facts: [
      { name: 'Status', value: r.status },
      { name: 'Outcome', value: r.outcome },
      { name: 'HTTP status', value: text(r.http_status) },
      { name: 'Error type', value: r.error_type },
      { name: 'Error code', value: r.error_code },
      { name: 'Fault of', value: r.fault_domain },
      { name: 'Ended by BDRouter', value: r.termination_cause },
      { name: 'Started', value: formatTime(r.started_at) },
      { name: 'First byte', value: formatTime(r.first_byte_at) },
      { name: 'Time to the first byte', value: ms(r.ttfb_ms) },
      { name: 'Completed', value: formatTime(r.completed_at) },
      { name: 'Duration', value: ms(r.duration_ms) },
    ],
  },
  {
    title: 'Who and what',
    facts: [
      { name: 'Request id', value: r.id },
      { name: 'Organization', value: r.org_id, link: linkTo('organization', r.org_id) },
      { name: 'API key id', value: r.api_key_id },
      { name: 'Model', value: r.model },
      { name: 'Model id', value: r.model_id },
      { name: 'Endpoint', value: r.endpoint },
      { name: 'Stream', value: yesNo(r.stream) },
      { name: 'Billing', value: r.billing_mode },
    ],
  },
  {
    title: 'Charge',
    facts: [
      { name: 'Held', value: formatMicros(r.hold_micros, r.currency) },
      { name: 'Charged', value: formatMicros(r.charge_micros, r.currency) },
      { name: 'Charged above the hold', value: formatMicros(r.overage_micros, r.currency) },
      { name: 'List price', value: usd(r.list_price_usd) },
      { name: 'Exchange rate', value: r.fx_rate },
      { name: 'Provider cost, charged', value: usd(r.provider_cost_usd) },
      { name: 'Provider cost, not charged', value: usd(r.absorbed_cost_usd) },
      { name: 'Ledger transaction', value: r.ledger_transaction_id },
      { name: 'Model price version', value: r.model_price_version_id },
      { name: 'Provider price version', value: r.provider_price_version_id },
      { name: 'Exchange rate id', value: r.fx_rate_id },
      { name: 'Next look of the worker', value: formatTime(r.settle_after) },
      { name: 'Attempts to settle', value: text(r.settle_attempts) },
    ],
  },
  {
    title: 'Usage',
    facts: [
      { name: 'Input tokens', value: formatCount(r.input_tokens) },
      { name: 'of these read from a cache', value: formatCount(r.cached_read_tokens) },
      { name: 'of these written to a cache', value: formatCount(r.cached_write_tokens) },
      { name: 'Output tokens', value: formatCount(r.output_tokens) },
      { name: 'of these for reasoning', value: formatCount(r.reasoning_tokens) },
      { name: 'Total tokens', value: formatCount(r.total_tokens) },
      { name: 'Output cap', value: formatCount(r.output_cap) },
      { name: 'Source', value: r.usage_source },
      { name: 'Estimated', value: yesNo(r.estimated) },
      { name: 'About the estimate', value: r.estimation_detail && JSON.stringify(r.estimation_detail) },
    ],
  },
  {
    title: 'Route',
    facts: [
      { name: 'Attempt id', value: r.attempt_id },
      { name: 'Provider model id', value: r.provider_model_id },
      { name: 'Provider that answered', value: r.served_provider },
      { name: 'Model that answered', value: r.served_model },
      { name: 'Provider status', value: text(r.upstream_status) },
      { name: 'Retries at the provider', value: text(r.upstream_retries) },
      { name: 'Gateway profile id', value: r.gateway_profile_id },
      { name: 'Gateway instance', value: r.gateway_instance },
    ],
  },
];
</script>

<template>
  <h1 tabindex="-1">
    Request
  </h1>
  <ProblemNote :refusal="loading.refusal" />
  <p v-if="loading.refusal?.code === 'not_found'">
    A request that was refused before money was held is not stored here.
  </p>
  <template v-if="request">
    <template
      v-for="group in groups(request)"
      :key="group.title"
    >
      <h2>{{ group.title }}</h2>
      <FactList :facts="group.facts" />
    </template>
  </template>
</template>
