<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { computed } from 'vue';
import { formatBps, formatDecimal, formatTime } from '../lib/format';
import { amounts, amountTitles } from '../lib/prices';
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

const requested = computed(() => (isObject(approval.payload.new) ? approval.payload.new : {}));
const isRate = computed(() => approval.kind === 'fx_change');
const rate = (value: unknown) => {
  const { base_currency: base, quote_currency: quote } = requested.value;
  return decimal(typeof base === 'string' && typeof quote === 'string' ? `${quote} for 1 ${base}` : '')(value);
};

const lines: { name: string; label: string; show: (value: unknown) => string | undefined }[] = [
  { name: 'pricing_mode', label: 'Pricing mode', show: word },
  { name: 'markup_bps', label: 'On top of the provider price', show: bps },
  ...amounts.map(({ name, label, unit }) => ({ name, label, show: decimal(unit) })),
  { name: 'base_currency', label: 'From', show: word },
  { name: 'quote_currency', label: 'To', show: word },
  { name: 'mid_rate', label: 'Market rate', show: rate },
  { name: 'spread_bps', label: 'Spread', show: bps },
  { name: 'rate', label: 'Rate for customers', show: rate },
  { name: 'source', label: 'Source', show: word },
];

const review = computed(() => approval.review);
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

const lowestMargin = computed(() => {
  const { margin_bps: margin = null, margin_model: model = null } = review.value ?? {};
  if (margin === null && model === null) {
    return 'not known: no route is active, or a price or the rate is missing';
  }
  const text = margin === null ? 'none: an amount is free for customers, and the provider charges for it' : formatBps(margin);
  return model === null ? text : `${text} (${model})`;
});
</script>

<template>
  <div class="scroll">
    <table>
      <caption>
        {{ isRate ? 'Values of the exchange rate' : 'In USD, for a million tokens where nothing else is said' }}
      </caption>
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
      <strong>Below cost.</strong> Customers would pay less than the provider charges. This can also be about a
      route that is not active, or about the time from or until a planned version.
    </p>
    <dl>
      <dt>Largest change of a value</dt>
      <dd>{{ review.change_bps === null ? 'has no percentage' : formatBps(review.change_bps) }}</dd>
      <dt>Lowest margin of the active routes</dt>
      <dd>{{ lowestMargin }}</dd>
    </dl>
    <template v-if="review.other_routes.length > 0">
      <h3>Other routes</h3>
      <p v-if="approval.subject_type === 'provider_model'">
        These routes are not active. One that would sell below cost starts only after two people approved the list
        price again.
      </p>
      <p v-else-if="isRate">
        These routes are not active. With this change they would sell below cost, or further below it. The approval
        confirms no price for them, but it may let one person start them.
      </p>
      <p v-else>
        These routes of the model are not active. The approval of a second person confirms the price for them as well,
        so one person can start them once it is in force. This does not hold where the table says so: the route, or a
        provider price above the list price, is newer than the request.
      </p>
      <div class="scroll">
        <table>
          <thead>
            <tr>
              <th scope="col">
                Model
              </th>
              <th scope="col">
                Route to
              </th>
              <th
                v-for="title in amountTitles"
                :key="title"
                scope="col"
              >
                {{ title }}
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
              <td>{{ route.model_slug }}</td>
              <td><a :href="href(`routes/${route.id}`)">{{ route.provider_slug }} {{ route.upstream_model_id }}</a></td>
              <td
                v-for="amount in amounts"
                :key="amount.name"
                class="number"
              >
                {{ formatDecimal(route.list_price?.[amount.name] ?? null) }}
              </td>
              <td class="number">
                {{ route.margin_bps === null ? (route.below_cost ? 'none' : 'not known') : formatBps(route.margin_bps) }}
                <template v-if="route.below_cost">
                  <br><strong>Below cost</strong>
                </template>
                <template v-if="approval.subject_type === 'model' && !route.price_confirmed">
                  <br><strong>Price not confirmed</strong>
                </template>
              </td>
            </tr>
          </tbody>
        </table>
      </div>
    </template>
  </template>
</template>
