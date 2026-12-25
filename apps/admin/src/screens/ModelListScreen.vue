<script setup lang="ts">
import type { Query, Schemas } from '@bdrouter/api-client/admin';
import { reactive, ref } from 'vue';
import ChoiceField from '../components/ChoiceField.vue';
import FilterForm from '../components/FilterForm.vue';
import ListTable from '../components/ListTable.vue';
import ProblemNote from '../components/ProblemNote.vue';
import PublicFields from '../components/PublicFields.vue';
import TextField from '../components/TextField.vue';
import { useAction, useIntention } from '../lib/action';
import { modalities, modelStatuses, visibilities } from '../lib/contract';
import { formatTime } from '../lib/format';
import { useFilters, useList } from '../lib/list';
import { enteredPublic, publicOf } from '../lib/models';
import { href } from '../lib/router';
import { api, may, send } from '../lib/session';

const filters = useFilters<Query<'/admin/v1/models'>>([
  { name: 'status', label: 'Status', choices: modelStatuses },
  { name: 'modality', label: 'Modality', choices: modalities },
  { name: 'visibility', label: 'Visibility', choices: visibilities },
]);
const list = useList((page) =>
  send(api.GET('/admin/v1/models', { params: { query: { ...filters.query(), ...page } } })),
);

const empty = () => ({ slug: '', modality: 'chat', shown: enteredPublic() });
const form = reactive(empty());
const created = ref<Schemas['Model']>();
const intention = useIntention();

const create = useAction(async () => {
  created.value = undefined;
  const body = { slug: form.slug, modality: form.modality as Schemas['Modality'], ...publicOf(form.shown) };
  created.value = await send(api.POST('/admin/v1/models', { params: { header: intention.header(body) }, body }));
  intention.done();
  Object.assign(form, empty());
  await list.reload();
});
</script>

<template>
  <h1 tabindex="-1">
    Models
  </h1>
  <FilterForm
    :fields="filters.fields"
    :values="filters.values"
    @apply="(values) => { filters.set(values); void list.reload(); }"
  />
  <ListTable
    v-slot="{ row }"
    :list="list"
    caption="Models"
    :columns="['Slug', 'Name', 'Modality', 'Visibility', 'Status', 'Created']"
  >
    <td><a :href="href(`models/${row.id}`)">{{ row.slug }}</a></td>
    <td>{{ row.display_name }}</td>
    <td>{{ row.modality }}</td>
    <td>{{ row.visibility }}</td>
    <td>{{ row.status }}</td>
    <td class="time">
      {{ formatTime(row.created_at) }}
    </td>
  </ListTable>

  <template v-if="may('catalog.edit')">
    <h2>New model</h2>
    <form @submit.prevent="create.start">
      <p>What customers ask for by its slug. It starts as a draft, which nobody else sees.</p>
      <TextField
        v-model="form.slug"
        label="Slug"
        hint="It never changes and is never free again, also when it is mistyped. One or two parts of small letters and digits, joined by a slash, for example family/model-1.5."
        required
        pattern="[a-z0-9]+([._\-][a-z0-9]+)*(\/[a-z0-9]+([._\-][a-z0-9]+)*)?"
        :maxlength="128"
      />
      <ChoiceField
        v-model="form.modality"
        label="Modality"
        :choices="modalities"
        hint="It never changes."
      />
      <PublicFields v-model="form.shown" />
      <ProblemNote :refusal="create.refusal" />
      <p
        v-if="created"
        role="status"
      >
        <a :href="href(`models/${created.id}`)">{{ created.slug }}</a> was created. Next it needs a route, and then a
        price.
      </p>
      <button
        type="submit"
        :aria-busy="create.busy"
      >
        Create the model
      </button>
    </form>
  </template>
</template>
