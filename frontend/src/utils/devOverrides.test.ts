import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import {
  extractDevApiOverrideRules,
  mergeModulesWithDevOverrides,
  shouldShowDevMountEntry,
  validateDevOverride,
  type DevModuleOverride,
} from './devOverrides.ts';
import type { ModuleMeta } from './moduleLoaderCore.ts';

describe('validateDevOverride', () => {
  it('接受合法的模块 key 与 HTTP/HTTPS 地址并规范化', () => {
    const res = validateDevOverride({
      key: 'Monitor_1',
      entryUrl: 'http://127.0.0.1:8090/monitor_1/assets/remoteEntry.js',
      apiBaseUrl: 'http://127.0.0.1:8090/extra/path',
      title: '  本地监控  ',
      enabled: true,
    });
    assert.equal(res.valid, true);
    assert.equal(res.normalized?.key, 'monitor_1');
    assert.equal(res.normalized?.apiBaseUrl, 'http://127.0.0.1:8090');
    assert.equal(res.normalized?.title, '本地监控');
    assert.equal(res.normalized?.cacheBust, true);
  });

  it('拦截保留路径、非法 key、非法协议与含凭据 URL', () => {
    const reserved = validateDevOverride({
      key: 'admin',
      entryUrl: 'http://127.0.0.1:8090/admin/assets/remoteEntry.js',
      apiBaseUrl: 'http://127.0.0.1:8090',
      enabled: true,
    });
    assert.equal(reserved.valid, false);

    const badScheme = validateDevOverride({
      key: 'demo',
      entryUrl: 'javascript:alert(1)',
      apiBaseUrl: 'http://user:pass@127.0.0.1:8090',
      enabled: true,
    });
    assert.equal(badScheme.valid, false);
    assert.ok(badScheme.errors.length >= 2);
  });
});

describe('mergeModulesWithDevOverrides & extractDevApiOverrideRules', () => {
  const serverModules: ModuleMeta[] = [
    {
      key: 'shield',
      path: '/shield',
      entry: '/shield/assets/remoteEntry.js',
      title: '代码质量',
      icon: 'Shield',
      description: '线上代码质量',
      order: 10,
      stage: 'published',
    },
  ];

  const overrides: DevModuleOverride[] = [
    {
      key: 'shield',
      entryUrl: 'http://127.0.0.1:8081/shield/assets/remoteEntry.js',
      apiBaseUrl: 'http://127.0.0.1:8081',
      title: '代码质量 (本地)',
      enabled: true,
      cacheBust: true,
    },
    {
      key: 'monitor',
      entryUrl: 'http://127.0.0.1:8090/monitor/assets/remoteEntry.js',
      apiBaseUrl: 'http://127.0.0.1:8090',
      enabled: true,
    },
    {
      key: 'ignored',
      entryUrl: 'http://127.0.0.1:8091/ignored/assets/remoteEntry.js',
      apiBaseUrl: 'http://127.0.0.1:8091',
      enabled: false,
    },
  ];

  it('覆盖同名存量模块并追加新虚拟模块，同时忽略停用项', () => {
    const merged = mergeModulesWithDevOverrides(serverModules, overrides);
    assert.equal(merged.length, 2);

    const shield = merged.find((m) => m.key === 'shield');
    assert.equal(shield?.sourceMode, 'dev-override');
    assert.equal(shield?.entry, 'http://127.0.0.1:8081/shield/assets/remoteEntry.js');
    assert.equal(shield?.title, '代码质量 (本地)');
    assert.equal(shield?.description, '线上代码质量');

    const monitor = merged.find((m) => m.key === 'monitor');
    assert.equal(monitor?.sourceMode, 'dev-virtual');
    assert.equal(monitor?.defaultPinned, true);
    assert.equal(monitor?.icon, 'Code2');

    assert.deepEqual(extractDevApiOverrideRules(overrides), [
      { prefix: 'shield', targetOrigin: 'http://127.0.0.1:8081' },
      { prefix: 'monitor', targetOrigin: 'http://127.0.0.1:8090' },
    ]);
  });
});

describe('shouldShowDevMountEntry (Q-3 受控触发判定)', () => {
  it('普通用户在生产构建且无参数时默认隐藏', () => {
    assert.equal(
      shouldShowDevMountEntry({
        user: { roles: ['viewer'] },
        search: '',
        isDevBuild: false,
        sessionUnlocked: false,
        hasActiveOverrides: false,
      }),
      false,
    );
  });

  it('支持 ?dev=1、快捷键解锁、研发/管理员角色与已有激活项触发显示', () => {
    assert.equal(shouldShowDevMountEntry({ user: { roles: [] }, search: '?dev=1' }), true);
    assert.equal(shouldShowDevMountEntry({ user: { roles: [] }, sessionUnlocked: true }), true);
    assert.equal(shouldShowDevMountEntry({ user: { roles: [] }, hasActiveOverrides: true }), true);
    assert.equal(shouldShowDevMountEntry({ user: { roles: ['developer'] } }), true);
    assert.equal(shouldShowDevMountEntry({ user: { roles: ['bench_admin'] } }), true);
    assert.equal(shouldShowDevMountEntry({ user: { roles: ['super_admin'] } }), true);
    assert.equal(shouldShowDevMountEntry({ user: { roles: [] }, isDevBuild: true }), true);
  });
});
