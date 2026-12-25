<script setup lang="ts">
import type { Schemas } from '@bdrouter/api-client/admin';
import { type Component, computed, nextTick, onMounted, onUnmounted, useTemplateRef, watch } from 'vue';
import ProblemNote from './components/ProblemNote.vue';
import { useAction } from './lib/action';
import { drain, readDrain } from './lib/drain';
import { formatTime } from './lib/format';
import { followAddress, href, route } from './lib/router';
import { logout, may, resume, session } from './lib/session';
import AccountScreen from './screens/AccountScreen.vue';
import ApprovalListScreen from './screens/ApprovalListScreen.vue';
import ApprovalScreen from './screens/ApprovalScreen.vue';
import AuditLogScreen from './screens/AuditLogScreen.vue';
import DailyReviewScreen from './screens/DailyReviewScreen.vue';
import EnrolmentScreen from './screens/EnrolmentScreen.vue';
import FxRateListScreen from './screens/FxRateListScreen.vue';
import GatewayScreen from './screens/GatewayScreen.vue';
import LoginScreen from './screens/LoginScreen.vue';
import ModelListScreen from './screens/ModelListScreen.vue';
import ModelPriceListScreen from './screens/ModelPriceListScreen.vue';
import ModelScreen from './screens/ModelScreen.vue';
import OrganizationListScreen from './screens/OrganizationListScreen.vue';
import OrganizationScreen from './screens/OrganizationScreen.vue';
import ProviderListScreen from './screens/ProviderListScreen.vue';
import ProviderModelListScreen from './screens/ProviderModelListScreen.vue';
import ProviderModelScreen from './screens/ProviderModelScreen.vue';
import ProviderPriceListScreen from './screens/ProviderPriceListScreen.vue';
import ProviderScreen from './screens/ProviderScreen.vue';
import RequestListScreen from './screens/RequestListScreen.vue';
import RequestScreen from './screens/RequestScreen.vue';
import RouteListScreen from './screens/RouteListScreen.vue';
import RouteScreen from './screens/RouteScreen.vue';
import SecondFactorScreen from './screens/SecondFactorScreen.vue';
import SettingListScreen from './screens/SettingListScreen.vue';
import SettingScreen from './screens/SettingScreen.vue';
import StaffListScreen from './screens/StaffListScreen.vue';
import StaffScreen from './screens/StaffScreen.vue';
import UserListScreen from './screens/UserListScreen.vue';
import UserScreen from './screens/UserScreen.vue';
import WalletListScreen from './screens/WalletListScreen.vue';
import WalletScreen from './screens/WalletScreen.vue';

interface Area {
  title: string;
  permission: Schemas['Permission'];
  list: Component;
  item?: Component;
}

const areas: Record<string, Area> = {
  orgs: { title: 'Organizations', permission: 'orgs.view', list: OrganizationListScreen, item: OrganizationScreen },
  users: { title: 'Users', permission: 'users.view', list: UserListScreen, item: UserScreen },
  wallets: { title: 'Wallets', permission: 'wallets.view', list: WalletListScreen, item: WalletScreen },
  requests: { title: 'Requests', permission: 'requests.view', list: RequestListScreen, item: RequestScreen },
  models: { title: 'Models', permission: 'catalog.view', list: ModelListScreen, item: ModelScreen },
  routes: { title: 'Routes', permission: 'catalog.view', list: RouteListScreen, item: RouteScreen },
  'provider-models': {
    title: 'Provider models',
    permission: 'catalog.view',
    list: ProviderModelListScreen,
    item: ProviderModelScreen,
  },
  providers: { title: 'Providers', permission: 'catalog.view', list: ProviderListScreen, item: ProviderScreen },
  'model-prices': { title: 'List prices', permission: 'prices.view', list: ModelPriceListScreen },
  'provider-prices': { title: 'Provider prices', permission: 'prices.view', list: ProviderPriceListScreen },
  'fx-rates': { title: 'Exchange rates', permission: 'prices.view', list: FxRateListScreen },
  approvals: { title: 'Approvals', permission: 'approvals.view', list: ApprovalListScreen, item: ApprovalScreen },
  'daily-review': { title: 'Daily review', permission: 'audit.view', list: DailyReviewScreen },
  staff: { title: 'Staff', permission: 'staff.manage', list: StaffListScreen, item: StaffScreen },
  'audit-logs': { title: 'Audit log', permission: 'audit.view', list: AuditLogScreen },
  gateway: { title: 'Gateway', permission: 'gateway.view', list: GatewayScreen },
  'system-settings': { title: 'Settings', permission: 'settings.view', list: SettingListScreen, item: SettingScreen },
};

