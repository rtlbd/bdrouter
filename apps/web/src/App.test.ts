import { expect, test } from 'vitest';
import { createSSRApp } from 'vue';
import { renderToString } from 'vue/server-renderer';
import App from './App.vue';

const render = (apiBaseUrl: string) => renderToString(createSSRApp(App, { apiBaseUrl }));

test('says what the page is and shows the configured API address', async () => {
  const html = await render('http://api.test');

  expect(html).toContain('BDRouter Console');
  expect(html).toContain('development skeleton');
  expect(html).toContain('http://api.test');
});

test('without a configured address, names the origin of the page', async () => {
  expect(await render('')).toContain('Same origin as this page');
});
