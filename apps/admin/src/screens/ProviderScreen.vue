<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { ref, shallowRef, useTemplateRef, watch } from 'vue';
import FactList from '../components/FactList.vue';
import ProblemNote from '../components/ProblemNote.vue';
import SecondQuestion from '../components/SecondQuestion.vue';
import StoppedRoutes from '../components/StoppedRoutes.vue';
import TextField from '../components/TextField.vue';
import { useAction } from '../lib/action';
import { focusOn } from '../lib/focus';
import { formatTime } from '../lib/format';
import { readAll, useItem } from '../lib/list';
import { href } from '../lib/router';
import { api, may, send } from '../lib/session';

const { id } = defineProps<{ id: string }>();
const params = { path: { id } };

const { value: provider, action: loading, set } = useItem(() => send(api.GET('/admin/v1/providers/{id}', { params })));

const name = ref('');
const outcome = ref('');
const stopped = shallowRef<string[]>([]);
/** The active routes that disabling the provider stops. The question is open while there is a value. */
const concerned = shallowRef<Schemas['Route'][]>();
const heading = useTemplateRef<HTMLElement>('heading');
const status = useTemplateRef<HTMLElement>('status');

watch(provider, (loaded) => {
  name.value = loaded?.display_name ?? '';
});

async function change(body: Schemas['UpdateProviderRequest']) {
  outcome.value = '';
  stopped.value = [];
  const changed = await send(api.PATCH('/admin/v1/providers/{id}', { params, body }));
  set(changed);
  stopped.value = changed.stopped_routes;
  outcome.value = 'The provider is changed.';
}

const rename = useAction(async () => {
  if (name.value === provider.value?.display_name) {
    outcome.value = 'There is nothing to change.';
    return;
  }
  await change({ display_name: name.value });
});

const ask = useAction(async () => {
  const active = await readAll((page) =>
    send(api.GET('/admin/v1/routes', { params: { query: { status: 'active', ...page } } })),
  );
  concerned.value = active.filter((route) => route.provider_slug === provider.value?.slug);
});
/** Only this answer closes the question: a new name that is saved meanwhile must not take its refusal away. */
const disable = useAction(async () => {
  await change({ status: 'disabled' });
  concerned.value = undefined;
  void focusOn(status);
});
watch(concerned, () => {
  disable.refusal = undefined; // it is about the question before
});
watch(() => provider.value?.status, () => {
  concerned.value = undefined; // somebody else may have disabled the provider, and the routes are old then
});
function goBack() {
  concerned.value = undefined;
  void focusOn(heading);
}
const enable = useAction(() => change({ status: 'active' }));
</script>

<template>
  <h1 tabindex="-1">
    Provider
  </h1>
  <ProblemNote :refusal="loading.refusal" />
  <template v-if="provider">
    <FactList
      :facts="[
        { name: 'Slug', value: provider.slug },
        { name: 'Name', value: provider.display_name },
        { name: 'Name in the gateway', value: provider.gateway_provider_name },
        { name: 'Kind', value: provider.kind },
        { name: 'Status', value: provider.status },
        { name: 'Created', value: formatTime(provider.created_at) },
        { name: 'Changed', value: formatTime(provider.updated_at) },
        { name: 'Id', value: provider.id },
      ]"
    />
    <p>
      <a :href="href('provider-models', { provider_id: id })">Models of this provider</a>
    </p>
    <p
      ref="status"
      role="status"
      tabindex="-1"
    >
      {{ outcome }}
    </p>
    <StoppedRoutes :routes="stopped" />

    <template v-if="may('catalog.edit')">
      <h2>Rename</h2>
      <form @submit.prevent="rename.start">
        <TextField
          v-model="name"
          label="Name"
          hint="Public. The slug and the name in the gateway cannot change."
          required
          :maxlength="100"
        />
        <ProblemNote :refusal="rename.refusal" />
        <button
          type="submit"
          :aria-busy="rename.busy"
        >
          Save the name
        </button>
      </form>

      <template v-if="provider.status === 'active'">
        <h2
          ref="heading"
          tabindex="-1"
        >
          Disable
        </h2>
        <form @submit.prevent="ask.start">
          <p>Its active routes stop at once. Enabling the provider again starts none of them.</p>
          <ProblemNote :refusal="ask.refusal" />
          <SecondQuestion
            v-if="concerned"
            yes="Yes, disable the provider"
            :busy="disable.busy"
            @yes="disable.start"
            @no="goBack"
          >
            <template v-if="concerned.length > 0">
              <p>Customers can no longer use these models, unless you give them another route:</p>
              <ul>
                <li
                  v-for="route in concerned"
                  :key="route.id"
                >
                  <a :href="href(`routes/${route.id}`)">{{ route.model_slug }}</a> on {{ route.provider_slug }}
                  {{ route.upstream_model_id }}
                </li>
              </ul>
            </template>
            <p v-else>
              The provider has no active route now. Disable it?
            </p>
            <ProblemNote :refusal="disable.refusal" />
          </SecondQuestion>
          <button
            v-else
            type="submit"
            class="danger"
            :aria-busy="ask.busy"
          >
            Disable the provider
          </button>
        </form>
      </template>
      <template v-else>
        <h2>Enable</h2>
        <form @submit.prevent="enable.start">
          <p>This starts no route. Each one needs a new probe and an activation of its own.</p>
          <ProblemNote :refusal="enable.refusal" />
          <button
            type="submit"
            :aria-busy="enable.busy"
          >
            Enable the provider
          </button>
        </form>
      </template>
    </template>
  </template>
</template>
