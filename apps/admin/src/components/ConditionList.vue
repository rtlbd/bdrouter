<script setup lang="ts">
import { computed } from 'vue';
import { say, unmetTexts } from '../lib/words';

export interface Condition {
  /** What has to be true. */
  text: string;
  /** The words of the API that say that it is not. */
  words: string[];
}

export interface Way {
  text: string;
  href: string;
}

/** The conditions of a start as a checklist. A word that no condition knows is shown as open, too. */
const { conditions, unmet, ways = {} } = defineProps<{
  conditions: Condition[];
  unmet: readonly string[];
  /** Where a condition can be met, by the word that says that it is open. */
  ways?: Record<string, Way>;
}>();

const lines = computed(() => {
  const known = conditions.map(({ text, words }) => ({ text, open: unmet.filter((word) => words.includes(word)) }));
  const others = unmet.filter((word) => !conditions.some(({ words }) => words.includes(word)));
  return [...known, ...others.map((word) => ({ text: word, open: [word] }))];
});
</script>

<template>
  <ul class="conditions">
    <li
      v-for="line in lines"
      :key="line.text"
      :class="{ open: line.open.length > 0 }"
    >
      <strong>{{ line.open.length > 0 ? 'Open' : 'Met' }}:</strong> {{ line.text }}
      <template
        v-for="word in line.open"
        :key="word"
      >
        <br>{{ say(unmetTexts, word) }}
        <a
          v-if="ways[word]"
          :href="ways[word].href"
        >{{ ways[word].text }}</a>
      </template>
    </li>
  </ul>
</template>
