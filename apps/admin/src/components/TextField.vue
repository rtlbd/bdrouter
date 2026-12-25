<script setup lang="ts">
import { useId } from 'vue';

/** The browser checks pattern and maxlength of a text, and min and max of a number. The API does so again. */
const {
  label,
  hint = '',
  type = 'text',
  pattern = undefined,
  maxlength = undefined,
  min = undefined,
  max = undefined,
} = defineProps<{
  label: string;
  hint?: string | undefined;
  type?: 'text' | 'number' | 'datetime-local';
  required?: boolean;
  pattern?: string;
  maxlength?: number;
  min?: number | undefined;
  max?: number | undefined;
}>();

/** A field of the type number gives a number, or '' while it is empty. */
const value = defineModel<string | number>({ required: true });
const id = useId();
</script>

<template>
  <label :for="id">{{ label }}</label>
  <input
    :id="id"
    v-model="value"
    :type="type"
    :required="required"
    :pattern="pattern"
    :maxlength="maxlength"
    :min="min"
    :max="max"
    :step="type === 'text' ? undefined : 1"
    :aria-describedby="hint ? id + 'hint' : undefined"
    autocomplete="off"
    spellcheck="false"
  >
  <p
    v-if="hint"
    :id="id + 'hint'"
    class="hint"
  >
    {{ hint }}
  </p>
</template>
