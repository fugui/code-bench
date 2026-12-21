import type { ModuleMeta } from './moduleLoaderCore.ts';

export const DEV_OVERRIDES_STORAGE_KEY = 'code_bench_dev_overrides_v1';
export const DEV_MODE_UNLOCKED_SESSION_KEY = 'code_bench_dev_mode_unlocked';

export interface DevModuleOverride {
  key: string;
  title?: string;
  icon?: string;
  description?: string;
  entryUrl: string;
  apiBaseUrl: string;
  enabled: boolean;
  cacheBust?: boolean;
}

export interface DevOverrideValidationResult {
  valid: boolean;
  errors: string[];
  normalized?: DevModuleOverride;
}

export const MODULE_KEY_REGEX = /^[a-z][a-z0-9_-]{1,31}$/;

export const RESERVED_MODULE_KEYS = new Set<string>([
  'api',
  'admin',
  'docs',
  'feedback',
  'uploads',
  'oauth2',
  'assets',
  'modelgate',
  'login',
  'logout',
  'health',
  'version',
  'static',
  'public',
  'favicon.svg',
  'version.json',
]);

export function normalizeApiBaseUrl(raw: string): string | null {
  const trimmed = raw.trim();
  if (!trimmed) return null;
  try {
    const parsed = new URL(trimmed);
    if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
      return null;
    }
    if (parsed.username || parsed.password) {
      return null;
    }
    return parsed.origin;
  } catch {
    return null;
  }
}

export function validateDevOverride(item: DevModuleOverride): DevOverrideValidationResult {
  const errors: string[] = [];
  const key = (item.key || '').trim().toLowerCase();
  const entryUrl = (item.entryUrl || '').trim();
  const apiBaseUrlRaw = (item.apiBaseUrl || '').trim();

  if (!key) {
    errors.push('模块 key 不能为空');
  } else if (!MODULE_KEY_REGEX.test(key)) {
    errors.push('模块 key 须以小写字母开头，仅含小写字母/数字/下划线/短横线，长度 2~32');
  } else if (RESERVED_MODULE_KEYS.has(key)) {
    errors.push(`模块 key "${key}" 为门户保留路径，禁止使用`);
  }

  let normalizedEntry = '';
  if (!entryUrl) {
    errors.push('remoteEntry.js 地址不能为空');
  } else {
    try {
      const parsed = new URL(entryUrl);
      if (parsed.protocol !== 'http:' && parsed.protocol !== 'https:') {
        errors.push('remoteEntry.js 地址仅支持 http:// 或 https:// 协议');
      } else {
        normalizedEntry = parsed.toString();
      }
    } catch {
      errors.push('remoteEntry.js 地址格式不合法，请输入完整 URL（如 http://127.0.0.1:8090/monitor/assets/remoteEntry.js）');
    }
  }

  let normalizedOrigin = '';
  if (!apiBaseUrlRaw) {
    errors.push('API 基准地址不能为空');
  } else {
    const origin = normalizeApiBaseUrl(apiBaseUrlRaw);
    if (!origin) {
      errors.push('API 基准地址仅支持不含账号密码的 http:// 或 https:// URL');
    } else {
      normalizedOrigin = origin;
    }
  }

  if (errors.length > 0) {
    return { valid: false, errors };
  }

  return {
    valid: true,
    errors: [],
    normalized: {
      key,
      title: item.title?.trim() || undefined,
      icon: item.icon?.trim() || undefined,
      description: item.description?.trim() || undefined,
      entryUrl: normalizedEntry,
      apiBaseUrl: normalizedOrigin,
      enabled: Boolean(item.enabled),
      cacheBust: item.cacheBust !== false,
    },
  };
}

function getSafeStorage(): Storage | null {
  try {
    if (typeof window !== 'undefined' && window.localStorage) {
      return window.localStorage;
    }
    if (typeof localStorage !== 'undefined') {
      return localStorage;
    }
  } catch {
    return null;
  }
  return null;
}

export function loadDevOverrides(): DevModuleOverride[] {
  const storage = getSafeStorage();
  if (!storage) return [];
  try {
    const raw = storage.getItem(DEV_OVERRIDES_STORAGE_KEY);
    if (!raw) return [];
    const parsed = JSON.parse(raw);
    if (!Array.isArray(parsed)) return [];
    const result: DevModuleOverride[] = [];
    for (const item of parsed) {
      if (!item || typeof item !== 'object') continue;
      if (typeof item.key !== 'string' || typeof item.entryUrl !== 'string' || typeof item.apiBaseUrl !== 'string') {
        continue;
      }
      result.push({
        key: item.key.trim().toLowerCase(),
        title: typeof item.title === 'string' && item.title.trim() ? item.title.trim() : undefined,
        icon: typeof item.icon === 'string' && item.icon.trim() ? item.icon.trim() : undefined,
        description: typeof item.description === 'string' && item.description.trim() ? item.description.trim() : undefined,
        entryUrl: item.entryUrl.trim(),
        apiBaseUrl: item.apiBaseUrl.trim(),
        enabled: Boolean(item.enabled),
        cacheBust: item.cacheBust !== false,
      });
    }
    return result;
  } catch {
    return [];
  }
}

export function saveDevOverrides(items: DevModuleOverride[]): DevModuleOverride[] {
  const storage = getSafeStorage();
  if (storage) {
    try {
      storage.setItem(DEV_OVERRIDES_STORAGE_KEY, JSON.stringify(items));
    } catch {
      // 忽略存储配额等异常
    }
  }
  return items;
}

