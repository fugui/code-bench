import { describe, it } from 'node:test';
import assert from 'node:assert/strict';
import {
  collectAncestorIds,
  computeOwnedReposForArchNode,
  findAncestorSubsystem,
  groupReposForArchSelector,
  parseArchElementDeepLink,
  parseRepoDeepLink,
} from './repoLinkage.ts';

describe('parseRepoDeepLink & parseArchElementDeepLink', () => {
  it('正确解析合法 repo_id、project_id 与 element_id', () => {
    assert.deepEqual(
      parseRepoDeepLink(new URLSearchParams('repo_id=18&project_id=99')),
      { repoId: '18', projectId: '99' },
    );
    assert.deepEqual(
      parseRepoDeepLink(new URLSearchParams('repo_id=abc&project_id=')),
      { repoId: null, projectId: null },
    );
    assert.equal(parseArchElementDeepLink(new URLSearchParams('element_id=55')), 55);
    assert.equal(parseArchElementDeepLink(new URLSearchParams('element_id=0')), null);
    assert.equal(parseArchElementDeepLink(new URLSearchParams('element_id=bad')), null);
  });
});

describe('collectAncestorIds & findAncestorSubsystem', () => {
  const elements = [
    { id: 1, type: 'product', identifier: 'PROD', parent_id: null, repo_id: null },
    { id: 2, type: 'subsystem', identifier: 'SUB_A', parent_id: 1, repo_id: null },
    { id: 3, type: 'group', identifier: 'GRP_1', parent_id: 2, repo_id: null },
    { id: 4, type: 'module', identifier: 'MOD_1', parent_id: 3, repo_id: 10 },
  ];

  it('从叶子节点向上收集所有祖先 ID 且能正确回溯所属子系统', () => {
    assert.deepEqual(collectAncestorIds(elements, 4), [1, 2, 3]);
    assert.deepEqual(collectAncestorIds(elements, 1), []);
    assert.deepEqual(collectAncestorIds(elements, 999), []);

    assert.equal(findAncestorSubsystem(elements, elements[3])?.id, 2);
    assert.equal(findAncestorSubsystem(elements, elements[1])?.id, 2);
    assert.equal(findAncestorSubsystem(elements, elements[0]), null);
  });
});

describe('computeOwnedReposForArchNode', () => {
  const elements = [
    { id: 1, type: 'product', identifier: 'PROD', parent_id: null, repo_id: null },
    { id: 2, type: 'subsystem', identifier: 'SUB_A', parent_id: 1, repo_id: null },
    { id: 3, type: 'subsystem', identifier: 'SUB_B', parent_id: 1, repo_id: null },
    { id: 4, type: 'module', identifier: 'MOD_1', parent_id: 2, repo_id: 10 },
    { id: 5, type: 'group', identifier: 'GRP_2', parent_id: 3, repo_id: 12 },
  ];

  const repos = [
    { id: 10, subsystem_id: 2, service_group: 'SUB_A', is_archived: false, is_active: true },
    { id: 11, subsystem_id: 2, service_group: 'SUB_A', is_archived: true, is_active: false },
    { id: 12, subsystem_id: null, service_group: 'sub_b', is_archived: false, is_active: true },
    { id: 13, subsystem_id: 99, service_group: 'OTHER', is_archived: false, is_active: true },
  ];

  it('选中 subsystem 时聚合该子系统下的代码仓及覆盖率', () => {
    const subSummary = computeOwnedReposForArchNode(elements[1], elements, repos);
    assert.equal(subSummary.total, 2);
    assert.equal(subSummary.boundCount, 1);
    assert.equal(subSummary.unboundCount, 1);
    assert.equal(subSummary.archivedCount, 1);
    assert.equal(subSummary.rows[0].boundModules.length, 1);
    assert.equal(subSummary.rows[0].boundModules[0].id, 4);
  });

  it('选中 product 时聚合并汇总下属所有子系统代码仓（含 service_group 兜底匹配）', () => {
    const prodSummary = computeOwnedReposForArchNode(elements[0], elements, repos);
    assert.equal(prodSummary.total, 3);
    assert.equal(prodSummary.boundCount, 2);
    assert.equal(prodSummary.unboundCount, 1);
    assert.equal(prodSummary.archivedCount, 1);
  });
});

describe('groupReposForArchSelector', () => {
  const repos = [
    { id: 1, name: 'zeta-arch', project_id: '101', managed_group_path: 'org/a', subsystem_id: 2, is_archived: true, is_active: false },
    { id: 2, name: 'alpha-core', project_id: '102', managed_group_path: 'org/a', subsystem_id: 2, is_archived: false, is_active: true },
    { id: 3, name: 'beta-shared', project_id: '103', managed_group_path: 'org/b', subsystem_id: 3, is_archived: false, is_active: true },
  ];

  it('优先分组当前子系统代码仓且活跃仓排在已归档仓之前', () => {
    const grouped = groupReposForArchSelector(repos, 2, '');
    assert.deepEqual(grouped.currentSubsystemRepos.map(r => r.id), [2, 1]);
    assert.deepEqual(grouped.otherRepos.map(r => r.id), [3]);
  });

  it('支持按名称、project_id 或组路径搜索过滤', () => {
    const byPid = groupReposForArchSelector(repos, 2, '103');
    assert.equal(byPid.currentSubsystemRepos.length, 0);
    assert.deepEqual(byPid.otherRepos.map(r => r.id), [3]);

    const byGroup = groupReposForArchSelector(repos, 2, 'org/a');
    assert.deepEqual(byGroup.currentSubsystemRepos.map(r => r.id), [2, 1]);
    assert.equal(byGroup.otherRepos.length, 0);
  });
});
