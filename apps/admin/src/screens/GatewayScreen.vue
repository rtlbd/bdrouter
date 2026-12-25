<script setup lang="ts">
import { computed } from 'vue';
import FactList from '../components/FactList.vue';
import ProblemNote from '../components/ProblemNote.vue';
import { checkLimits, judge } from '../lib/checks';
import { useNow } from '../lib/clock';
import { drain } from '../lib/drain';
import { formatCount, formatTime } from '../lib/format';
import { useItem } from '../lib/list';
import { linkTo } from '../lib/links';
import { href } from '../lib/router';
import { api, send } from '../lib/session';
import { canaryTexts, livenessTexts, probeErrorTexts, say } from '../lib/words';

const { value: health, action: reading } = useItem(async () => {
  const found = await send(api.GET('/admin/v1/gateway/health'));
  drain.state = found.drain;
  drain.unknown = false;
  return found;
});

/** The results grow old while the page is open. */
const now = useNow();

const parts = computed(() => {
  if (!health.value) {
    return [];
  }
  const { gateway, profiles, drift, evidence } = health.value;
  const check = (name: string, status: string | null, at: string | null, limit: number, detail = '') => ({
    name,
    at,
    detail,
    ...judge(status, at, limit, now.value),
  });
  const alive = gateway.live === null ? 'unknown' : gateway.live ? 'ok' : 'failed';
  const failed = drift.failed.length;
  const lost = evidence.dropped_logs;
  return [
    check('The gateway answers', alive, gateway.checked_at, checkLimits.gateway, gateway.reason === null ? '' : say(livenessTexts, gateway.reason)),
    ...profiles.map((profile) =>
      check(
        `The rules of the profile ${profile.name}`,
        profile.canary_status,
        profile.canary_checked_at,
        checkLimits.gateway,
        profile.canary_error === null ? '' : say(canaryTexts, profile.canary_error),
      ),
    ),
    ...(drift.active_routes === 0
      ? [{ name: 'The active routes', at: null, detail: '', good: false, text: 'there is none', age: '—' }]
      : [
          check('The active routes', failed === 0 ? 'ok' : 'failed', drift.checked_at, checkLimits.drift, `${formatCount(failed)} of ${formatCount(drift.active_routes)} failed. The time is that of the oldest check.`),
        ]),
    check('The configuration', drift.configuration.status, drift.configuration.checked_at, checkLimits.drift, drift.configuration.differences.length === 0 ? '' : `Not as expected: ${drift.configuration.differences.join(', ')}`),
    check('The log of the gateway', lost === null ? 'unknown' : lost === 0 ? 'ok' : 'failed', evidence.checked_at, checkLimits.gateway, lost === null ? '' : `${formatCount(lost)} rows lost since its start.`),
  ];
});
const workerAway = computed(
  () => health.value !== undefined && !judge('ok', health.value.gateway.checked_at, checkLimits.gateway, now.value).good,
);
</script>

<template>
  <h1 tabindex="-1">
    Gateway
  </h1>
  <p>
    What the worker found when it last looked. The staff API cannot reach the gateway.
  </p>
  <ProblemNote :refusal="reading.refusal" />
  <button
    type="button"
    :aria-busy="reading.busy"
    @click="reading.start"
  >
    Read again
  </button>
  <template v-if="health">
    <p
      v-if="workerAway"
      class="notice"
    >
      <strong>The worker has not looked at the gateway for more than 3 minutes.</strong> It may be away. Then
      probes wait as well, and nothing here says how the gateway is now.
    </p>
    <div class="scroll">
      <table>
        <caption>Checks</caption>
        <thead>
          <tr>
            <th scope="col">
              Part
            </th>
            <th scope="col">
              Result
            </th>
            <th scope="col">
              Checked
            </th>
            <th scope="col">
              Details
            </th>
          </tr>
        </thead>
        <tbody>
          <tr
            v-for="part in parts"
            :key="part.name"
          >
            <td>{{ part.name }}</td>
            <td :class="{ bad: !part.good }">
              {{ part.text }}
            </td>
            <td>{{ part.age }}<br>{{ formatTime(part.at) }}</td>
            <td>{{ part.detail }}</td>
          </tr>
        </tbody>
      </table>
    </div>
    <template v-if="health.drift.failed.length > 0">
      <h2>Active routes whose last check failed</h2>
      <ul>
        <li
          v-for="failure in health.drift.failed"
          :key="failure.route_id"
        >
          <a :href="href(`routes/${failure.route_id}`)">{{ failure.model }}</a>, {{ formatTime(failure.checked_at) }}:
          {{ say(probeErrorTexts, failure.error) }}
        </li>
      </ul>
    </template>

    <h2>Drain mode</h2>
    <FactList
      :facts="[
        { name: 'New requests of customers', value: health.drain.on ? 'are refused' : 'are accepted' },
        { name: 'Since', value: formatTime(health.drain.since) },
        { name: 'Requests that still run', value: formatCount(health.drain.open_requests) },
        { name: 'The gateway can be restarted', value: health.drain.quiet ? 'yes' : health.drain.on ? 'not yet: read again' : 'no: switch drain mode on first' },
      ]"
    />
    <p v-if="linkTo('system_setting', 'inference_drain')">
      <a :href="linkTo('system_setting', 'inference_drain')">The setting of drain mode</a>
    </p>
    <p>
      The gateway is expected to have the version {{ health.gateway.pinned_version }} (instance
      {{ health.gateway.instance }}). Which one runs is not known here.
    </p>
  </template>
</template>
