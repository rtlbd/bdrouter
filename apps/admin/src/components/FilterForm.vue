<script setup lang="ts">
import { reactive, useId } from 'vue';
import type { Field, Values } from '../lib/list';

const { fields, values, submit = 'Apply' } = defineProps<{
  fields: Field[];
  values: Values;
  submit?: string;
}>();
const emit = defineEmits<{ apply: [values: Values] }>();

const id = useId();
const nothing: Values = Object.fromEntries(fields.map((field) => [field.name, '']));
const entered = reactive<Values>({ ...nothing, ...values });

function clear() {
  Object.assign(entered, nothing);
  emit('apply', {});
}
</script>

<template>
  <form
    class="filters"
    role="search"
    aria-label="Filters"
    @submit.prevent="emit('apply', { ...entered })"
  >
    <div
      v-for="field in fields"
      :key="field.name"
    >
      <label :for="id + field.name">{{ field.label }}{{ field.time ? ' (UTC)' : '' }}</label>
      <select
        v-if="field.choices"
        :id="id + field.name"
        v-model="entered[field.name]"
        :name="field.name"
      >
        <option value="">
          any
        </option>
        <option
          v-for="choice in field.choices"
          :key="choice"
        >
          {{ choice }}
        </option>
      </select>
      <input
        v-else
        :id="id + field.name"
        v-model="entered[field.name]"
        :name="field.name"
        :type="field.time ? 'datetime-local' : 'text'"
        :step="field.time ? 1 : undefined"
        autocomplete="off"
        spellcheck="false"
      >
    </div>
    <div class="buttons">
      <button type="submit">
        {{ submit }}
      </button>
      <button
        type="button"
        class="quiet"
        @click="clear"
      >
        Clear
      </button>
    </div>
  </form>
</template>
