import React, { useEffect, useMemo, useState, useRef } from 'react';
import { useToast } from '../components/Toast';
import {
  useConfirm,
  Modal,
  EmptyState,
  DepartmentTreeSelect,
  type Department,
  flattenDepartmentTree,
  getDepartmentDisplayPath,
} from '@code/common';
import MemberSearchSelect from '../components/MemberSearchSelect';


import { AUTH_TOKEN_KEY } from '../config';

function TeamsTab() {
  const [teams, setTeams] = useState<Department[]>([]);
  const [showModal, setShowModal] = useState(false);
  const [editingId, setEditingId] = useState<number | null>(null);
  const [editingExtSource, setEditingExtSource] = useState<string>('');
  const [formData, setFormData] = useState<{
    name: string;
    parent_id: number | null;
    leader_id: string | number;
  }>({ name: '', parent_id: null, leader_id: '' });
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

  const flattenedTeams = useMemo(() => flattenDepartmentTree(teams), [teams]);

  const parentSelectOptions = useMemo(() => {
    if (!editingId) return teams;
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
    return teams.filter(t => !excluded.has(t.id));
  }, [teams, editingId]);

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    const url = editingId ? `/api/departments/${editingId}` : '/api/departments';
    const method = editingId ? 'PATCH' : 'POST';
    const isIdataNode = Boolean(editingId && editingExtSource === 'idata');
    const payload: Record<string, unknown> = {
      leader_id: formData.leader_id ? Number(formData.leader_id) : null,
    };
    if (!isIdataNode) {
      payload.name = formData.name;
      payload.parent_id = formData.parent_id ?? null;
    }

    repoFetch(url, {
      method,
      headers: { 'Content-Type': 'application/json' },
      body: JSON.stringify(payload)
    })
    .then(res => {
      if (res.ok) {
        setShowModal(false);
        fetchTeams();
      } else {
        res.json().then(err => showToast(err.error || '保存失败', 'error'));
      }
    })
    .catch(console.error);
  };

  const handleDelete = async (id: number, name: string) => {
    const ok = await confirm({
      title: `确认删除部门 "${name}" 吗？`,
      content: '删除后该部门下绑定的代码仓和成员关联关系将需要重新分配。',
      type: 'danger',
      confirmText: '确认删除',
    });
    if (!ok) return;

    try {
      const res = await repoFetch(`/api/departments/${id}`, { method: 'DELETE' });
      if (res.ok) {
        showToast('部门已删除', 'success');
        fetchTeams();
      } else {
        const data = await res.json();
        showToast(data.error || '删除失败', 'error');
      }
    } catch (err) {
      console.error(err);
    }
  };


  const openAdd = () => {
    setEditingId(null);
    setEditingExtSource('');
    setFormData({ name: '', parent_id: null, leader_id: '' });
    setShowModal(true);
  };

  const openEdit = (t: Department) => {
    setEditingId(t.id);
    setEditingExtSource(t.ext_source || '');
    setFormData({
      name: t.name,
      parent_id: t.parent_id ?? null,
      leader_id: t.leader_id || '',
    });
    setShowModal(true);
  };

  const handleFileUpload = (e: React.ChangeEvent<HTMLInputElement>) => {
    const file = e.target.files?.[0];
    if (!file) return;

    const formData = new FormData();
    formData.append('file', file);

    repoFetch('/api/departments/import', {
      method: 'POST',
      body: formData,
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

  return (
    <div>
      <div style={{ display: 'flex', justifyContent: 'flex-end', alignItems: 'center', marginBottom: '1rem' }}>
        <div style={{ display: 'flex', gap: '0.5rem' }}>
          <input 
            type="file" 
            accept=".csv" 
            ref={fileInputRef} 
            onChange={handleFileUpload} 
            style={{ display: 'none' }} 
          />
          <button className="btn btn-primary" onClick={openAdd}>新增部门</button>
          <button 
            className="btn btn-success" 
            style={{ background: 'var(--success-color)', borderColor: 'var(--success-color)', color: 'white' }}
            onClick={() => fileInputRef.current?.click()}
          >
            批量导入
          </button>
          <button 
            className="btn btn-success" 
            style={{ background: 'var(--success-color)', borderColor: 'var(--success-color)', color: 'white' }}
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
            {flattenedTeams.length === 0 ? (
              <EmptyState
                inTable
                colSpan={7}
                type="data"
                title="暂未录入任何部门"
                description="部门用于组织管理代码仓、架构节点与成员权限。"
                action={
                  <button className="btn btn-primary" onClick={openAdd} style={{ padding: '0.45rem 1rem', fontSize: '0.85rem' }}>
                    新增部门
                  </button>
                }
              />
            ) : flattenedTeams.map((t, idx) => {
              const isIdata = t.ext_source === 'idata';
              const fullPath = getDepartmentDisplayPath(t);
              return (
                <tr key={t.id}>
                  <td style={{ fontWeight: 500 }}>{idx + 1}</td>
                  <td>
                    <div
                      style={{
                        paddingLeft: `${t.depth * 18}px`,
                        display: 'flex',
                        alignItems: 'center',
                        gap: '0.35rem',
                      }}
                      title={fullPath}
                    >
                      {t.depth > 0 && (
                        <span style={{ color: 'var(--color-text-muted)' }}>└</span>
                      )}
                      <span style={{ fontWeight: t.depth === 0 ? 600 : 400 }}>{t.name}</span>
                    </div>
                  </td>
                  <td>
                    {isIdata ? (
                      <span className="code-badge code-badge--primary">iData 同步</span>
                    ) : (
                      <span className="code-badge code-badge--muted">本地手工</span>
                    )}
                  </td>
                  <td>{t.user_count || 0} 人</td>
                  <td>{t.repo_count || 0} 个</td>
                  <td>{t.leader ? `${t.leader.name} (${t.leader.employee_id || t.leader.id})` : t.leader_id || <span style={{ color: 'var(--color-text-muted)' }}>未配置</span>}</td>
                  <td style={{ display: 'flex', gap: '0.5rem' }}>
                    <button className="btn btn-primary" onClick={() => openEdit(t)} style={{ padding: '0.4rem 0.8rem', fontSize: '0.875rem' }}>编辑</button>
                    <button
                      className="btn btn-outline"
                      disabled={isIdata}
                      title={isIdata ? 'iData 同步节点不可删除' : '删除部门'}
                      onClick={() => handleDelete(t.id, t.name)}
                      style={{
                        padding: '0.4rem 0.8rem',
                        fontSize: '0.875rem',
                        background: 'transparent',
                        color: isIdata ? 'var(--color-text-muted)' : 'var(--danger-color)',
                        border: `1px solid ${isIdata ? 'var(--color-border-primary)' : 'var(--danger-color)'}`,
                        cursor: isIdata ? 'not-allowed' : 'pointer',
                      }}
                    >
                      删除
                    </button>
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
            <div style={{ fontSize: '0.8125rem', color: 'var(--color-text-secondary)', padding: '0.5rem 0.75rem', borderRadius: '6px', background: 'var(--color-bg-muted)' }}>
              iData 同步部门的名称与层级由组织架构同步维护，仅可调整部门负责人。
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
              onChange={(id) => setFormData({...formData, leader_id: id})} 
            />
          </div>
        </form>
      </Modal>
    </div>
  );
}

export default TeamsTab;

