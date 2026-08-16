export const pageIds = [
  'overview',
  'setup',
  'login',
  'backends',
  'models',
  'keys',
  'usage',
  'billing',
  'alerts',
  'audit',
  'settings',
] as const;

export type PageId = (typeof pageIds)[number];

const pageIdSet = new Set<string>(pageIds);

export function resolvePage(hash: string): PageId {
  const candidate = hash.replace(/^#\/?/, '').split(/[/?]/, 1)[0];
  return pageIdSet.has(candidate) ? (candidate as PageId) : 'overview';
}

export function pageHref(page: PageId): string {
  return `#/${page}`;
}
