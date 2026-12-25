<script setup lang="ts">
import { useId } from 'vue';
import { visibilities } from '../lib/contract';
import type { EnteredPublic } from '../lib/models';
import ChoiceField from './ChoiceField.vue';
import TextField from './TextField.vue';

/** The fields change the object that they get. */
const form = defineModel<EnteredPublic>({ required: true });
const id = useId();
</script>

<template>
  <TextField
    v-model="form.display_name"
    label="Name"
    hint="Public."
    required
    :maxlength="100"
  />
  <label :for="id">Description (optional)</label>
  <textarea
    :id="id"
    v-model="form.description"
    maxlength="2000"
    rows="3"
    :aria-describedby="id + 'hint'"
  />
  <p
    :id="id + 'hint'"
    class="hint"
  >
    Public.
  </p>
  <TextField
    v-model="form.family"
    label="Family (optional)"
    hint="Public. Models of one family have the same text here."
    :maxlength="100"
  />
  <ChoiceField
    v-model="form.visibility"
    label="Visibility"
    :choices="visibilities"
    hint="A private model is served to nobody for now, and looks like an unknown one to customers."
  />
</template>
