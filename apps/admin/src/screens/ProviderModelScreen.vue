<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { ref, shallowRef, watch } from 'vue';
import CapabilityFields from '../components/CapabilityFields.vue';
import ChoiceField from '../components/ChoiceField.vue';
import FactList from '../components/FactList.vue';
import LimitFields from '../components/LimitFields.vue';
import ProblemNote from '../components/ProblemNote.vue';
import ReasonForm from '../components/ReasonForm.vue';
import RouteTable from '../components/RouteTable.vue';
import SecondQuestion from '../components/SecondQuestion.vue';
import StoppedRoutes from '../components/StoppedRoutes.vue';
import { useAction } from '../lib/action';
import { capabilitiesOf, describe, entered, sameCapabilities, setsFlagsBack } from '../lib/capabilities';
import { providerModelStatuses } from '../lib/contract';
import { formatCount, formatTime, yesNo } from '../lib/format';
import { enteredLimits, limitsOf } from '../lib/limits';
import { readAll, useItem, useList } from '../lib/list';
import { linkTo } from '../lib/links';
import { href } from '../lib/router';
import { api, may, send } from '../lib/session';

const { id } = defineProps<{ id: string }>();
const params = { path: { id } };
type Change = Schemas['UpdateProviderModelRequest'];

const { value: model, action: loading } = useItem(() => send(api.GET('/admin/v1/provider-models/{id}', { params })));
const routes = useList((page) =>
  send(api.GET('/admin/v1/routes', { params: { query: { provider_model_id: id, ...page } } })),
);

const limits = ref(enteredLimits());
const capabilities = ref(entered());
const status = ref('');
/** Counts the changes: the forms start anew after each. */
const changes = ref(0);
watch([model, changes], ([loaded]) => {
  if (loaded) {
    limits.value = enteredLimits(loaded);
    capabilities.value = entered(loaded.capabilities);
    status.value = loaded.status;
  }
});

const outcome = ref('');
const stopped = shallowRef<string[]>([]);
const question = shallowRef<{ body: Change; setsBack: boolean; routes: Schemas['Route'][] }>();

async function apply(body: Change) {
  const changed = await send(api.PATCH('/admin/v1/provider-models/{id}', { params, body }));
  const before = model.value;
  model.value = changed;
  changes.value++;
  stopped.value = changed.stopped_routes;
  question.value = undefined;
  outcome.value =
    before && isVerified(before) && !isVerified(changed)
      ? 'The provider model is changed, and it has to be verified again.'
      : 'The provider model is changed.';
  await routes.reload();
}
const confirmed = useAction(async () => {
  if (question.value) {
    await apply(question.value.body);
  }
});

const isVerified = (of: Schemas['ProviderModel']) => of.cap_verified || of.usage_reliability === 'verified';

/** Asks first when the change takes a verification back that somebody gave, or stops a route. */
async function change(body: Change) {
  outcome.value = '';
  stopped.value = [];
  if (!model.value) {
    return;
  }
  const setsBack = isVerified(model.value) && setsFlagsBack(model.value, body);
  if (setsBack || body.cap_verified === false || body.usage_reliability === 'unverified' || body.status === 'disabled') {
    const active = await readAll((page) =>
      send(api.GET('/admin/v1/routes', { params: { query: { provider_model_id: id, status: 'active', ...page } } })),
    );
    if (setsBack || active.length > 0) {
      question.value = { body, setsBack, routes: active };
      return;
    }
  }
  await apply(body);
}

async function changeFacts(reason: string) {
  if (!model.value) {
    return;
  }
  const { modality, ...numbers } = limitsOf(limits.value);
  const can = capabilitiesOf(capabilities.value);
  const body: Omit<Change, 'reason'> = {
    ...(modality === model.value.modality ? {} : { modality }),
    ...(numbers.context_window === model.value.context_window ? {} : { context_window: numbers.context_window }),
    ...(numbers.max_output_tokens === model.value.max_output_tokens ? {} : { max_output_tokens: numbers.max_output_tokens }),
    ...(numbers.default_output_cap === model.value.default_output_cap ? {} : { default_output_cap: numbers.default_output_cap }),
    ...(sameCapabilities(can, model.value.capabilities) ? {} : { capabilities: can }),
  };
  if (Object.keys(body).length === 0) {
    outcome.value = 'There is nothing to change.';
    return;
  }
  await change({ ...body, reason });
}

const changeStatus = async (reason: string) => {
  if (status.value === model.value?.status) {
    outcome.value = 'There is nothing to change.';
    return;
  }
  await change({ status: status.value as Schemas['ProviderModelStatus'], reason });
};
</script>

