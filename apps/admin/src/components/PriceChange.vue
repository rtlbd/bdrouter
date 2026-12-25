<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { computed } from 'vue';
import { formatBps, formatDecimal, formatTime } from '../lib/format';
import { amounts } from '../lib/prices';
import { href } from '../lib/router';
import { guardRailTexts, say } from '../lib/words';

/** The change of a price or a rate: the present and the requested values, and what follows from them. */
const { approval } = defineProps<{ approval: Schemas['ApprovalDetail'] }>();

type Values = Record<string, unknown>;
const isObject = (value: unknown): value is Values => typeof value === 'object' && value !== null && !Array.isArray(value);
const valuesOf = (version: unknown): Values =>
  isObject(version) && isObject(version.values) ? version.values : {};
const startOf = (version: unknown): string | null =>
  isObject(version) && typeof version.effective_from === 'string' ? version.effective_from : null;

const bps = (value: unknown) => (typeof value === 'number' ? formatBps(value) : undefined);
const decimal = (unit: string) => (value: unknown) => (typeof value === 'string' ? formatDecimal(value, unit) : undefined);
const word = (value: unknown) => (typeof value === 'string' ? value : undefined);

const lines: { name: string; label: string; show: (value: unknown) => string | undefined }[] = [
  { name: 'pricing_mode', label: 'Pricing mode', show: word },
  { name: 'markup_bps', label: 'On top of the provider price', show: bps },
  ...amounts.map(({ name, label, unit }) => ({ name, label, show: decimal(unit) })),
  { name: 'base_currency', label: 'From', show: word },
  { name: 'quote_currency', label: 'To', show: word },
  { name: 'mid_rate', label: 'Market rate', show: decimal('') },
  { name: 'spread_bps', label: 'Spread', show: bps },
  { name: 'rate', label: 'Rate for customers', show: decimal('') },
  { name: 'source', label: 'Source', show: word },
];

const review = computed(() => approval.review);
const requested = computed(() => (isObject(approval.payload.new) ? approval.payload.new : {}));
/** A pending request is compared with what applies now, a decided one with what applied when it was made. */
const before = computed(() => (review.value ? review.value.replaces : approval.payload.replaces));

const rows = computed(() => {
  const old = valuesOf(before.value);
  const known = lines.filter(({ name }) => name in requested.value || name in old);
  const others = Object.keys({ ...old, ...requested.value })
    .filter((name) => !lines.some((line) => line.name === name))
    .map((name) => ({ name, label: name, show: () => undefined }));
  return [...known, ...others].map(({ name, label, show }) => {
    const text = (value: unknown) =>
      value === null || value === undefined ? '—' : (show(value) ?? JSON.stringify(value));
    return { name, label, before: text(old[name]), after: text(requested.value[name]) };
  });
});
</script>

<template>
  <div class="scroll">
    <table>
      <caption>In USD, for a million tokens where nothing else is said</caption>
      <thead>
        <tr>
          <th scope="col">
            Value
          </th>
          <th scope="col">
            {{ review ? 'Now' : 'Before' }}
          </th>
          <th scope="col">
            Requested
          </th>
        </tr>
      </thead>
      <tbody>
        <tr
          v-for="row in rows"
          :key="row.name"
        >
          <td>{{ row.label }}</td>
          <td>{{ row.before }}</td>
          <td>
            <strong v-if="row.after !== row.before">{{ row.after }} (changed)</strong>
            <template v-else>
              {{ row.after }}
            </template>
          </td>
        </tr>
      </tbody>
    </table>
  </div>
  <p>
    {{ before ? `The version before began ${formatTime(startOf(before))}.` : 'There is no version before.' }}
    The new one begins
    {{ startOf(approval.payload) === null ? 'with the approval' : formatTime(startOf(approval.payload)) }}.
    <template v-if="approval.payload.withdraws">
      <strong>It takes the place of the version that is planned for {{ formatTime(startOf(approval.payload.withdraws)) }}.</strong>
    </template>
  </p>
  <template v-if="review">
    <h3>Review</h3>
    <p
      v-if="review.obstacle"
      class="notice"
    >
      <strong>It cannot be applied now.</strong> {{ review.obstacle }}
    </p>
    <div
      v-if="review.beyond_guard_rail"
      class="notice"
    >
      <p><strong>Needs a second person.</strong> Whoever requested the change cannot approve it alone:</p>
      <ul>
        <li
          v-for="reason in review.reasons"
          :key="reason"
        >
          {{ say(guardRailTexts, reason) }}
        </li>
      </ul>
    </div>
    <p
      v-if="review.below_cost"
      class="notice"
    >
      <strong>Below cost.</strong> Customers would pay less than the provider charges.
    </p>
    <dl>
      <dt>Largest change of a value</dt>
      <dd>{{ review.change_bps === null ? 'has no percentage' : formatBps(review.change_bps) }}</dd>
      <dt>Lowest margin after it</dt>
      <dd>
        {{ review.margin_bps === null ? 'not known: a price or the rate is missing' : formatBps(review.margin_bps) }}
        {{ review.margin_model ? `(${review.margin_model})` : '' }}
      </dd>
    </dl>
    <template v-if="review.other_routes && review.other_routes.length > 0">
      <h3>Other routes</h3>
      <p>
        These routes of the model are not active. The approval confirms the price for them as well, so one person can
        start them afterwards.
      </p>
      <div class="scroll">
        <table>
          <thead>
            <tr>
              <th scope="col">
                Route to
              </th>
              <th
                v-for="amount in amounts"
                :key="amount.name"
                scope="col"
              >
                {{ amount.label }}
              </th>
              <th scope="col">
                Margin
              </th>
            </tr>
          </thead>
          <tbody>
            <tr
              v-for="route in review.other_routes"
              :key="route.id"
            >
              <td><a :href="href(`routes/${route.id}`)">{{ route.provider_slug }} {{ route.upstream_model_id }}</a></td>
              <td
                v-for="amount in amounts"
                :key="amount.name"
                class="number"
              >
                {{ formatDecimal(route.list_price?.[amount.name] ?? null) }}
              </td>
              <td class="number">
                {{ route.margin_bps === null ? 'not known' : formatBps(route.margin_bps) }}
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </template>
  </template>
</template>
