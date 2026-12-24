import { shallowRef } from 'vue';

/**
 * The address of a screen is the part behind #, for example #/orgs/<id> or #/requests?org_id=<id>.
 * It works with every web server, and no server log sees it.
 */
export interface Route {
  /** Counts the navigations. A screen starts anew with each, also when it is the same one. */
  visit: number;
  screen: string;
  id: string | undefined;
  query: URLSearchParams;
}

let visits = 0;

/** The address that the page shows already. */
let shown = '';

function read(): Route {
  shown = window.location.hash;
  const [path = '', query = ''] = window.location.hash.replace(/^#\/?/, '').split('?', 2);
  const [screen = '', id] = path.split('/', 2);
  return { visit: ++visits, screen, id: id || undefined, query: new URLSearchParams(query) };
}

export const route = shallowRef(read());

const follow = () => {
  if (window.location.hash !== shown) {
    route.value = read();
  }
};

/** Starts to follow the address, and returns the function that stops it. */
export function followAddress(): () => void {
  route.value = read();
  window.addEventListener('hashchange', follow);
  return () => {
    window.removeEventListener('hashchange', follow);
  };
}

export function href(path: string, query: Record<string, string> = {}): string {
  const text = new URLSearchParams(query).toString();
  return `#/${path}${text === '' ? '' : `?${text}`}`;
}

export function navigate(path: string, query: Record<string, string> = {}): void {
  window.location.hash = href(path, query);
  follow(); // the event comes later, and until then the page would show the screen before
}

/** Notes in the address what the screen shows by now. The screen stays as it is. */
export function amendAddress(address: string): void {
  if (address !== window.location.hash) {
    window.history.pushState(null, '', address);
    shown = window.location.hash;
  }
}
