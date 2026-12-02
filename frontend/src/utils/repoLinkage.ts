export interface RepoArchBindingItem {
  id: number;
  identifier: string;
  name_cn: string;
  name_en: string;
  type: string;
  fd_code?: string;
  subdirectory?: string;
  build_dir?: string;
  full_path: string;
}

export interface BenchRepositoryItem {
  id: number;
  name: string;
  url: string;
  http_url?: string;
  owner_id: number;
  owner?: {
    id: number;
    name?: string;
    username?: string;
    employee_id?: string;
  };
  branch: string;
  department_id?: number | null;
  department?: {
    id: number;
    name: string;
    parent_id?: number | null;
    dept_path?: string;
  };
  subsystem_id?: number | null;
  subsystem?: {
    id: number;
    name?: string;
    name_cn?: string;
    identifier: string;
    parent_id?: number | null;
    parent?: {
      id: number;
      name_cn?: string;
      identifier: string;
    };
  };
  service_group?: string;
  project_id?: string;
  related_members?: string[];
  is_active?: boolean;
  source_type?: string;
  managed_group_path?: string;
  is_archived?: boolean;
  source_synced_at?: string;
  arch_module_count?: number;
  arch_modules?: RepoArchBindingItem[];
}

export interface ArchElementItem {
  id: number;
  identifier: string;
  name_cn: string;
  name_en: string;
  type: 'product' | 'subsystem' | 'group' | 'module';
  parent_id: number | null;
  owner_id: number | null;
  repo_id: number | null;
  build_dir: string;
  artifacts: string;
  fd_code: string;
  subdirectory: string;
  description: string;
}

export interface RepoDeepLinkParams {
  repoId: string | null;
  projectId: string | null;
}

export interface OwnedRepoRow<T extends { id: number } = BenchRepositoryItem> {
  repo: T;
  boundModules: ArchElementItem[];
}

export interface OwnedReposSummary<T extends { id: number } = BenchRepositoryItem> {
  rows: Array<OwnedRepoRow<T>>;
  total: number;
  boundCount: number;
  unboundCount: number;
  archivedCount: number;
}

export interface GroupedRepoOptions<T extends { id: number } = BenchRepositoryItem> {
  currentSubsystemRepos: T[];
  otherRepos: T[];
}

/**
 * 解析代码仓台账 URL 中的深链参数（?repo_id=<id>&project_id=<pid>）。
 */
export function parseRepoDeepLink(searchParams: URLSearchParams): RepoDeepLinkParams {
  const rawRepoId = (searchParams.get('repo_id') || '').trim();
  const rawProjectId = (searchParams.get('project_id') || '').trim();

  const repoId = /^\d+$/.test(rawRepoId) && Number(rawRepoId) > 0 ? rawRepoId : null;
  const projectId = rawProjectId !== '' ? rawProjectId : null;

  return { repoId, projectId };
}

/**
 * 解析架构元素树 URL 中的深链定位参数（?element_id=<id>）。
 */
export function parseArchElementDeepLink(searchParams: URLSearchParams): number | null {
  const raw = (searchParams.get('element_id') || '').trim();
  if (!/^\d+$/.test(raw)) return null;
  const id = Number(raw);
  return Number.isInteger(id) && id > 0 ? id : null;
}

/**
 * 收集目标节点的所有祖先节点 ID（含防环保护），用于深链定位自动展开树路径。
 */
export function collectAncestorIds(
  elements: Array<{ id: number; parent_id: number | null }>,
  targetId: number,
): number[] {
  const map = new Map<number, { id: number; parent_id: number | null }>();
  for (const el of elements) {
    map.set(el.id, el);
  }

  const target = map.get(targetId);
  if (!target) return [];

  const ancestors: number[] = [];
  const visited = new Set<number>([targetId]);
  let currParentId = target.parent_id;

  while (currParentId && !visited.has(currParentId)) {
    visited.add(currParentId);
    const parent = map.get(currParentId);
    if (!parent) break;
    ancestors.unshift(parent.id);
    currParentId = parent.parent_id;
  }

  return ancestors;
}

/**
 * 向上回溯查找节点所属的 subsystem 节点（若当前就是 subsystem 则返回自身）。
 */
export function findAncestorSubsystem<
  T extends { id: number; type: string; parent_id: number | null },
