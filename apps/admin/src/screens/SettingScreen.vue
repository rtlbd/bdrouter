<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { computed, ref, shallowRef, useTemplateRef, watch } from 'vue';
import ChoiceField from '../components/ChoiceField.vue';
import FactList from '../components/FactList.vue';
import ProblemNote from '../components/ProblemNote.vue';
import ReasonField from '../components/ReasonField.vue';
import SecondQuestion from '../components/SecondQuestion.vue';
import TextField from '../components/TextField.vue';
import { useAction, useIntention } from '../lib/action';
import { readDrain } from '../lib/drain';
import { focusOn } from '../lib/focus';
import { formatTime, yesNo } from '../lib/format';
import { linkTo } from '../lib/links';
import { useItem } from '../lib/list';
import { href } from '../lib/router';
import { api, may, send } from '../lib/session';
import { aboutSetting, formatSetting } from '../lib/settings';

/** The key of the setting. */
const { id } = defineProps<{ id: string }>();
const path = { key: id as Schemas['SystemSettingKey'] }; // an unknown one is a 404

const { value: setting, action: loading, set } = useItem(() =>
  send(api.GET('/admin/v1/system-settings/{key}', { params: { path } })),
);
const about = computed(() => aboutSetting(id));

/** 'on' or 'off', or a number; '' while the field is empty. */
const entered = ref<string | number>('');
const reason = ref('');
watch(setting, (loaded) => {
  if (loaded) {
    entered.value = typeof loaded.value === 'boolean' ? formatSetting(id, loaded.value) : loaded.value;
  }
});
const wanted = computed(() =>
  typeof setting.value?.value === 'boolean' ? entered.value === 'on' : entered.value,
);

type Body = Schemas['UpdateSystemSettingRequest'];
const question = shallowRef<Body>();
const heading = useTemplateRef<HTMLElement>('heading');
const status = useTemplateRef<HTMLElement>('status');
const outcome = ref('');
const approvalId = ref('');
const intention = useIntention();

async function apply(body: Body) {
  const answer = await send(
    api.PUT('/admin/v1/system-settings/{key}', { params: { path, header: intention.header(body) }, body }),
  );
  intention.done();
  if (question.value) {
    question.value = undefined;
    void focusOn(status);
  }
  reason.value = '';
  if ('payload' in answer) {
    approvalId.value = answer.id; // 202: a second person decides
    return;
  }
  set(answer);
  outcome.value = 'The setting is changed.';
  void readDrain(); // a reading that hangs must not keep the next change waiting
}

const change = useAction(async () => {
  outcome.value = '';
  approvalId.value = '';
  if (wanted.value === setting.value?.value) {
    outcome.value = 'There is nothing to change.';
    return;
  }
  if (typeof wanted.value === 'string') {
    outcome.value = 'Enter a number first.'; // an empty field must not count as 0
    return;
  }
  const body = { value: wanted.value, reason: reason.value };
  if (about.value.question) {
    question.value = body;
    return;
  }
  await apply(body);
});
const confirmed = useAction(async () => {
  if (question.value) {
    await apply(question.value);
  }
});
watch(question, () => {
  confirmed.refusal = undefined; // it is about the question before
});
function goBack() {
  question.value = undefined;
  void focusOn(heading);
}
</script>

<template>
  <h1 tabindex="-1">
    Setting
  </h1>
  <ProblemNote :refusal="loading.refusal" />
  <template v-if="setting">
    <FactList
      :facts="[
        { name: 'Setting', value: setting.key },
        { name: 'Meaning', value: about.meaning },
        { name: 'Value', value: formatSetting(setting.key, setting.value) },
        { name: 'A higher value needs a second person', value: yesNo(setting.raise_needs_approval) },
        { name: 'Changed by', value: setting.updated_by ?? 'the installation', link: linkTo('staff_user', setting.updated_by) },
        { name: 'Changed', value: formatTime(setting.updated_at) },
      ]"
    />
    <p
      ref="status"
      role="status"
      tabindex="-1"
    >
      {{ outcome }}
      <template v-if="approvalId">
        Nothing has changed yet. <a :href="href(`approvals/${approvalId}`)">The approval request</a> waits for a second
        person.
      </template>
    </p>
    <template v-if="may('settings.edit')">
      <h2
        ref="heading"
        tabindex="-1"
      >
        Change
      </h2>
      <SecondQuestion
        v-if="question"
        :yes="`Yes, set it to ${formatSetting(id, question.value)}`"
        :busy="confirmed.busy"
        @yes="confirmed.start"
        @no="goBack"
      >
        <p>
          Change <code>{{ id }}</code> from {{ formatSetting(id, setting.value) }} to
          <strong>{{ formatSetting(id, question.value) }}</strong>?
        </p>
        <p>{{ about.question?.(question.value) }}</p>
        <ProblemNote :refusal="confirmed.refusal" />
      </SecondQuestion>
      <form
        v-else
        @submit.prevent="change.start"
      >
        <ChoiceField
          v-if="typeof setting.value === 'boolean'"
          v-model="(entered as string)"
          label="New value"
          :choices="['on', 'off']"
        />
        <TextField
          v-else
          v-model="entered"
          :label="`New value${about.number ? `, in ${about.number.unit}` : ''}`"
          type="number"
          required
          :min="about.number?.min"
          :max="about.number?.max"
          :hint="entered === '' ? '' : `That is ${formatSetting(id, Number(entered))}.`"
        />
        <ReasonField
          v-model="reason"
          label="Reason for the change"
        />
        <ProblemNote :refusal="change.refusal" />
        <button
          type="submit"
          :aria-busy="change.busy"
        >
          Change the setting
        </button>
      </form>
    </template>
  </template>
</template>
