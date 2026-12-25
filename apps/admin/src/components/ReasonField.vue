<script setup lang="ts">
import { useId } from 'vue';

const { label, minlength = 1 } = defineProps<{ label: string; minlength?: number }>();
const reason = defineModel<string>({ required: true });
const id = useId();
</script>

<template>
  <label :for="id">{{ label }}</label>
  <textarea
    :id="id"
    v-model="reason"
    required
    :minlength="minlength"
    maxlength="1000"
    rows="2"
    :aria-describedby="id + 'hint'"
  />
  <p
    :id="id + 'hint'"
    class="hint"
  >
    <template v-if="minlength > 1">
      At least {{ minlength }} characters.
    </template>
    It is recorded for good. Write no secret and no needless personal data.
  </p>
</template>
