import React, { useEffect, useMemo, useState, useRef } from 'react';
import { Link } from 'react-router-dom';
import { useToast } from '../components/Toast';
import {
  useConfirm,
  Modal,
  EmptyState,
  DepartmentTreeSelect,
  type Department,
  type FlatDepartmentItem,
  flattenDepartmentTree,
  getDepartmentDisplayPath,
  findHideableRootDepartment,
  stripDepartmentRootPrefix,
} from '@code/common';
import MemberSearchSelect from '../components/MemberSearchSelect';
import { AUTH_TOKEN_KEY, appNavigatePath } from '../config';

function TeamsTab() {
  const [teams, setTeams] = useState<Department[]>([]);
  const [collapsedNodeIds, setCollapsedNodeIds] = useState<Set<number>>(() => new Set());
  const [showModal, setShowModal] = useState(false);
  const [editingId, setEditingId] = useState<number | null>(null);
  const [editingExtSource, setEditingExtSource] = useState<string>('');
  const [editingInitialCollapse, setEditingInitialCollapse] = useState<boolean>(false);
  const [editingHasChildren, setEditingHasChildren] = useState<boolean>(false);
  const [formData, setFormData] = useState<{
    name: string;
    parent_id: number | null;
    leader_id: string | number;
    collapse_children: boolean;
  }>({ name: '', parent_id: null, leader_id: '', collapse_children: false });
  const fileInputRef = useRef<HTMLInputElement>(null);
  const { showToast } = useToast();
  const confirm = useConfirm();

  const repoFetch = (url: string, options: RequestInit = {}) => {
    return fetch(url, {
      ...options,
      headers: {
        ...options.headers,
        'Authorization': `Bearer ${localStorage.getItem(AUTH_TOKEN_KEY)}`
      }
    });
  };

  useEffect(() => {
    fetchTeams();
  }, []);

  const fetchTeams = () => {
    repoFetch('/api/departments')
      .then(res => res.json())
      .then(data => setTeams(Array.isArray(data) ? data : []))
      .catch(err => {
        console.error(err);
        setTeams([]);
      });
  };

  const hiddenRoot = useMemo(() => findHideableRootDepartment(teams), [teams]);
  const hiddenRootPrefix = hiddenRoot ? (hiddenRoot.dept_path || hiddenRoot.name || '').trim() : '';

  const flattenedTeams = useMemo(
    () => flattenDepartmentTree(teams, { hideSingleRoot: true }),
    [teams]
  );

  const visibleTeams = useMemo(() => {
    if (collapsedNodeIds.size === 0) return flattenedTeams;

    const result: FlatDepartmentItem[] = [];
    let hiddenBelowDepth: number | null = null;
    for (const item of flattenedTeams) {
      if (hiddenBelowDepth !== null) {
        if (item.depth > hiddenBelowDepth) {
          continue;
        }
        hiddenBelowDepth = null;
      }
      result.push(item);
      if (item.hasChildren && collapsedNodeIds.has(item.id)) {
        hiddenBelowDepth = item.depth;
      }
    }
    return result;
  }, [flattenedTeams, collapsedNodeIds]);

  const expandableIds = useMemo(
    () => flattenedTeams.filter(t => t.hasChildren).map(t => t.id),
    [flattenedTeams]
  );

  const parentSelectOptions = useMemo(() => {
    if (!editingId) {
      return teams.filter(t => !t.collapse_children);
    }
    const excluded = new Set<number>([editingId]);
    let changed = true;
    while (changed) {
      changed = false;
      for (const item of teams) {
        if (item.parent_id && excluded.has(item.parent_id) && !excluded.has(item.id)) {
          excluded.add(item.id);
          changed = true;
        }
      }
    }
    return teams.filter(t => !excluded.has(t.id) && !t.collapse_children);
  }, [teams, editingId]);

  const toggleNodeExpand = (id: number) => {
    setCollapsedNodeIds(prev => {
      const next = new Set(prev);
      if (next.has(id)) {
        next.delete(id);
      } else {
        next.add(id);
      }
      return next;
    });
  };

  const expandAll = () => setCollapsedNodeIds(new Set());
  const collapseAll = () => setCollapsedNodeIds(new Set(expandableIds));

  const executeCollapseToggle = async (deptId: number, nextCollapse: boolean): Promise<boolean> => {
    try {
      const res = await repoFetch(`/api/departments/${deptId}/collapse`, {
        method: 'POST',
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify({ collapse_children: nextCollapse }),
      });
      const data = await res.json().catch(() => ({}));
      if (!res.ok) {
        showToast(data.error || '操作失败', 'error');
        return false;
      }
      if (nextCollapse) {
        const mergedCount = data.merged_departments || 0;
        const movedUsers = data.moved_users || 0;
        const movedRepos = data.moved_repos || 0;
        showToast(
          mergedCount > 0
            ? `已归并 ${mergedCount} 个下级部门，迁移 ${movedUsers} 名成员与 ${movedRepos} 个代码仓`
            : '已开启下级归并，后续同步将收口至此层级',
          'success'
        );
      } else {
        showToast('已取消归并，后续成员登录将恢复下级部门展开', 'success');
      }
      return true;
    } catch (err) {
      console.error(err);
      showToast('请求失败，请稍后重试', 'error');
      return false;
    }
  };

  const handleToggleCollapse = async (dept: FlatDepartmentItem, nextCollapse: boolean) => {
    const ok = await confirm({
      title: nextCollapse
        ? `确认将「${dept.name}」设为归并节点吗？`
        : `确认取消「${dept.name}」的下级归并吗？`,
      content: nextCollapse
        ? `开启后，该部门下级所有子部门（直属/下属共 ${dept.user_count || 0} 名成员、${dept.repo_count || 0} 个代码仓）将统一收口归属至「${dept.name}」，子部门节点将被清理；后续 iData 同步也将在此层级自动截断。`
        : '取消归并后，允许继续添加子部门；已由 iData 同步的部门会在下属成员下次登录时按组织架构重新自动展开。',
      type: nextCollapse ? 'warning' : 'info',
      confirmText: nextCollapse ? '确认归并' : '确认取消',
    });
    if (!ok) return;

    const succeeded = await executeCollapseToggle(dept.id, nextCollapse);
    if (succeeded) {
      fetchTeams();
    }
  };

  const handleSubmit = async (e: React.FormEvent) => {
    e.preventDefault();
    const url = editingId ? `/api/departments/${editingId}` : '/api/departments';
    const method = editingId ? 'PATCH' : 'POST';
    const isIdataNode = Boolean(editingId && editingExtSource === 'idata');

    const collapseChanged = Boolean(editingId && formData.collapse_children !== editingInitialCollapse);
    if (collapseChanged && formData.collapse_children && editingHasChildren) {
      const ok = await confirm({
        title: `确认开启「${formData.name}」的下级归并吗？`,
        content: '该部门当前存在下级子部门，保存后将把全部后代部门的成员与代码仓迁移至本节点并清理子部门。',
        type: 'warning',
        confirmText: '确认归并并保存',
      });
      if (!ok) return;
    }

    const payload: Record<string, unknown> = {
      leader_id: formData.leader_id ? Number(formData.leader_id) : null,
    };
    if (!isIdataNode) {
      payload.name = formData.name;
      payload.parent_id = formData.parent_id ?? null;
    }

    try {
      const res = await repoFetch(url, {
        method,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload)
      });
      if (!res.ok) {
        const err = await res.json().catch(() => ({}));
        showToast(err.error || '保存失败', 'error');
        return;
      }

      if (editingId && collapseChanged) {
        const collapseOk = await executeCollapseToggle(editingId, formData.collapse_children);
        if (!collapseOk) {
          fetchTeams();
          return;
        }
      }

      setShowModal(false);
      fetchTeams();
    } catch (err) {
      console.error(err);
    }
  };

  const handleDelete = async (dept: FlatDepartmentItem) => {
    const isIdata = dept.ext_source === 'idata';
    const ok = await confirm({
      title: `确认删除部门 "${dept.name}" 吗？`,
      content: isIdata
        ? '该部门来自 iData 同步，当前无下级子部门、成员和代码仓。删除后，若后续仍有该部门在职成员通过 SSO 登录，系统将自动重新创建该部门节点。'
        : '删除后该部门将从组织树中移除。',
      type: 'danger',
      confirmText: '确认删除',
    });
    if (!ok) return;

    try {
      const res = await repoFetch(`/api/departments/${dept.id}`, { method: 'DELETE' });
      if (res.ok) {
        showToast('部门已删除', 'success');
        fetchTeams();
      } else {
        const data = await res.json().catch(() => ({}));
        showToast(data.error || '删除失败', 'error');
      }
    } catch (err) {
      console.error(err);
    }
  };

  const openAdd = () => {
    setEditingId(null);
    setEditingExtSource('');
    setEditingInitialCollapse(false);
    setEditingHasChildren(false);
    setFormData({ name: '', parent_id: null, leader_id: '', collapse_children: false });
    setShowModal(true);
  };

  const openEdit = (t: FlatDepartmentItem) => {
    setEditingId(t.id);
    setEditingExtSource(t.ext_source || '');
    setEditingInitialCollapse(Boolean(t.collapse_children));
    setEditingHasChildren(t.hasChildren);
    setFormData({
      name: t.name,
      parent_id: t.parent_id ?? null,
      leader_id: t.leader_id || '',
      collapse_children: Boolean(t.collapse_children),
    });
    setShowModal(true);
  };

  const handleFileUpload = (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    if (!file) return;

    const uploadForm = new FormData();
    uploadForm.append('file', file);

    repoFetch('/api/departments/import', {
      method: 'POST',
      body: uploadForm,
    })
      .then(res => res.json())
      .then(data => {
        if (data.error) {
          showToast(`导入失败: ${data.error}`, 'error');
        } else {
          showToast(data.message || '导入成功', 'success');
          fetchTeams();
        }
      })
      .catch(err => {
        console.error(err);
        showToast('导入请求出错', 'error');
      })
      .finally(() => {
        if (fileInputRef.current) fileInputRef.current.value = '';
      });
  };

  const getDeleteDisabledReason = (t: FlatDepartmentItem): string => {
    if (t.hasChildren) return '该部门下仍有子部门，请先删除子部门或归并下级';
    if ((t.user_count || 0) > 0) return '该部门下仍有成员，请先转移成员后再删除';
    if ((t.repo_count || 0) > 0) return '该部门下仍有代码仓，请先转移代码仓后再删除';
    return '删除部门';
  };

  return (
    <div>
      <div className="code-dept-toolbar">
        <div className="code-dept-toolbar-group">
          {expandableIds.length > 0 && (
            <>
              <button type="button" className="btn btn-secondary" onClick={expandAll}>
                全部展开
              </button>
              <button type="button" className="btn btn-secondary" onClick={collapseAll}>
                全部折叠
              </button>
            </>
          )}
        </div>
        <div className="code-dept-toolbar-group">
          <input
            type="file"
            accept=".csv"
            ref={fileInputRef}
            onChange={handleFileUpload}
            style={{ display: 'none' }}
          />
          <button type="button" className="btn btn-primary" onClick={openAdd}>新增部门</button>
          <button
            type="button"
            className="btn btn-success"
            onClick={() => fileInputRef.current?.click()}
          >
            批量导入
          </button>
          <button
            type="button"
            className="btn btn-success"
            onClick={() => {
              repoFetch('/api/departments/export')
                .then(res => res.blob())
                .then(blob => {
                  const url = URL.createObjectURL(blob);
                  const a = document.createElement('a');
                  a.href = url;
                  a.download = 'departments.csv';
                  a.click();
                  URL.revokeObjectURL(url);
                })
                .catch(() => showToast('导出失败', 'error'));
            }}
          >
            批量导出
          </button>
        </div>
      </div>

      <div className="card" style={{ padding: 0, overflow: 'hidden' }}>
        <table className="table">
          <thead>
            <tr>
              <th>序号</th>
              <th>部门名称</th>
              <th>来源</th>
              <th>部门人数</th>
              <th>代码仓数</th>
              <th>部门负责人</th>
              <th>操作</th>
            </tr>
          </thead>
          <tbody>
            {visibleTeams.length === 0 ? (
              <EmptyState
                inTable
                colSpan={7}
                type="data"
                title="暂未录入任何部门"
                description="部门用于组织管理代码仓、架构节点与成员权限。"
                action={
                  <button type="button" className="btn btn-primary" onClick={openAdd}>
                    新增部门
                  </button>
                }
              />
            ) : visibleTeams.map((t, idx) => {
              const isIdata = t.ext_source === 'idata';
              const rawPath = getDepartmentDisplayPath(t);
              const fullPath = hiddenRootPrefix
                ? stripDepartmentRootPrefix(rawPath, hiddenRootPrefix)
                : rawPath;
              const isCollapsedInTree = collapsedNodeIds.has(t.id);
              const userCount = t.user_count || 0;
              const repoCount = t.repo_count || 0;
              const canDelete = !t.hasChildren && userCount === 0 && repoCount === 0;
              const deleteTitle = getDeleteDisabledReason(t);

              return (
                <tr key={t.id}>
                  <td style={{ fontWeight: 500 }}>{idx + 1}</td>
                  <td>
                    <div
                      className="code-dept-name-cell"
                      style={{ paddingLeft: `${t.depth * 18}px` }}
                      title={fullPath}
                    >
                      {t.hasChildren ? (
                        <button
                          type="button"
                          className="code-dept-toggle-btn"
                          onClick={() => toggleNodeExpand(t.id)}
                          title={isCollapsedInTree ? '展开子部门' : '收起子部门'}
                        >
                          {isCollapsedInTree ? '▶' : '▼'}
                        </button>
                      ) : (
                        <span className="code-dept-toggle-spacer" />
                      )}
                      {t.depth > 0 && (
                        <span className="code-dept-branch-mark">└</span>
                      )}
                      <span className={`code-dept-name-text${t.depth === 0 ? ' code-dept-name-text--root' : ''}`}>
                        {t.name}
                      </span>
                      {t.collapse_children && (
                        <span className="code-badge code-badge--warning">已归并下级</span>
                      )}
                    </div>
                  </td>
                  <td>
                    {isIdata ? (
                      <span className="code-badge code-badge--primary">iData 同步</span>
                    ) : (
                      <span className="code-badge code-badge--muted">本地手工</span>
                    )}
                  </td>
                  <td>
                    {userCount > 0 ? (
                      <Link
                        to={appNavigatePath(`/admin/users?department_id=${t.id}`)}
                        className="code-dept-count-link"
                        title={`查看「${t.name}」及下级共 ${userCount} 名成员`}
                      >
                        {userCount} 人
                      </Link>
                    ) : (
                      <span className="code-dept-count-zero">0 人</span>
                    )}
                  </td>
                  <td>
                    {repoCount > 0 ? (
                      <Link
                        to={appNavigatePath(`/admin/teams/repositories?department_id=${t.id}`)}
                        className="code-dept-count-link"
                        title={`查看「${t.name}」及下级共 ${repoCount} 个代码仓`}
                      >
                        {repoCount} 个
                      </Link>
                    ) : (
                      <span className="code-dept-count-zero">0 个</span>
                    )}
                  </td>
                  <td>
                    {t.leader
                      ? `${t.leader.name} (${t.leader.employee_id || t.leader.id})`
                      : t.leader_id || <span className="code-dept-count-zero">未配置</span>}
                  </td>
                  <td>
                    <div className="code-dept-actions">
                      <button
                        type="button"
                        className="btn btn-primary code-dept-action-btn"
                        onClick={() => openEdit(t)}
                      >
                        编辑
                      </button>
                      {t.collapse_children ? (
                        <button
                          type="button"
                          className="btn btn-secondary code-dept-action-btn"
                          onClick={() => handleToggleCollapse(t, false)}
                        >
                          取消归并
                        </button>
                      ) : t.hasChildren ? (
                        <button
                          type="button"
                          className="btn btn-secondary code-dept-action-btn"
                          onClick={() => handleToggleCollapse(t, true)}
                        >
                          归并下级
                        </button>
                      ) : null}
                      <button
                        type="button"
                        className="btn btn-outline code-dept-action-btn"
                        disabled={!canDelete}
                        title={deleteTitle}
                        onClick={() => handleDelete(t)}
                        style={{
                          background: 'transparent',
                          color: !canDelete ? 'var(--color-text-muted)' : 'var(--color-danger)',
                          border: `1px solid ${!canDelete ? 'var(--color-border-primary)' : 'var(--color-danger)'}`,
                          cursor: !canDelete ? 'not-allowed' : 'pointer',
                        }}
                      >
                        删除
                      </button>
                    </div>
                  </td>
                </tr>
              );
            })}
          </tbody>
        </table>
      </div>

      {/* 部门新增/编辑 Modal */}
      <Modal
        open={showModal}
        onClose={() => setShowModal(false)}
        title={editingId ? '编辑部门' : '新增部门'}
        width="sm"
        footer={
          <>
            <button type="button" onClick={() => setShowModal(false)} className="btn btn-secondary">取消</button>
            <button type="button" onClick={handleSubmit} className="btn btn-primary">{editingId ? '保存' : '确认录入'}</button>
          </>
        }
      >
        <form onSubmit={handleSubmit} style={{ display: 'flex', flexDirection: 'column', gap: '1.25rem' }}>
          {editingId && editingExtSource === 'idata' && (
            <div className="code-dept-collapse-hint">
              iData 同步部门的名称与层级由组织架构同步维护，可调整部门负责人或设置是否归并下级。
            </div>
          )}
          <div>
            <label style={{ display: 'block', marginBottom: '0.5rem', fontSize: '0.875rem', fontWeight: 500 }}>上级部门</label>
            <DepartmentTreeSelect
              departments={parentSelectOptions}
              value={formData.parent_id}
              onChange={(val) => setFormData({ ...formData, parent_id: val })}
              placeholder="无（作为顶级部门）"
              allowClear
              disabled={Boolean(editingId && editingExtSource === 'idata')}
            />
          </div>
          <div>
            <label style={{ display: 'block', marginBottom: '0.5rem', fontSize: '0.875rem', fontWeight: 500 }}>部门名称</label>
            <input
              required
              type="text"
              disabled={Boolean(editingId && editingExtSource === 'idata')}
              value={formData.name}
              onChange={e => setFormData({ ...formData, name: e.target.value })}
              style={{ width: '100%', padding: '0.625rem 0.75rem', borderRadius: '6px', border: '1px solid var(--border-color)', background: 'var(--bg-color)', color: 'var(--text-color)', boxSizing: 'border-box' }}
            />
          </div>
          <div>
            <label style={{ display: 'block', marginBottom: '0.5rem', fontSize: '0.875rem', fontWeight: 500 }}>部门负责人</label>
            <MemberSearchSelect
              value={formData.leader_id}
              onChange={(id) => setFormData({ ...formData, leader_id: id })}
            />
          </div>
          {editingId && (
            <div className="code-dept-collapse-hint">
              <label className="code-dept-checkbox-row">
                <input
                  type="checkbox"
                  checked={formData.collapse_children}
                  onChange={e => setFormData({ ...formData, collapse_children: e.target.checked })}
                />
                <span>
                  <strong>归并下级部门</strong>（不展示叶子节点）：开启后下属成员与代码仓将收口归属至本部门，且后续 iData 同步不再向下展开。
                </span>
              </label>
            </div>
          )}
        </form>
      </Modal>
    </div>
  );
}

export default TeamsTab;
