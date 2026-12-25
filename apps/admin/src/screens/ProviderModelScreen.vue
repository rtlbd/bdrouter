<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { ref, shallowRef, useTemplateRef, watch } from 'vue';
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
import { focusOn } from '../lib/focus';
import { formatCount, formatTime, yesNo } from '../lib/format';
import { enteredLimits, limitsOf } from '../lib/limits';
import { readAll, useItem, useList } from '../lib/list';
import { linkTo } from '../lib/links';
import { href } from '../lib/router';
import { api, asRefusal, may, type Refusal, send } from '../lib/session';

const { id } = defineProps<{ id: string }>();
const params = { path: { id } };
type Change = Schemas['UpdateProviderModelRequest'];

const { value: model, action: loading, set, renew } = useItem(() => send(api.GET('/admin/v1/provider-models/{id}', { params })));
const routes = useList((page) =>
  send(api.GET('/admin/v1/routes', { params: { query: { provider_model_id: id, ...page } } })),
);

const limits = ref(enteredLimits());
const capabilities = ref(entered());
const status = ref('');
/** Counts the changes: the forms start anew after each. */
const changes = ref(0);
watch([() => model.value?.updated_at, changes], () => {
  const loaded = model.value;
  if (loaded) {
    limits.value = enteredLimits(loaded);
    capabilities.value = entered(loaded.capabilities);
    status.value = loaded.status;
  }
});

const outcome = ref('');
const stopped = shallowRef<string[]>([]);
const question = shallowRef<{ body: Change; setsBack: boolean; routes: Schemas['Route'][] }>();
/** The provider model has changed since it was read. It is shown beside the new values: the form can be another one now. */
const conflict = shallowRef<Refusal>();

const statusLine = useTemplateRef<HTMLElement>('statusLine');
const usageHeading = useTemplateRef<HTMLElement>('usageHeading');
const capHeading = useTemplateRef<HTMLElement>('capHeading');
const factsHeading = useTemplateRef<HTMLElement>('factsHeading');
const statusHeading = useTemplateRef<HTMLElement>('statusHeading');
const headingOf = (body: Change) =>
  body.usage_reliability !== undefined
    ? usageHeading
    : body.cap_verified !== undefined
      ? capHeading
      : body.status !== undefined
        ? statusHeading
        : factsHeading;

/** Counts what the person starts, so that a late reading says nothing about something newer. */
let run = 0;
function begin(said = '') {
  run++;
  outcome.value = said;
  stopped.value = [];
  conflict.value = undefined;
}

/** The question is about values that no longer hold. What was typed as a reason stays. */
function close(said: string) {
  outcome.value = said;
  question.value = undefined;
  void focusOn(statusLine);
}

async function apply(body: Change) {
  const mine = ++run;
  let changed: Schemas['UpdatedProviderModel'];
  try {
    changed = await send(api.PATCH('/admin/v1/provider-models/{id}', { params, body }));
  } catch (error) {
    const refusal = asRefusal(error);
    if (refusal.code === 'conflict') {
      close('This request changed nothing: the provider model has changed since it was read, perhaps by an earlier try of yours.');
      conflict.value = refusal;
      void renew().then((read) => {
        if (mine === run) {
          outcome.value += read ? ' These are the values of now.' : ' The new values could not be read. Load the page again.';
          void routes.reload();
        }
      });
      return;
    }
    if (refusal.code === 'no_answer') {
      // The change may have been carried out all the same.
      void renew().then((read) => {
        if (mine === run && read && model.value?.updated_at !== body.seen_updated_at) {
          close('No answer came, and the provider model has changed since it was read, perhaps by this request. These are the values of now.');
          void routes.reload();
        }
      });
    }
    throw refusal;
  }
  const before = model.value;
  set(changed);
  changes.value++;
  stopped.value = changed.stopped_routes;
  if (question.value) {
    question.value = undefined;
    void focusOn(statusLine);
  }
  outcome.value =
    before && isVerified(before) && !isVerified(changed)
      ? 'The provider model is changed, and it has to be verified again.'
      : 'The provider model is changed.';
  void routes.reload();
}
const confirmed = useAction(async () => {
  if (question.value) {
    await apply(question.value.body);
  }
});
watch(question, () => {
  confirmed.refusal = undefined; // it is about the question before
});
function goBack() {
  const { body } = question.value ?? {};
  question.value = undefined;
  if (body) {
    void focusOn(headingOf(body));
  }
}

const isVerified = (of: Schemas['ProviderModel']) => of.cap_verified || of.usage_reliability === 'verified';

/** Asks first when the change takes a verification back that somebody gave, or stops a route. */
async function change(wanted: Omit<Change, 'seen_updated_at'>) {
  begin();
  if (!model.value) {
    return;
  }
  // The text as it was read: a Date would lose the microseconds.
  const body: Change = { ...wanted, seen_updated_at: model.value.updated_at };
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
  const body: Omit<Change, 'reason' | 'seen_updated_at'> = {
    ...(modality === model.value.modality ? {} : { modality }),
    ...(numbers.context_window === model.value.context_window ? {} : { context_window: numbers.context_window }),
    ...(numbers.max_output_tokens === model.value.max_output_tokens ? {} : { max_output_tokens: numbers.max_output_tokens }),
    ...(numbers.default_output_cap === model.value.default_output_cap ? {} : { default_output_cap: numbers.default_output_cap }),
    ...(sameCapabilities(can, model.value.capabilities) ? {} : { capabilities: can }),
  };
  if (Object.keys(body).length === 0) {
    begin('There is nothing to change.');
    return;
  }
  await change({ ...body, reason });
}

const changeStatus = async (reason: string) => {
  if (status.value === model.value?.status) {
    begin('There is nothing to change.');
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
    <p
      ref="statusLine"
      role="status"
      tabindex="-1"
    >
      {{ outcome }}
    </p>
    <ProblemNote :refusal="conflict" />
    <StoppedRoutes :routes="stopped" />

    <template v-if="may('catalog.edit')">
      <SecondQuestion
        v-if="question"
        yes="Yes, change it"
        :busy="confirmed.busy"
        @yes="confirmed.start"
        @no="goBack"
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
        <h3
          ref="usageHeading"
          tabindex="-1"
        >
          Usage reports
        </h3>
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
        <h3
          ref="capHeading"
          tabindex="-1"
        >
          Output cap
        </h3>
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

        <h2
          ref="factsHeading"
          tabindex="-1"
        >
          Limits and capabilities
        </h2>
        <ReasonForm
          label="Reason for the change, and where the evidence is"
          button="Save the changes"
          :minlength="10"
          :run="changeFacts"
        >
          <LimitFields v-model="limits" />
          <CapabilityFields v-model="capabilities" />
        </ReasonForm>

        <h2
          ref="statusHeading"
          tabindex="-1"
        >
          Status
        </h2>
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
