<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { formatBps, formatDecimal, formatTime } from '../lib/format';
import { linkTo } from '../lib/links';
import { amounts } from '../lib/prices';
import FactList from './FactList.vue';

/** A version of a list price. */
defineProps<{ price: Schemas['ModelPrice'] }>();
</script>

<template>
  <FactList
    :facts="[
      { name: 'Pricing mode', value: price.pricing_mode },
      ...(price.pricing_mode === 'cost_plus'
        ? [{ name: 'On top of the provider price', value: formatBps(price.markup_bps) }]
        : amounts.map((a) => ({ name: a.label, value: price[a.name] === null ? null : formatDecimal(price[a.name], a.unit) }))),
      { name: 'In force since', value: formatTime(price.effective_from) },
      { name: 'Approval', value: price.approval_request_id, link: linkTo('approval_request', price.approval_request_id) },
    ]"
  />
</template>
