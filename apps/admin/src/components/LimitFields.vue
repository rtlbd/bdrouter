<script setup lang="ts">
import { modalities } from '../lib/contract';
import type { EnteredLimits } from '../lib/limits';
import ChoiceField from './ChoiceField.vue';
import TextField from './TextField.vue';

/** The fields change the object that they get. */
const form = defineModel<EnteredLimits>({ required: true });
const most = 2147483647;
</script>

<template>
  <ChoiceField
    v-model="form.modality"
    label="Modality"
    :choices="modalities"
  />
  <TextField
    v-model="form.context_window"
    label="Context window in tokens (optional)"
    type="number"
    :min="1"
    :max="most"
  />
  <template v-if="form.modality === 'chat'">
    <TextField
      v-model="form.max_output_tokens"
      label="Most output tokens of an answer"
      type="number"
      required
      :min="16"
      :max="most"
    />
    <TextField
      v-model="form.default_output_cap"
      label="Output cap of a request that sets none"
      type="number"
      required
      :min="16"
      :max="most"
      hint="At most the number above. The hold of such a request rests on it."
    />
  </template>
</template>
