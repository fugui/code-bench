export interface RemoteContainer {
  init: (shareScope: unknown) => Promise<void> | void;
  get: (module: string) => Promise<() => unknown>;
}

export interface ModuleMeta {
  key: string;
  path: string;
  entry: string;
  title: string;
  icon?: string;
  description?: string;
  superAdminOnly?: boolean;
  order?: number;
  defaultPinned?: boolean;
  stage?: 'draft' | 'beta' | 'published' | 'disabled';
  visibility?: 'owner_only' | 'whitelist' | 'public';
  isOwner?: boolean;
  lastHealthStatus?: string;
  lastHealthVersion?: string;
  sourceMode?: 'server' | 'dev-override' | 'dev-virtual';
  devApiBaseUrl?: string;
  cacheBust?: boolean;
}

export interface LoadRemoteOptions {
  cacheBust?: boolean;
  nonce?: number;
}

export function buildRemoteEntryUrl(entryUrl: string, options?: LoadRemoteOptions): string {
  if (!options?.cacheBust) {
    return entryUrl;
  }
  const stamp = options.nonce && options.nonce > 0 ? options.nonce : Date.now();
  const sep = entryUrl.includes('?') ? '&' : '?';
  return `${entryUrl}${sep}_t=${stamp}`;
}

export function normalizeEntryCachePrefix(entryUrl: string): string {
  const hashIdx = entryUrl.indexOf('#');
  const withoutHash = hashIdx >= 0 ? entryUrl.slice(0, hashIdx) : entryUrl;
  const queryIdx = withoutHash.indexOf('?');
  return queryIdx >= 0 ? withoutHash.slice(0, queryIdx) : withoutHash;
}

function matchesEntryPrefix(cacheKey: string, entryUrl: string, basePrefix: string): boolean {
  return (
    cacheKey === entryUrl ||
    cacheKey === basePrefix ||
    cacheKey.startsWith(`${basePrefix}?`) ||
    cacheKey.startsWith(`${basePrefix}::`) ||
    (cacheKey.includes('::') && cacheKey.split('::')[0].startsWith(`${basePrefix}?`))
  );
}

export interface ModuleLoaderCacheInstance {
  loadRemoteContainer: (entryUrl: string, options?: LoadRemoteOptions) => Promise<RemoteContainer>;
  loadRemoteModule: <T = any>(entryUrl: string, exposePath: string, options?: LoadRemoteOptions) => Promise<T>;
  invalidateRemoteModule: (entryUrl: string) => void;
  getCacheSizes: () => { containers: number; modules: number };
}

export function createModuleLoaderCache(
  importer: (url: string) => Promise<unknown>,
  getSharedScope: () => unknown,
): ModuleLoaderCacheInstance {
  const containerCache = new Map<string, Promise<RemoteContainer>>();
  const moduleCache = new Map<string, Promise<unknown>>();

  const loadRemoteContainer = async (entryUrl: string, options?: LoadRemoteOptions): Promise<RemoteContainer> => {
    const resolvedUrl = buildRemoteEntryUrl(entryUrl, options);
    const cached = containerCache.get(resolvedUrl);
    if (cached) {
      return cached;
    }

    const promise = (async () => {
      const container = (await importer(resolvedUrl)) as RemoteContainer;
      if (!container || typeof container.init !== 'function' || typeof container.get !== 'function') {
        throw new Error(`Remote entry at "${resolvedUrl}" does not satisfy the Module Federation container contract.`);
      }

      const sharedScope = getSharedScope();
      try {
        await container.init(sharedScope);
      } catch (err) {
        console.warn(`[ModuleLoader] container.init warning for "${resolvedUrl}":`, err);
      }
      return container;
    })().catch((err) => {
      containerCache.delete(resolvedUrl);
      throw err;
    });

    containerCache.set(resolvedUrl, promise);
    return promise;
  };

  const loadRemoteModule = async <T = any>(
    entryUrl: string,
    exposePath: string,
    options?: LoadRemoteOptions,
  ): Promise<T> => {
    const resolvedUrl = buildRemoteEntryUrl(entryUrl, options);
    const cacheKey = `${resolvedUrl}::${exposePath}`;
    const cached = moduleCache.get(cacheKey);
    if (cached) {
      return cached as Promise<T>;
    }

    const promise = (async () => {
      const container = await loadRemoteContainer(resolvedUrl, { cacheBust: false });
      const factory = await container.get(exposePath);
      if (typeof factory !== 'function') {
        throw new Error(`Factory for "${exposePath}" in "${resolvedUrl}" is not a function.`);
      }
      return factory();
    })().catch((err) => {
      moduleCache.delete(cacheKey);
      throw err;
    });

    moduleCache.set(cacheKey, promise);
    return promise as Promise<T>;
  };

  const invalidateRemoteModule = (entryUrl: string): void => {
    const basePrefix = normalizeEntryCachePrefix(entryUrl);
    for (const key of Array.from(containerCache.keys())) {
      if (matchesEntryPrefix(key, entryUrl, basePrefix)) {
        containerCache.delete(key);
      }
    }
    for (const key of Array.from(moduleCache.keys())) {
      if (matchesEntryPrefix(key, entryUrl, basePrefix)) {
        moduleCache.delete(key);
      }
    }
  };

  return {
    loadRemoteContainer,
    loadRemoteModule,
    invalidateRemoteModule,
    getCacheSizes: () => ({
      containers: containerCache.size,
      modules: moduleCache.size,
    }),
  };
}