<template>
  <h1 tabindex="-1">
    Provider model
  </h1>
  <ProblemNote :refusal="loading.refusal" />
  <template v-if="model">
    <FactList
      :facts="[
        { name: 'Model at the provider', value: model.upstream_model_id },
        { name: 'Provider', value: model.provider_slug, link: linkTo('provider', model.provider_id) },
        { name: 'Modality', value: model.modality },
        { name: 'Context window', value: formatCount(model.context_window) },
        { name: 'Most output tokens', value: formatCount(model.max_output_tokens) },
        { name: 'Output cap without a wish', value: formatCount(model.default_output_cap) },
        { name: 'Capabilities', value: describe(model.capabilities) },
        { name: 'Usage reports', value: model.usage_reliability },
        { name: 'Output cap verified', value: yesNo(model.cap_verified) },
        { name: 'Status', value: model.status },
        { name: 'Created', value: formatTime(model.created_at) },
        { name: 'Changed', value: formatTime(model.updated_at) },
        { name: 'Id', value: model.id },
      ]"
    />
    <p v-if="may('prices.view')">
      <a :href="href('provider-prices', { provider_model_id: id })">What the provider charges</a>
    </p>
    <p role="status">
      {{ outcome }}
    </p>
    <StoppedRoutes :routes="stopped" />

    <template v-if="may('catalog.edit')">
      <SecondQuestion
        v-if="question"
        yes="Yes, change it"
        :busy="confirmed.busy"
        @yes="confirmed.start"
        @no="question = undefined"
      >
        <p v-if="question.setsBack">
          The model may do more than what was verified. Both verifications, of the usage reports and of the output
          cap, are taken back. Somebody has to verify them again.
        </p>
        <template v-if="question.routes.length > 0">
          <p>
            {{ question.routes.length === 1 ? 'This active route stops' : 'These active routes stop' }} at once, and
            customers can no longer use the model. Each route needs a new probe and an activation:
          </p>
          <ul>
            <li
              v-for="route in question.routes"
              :key="route.id"
            >
              <a :href="href(`routes/${route.id}`)">{{ route.model_slug }}</a>
            </li>
          </ul>
        </template>
        <p v-else>
          No active route uses the provider model now.
        </p>
        <ProblemNote :refusal="confirmed.refusal" />
      </SecondQuestion>
      <div
        v-show="!question"
        :key="changes"
      >
        <h2>Verification</h2>
        <p>
          Both have to be verified before a route can start. They hold for the values of that time: a model that may
          do more is verified again.
        </p>
        <h3>Usage reports</h3>
        <ReasonForm
          v-if="model.usage_reliability === 'unverified'"
          label="How it was shown that the provider reports the usage correctly"
          button="Call the usage reports verified"
          :minlength="10"
          :run="(reason) => change({ usage_reliability: 'verified', reason })"
        />
        <ReasonForm
          v-else
          label="Why the usage reports are not reliable"
          button="Withdraw the verification of the usage reports"
          danger
          :minlength="10"
          :run="(reason) => change({ usage_reliability: 'unverified', reason })"
        />
        <h3>Output cap</h3>
        <ReasonForm
          v-if="!model.cap_verified"
          label="How it was shown that the provider keeps the output cap"
          button="Call the output cap verified"
          :minlength="10"
          :run="(reason) => change({ cap_verified: true, reason })"
        >
          <p>
            A probe that passed is no proof. If the audit log says that the cap was withdrawn by the system, an answer
            was longer than allowed: find out why first.
          </p>
        </ReasonForm>
        <ReasonForm
          v-else
          label="Why the output cap does not hold"
          button="Withdraw the verification of the output cap"
          danger
          :minlength="10"
          :run="(reason) => change({ cap_verified: false, reason })"
        />

        <h2>Limits and capabilities</h2>
        <ReasonForm
          label="Reason for the change, and where the evidence is"
          button="Save the changes"
          :minlength="10"
          :run="changeFacts"
        >
          <LimitFields v-model="limits" />
          <CapabilityFields v-model="capabilities" />
        </ReasonForm>

        <h2>Status</h2>
        <ReasonForm
          label="Reason for the status"
          button="Change the status"
          :minlength="10"
          :run="changeStatus"
        >
          <ChoiceField
            v-model="status"
            label="Status"
            :choices="providerModelStatuses"
            hint="deprecated keeps its active routes and starts no other one. disabled stops them at once."
          />
        </ReasonForm>
      </div>
    </template>

    <h2>Routes</h2>
    <RouteTable :list="routes" />
  </template>
</template>
