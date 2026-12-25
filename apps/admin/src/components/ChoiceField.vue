<script setup lang="ts">
import { useId } from 'vue';

export interface Choice {
  value: string;
  text: string;
}

/** A value from a closed list, or a thing of the catalog by its id. */
const { label, choices, hint = '' } = defineProps<{ label: string; choices: readonly (string | Choice)[]; hint?: string }>();
const value = defineModel<string>({ required: true });
const id = useId();

const valueOf = (choice: string | Choice) => (typeof choice === 'string' ? choice : choice.value);
</script>

<template>
  <label :for="id">{{ label }}</label>
  <select
    :id="id"
    v-model="value"
    required
    :aria-describedby="hint ? id + 'hint' : undefined"
  >
    <option
      v-if="value === ''"
      value=""
      disabled
    >
      choose
    </option>
    <option
      v-for="choice in choices"
      :key="valueOf(choice)"
      :value="valueOf(choice)"
    >
      {{ typeof choice === 'string' ? choice : choice.text }}
    </option>
  </select>
  <p
    v-if="hint"
    :id="id + 'hint'"
    class="hint"
  >
    {{ hint }}
  </p>
</template>
