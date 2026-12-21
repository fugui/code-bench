import * as React from 'react';
import * as ReactDOM from 'react-dom';
import * as ReactRouterDom from 'react-router-dom';
import { AUTH_TOKEN_KEY } from '../config';
import {
  buildRemoteEntryUrl,
  createModuleLoaderCache,
  type LoadRemoteOptions,
  type ModuleMeta,
  type RemoteContainer,
} from './moduleLoaderCore';

export type { LoadRemoteOptions, ModuleMeta, RemoteContainer };
export { buildRemoteEntryUrl };

export const DEFAULT_FALLBACK_MODULES: ModuleMeta[] = [];

function getSharedScope() {
  const defaultScope = {
    react: {
      '18.2.0': {
        get: () => Promise.resolve(() => React),
        loaded: 1,
        scope: 'default',
      },
    },
    'react-dom': {
      '18.2.0': {
        get: () => Promise.resolve(() => ReactDOM),
        loaded: 1,
        scope: 'default',
      },
    },
    'react-router-dom': {
      '6.22.3': {
        get: () => Promise.resolve(() => ReactRouterDom),
        loaded: 1,
        scope: 'default',
      },
    },
  };

  if (!(globalThis as any).__federation_shared__) {
    (globalThis as any).__federation_shared__ = {};
  }
  const shared = (globalThis as any).__federation_shared__;
  shared.default = {
    ...defaultScope,
    ...(shared.default || {}),
  };

  return shared.default;
}

const loader = createModuleLoaderCache(
  (url) => import(/* @vite-ignore */ url),
  getSharedScope,
);

export function loadRemoteContainer(entryUrl: string, options?: LoadRemoteOptions): Promise<RemoteContainer> {
  return loader.loadRemoteContainer(entryUrl, options);
}

export function loadRemoteModule<T = any>(
  entryUrl: string,
  exposePath: string,
  options?: LoadRemoteOptions,
): Promise<T> {
  return loader.loadRemoteModule<T>(entryUrl, exposePath, options);
}

export function invalidateRemoteModule(entryUrl: string): void {
  loader.invalidateRemoteModule(entryUrl);
}

export async function fetchActiveModules(): Promise<ModuleMeta[]> {
  try {
    const token = typeof localStorage !== 'undefined' ? localStorage.getItem(AUTH_TOKEN_KEY) : null;
    const headers: Record<string, string> = {
      'X-Portal-Request': 'true',
      ...(token ? { Authorization: `Bearer ${token}` } : {}),
    };
    const res = await fetch('/api/modules', { headers });
    if (!res.ok) {
      throw new Error(`Failed to fetch modules: HTTP ${res.status}`);
    }
    const data = await res.json();
    if (Array.isArray(data.modules)) {
      return (data.modules as ModuleMeta[]).slice().sort((a, b) => {
        const orderA = a.order ?? 100;
        const orderB = b.order ?? 100;
        if (orderA !== orderB) {
          return orderA - orderB;
        }
        return a.key.localeCompare(b.key);
      });
    }
    return DEFAULT_FALLBACK_MODULES;
  } catch (err) {
    console.warn('[ModuleLoader] Failed to fetch active modules:', err);
    return DEFAULT_FALLBACK_MODULES;
  }
}
