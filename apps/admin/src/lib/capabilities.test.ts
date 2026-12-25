import { expect, test } from 'vitest';
import { providerModel } from '../testing/console';
import { type Capabilities, capabilitiesOf, describe, entered, sameCapabilities, setsFlagsBack } from './capabilities';

const can = (more: Capabilities): { capabilities: Capabilities } => ({
  capabilities: { streaming: true, vision: true, image_input_tokens: 1000, reasoning_efforts: ['low'], ...more },
});

// The same cases as the trigger "verification" of migration 0018, which decides.
test.each([
  ['nothing', {}, false],
  ['a lower limit', { max_output_tokens: 100 }, false],
  ['a higher limit', { max_output_tokens: 4097 }, true],
  ['another modality', { modality: 'embedding' as const, max_output_tokens: null }, true],
  ['another default', { default_output_cap: 4096, context_window: null }, false],
  ['the same capabilities', can({}), false],
  ['a new capability', can({ tools: true }), true],
  ['one that is said to be no', can({ tools: false }), false],
  ['prompt caching, which is only shown', can({ prompt_caching: true }), false],
  ['one less', can({ vision: false }), false],
  ['a new effort', can({ reasoning_efforts: ['low', 'high'] }), true],
  ['no effort', can({ reasoning_efforts: [] }), false],
  ['fewer tokens for an image', can({ image_input_tokens: 999 }), true],
  ['more tokens for an image', can({ image_input_tokens: 1001 }), false],
])('%s sets the verified flags back: %s', (_, change, expected) => {
  expect(setsFlagsBack(providerModel(can({})), { ...change, reason: 'Because.' })).toBe(expected);
});

test('a new number of tokens for an image sets the flags back, whatever it is', () => {
  const change = { capabilities: { streaming: true, image_input_tokens: 100_000 }, reason: 'Because.' };
  expect(setsFlagsBack(providerModel({ capabilities: { streaming: true } }), change)).toBe(true);
});

test('the form gives back what it got, without what is no', () => {
  const all: Capabilities = { ...can({}).capabilities, tools: false, reasoning_efforts: ['high', 'low'] };
  expect(capabilitiesOf(entered(all))).toEqual({
    streaming: true, vision: true, image_input_tokens: 1000, reasoning_efforts: ['low', 'high'],
  });
  expect(sameCapabilities(all, capabilitiesOf(entered(all)))).toBe(true);
  expect(sameCapabilities({}, { reasoning_efforts: [], tools: false })).toBe(true);
  expect(sameCapabilities({}, { tools: true })).toBe(false);
  expect(describe(all)).toBe('Streaming; Vision; 1,000 input tokens for an image; reasoning efforts high, low');
  expect(describe({})).toBe('none');
});