>(elements: T[], node: T | null): T | null {
  if (!node) return null;
  const map = new Map<number, T>();
  for (const el of elements) {
    map.set(el.id, el);
  }

  const visited = new Set<number>();
  let curr: T | undefined = node;
  while (curr && !visited.has(curr.id)) {
    visited.add(curr.id);
    if (curr.type === 'subsystem') {
      return curr;
    }
    curr = curr.parent_id ? map.get(curr.parent_id) : undefined;
  }
  return null;
}

/**
 * 为选中的 product 或 subsystem 聚合其管辖下的代码仓及各自绑定的架构模块列表与覆盖率指标。
 */
export function computeOwnedReposForArchNode<
  E extends { id: number; type: string; identifier: string; parent_id: number | null; repo_id: number | null },
  R extends {
    id: number;
    subsystem_id?: number | null;
    service_group?: string;
    is_archived?: boolean;
    is_active?: boolean;
  },
>(
  selectedNode: E | null,
  elements: E[],
  repos: R[],
): OwnedReposSummary<R> {
  if (!selectedNode || (selectedNode.type !== 'product' && selectedNode.type !== 'subsystem')) {
    return { rows: [], total: 0, boundCount: 0, unboundCount: 0, archivedCount: 0 };
  }

  let targetSubsystems: E[] = [];
  if (selectedNode.type === 'subsystem') {
    targetSubsystems = [selectedNode];
  } else {
    targetSubsystems = elements.filter(
      el => el.type === 'subsystem' && el.parent_id === selectedNode.id,
    );
  }

  const subsystemIds = new Set<number>(targetSubsystems.map(s => s.id));
  const subsystemIdentifiers = new Set<string>(
    targetSubsystems.map(s => s.identifier.trim().toLowerCase()).filter(Boolean),
  );

  const matchedRepos = repos.filter(repo => {
    if (repo.subsystem_id && subsystemIds.has(repo.subsystem_id)) {
      return true;
    }
    if (!repo.subsystem_id && repo.service_group) {
      return subsystemIdentifiers.has(repo.service_group.trim().toLowerCase());
    }
    return false;
  });

  const modulesByRepo = new Map<number, E[]>();
  for (const el of elements) {
    if (el.repo_id && (el.type === 'group' || el.type === 'module')) {
      const arr = modulesByRepo.get(el.repo_id);
      if (arr) {
        arr.push(el);
      } else {
        modulesByRepo.set(el.repo_id, [el]);
      }
    }
  }

  let boundCount = 0;
  let unboundCount = 0;
  let archivedCount = 0;

  const rows: Array<OwnedRepoRow<R>> = matchedRepos.map(repo => {
    const bound = (modulesByRepo.get(repo.id) || []) as unknown as ArchElementItem[];
    if (bound.length > 0) {
      boundCount += 1;
    } else {
      unboundCount += 1;
    }
    if (repo.is_archived || repo.is_active === false) {
      archivedCount += 1;
    }
    return { repo, boundModules: bound };
  });

  return {
    rows,
    total: rows.length,
    boundCount,
    unboundCount,
    archivedCount,
  };
}

/**
 * 为架构元素抽屉中的代码仓选择器提供搜索过滤及“当前子系统优先 + 活跃状态优先”分组。
 */
export function groupReposForArchSelector<
  R extends {
    id: number;
    name: string;
    project_id?: string;
    managed_group_path?: string;
    subsystem_id?: number | null;
    is_archived?: boolean;
    is_active?: boolean;
  },
>(
  repos: R[],
  currentSubsystemId: number | null,
  searchQuery: string,
): GroupedRepoOptions<R> {
  const q = searchQuery.trim().toLowerCase();

  const filtered = q
    ? repos.filter(r => {
        return (
          r.name.toLowerCase().includes(q) ||
          (r.project_id || '').toLowerCase().includes(q) ||
          (r.managed_group_path || '').toLowerCase().includes(q)
        );
      })
    : [...repos];

  const sortWeight = (r: R) => (r.is_archived || r.is_active === false ? 1 : 0);
  filtered.sort((a, b) => {
    const wa = sortWeight(a);
    const wb = sortWeight(b);
    if (wa !== wb) return wa - wb;
    return a.name.localeCompare(b.name);
  });

  if (!currentSubsystemId) {
    return {
      currentSubsystemRepos: [],
      otherRepos: filtered,
    };
  }

  const currentSubsystemRepos: R[] = [];
  const otherRepos: R[] = [];

  for (const r of filtered) {
    if (r.subsystem_id === currentSubsystemId) {
      currentSubsystemRepos.push(r);
    } else {
      otherRepos.push(r);
    }
  }

  return { currentSubsystemRepos, otherRepos };
}