const step = computed(() => session.step);
const area = computed(() => (Object.hasOwn(areas, route.value.screen) ? areas[route.value.screen] : undefined));
const screen = computed(() => (route.value.id === undefined ? area.value?.list : area.value?.item));
const isAccount = computed(() => route.value.screen === '' || route.value.screen === 'account');

/** Another staff user in the same tab does not see what the screen had read for the one before. */
const key = computed(() => `${step.value.name === 'signedIn' ? step.value.me.id : ''} ${String(route.value.visit)}`);

const signOut = useAction(logout);

const main = useTemplateRef('main');

// A new screen gets the focus on its heading, so that a screen reader says where the page is.
watch([key, () => step.value.name], async () => {
  const signedIn = step.value.name === 'signedIn';
  const title = isAccount.value ? 'Your account' : (area.value?.title ?? 'Not found');
  document.title = `${signedIn ? `${title} – ` : ''}BDRouter Staff`;
  await nextTick();
  main.value?.querySelector('h1')?.focus();
});

watch(key, readDrain);

let stop = () => {};
onMounted(() => {
  stop = followAddress();
  void resume();
});
onUnmounted(() => {
  stop();
});
</script>

<template>
  <header v-if="step.name === 'signedIn'">
    <strong>BDRouter Staff</strong>
    <nav aria-label="Areas">
      <ul>
        <template
          v-for="(entry, path) in areas"
          :key="path"
        >
          <li v-if="may(entry.permission)">
            <a
              :href="href(path)"
              :aria-current="route.screen === path ? 'page' : undefined"
            >{{ entry.title }}</a>
          </li>
        </template>
      </ul>
    </nav>
    <a
      :href="href('account')"
      :aria-current="isAccount ? 'page' : undefined"
    >{{ step.me.email }} ({{ step.me.role }})</a>
    <button
      type="button"
      class="quiet"
      :aria-busy="signOut.busy"
      @click="signOut.start"
    >
      Sign out
    </button>
  </header>
  <main
    ref="main"
    :class="{ narrow: step.name !== 'signedIn' }"
  >
    <p
      v-if="step.name === 'starting'"
      role="status"
    >
      Loading …
    </p>
    <template v-else-if="step.name === 'unreachable'">
      <h1 tabindex="-1">
        BDRouter Staff
      </h1>
      <ProblemNote :refusal="step.refusal" />
      <button
        type="button"
        @click="resume()"
      >
        Try again
      </button>
    </template>
    <LoginScreen
      v-else-if="step.name === 'signedOut'"
      :notice="step.notice"
    />
    <SecondFactorScreen v-else-if="step.name === 'secondFactor'" />
    <EnrolmentScreen v-else-if="step.name === 'enrolment'" />
    <template v-else>
      <ProblemNote :refusal="signOut.refusal" />
      <p
        v-if="drain.state?.on"
        class="drain"
        role="status"
      >
        <strong>Drain mode is on since {{ formatTime(drain.state.since) }}.</strong> New requests of customers are
        refused. <a :href="href('gateway')">See the gateway</a>
      </p>
      <p
        v-if="drain.unknown"
        class="notice"
        role="status"
      >
        Whether drain mode is on could not be read.
      </p>
      <AccountScreen
        v-if="isAccount"
        :key="key"
        :me="step.me"
        :notice="step.notice"
      />
      <template v-else-if="!area || !screen">
        <h1 tabindex="-1">
          Not found
        </h1>
        <p>There is no such page.</p>
      </template>
      <template v-else-if="!may(area.permission)">
        <h1 tabindex="-1">
          {{ area.title }}
        </h1>
        <p>Your role does not include this area.</p>
      </template>
      <component
        :is="screen"
        v-else
        v-bind="route.id === undefined ? {} : { id: route.id }"
        :key="key"
      />
    </template>
  </main>
</template>
