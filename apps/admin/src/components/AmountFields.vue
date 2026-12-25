<script setup lang="ts">
import { amounts, type Amounts } from '../lib/prices';
import TextField from './TextField.vue';

/** The five amounts of a price. The field changes the object that it gets. */
const form = defineModel<Amounts>({ required: true });

const hints: Partial<Record<keyof Amounts, string>> = {
  output_usd_per_mtok: 'Includes reasoning tokens.',
  cached_read_usd_per_mtok: 'Empty: these tokens cost what other input tokens cost.',
  cached_write_usd_per_mtok: 'Empty: these tokens cost what other input tokens cost.',
  per_request_usd: 'Empty: none.',
};
</script>

<template>
  <TextField
    v-for="amount in amounts"
    :key="amount.name"
    v-model="form[amount.name]"
    :label="`${amount.label}, ${amount.unit}${amount.optional ? ' (optional)' : ''}`"
    :hint="hints[amount.name]"
    :required="!amount.optional"
    pattern="[0-9]{1,10}(\.[0-9]{1,10})?"
  />
</template>
