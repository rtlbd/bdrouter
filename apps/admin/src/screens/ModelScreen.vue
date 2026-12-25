<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { computed, ref, watch } from 'vue';
import ConditionList from '../components/ConditionList.vue';
import FactList from '../components/FactList.vue';
import PriceFacts from '../components/PriceFacts.vue';
import ProblemNote from '../components/ProblemNote.vue';
import PublicFields from '../components/PublicFields.vue';
import RouteTable from '../components/RouteTable.vue';
import { useAction } from '../lib/action';
import { serviceConditions } from '../lib/conditions';
import { formatTime } from '../lib/format';
import { fixedList, useItem } from '../lib/list';
import { enteredPublic, publicOf } from '../lib/models';
import { href } from '../lib/router';
import { api, may, send } from '../lib/session';

const { id } = defineProps<{ id: string }>();
const params = { path: { id } };

const { value: model, action: loading, set, renew } = useItem(() => send(api.GET('/admin/v1/models/{id}', { params })));
const routes = computed(() => fixedList(model.value?.routes ?? []));
const activeRoute = computed(() => model.value?.routes.find((route) => route.status === 'active'));

const form = ref(enteredPublic());
const outcome = ref('');
watch(model, (loaded) => {
  form.value = enteredPublic(loaded);
});

/**
 * The answer has neither the routes nor the conditions, which the change can concern: read it all again.
 * Until then the page has what the answer says, or a next change would be compared with the old values.
 */
async function change(body: Schemas['UpdateModelRequest']) {
  outcome.value = '';
  const changed = await send(api.PATCH('/admin/v1/models/{id}', { params, body }));
  if (model.value) {
    set({ ...model.value, ...changed });
  }
  outcome.value = 'The model is changed.';
  void renew();
}

const save = useAction(async () => {
  const entered = publicOf(form.value);
  const before = model.value && publicOf(enteredPublic(model.value));
  const names = ['display_name', 'description', 'family', 'visibility'] as const;
  const body = Object.fromEntries(names.filter((n) => entered[n] !== before?.[n]).map((n) => [n, entered[n]]));
  if (Object.keys(body).length === 0) {
    outcome.value = 'There is nothing to change.';
    return;
  }
  await change(body);
});
const setStatus = useAction(async (status: Schemas['ModelStatus']) => {
  try {
    await change({ status });
  } catch (error) {
    void renew(); // the conditions have changed since they were read
    throw error;
  }
});

const effects: Record<Schemas['ModelStatus'], string> = {
  draft: 'Nobody but staff sees a draft.',
  active: 'Customers can use the model, and the lists show it.',
  deprecated: 'Customers can still use the model. The lists no longer show it.',
  disabled: 'Customers cannot use the model.',
};
</script>

<template>
  <h1 tabindex="-1">
    Model
  </h1>
  <ProblemNote :refusal="loading.refusal" />
  <template v-if="model">
    <FactList
      :facts="[
        { name: 'Slug', value: model.slug },
        { name: 'Name', value: model.display_name },
        { name: 'Description', value: model.description },
        { name: 'Family', value: model.family },
        { name: 'Modality', value: model.modality },
        { name: 'Visibility', value: model.visibility },
        { name: 'Status', value: model.status },
        { name: 'Created', value: formatTime(model.created_at) },
        { name: 'Changed', value: formatTime(model.updated_at) },
        { name: 'Id', value: model.id },
      ]"
    />
    <p
      v-if="model.unmet.length > 0 && (model.status === 'active' || model.status === 'deprecated')"
      class="notice"
    >
      The model is {{ model.status }}, but nobody can use it: requests for it are refused until every condition
      below is met.
    </p>
    <p
      v-if="model.visibility === 'private' && model.status !== 'draft'"
      class="notice"
    >
      The model is private, so nobody can use it for now.
    </p>

    <h2>Conditions</h2>
    <ConditionList
      :conditions="serviceConditions(activeRoute !== undefined)"
      :unmet="model.unmet"
      :ways="activeRoute ? { probe_failed: { text: 'Open the route.', href: href(`routes/${activeRoute.id}`) } } : {}"
    />

    <h2>Routes</h2>
    <RouteTable
      v-if="model.routes.length > 0"
      :list="routes"
    />
    <p v-else>
      The model has no route.
    </p>
    <p v-if="may('catalog.edit')">
      <a :href="href('routes', { model_id: id })">Make a route for this model</a>
    </p>

    <h2>List price</h2>
    <PriceFacts
      v-if="model.price"
      :price="model.price"
    />
    <p v-else>
      No price is in force. Requests for the model are refused with 503 until there is one.
    </p>
    <p
      v-if="model.routes.length === 0"
      class="notice"
    >
      Make the route first: a price counts only for the routes that existed when it was requested.
    </p>
    <p v-if="may('prices.view')">
      <a :href="href('model-prices', { model_id: id })">Versions of the price</a>
    </p>

    <p role="status">
      {{ outcome }}
    </p>
    <template v-if="may('catalog.edit')">
      <h2>Status</h2>
      <ProblemNote :refusal="setStatus.refusal" />
      <form
        v-if="model.status !== 'active'"
        @submit.prevent="setStatus.start('active')"
      >
        <p id="activation">
          {{ effects.active }}
          <strong v-if="model.unmet.length > 0">That needs every condition above.</strong>
        </p>
        <button
          type="submit"
          :disabled="model.unmet.length > 0"
          :aria-busy="setStatus.busy"
          aria-describedby="activation"
        >
          Activate the model
        </button>
      </form>
      <form
        v-if="model.status === 'active'"
        @submit.prevent="setStatus.start('deprecated')"
      >
        <p>{{ effects.deprecated }}</p>
        <button
          type="submit"
          :aria-busy="setStatus.busy"
        >
          Deprecate the model
        </button>
      </form>
      <form
        v-if="model.status !== 'disabled'"
        @submit.prevent="setStatus.start('disabled')"
      >
        <p>{{ effects.disabled }} Its routes stay as they are.</p>
        <button
          type="submit"
          class="danger"
          :aria-busy="setStatus.busy"
        >
          Disable the model
        </button>
      </form>

      <h2>What customers read</h2>
      <form @submit.prevent="save.start">
        <PublicFields v-model="form" />
        <ProblemNote :refusal="save.refusal" />
        <button
          type="submit"
          :aria-busy="save.busy"
        >
          Save the changes
        </button>
      </form>
    </template>
  </template>
</template>
