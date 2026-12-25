<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { computed, onUnmounted, ref, watch } from 'vue';
import ConditionList from '../components/ConditionList.vue';
import FactList from '../components/FactList.vue';
import ProblemNote from '../components/ProblemNote.vue';
import { useAction } from '../lib/action';
import { startConditions } from '../lib/conditions';
import { formatTime } from '../lib/format';
import { useItem } from '../lib/list';
import { linkTo } from '../lib/links';
import { href } from '../lib/router';
import { api, may, send } from '../lib/session';
import { probeErrorTexts, say } from '../lib/words';

const { id } = defineProps<{ id: string }>();
const params = { path: { id } };

const { value: route, action: loading } = useItem(() => send(api.GET('/admin/v1/routes/{id}', { params })));
const isOpen = computed(() => ['queued', 'running'].includes(route.value?.probe?.status ?? ''));

/** While a probe is open the route is read again every 3 seconds, for 2 minutes at most. */
const period = 3000;
const most = 40;
const reads = ref(0);
let timer: ReturnType<typeof setInterval> | undefined;

function rest() {
  clearInterval(timer);
  timer = undefined;
}
function follow() {
  rest();
  reads.value = 0;
  timer = setInterval(() => {
    if (reads.value >= most) {
      rest();
      return;
    }
    reads.value++;
    void loading.start(); // does nothing while the answer before is on its way
  }, period);
}
watch(isOpen, (open) => {
  if (open) {
    follow();
  } else {
    rest();
  }
});
onUnmounted(rest);

const outcome = ref('');
const probe = useAction(async () => {
  outcome.value = '';
  route.value = await send(api.POST('/admin/v1/routes/{id}/probe', { params }));
  if (isOpen.value) {
    follow(); // also when an older probe was still open and its 2 minutes had passed
  }
});
const setStatus = useAction(async (status: Schemas['RouteStatus']) => {
  outcome.value = '';
  try {
    route.value = await send(api.PATCH('/admin/v1/routes/{id}', { params, body: { status } }));
  } catch (error) {
    await loading.start(); // the conditions have changed since they were read
    throw error;
  }
  outcome.value = status === 'active' ? 'The route is active.' : 'The route is stopped.';
});

const ways = computed(() => {
  if (!route.value) {
    return {};
  }
  const providerModel = {
    text: 'Open the provider model.',
    href: href(`provider-models/${route.value.provider_model_id}`),
  };
  return {
    provider_disabled: providerModel,
    provider_model_disabled: providerModel,
    usage_not_verified: providerModel,
    cap_not_verified: providerModel,
    price_not_confirmed: { text: 'Request the price.', href: href('model-prices', { model_id: route.value.model_id }) },
  };
});
const reasonOf = (word: string | null) => (word === null ? null : say(probeErrorTexts, word));
</script>

<template>
  <h1 tabindex="-1">
    Route
  </h1>
  <ProblemNote :refusal="loading.refusal" />
  <template v-if="route">
    <FactList
      :facts="[
        { name: 'Model', value: route.model_slug, link: linkTo('model', route.model_id) },
        { name: 'Provider model', value: `${route.provider_slug} ${route.upstream_model_id}`, link: linkTo('provider_model', route.provider_model_id) },
        { name: 'Profile of the gateway', value: route.gateway_profile },
        { name: 'Status', value: route.status },
        { name: 'Last check', value: `${route.last_probe_status ?? 'never'}, ${formatTime(route.last_probe_at)}` },
        { name: 'Why it failed', value: reasonOf(route.last_probe_error) },
        { name: 'Created', value: formatTime(route.created_at) },
        { name: 'Changed', value: formatTime(route.updated_at) },
        { name: 'Id', value: route.id },
      ]"
    />
    <p role="status">
      {{ outcome }}
    </p>

    <h2>Probe</h2>
    <p>
      The worker sends one small request through the gateway on this route. No customer pays for it. A probe that
      passed opens the activation for an hour.
    </p>
    <FactList
      v-if="route.probe"
      :facts="[
        { name: 'Last requested probe', value: route.probe.status },
        { name: 'Requested', value: formatTime(route.probe.requested_at) },
        { name: 'Finished', value: formatTime(route.probe.finished_at) },
        { name: 'Why it failed', value: reasonOf(route.probe.error) },
      ]"
    />
    <p v-else>
      Nobody has requested a probe.
    </p>
    <p role="status">
      <template v-if="isOpen && reads < most">
        The probe is open. This page looks for the result every 3 seconds.
      </template>
      <template v-else-if="isOpen">
        The probe is still open after 2 minutes. The worker may be away: see <a :href="href('gateway')">the gateway</a>.
      </template>
    </p>
    <ProblemNote :refusal="probe.refusal" />
    <button
      v-if="isOpen && reads >= most"
      type="button"
      class="quiet"
      @click="follow"
    >
      Look again
    </button>
    <form
      v-if="may('routes.probe') && !isOpen"
      @submit.prevent="probe.start"
    >
      <button
        type="submit"
        :aria-busy="probe.busy"
      >
        Probe the route
      </button>
    </form>

    <h2>Conditions</h2>
    <p>{{ route.status === 'active' ? 'What would keep the route from starting now:' : 'What the route needs to start:' }}</p>
    <ConditionList
      :conditions="startConditions"
      :unmet="route.unmet"
      :ways="ways"
    />

    <template v-if="may('catalog.edit')">
      <ProblemNote :refusal="setStatus.refusal" />
      <template v-if="route.status === 'active'">
        <h2>Stop</h2>
        <form @submit.prevent="setStatus.start('disabled')">
          <p>
            Customers can no longer use the model until a route of it is active. Starting this one again needs a
            check that passed within the last hour.
          </p>
          <button
            type="submit"
            class="danger"
            :aria-busy="setStatus.busy"
          >
            Stop the route
          </button>
        </form>
      </template>
      <template v-else>
        <h2>Start</h2>
        <form @submit.prevent="setStatus.start('active')">
          <p id="activation">
            A model has one active route.
            <strong v-if="route.unmet.length > 0">Every condition above has to be met first.</strong>
          </p>
          <button
            type="submit"
            :disabled="route.unmet.length > 0"
            :aria-busy="setStatus.busy"
            aria-describedby="activation"
          >
            Start the route
          </button>
        </form>
      </template>
    </template>
  </template>
</template>
