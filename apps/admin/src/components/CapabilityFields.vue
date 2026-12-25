<script setup lang="ts">
import { useId } from 'vue';
import { type Entered, flags } from '../lib/capabilities';
import { reasoningEfforts } from '../lib/contract';
import TextField from './TextField.vue';

/** The fields change the object that they get. */
const form = defineModel<Entered>({ required: true });
const id = useId();
</script>

<template>
  <fieldset>
    <legend>Capabilities</legend>
    <p class="hint">
      Tick only what was shown to work for this model of this provider. Customers are refused everything else.
    </p>
    <div
      v-for="flag in flags"
      :key="flag.name"
      class="check"
    >
      <input
        :id="id + flag.name"
        v-model="form.flags[flag.name]"
        type="checkbox"
      >
      <label :for="id + flag.name">{{ flag.label }}</label>
      <span class="hint">{{ flag.hint }}</span>
    </div>
    <TextField
      v-model="form.image_input_tokens"
      label="Input tokens for one image"
      type="number"
      :min="1"
      :max="100000"
      hint="The largest number of input tokens that the provider counts for one image, at any size and any detail that is accepted. The hold of a request rests on it, and nobody looks at the size of an image. The reason of the change names the source. When a provider names no largest number, vision stays off."
    />
    <fieldset class="efforts">
      <legend>Reasoning efforts</legend>
      <div
        v-for="word in reasoningEfforts"
        :key="word"
        class="check"
      >
        <input
          :id="id + word"
          v-model="form.reasoning_efforts"
          type="checkbox"
          :value="word"
        >
        <label :for="id + word">{{ word }}</label>
      </div>
    </fieldset>
  </fieldset>
</template>
