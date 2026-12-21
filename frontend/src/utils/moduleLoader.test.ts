import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import {
  buildRemoteEntryUrl,
  createModuleLoaderCache,
  normalizeEntryCachePrefix,
} from './moduleLoaderCore.ts';

describe('moduleLoaderCore', () => {
  it('buildRemoteEntryUrl 正确处理 cacheBust 与已有 query 参数', () => {
    const base = 'http://127.0.0.1:8090/monitor/assets/remoteEntry.js';
    assert.equal(buildRemoteEntryUrl(base, { cacheBust: false }), base);
    assert.equal(buildRemoteEntryUrl(base, { cacheBust: true, nonce: 12345 }), `${base}?_t=12345`);
    assert.equal(buildRemoteEntryUrl(`${base}?v=1`, { cacheBust: true, nonce: 99 }), `${base}?v=1&_t=99`);
    assert.equal(normalizeEntryCachePrefix(`${base}?_t=123#hash`), base);
  });

  it('invalidateRemoteModule 清除容器与模块缓存（含时间戳变体）并在下次重新加载', async () => {
    let importCount = 0;
    const loader = createModuleLoaderCache(
      async (url) => {
        importCount += 1;
        const version = importCount;
        return {
          init: async () => {},
          get: async (exposePath: string) => () => ({ url, exposePath, version }),
        };
      },
      () => ({}),
    );

    const base = 'http://127.0.0.1:8090/monitor/assets/remoteEntry.js';

    const first = await loader.loadRemoteModule<{ version: number }>(base, './App', { cacheBust: true, nonce: 1 });
    const second = await loader.loadRemoteModule<{ version: number }>(base, './App', { cacheBust: true, nonce: 1 });
    assert.equal(first.version, 1);
    assert.equal(second.version, 1);
    assert.equal(importCount, 1);
    assert.deepEqual(loader.getCacheSizes(), { containers: 1, modules: 1 });

    loader.invalidateRemoteModule(base);
    assert.deepEqual(loader.getCacheSizes(), { containers: 0, modules: 0 });

    const third = await loader.loadRemoteModule<{ version: number }>(base, './App', { cacheBust: true, nonce: 2 });
    assert.equal(third.version, 2);
    assert.equal(importCount, 2);
  });
});
