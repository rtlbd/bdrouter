import { computed, type ComputedRef, onUnmounted, ref } from 'vue';

/**
 * The clock of the server, by the Date header of its last answer. The clock of the computer can be
 * wrong, and an old check of the gateway must not look like a new one because of it.
 */
const ahead = ref(0);

export function noteServerTime(date: string | null): void {
  const time = Date.parse(date ?? '');
  if (!Number.isNaN(time)) {
    ahead.value = time - Date.now();
  }
}

export const serverNow = (): number => Date.now() + ahead.value;

/** The time of the server for a screen that stays open. It asks the server for nothing. */
export function useNow(): ComputedRef<number> {
  const local = ref(Date.now());
  const timer = setInterval(() => {
    local.value = Date.now();
  }, 5000);
  onUnmounted(() => {
    clearInterval(timer);
  });
  return computed(() => local.value + ahead.value);
}