export function upsertDevOverride(item: DevModuleOverride): DevModuleOverride[] {
  const current = loadDevOverrides();
  const key = item.key.trim().toLowerCase();
  const idx = current.findIndex((x) => x.key === key);
  const normalized: DevModuleOverride = {
    ...item,
    key,
    cacheBust: item.cacheBust !== false,
  };
  const next = idx >= 0
    ? current.map((x, i) => (i === idx ? normalized : x))
    : [...current, normalized];
  return saveDevOverrides(next);
}

export function toggleDevOverride(key: string, enabled: boolean): DevModuleOverride[] {
  const target = key.trim().toLowerCase();
  const next = loadDevOverrides().map((x) => (x.key === target ? { ...x, enabled } : x));
  return saveDevOverrides(next);
}

export function removeDevOverride(key: string): DevModuleOverride[] {
  const target = key.trim().toLowerCase();
  const next = loadDevOverrides().filter((x) => x.key !== target);
  return saveDevOverrides(next);
}

export function disableAllDevOverrides(): DevModuleOverride[] {
  const next = loadDevOverrides().map((x) => ({ ...x, enabled: false }));
  return saveDevOverrides(next);
}

export function clearDevOverrides(): DevModuleOverride[] {
  return saveDevOverrides([]);
}

/**
 * 将本地启用的 DevModuleOverride 与服务端 /api/modules 返回列表合并：
 * - 同名 key：覆盖 entry（及可选 title/icon/description），标记 sourceMode = 'dev-override'；
 * - 新 key：追加为虚拟模块，标记 sourceMode = 'dev-virtual' 且 defaultPinned = true。
 */
export function mergeModulesWithDevOverrides(
  serverModules: ModuleMeta[],
  overrides: DevModuleOverride[],
): ModuleMeta[] {
  const merged: ModuleMeta[] = serverModules.map((m) => ({
    ...m,
    sourceMode: m.sourceMode || 'server',
  }));
  const indexByKey = new Map<string, number>();
  merged.forEach((m, idx) => indexByKey.set(m.key, idx));

  for (const ov of overrides) {
    if (!ov.enabled) continue;
    const key = ov.key.trim().toLowerCase();
    if (!key) continue;
    const origin = normalizeApiBaseUrl(ov.apiBaseUrl) || ov.apiBaseUrl.replace(/\/+$/g, '');
    const cacheBust = ov.cacheBust !== false;

    const existingIdx = indexByKey.get(key);
    if (existingIdx !== undefined) {
      const existing = merged[existingIdx];
      merged[existingIdx] = {
        ...existing,
        entry: ov.entryUrl,
        title: ov.title || existing.title,
        icon: ov.icon || existing.icon,
        description: ov.description || existing.description,
        sourceMode: 'dev-override',
        devApiBaseUrl: origin,
        cacheBust,
      };
    } else {
      merged.push({
        key,
        path: `/${key}`,
        entry: ov.entryUrl,
        title: ov.title || `${key.charAt(0).toUpperCase() + key.slice(1)} (本地调试)`,
        icon: ov.icon || 'Code2',
        description: ov.description || '当前浏览器本地调试挂载模块，仅对自己可见。',
        order: 999,
        defaultPinned: true,
        sourceMode: 'dev-virtual',
        devApiBaseUrl: origin,
        cacheBust,
      });
      indexByKey.set(key, merged.length - 1);
    }
  }

  return merged;
}

export function extractDevApiOverrideRules(
  overrides: DevModuleOverride[],
): Array<{ prefix: string; targetOrigin: string }> {
  const rules: Array<{ prefix: string; targetOrigin: string }> = [];
  for (const ov of overrides) {
    if (!ov.enabled) continue;
    const key = ov.key.trim().toLowerCase();
    const origin = normalizeApiBaseUrl(ov.apiBaseUrl);
    if (!key || !origin) continue;
    rules.push({ prefix: key, targetOrigin: origin });
  }
  return rules;
}

function parseUserRoles(user: { roles?: unknown } | null | undefined): string[] {
  if (!user) return [];
  if (Array.isArray(user.roles)) {
    return user.roles.filter((r): r is string => typeof r === 'string');
  }
  if (typeof user.roles === 'string') {
    try {
      const parsed = JSON.parse(user.roles);
      if (Array.isArray(parsed)) {
        return parsed.filter((r): r is string => typeof r === 'string');
      }
    } catch {
      return [];
    }
  }
  return [];
}

/**
 * Q-3 决议：生产环境仅对研发/管理员角色，或显式通过 ?dev=1 / 快捷键激活，
 * 或当前已有生效本地调试项的用户展示「开发者调试挂载」入口。
 */
export function shouldShowDevMountEntry(opts: {
  user: { roles?: unknown; is_admin?: boolean } | null | undefined;
  search?: string;
  isDevBuild?: boolean;
  sessionUnlocked?: boolean;
  hasActiveOverrides?: boolean;
}): boolean {
  if (opts.isDevBuild || opts.sessionUnlocked || opts.hasActiveOverrides) {
    return true;
  }
  if (opts.search) {
    try {
      const params = new URLSearchParams(opts.search);
      if (params.get('dev') === '1') {
        return true;
      }
    } catch {
      // 忽略异常 query
    }
  }
  if (opts.user?.is_admin) {
    return true;
  }
  const roles = parseUserRoles(opts.user);
  return roles.some((role) => (
    role === 'super_admin' ||
    role === 'bench_admin' ||
    role === 'developer' ||
    role === 'dev' ||
    role.endsWith('_admin')
  ));
}
