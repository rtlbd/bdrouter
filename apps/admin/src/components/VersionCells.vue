<script setup lang="ts">
import { formatTime } from '../lib/format';
import { lastWithdrawal, type Version } from '../lib/prices';
import { may } from '../lib/session';
import { serverNow } from '../lib/clock';
import ThingLink from './ThingLink.vue';

/** The cells that every version has: status, beginning, end and approval. */
const { version } = defineProps<{ version: Version }>();
const emit = defineEmits<{ withdraw: [] }>();

const inTime = () => Date.parse(lastWithdrawal(version)) > serverNow();
</script>

<template>
  <td class="status">
    {{ version.status }}
    <template v-if="version.status === 'planned'">
      <br>
      <template v-if="inTime()">
        <span class="hint">can be withdrawn until {{ formatTime(lastWithdrawal(version)) }}</span>
        <button
          v-if="may('prices.approve')"
          type="button"
          class="quiet"
          @click="emit('withdraw')"
        >
          Withdraw
        </button>
      </template>
      <span
        v-else
        class="hint"
      >begins too soon to be withdrawn</span>
    </template>
  </td>
  <td class="time">
    {{ formatTime(version.effective_from) }}
  </td>
  <td class="time">
    {{ version.status === 'withdrawn' ? 'never began' : formatTime(version.effective_to) }}
  </td>
  <td>
    <ThingLink
      :id="version.approval_request_id"
      type="approval_request"
      name="request"
    />
  </td>
</template>
