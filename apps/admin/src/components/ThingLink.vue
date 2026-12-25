<script setup lang="ts">
import { linkTo } from '../lib/links';

/** The id or the name of a thing, with a link where the role may open it. */
defineProps<{ type: string; id: string | null; name?: string | undefined }>();
</script>

<template>
  <a
    v-if="linkTo(type, id)"
    :href="linkTo(type, id)"
  >{{ name ?? id }}</a>
  <template v-else>
    {{ name ?? id ?? '—' }}
  </template>
</template>
