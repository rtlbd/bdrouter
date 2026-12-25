<script setup lang="ts">
import { onMounted, ref, useTemplateRef } from 'vue';

/** Shows a secret that cannot be read again. Whoever uses it forgets the secret on `stored`. */
const { secret } = defineProps<{ name: string; secret: string }>();
const emit = defineEmits<{ stored: [] }>();

const copied = ref('');
const section = useTemplateRef('section');

// It replaces the form that had the focus.
onMounted(() => section.value?.focus());

async function copy() {
  try {
    await navigator.clipboard.writeText(secret);
    copied.value = 'Copied.';
  } catch {
    copied.value = 'The browser did not allow copying. Select the text instead.';
  }
}
</script>

<template>
  <section
    ref="section"
    tabindex="-1"
    class="once"
    :aria-label="name"
  >
    <p><strong>{{ name }}</strong> is shown only now. The console does not keep it.</p>
    <pre>{{ secret }}</pre>
    <div class="buttons">
      <button
        type="button"
        @click="copy"
      >
        Copy
      </button>
      <button
        type="button"
        class="quiet"
        @click="emit('stored')"
      >
        I have stored it
      </button>
    </div>
    <p role="status">
      {{ copied }}
    </p>
  </section>
</template>
