import { nextTick, type Ref } from 'vue';

/**
 * Moves the focus after a question or a form has closed. The button that had it is gone then, and the
 * next Tab would begin at the top of the page.
 */
export async function focusOn(target: Readonly<Ref<HTMLElement | null>>): Promise<void> {
  await nextTick();
  target.value?.focus();
}
