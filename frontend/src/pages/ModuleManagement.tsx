import React, { useCallback, useEffect, useMemo, useState } from 'react';
import {
  DepartmentTreeSelect,
  Drawer,
  EmptyState,
  Modal,
  StatusTag,
  Switch,
  TableToolbar,
  useConfirm,
  type Department,
} from '@code/common';
import {
  Activity,
  Edit3,
  Plus,
  RefreshCw,
  RotateCcw,
  Trash2,
  ArrowRight,
  PowerOff,
  CheckCircle2,
  XCircle,
} from 'lucide-react';
import { AUTH_TOKEN_KEY } from '../config';
import { useToast } from '../components/Toast';
import MultiMemberSearchSelect from '../components/MultiMemberSearchSelect';
import { SUPPORTED_ICON_OPTIONS } from '../components/DevMountDrawer';
import './ModuleManagement.css';

interface PortalModuleAdmin {
  id: number;
  key: string;
  url: string;
  title: string;
  icon: string;
  description: string;
  order: number;
  defaultPinned: boolean;
  superAdminOnly: boolean;
  stage: 'draft' | 'beta' | 'published' | 'disabled';
  visibility: 'owner_only' | 'whitelist' | 'public';
  allowed_user_ids: number[];
  allowed_dept_ids: number[];
  owner_id?: number;
  source: 'config' | 'ui' | 'registry';
  last_health_status: string;
  last_health_version: string;
  last_checked_at?: string;
  has_baseline: boolean;
  updated_at?: string;
}

interface ProbeCheckResult {
  url: string;
  ok: boolean;
  status_code?: number;
  content_type?: string;
  cors_origin?: string;
  latency_ms: number;
  version?: string;
  error?: string;
}

interface ProbeReport {
  ok: boolean;
  health: ProbeCheckResult;
  version: ProbeCheckResult;
  remote_entry: ProbeCheckResult;
  checked_at: string;
  save_error?: string;
}

interface ModuleFormState {
  id?: number;
  key: string;
  url: string;
  title: string;
  icon: string;
  description: string;
  order: number;
  defaultPinned: boolean;
  superAdminOnly: boolean;
  stage: 'draft' | 'beta' | 'published' | 'disabled';
  visibility: 'owner_only' | 'whitelist' | 'public';
  allowed_user_ids: string[];
  allowed_dept_ids: number[];
}

const EMPTY_FORM: ModuleFormState = {
  key: '',
  url: '',
  title: '',
  icon: 'Layers',
  description: '',
  order: 100,
  defaultPinned: false,
  superAdminOnly: false,
  stage: 'draft',
  visibility: 'owner_only',
  allowed_user_ids: [],
  allowed_dept_ids: [],
};

const STAGE_META: Record<string, { text: string; status: 'success' | 'running' | 'warning' | 'neutral' }> = {
  published: { text: '已上线 (published)', status: 'success' },
  beta: { text: '灰度 (beta)', status: 'running' },
  draft: { text: '草稿 (draft)', status: 'warning' },
  disabled: { text: '已停用 (disabled)', status: 'neutral' },
};

const VISIBILITY_LABEL: Record<string, string> = {
  public: '全员可见',
  whitelist: '白名单/部门树',
  owner_only: '仅创建者',
};

export default function ModuleManagement() {
  const { showToast } = useToast();
  const confirm = useConfirm();

  const [items, setItems] = useState<PortalModuleAdmin[]>([]);
  const [departments, setDepartments] = useState<Department[]>([]);
  const [loading, setLoading] = useState(true);
  const [search, setSearch] = useState('');
  const [stageFilter, setStageFilter] = useState('all');
  const [sourceFilter, setSourceFilter] = useState('all');
  const [allowDraftProxy, setAllowDraftProxy] = useState(false);

  const [drawerOpen, setDrawerOpen] = useState(false);
  const [form, setForm] = useState<ModuleFormState>(EMPTY_FORM);
  const [saving, setSaving] = useState(false);

  const [probeOpen, setProbeOpen] = useState(false);
  const [probing, setProbing] = useState(false);
  const [batchProbing, setBatchProbing] = useState(false);
  const [probeTarget, setProbeTarget] = useState<{ key: string; title: string; url: string } | null>(null);
  const [probeReport, setProbeReport] = useState<ProbeReport | null>(null);

  const authFetch = useCallback((url: string, options: RequestInit = {}) => {
    const token = localStorage.getItem(AUTH_TOKEN_KEY);
    return fetch(url, {
      ...options,
      headers: {
        'Content-Type': 'application/json',
        'X-Portal-Request': 'true',
        ...(options.headers || {}),
        ...(token ? { Authorization: `Bearer ${token}` } : {}),
      },
    });
  }, []);

  const notifyModulesChanged = () => {
    window.dispatchEvent(new Event('portal-modules-changed'));
  };

  const fetchModules = useCallback(async () => {
    setLoading(true);
    try {
      const res = await authFetch('/api/admin/modules');
      const data = await res.json();
      if (!res.ok) {
        throw new Error(data.error || `HTTP ${res.status}`);
      }
      setItems(Array.isArray(data.items) ? data.items : []);
      setAllowDraftProxy(Boolean(data.allow_dev_draft_proxy));
    } catch (err: any) {
      showToast(`加载微应用列表失败: ${err.message}`, 'error');
    } finally {
      setLoading(false);
    }
  }, [authFetch, showToast]);

  const fetchDepartments = useCallback(async () => {
    try {
      const res = await authFetch('/api/departments');
      if (!res.ok) return;
      const data = await res.json();
      const list = Array.isArray(data) ? data : data.items || [];
      setDepartments(list);
    } catch {
      // ignore
    }
  }, [authFetch]);

  useEffect(() => {
    fetchModules();
    fetchDepartments();
  }, [fetchModules, fetchDepartments]);

  const filteredItems = useMemo(() => {
    const q = search.trim().toLowerCase();
    return items.filter((m) => {
      if (stageFilter !== 'all' && m.stage !== stageFilter) return false;
      if (sourceFilter !== 'all' && m.source !== sourceFilter) return false;
      if (!q) return true;
      return (
        m.key.toLowerCase().includes(q) ||
        m.title.toLowerCase().includes(q) ||
        m.url.toLowerCase().includes(q) ||
        (m.description || '').toLowerCase().includes(q)
      );
    });
  }, [items, search, stageFilter, sourceFilter]);

  const stats = useMemo(() => {
    return {
      total: items.length,
      published: items.filter((i) => i.stage === 'published').length,
      beta: items.filter((i) => i.stage === 'beta').length,
      draft: items.filter((i) => i.stage === 'draft').length,
      disabled: items.filter((i) => i.stage === 'disabled').length,
    };
  }, [items]);

  const openCreate = () => {
    setForm(EMPTY_FORM);
    setDrawerOpen(true);
  };

  const openEdit = (m: PortalModuleAdmin) => {
    setForm({
      id: m.id,
      key: m.key,
      url: m.url,
      title: m.title,
      icon: m.icon || 'Layers',
      description: m.description || '',
      order: m.order ?? 100,
      defaultPinned: Boolean(m.defaultPinned),
      superAdminOnly: Boolean(m.superAdminOnly),
      stage: m.stage,
      visibility: m.visibility,
      allowed_user_ids: (m.allowed_user_ids || []).map((id) => String(id)),
      allowed_dept_ids: m.allowed_dept_ids || [],
    });
    setDrawerOpen(true);
  };

  const handleSave = async (e: React.FormEvent) => {
    e.preventDefault();
    setSaving(true);
    try {
      const payload = {
        key: form.key.trim().toLowerCase(),
        url: form.url.trim(),
        title: form.title.trim(),
        icon: form.icon,
        description: form.description.trim(),
        order: Number(form.order) || 100,
        defaultPinned: form.defaultPinned,
        superAdminOnly: form.superAdminOnly,
        stage: form.stage,
        visibility: form.visibility,
        allowed_user_ids: form.allowed_user_ids.map((id) => Number(id)).filter((n) => Number.isFinite(n) && n > 0),
        allowed_dept_ids: form.allowed_dept_ids,
      };

      const isEdit = Boolean(form.id);
      const res = await authFetch(isEdit ? `/api/admin/modules/${form.id}` : '/api/admin/modules', {
        method: isEdit ? 'PATCH' : 'POST',
        body: JSON.stringify(payload),
      });
      const data = await res.json();
      if (!res.ok) {
        throw new Error(data.error || `HTTP ${res.status}`);
      }
      showToast(isEdit ? `模块 ${data.key} 已更新并热重载网关` : `模块 ${data.key} 已创建并热重载网关`, 'success');
      setDrawerOpen(false);
      await fetchModules();
      notifyModulesChanged();
    } catch (err: any) {
      showToast(`保存失败: ${err.message}`, 'error');
    } finally {
      setSaving(false);
    }
  };

  const runProbe = async (target: { id?: number; key: string; title: string; url: string; saveResult: boolean }) => {
    setProbeTarget({ key: target.key, title: target.title || target.key, url: target.url });
    setProbeReport(null);
    setProbeOpen(true);
    setProbing(true);
    try {
      const res = await authFetch('/api/admin/modules/probe', {
        method: 'POST',
        body: JSON.stringify({
          id: target.id || 0,
          key: target.key,
          url: target.url,
          save_result: target.saveResult,
        }),
      });
      const data = await res.json();
      if (!res.ok) {
        throw new Error(data.error || `HTTP ${res.status}`);
      }
      const report = data as ProbeReport;
      setProbeReport(report);
      if (report.save_error) {
        showToast(`探测完成，但结果保存失败: ${report.save_error}`, 'error');
      }
      if (target.saveResult) {
        await fetchModules();
        notifyModulesChanged();
      }
    } catch (err: any) {
      showToast(`探测失败: ${err.message}`, 'error');
      setProbeOpen(false);
    } finally {
      setProbing(false);
    }
  };

  const runProbeAll = async () => {
    const targets = items.filter((m) => m.stage !== 'disabled');
    if (targets.length === 0) {
      showToast('暂无可探测的非停用模块', 'info');
      return;
    }
    setBatchProbing(true);
    try {
      let healthyCount = 0;
      let unhealthyCount = 0;
      let saveErrorCount = 0;
      let requestErrorCount = 0;

      const results = await Promise.allSettled(
        targets.map(async (m) => {
          const res = await authFetch('/api/admin/modules/probe', {
            method: 'POST',
            body: JSON.stringify({
              id: m.id,
              key: m.key,
              url: m.url,
              save_result: true,
            }),
          });
          const data = await res.json();
          if (!res.ok) {
            throw new Error(data.error || `HTTP ${res.status}`);
          }
          return data as ProbeReport;
        })
      );

      for (const r of results) {
        if (r.status === 'rejected') {
          requestErrorCount += 1;
          continue;
        }
        if (r.value.save_error) {
          saveErrorCount += 1;
        }
        if (r.value.ok) {
          healthyCount += 1;
        } else {
          unhealthyCount += 1;
        }
      }

      await fetchModules();
      notifyModulesChanged();

      const parts = [`健康 ${healthyCount}`, `异常 ${unhealthyCount}`];
      if (saveErrorCount > 0) parts.push(`保存失败 ${saveErrorCount}`);
      if (requestErrorCount > 0) parts.push(`请求失败 ${requestErrorCount}`);

      const toastType =
        saveErrorCount > 0 || requestErrorCount > 0
          ? 'error'
          : unhealthyCount > 0
            ? 'warning'
            : 'success';
      showToast(`批量探测完成（共 ${targets.length} 个）：${parts.join('，')}`, toastType);
    } finally {
      setBatchProbing(false);
    }
  };

  const handleStageChange = async (m: PortalModuleAdmin, nextStage: 'draft' | 'beta' | 'published' | 'disabled') => {
    const labelMap: Record<string, string> = {
      beta: '流转至灰度 (beta)',
      published: '正式发布上线 (published)',
      disabled: '停用下线 (disabled)',
      draft: '回退为草稿 (draft)',
    };
    const ok = await confirm({
      title: labelMap[nextStage] || '状态流转',
      message: `确认将模块 "${m.title} (${m.key})" ${labelMap[nextStage]} 吗？变更将立即刷新动态反向代理网关。`,
      confirmText: '确认执行',
      cancelText: '取消',
    });
    if (!ok) return;

    try {
      const res = await authFetch(`/api/admin/modules/${m.id}/stage`, {
        method: 'PATCH',
        body: JSON.stringify({ stage: nextStage }),
      });
      const data = await res.json();
      if (!res.ok) {
        throw new Error(data.error || `HTTP ${res.status}`);
      }
      showToast(`模块 ${m.key} 已切换为 ${nextStage}`, 'success');
      await fetchModules();
      notifyModulesChanged();
    } catch (err: any) {
      showToast(`状态流转失败: ${err.message}`, 'error');
    }
  };

  const handleRestoreBaseline = async (m: PortalModuleAdmin) => {
    const ok = await confirm({
      title: '恢复 config.yaml 基线配置',
      message: `确认将模块 "${m.key}" 强制重置为 config.yaml 中的基线定义（含 URL、标题、排序与上线状态）吗？此操作将写入审计日志。`,
      confirmText: '恢复基线',
      cancelText: '取消',
    });
    if (!ok) return;

    try {
      const res = await authFetch(`/api/admin/modules/${m.id}/restore-baseline`, { method: 'POST' });
      const data = await res.json();
      if (!res.ok) {
        throw new Error(data.error || `HTTP ${res.status}`);
      }
      showToast(`模块 ${m.key} 已恢复基线配置`, 'success');
      await fetchModules();
      notifyModulesChanged();
    } catch (err: any) {
      showToast(`恢复基线失败: ${err.message}`, 'error');
    }
  };

  const handleDelete = async (m: PortalModuleAdmin) => {
    const ok = await confirm({
      title: '删除微应用模块',
      message: `确认删除模块 "${m.title} (${m.key})" 吗？删除后动态代理路由将立即摘除。`,
      confirmText: '确认删除',
      cancelText: '取消',
    });
    if (!ok) return;

    try {
      const res = await authFetch(`/api/admin/modules/${m.id}`, { method: 'DELETE' });
      const data = await res.json();
      if (!res.ok) {
        throw new Error(data.error || `HTTP ${res.status}`);
      }
      showToast(`模块 ${m.key} 已删除`, 'success');
      await fetchModules();
      notifyModulesChanged();
    } catch (err: any) {
      showToast(`删除失败: ${err.message}`, 'error');
    }
  };

  const renderProbeRow = (label: string, item: ProbeCheckResult) => (
    <div className="mod-mgmt-probe-item">
      <div className="mod-mgmt-probe-item-head">
        <div style={{ display: 'flex', alignItems: 'center', gap: '0.45rem', fontWeight: 600 }}>
          {item.ok ? <CheckCircle2 size={16} color="#10b981" /> : <XCircle size={16} color="#ef4444" />}
          <span>{label}</span>
        </div>
        <span style={{ fontSize: '0.78rem', color: 'var(--text-secondary)' }}>
          {item.status_code ? `HTTP ${item.status_code}` : '连接失败'} · {item.latency_ms}ms
        </span>
      </div>
      <div className="mod-mgmt-mono" style={{ color: 'var(--text-secondary)', wordBreak: 'break-all' }}>
        {item.url}
      </div>
      <div style={{ fontSize: '0.78rem', color: 'var(--text-secondary)', display: 'flex', gap: '1rem', flexWrap: 'wrap' }}>
        {item.content_type && <span>Content-Type: {item.content_type}</span>}
        {item.cors_origin && <span>CORS: {item.cors_origin}</span>}
        {item.version && <span>Version: {item.version}</span>}
        {item.error && <span style={{ color: '#ef4444' }}>错误: {item.error}</span>}
      </div>
    </div>
  );

  return (
    <div className="mod-mgmt-page">
      <div className="mod-mgmt-header">
        <div>
          <h2 className="mod-mgmt-title">微应用动态注册中心</h2>
          <p className="mod-mgmt-subtitle">
            以数据库 <code>portal_modules</code> 为唯一事实源，免改配置、免重启热更新反向代理与灰度发布。
            {allowDraftProxy ? '（当前环境已开启普通开发者服务端草稿代理）' : '（生产安全模式：仅管理员可操作服务端代理）'}
          </p>
        </div>
        <div style={{ display: 'flex', gap: '0.6rem' }}>
          <button
            type="button"
            className="mod-mgmt-btn"
            disabled={batchProbing || loading || items.every((m) => m.stage === 'disabled')}
            onClick={runProbeAll}
          >
            <Activity size={14} />
            {batchProbing ? '探测中...' : '探测全部'}
          </button>
          <button type="button" className="mod-mgmt-btn" onClick={fetchModules}>
            <RefreshCw size={14} />
            刷新
          </button>
          <button type="button" className="mod-mgmt-btn mod-mgmt-btn--primary" onClick={openCreate}>
            <Plus size={14} />
            新建微应用
          </button>
        </div>
      </div>

      <div className="mod-mgmt-stats">
        <div className="mod-mgmt-stat-card">
          <span className="mod-mgmt-stat-label">全部注册模块</span>
          <span className="mod-mgmt-stat-value">{stats.total}</span>
        </div>
        <div className="mod-mgmt-stat-card">
          <span className="mod-mgmt-stat-label">已上线 (Published)</span>
          <span className="mod-mgmt-stat-value" style={{ color: '#10b981' }}>{stats.published}</span>
        </div>
        <div className="mod-mgmt-stat-card">
          <span className="mod-mgmt-stat-label">灰度验收 (Beta)</span>
          <span className="mod-mgmt-stat-value" style={{ color: 'var(--primary-color)' }}>{stats.beta}</span>
        </div>
        <div className="mod-mgmt-stat-card">
          <span className="mod-mgmt-stat-label">草稿 (Draft)</span>
          <span className="mod-mgmt-stat-value" style={{ color: '#d97706' }}>{stats.draft}</span>
        </div>
        <div className="mod-mgmt-stat-card">
          <span className="mod-mgmt-stat-label">已停用 (Disabled)</span>
          <span className="mod-mgmt-stat-value" style={{ color: 'var(--text-secondary)' }}>{stats.disabled}</span>
        </div>
      </div>

      <div className="mod-mgmt-card">
        <div style={{ padding: '1rem 1rem 0 1rem' }}>
          <TableToolbar
            search={search}
            onSearchChange={setSearch}
            searchPlaceholder="搜索模块 key、名称、URL 或简介..."
            filters={[
              {
                key: 'stage',
                label: '阶段',
                value: stageFilter,
                onChange: setStageFilter,
                options: [
                  { value: 'all', label: '全部阶段' },
                  { value: 'published', label: '已上线 (published)' },
                  { value: 'beta', label: '灰度 (beta)' },
                  { value: 'draft', label: '草稿 (draft)' },
                  { value: 'disabled', label: '已停用 (disabled)' },
                ],
              },
              {
                key: 'source',
                label: '来源',
                value: sourceFilter,
                onChange: setSourceFilter,
                options: [
                  { value: 'all', label: '全部来源' },
                  { value: 'config', label: '基线 (config)' },
                  { value: 'ui', label: '管理界面 (ui)' },
                  { value: 'registry', label: '自动注册 (registry)' },
                ],
              },
            ]}
            totalCount={items.length}
            filteredCount={filteredItems.length}
            hasActiveFilter={Boolean(search.trim() || stageFilter !== 'all' || sourceFilter !== 'all')}
            onReset={() => {
              setSearch('');
              setStageFilter('all');
              setSourceFilter('all');
            }}
          />
        </div>

        <div className="mod-mgmt-table-wrap">
          {loading ? (
            <div style={{ padding: '3rem', textAlign: 'center', color: 'var(--text-secondary)' }}>加载中...</div>
          ) : filteredItems.length === 0 ? (
            <div style={{ padding: '2.5rem' }}>
              <EmptyState title="暂无匹配的微应用模块" description="可调整筛选条件或点击右上角「新建微应用」动态注册。" />
            </div>
          ) : (
            <table className="mod-mgmt-table">
              <thead>
                <tr>
                  <th>模块 / Key</th>
                  <th>阶段与可见性</th>
                  <th>上游代理地址</th>
                  <th>排序</th>
                  <th>最近探测</th>
                  <th>操作</th>
                </tr>
              </thead>
              <tbody>
                {filteredItems.map((m) => {
                  const stageMeta = STAGE_META[m.stage] || { text: m.stage, status: 'neutral' as const };
                  return (
                    <tr key={m.id}>
                      <td>
                        <div style={{ display: 'flex', flexDirection: 'column', gap: '0.25rem' }}>
                          <div style={{ display: 'flex', alignItems: 'center', gap: '0.45rem', flexWrap: 'wrap' }}>
                            <strong style={{ color: 'var(--text-color)' }}>{m.title}</strong>
                            <span className={`mod-mgmt-pill mod-mgmt-pill--${m.source}`}>{m.source}</span>
                            {m.superAdminOnly && (
                              <span style={{ fontSize: '0.68rem', color: '#ef4444', fontWeight: 700 }}>仅超管</span>
                            )}
                          </div>
                          <span className="mod-mgmt-mono" style={{ color: 'var(--text-secondary)' }}>
                            /{m.key} · icon: {m.icon}
                          </span>
                        </div>
                      </td>
                      <td>
                        <div style={{ display: 'flex', flexDirection: 'column', gap: '0.25rem', alignItems: 'flex-start' }}>
                          <StatusTag status={stageMeta.status} text={stageMeta.text} size="sm" />
                          <span style={{ fontSize: '0.75rem', color: 'var(--text-secondary)' }}>
                            {VISIBILITY_LABEL[m.visibility] || m.visibility}
                            {m.visibility === 'whitelist' && (
                              <>（用户 {m.allowed_user_ids?.length || 0} / 部门 {m.allowed_dept_ids?.length || 0}）</>
                            )}
                          </span>
                        </div>
                      </td>
                      <td>
                        <span className="mod-mgmt-mono" style={{ color: 'var(--text-color)' }}>
                          {m.url}
                        </span>
                      </td>
                      <td>{m.order}</td>
                      <td>
                        {m.last_health_status ? (
                          <div style={{ display: 'flex', flexDirection: 'column', gap: '0.2rem', alignItems: 'flex-start' }}>
                            <StatusTag
                              status={m.last_health_status === 'healthy' ? 'success' : 'failed'}
                              text={m.last_health_status === 'healthy' ? '健康' : '异常'}
                              size="sm"
                            />
                            {m.last_health_version && (
                              <span className="mod-mgmt-mono" style={{ color: 'var(--text-secondary)' }}>
                                {m.last_health_version}
                              </span>
                            )}
                          </div>
                        ) : (
                          <span style={{ color: 'var(--text-secondary)', fontSize: '0.78rem' }}>未探测</span>
                        )}
                      </td>
                      <td>
                        <div className="mod-mgmt-actions">
                          <button
                            type="button"
                            className="mod-mgmt-btn"
                            onClick={() => runProbe({ id: m.id, key: m.key, title: m.title, url: m.url, saveResult: true })}
                          >
                            <Activity size={13} />
                            探测
                          </button>
                          <button type="button" className="mod-mgmt-btn" onClick={() => openEdit(m)}>
                            <Edit3 size={13} />
                            编辑
                          </button>
                          {m.stage === 'draft' && (
                            <button type="button" className="mod-mgmt-btn" onClick={() => handleStageChange(m, 'beta')}>
                              <ArrowRight size={13} />
                              转灰度
                            </button>
                          )}
                          {(m.stage === 'draft' || m.stage === 'beta' || m.stage === 'disabled') && (
                            <button type="button" className="mod-mgmt-btn mod-mgmt-btn--primary" onClick={() => handleStageChange(m, 'published')}>
                              上线
                            </button>
                          )}
                          {m.stage !== 'disabled' && (
                            <button type="button" className="mod-mgmt-btn" onClick={() => handleStageChange(m, 'disabled')}>
                              <PowerOff size={13} />
                              停用
                            </button>
                          )}
                          {m.has_baseline && (
                            <button type="button" className="mod-mgmt-btn" onClick={() => handleRestoreBaseline(m)}>
                              <RotateCcw size={13} />
                              恢复基线
                            </button>
                          )}
                          <button type="button" className="mod-mgmt-btn mod-mgmt-btn--danger" onClick={() => handleDelete(m)}>
                            <Trash2 size={13} />
                            删除
                          </button>
                        </div>
                      </td>
                    </tr>
                  );
                })}
              </tbody>
            </table>
          )}
        </div>
      </div>

      {/* 新建 / 编辑抽屉 */}
      <Drawer
        open={drawerOpen}
        onClose={() => !saving && setDrawerOpen(false)}
        title={form.id ? `编辑微应用：${form.key}` : '新建动态微应用'}
        subtitle="提交后立即写入 portal_modules 并原子替换内存反向代理快照（零重启生效）"
        width="lg"
        footer={
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', width: '100%' }}>
            <button
              type="button"
              className="mod-mgmt-btn"
              disabled={!form.key.trim() || !form.url.trim()}
              onClick={() => runProbe({ id: form.id, key: form.key.trim(), title: form.title.trim(), url: form.url.trim(), saveResult: false })}
            >
              <Activity size={14} />
              预探测连通性
            </button>
            <div style={{ display: 'flex', gap: '0.6rem' }}>
              <button type="button" className="mod-mgmt-btn" disabled={saving} onClick={() => setDrawerOpen(false)}>
                取消
              </button>
              <button type="submit" form="module-mgmt-form" className="mod-mgmt-btn mod-mgmt-btn--primary" disabled={saving}>
                {saving ? '保存中...' : '保存并热更新网关'}
              </button>
            </div>
          </div>
        }
      >
        <form id="module-mgmt-form" className="mod-mgmt-form" onSubmit={handleSave}>
          <div className="mod-mgmt-grid">
            <div className="mod-mgmt-field">
              <label className="mod-mgmt-label">路由 Key *（全局唯一，禁建同名草稿）</label>
              <input
                type="text"
                required
                disabled={Boolean(form.id)}
                className="mod-mgmt-input mod-mgmt-mono"
                placeholder="如 monitor"
                value={form.key}
                onChange={(e) => setForm((p) => ({ ...p, key: e.target.value }))}
              />
            </div>
            <div className="mod-mgmt-field">
              <label className="mod-mgmt-label">显示名称 *</label>
              <input
                type="text"
                required
                className="mod-mgmt-input"
                placeholder="如 集群监控诊断"
                value={form.title}
                onChange={(e) => setForm((p) => ({ ...p, title: e.target.value }))}
              />
            </div>
          </div>

          <div className="mod-mgmt-field">
            <label className="mod-mgmt-label">上游基准地址 (URL) *（将执行 SSRF 网段/端口安全校验）</label>
            <input
              type="text"
              required
              className="mod-mgmt-input mod-mgmt-mono"
              placeholder="http://10.0.0.12:8090"
              value={form.url}
              onChange={(e) => setForm((p) => ({ ...p, url: e.target.value }))}
            />
          </div>

          <div className="mod-mgmt-grid">
            <div className="mod-mgmt-field">
              <label className="mod-mgmt-label">图标 (Lucide)</label>
              <select
                className="mod-mgmt-select"
                value={form.icon}
                onChange={(e) => setForm((p) => ({ ...p, icon: e.target.value }))}
              >
                {SUPPORTED_ICON_OPTIONS.map((name) => (
                  <option key={name} value={name}>{name}</option>
                ))}
              </select>
            </div>
            <div className="mod-mgmt-field">
              <label className="mod-mgmt-label">排序权重（越小越靠前）</label>
              <input
                type="number"
                className="mod-mgmt-input"
                value={form.order}
                onChange={(e) => setForm((p) => ({ ...p, order: Number(e.target.value) }))}
              />
            </div>
          </div>

          <div className="mod-mgmt-field">
            <label className="mod-mgmt-label">简介说明</label>
            <textarea
              rows={2}
              className="mod-mgmt-textarea"
              placeholder="展示在工作台首页卡片的应用简介"
              value={form.description}
              onChange={(e) => setForm((p) => ({ ...p, description: e.target.value }))}
            />
          </div>

          <div className="mod-mgmt-grid">
            <div className="mod-mgmt-field">
              <label className="mod-mgmt-label">生命周期阶段</label>
              <select
                className="mod-mgmt-select"
                value={form.stage}
                onChange={(e) => setForm((p) => ({ ...p, stage: e.target.value as ModuleFormState['stage'] }))}
              >
                <option value="draft">草稿 (draft)</option>
                <option value="beta">灰度验收 (beta)</option>
                <option value="published">正式上线 (published)</option>
                <option value="disabled">停用下线 (disabled)</option>
              </select>
            </div>
            <div className="mod-mgmt-field">
              <label className="mod-mgmt-label">可见性策略</label>
              <select
                className="mod-mgmt-select"
                value={form.visibility}
                onChange={(e) => setForm((p) => ({ ...p, visibility: e.target.value as ModuleFormState['visibility'] }))}
              >
                <option value="owner_only">仅创建者可见 (owner_only)</option>
                <option value="whitelist">指定用户/部门子树 (whitelist)</option>
                <option value="public">全员可见 (public)</option>
              </select>
            </div>
          </div>

          {form.visibility === 'whitelist' && (
            <>
              <div className="mod-mgmt-field">
                <label className="mod-mgmt-label">白名单用户</label>
                <MultiMemberSearchSelect
                  value={form.allowed_user_ids}
                  onChange={(ids) => setForm((p) => ({ ...p, allowed_user_ids: ids }))}
                />
              </div>
              <div className="mod-mgmt-field">
                <label className="mod-mgmt-label">白名单部门（自动匹配该部门及其全部子部门）</label>
                <DepartmentTreeSelect
                  mode="multiple"
                  departments={departments}
                  value={form.allowed_dept_ids}
                  onChange={(ids) => setForm((p) => ({ ...p, allowed_dept_ids: ids }))}
                  placeholder="选择一个或多个可见部门..."
                />
              </div>
            </>
          )}

          <div style={{ display: 'flex', gap: '2rem', flexWrap: 'wrap', paddingTop: '0.25rem' }}>
            <Switch
              checked={form.defaultPinned}
              onChange={(checked) => setForm((p) => ({ ...p, defaultPinned: checked }))}
              label="默认钉选至左侧常用栏"
            />
            <Switch
              checked={form.superAdminOnly}
              onChange={(checked) => setForm((p) => ({ ...p, superAdminOnly: checked }))}
              label="仅超级管理员可见"
            />
          </div>
        </form>
      </Drawer>

      {/* 连通性探测结果弹窗 */}
      <Modal
        open={probeOpen}
        onClose={() => !probing && setProbeOpen(false)}
        title={probeTarget ? `连通性探测：${probeTarget.title} (${probeTarget.key})` : '连通性探测'}
        width="md"
      >
        {probing ? (
          <div style={{ padding: '2rem', textAlign: 'center', color: 'var(--text-secondary)' }}>
            正在并行探测 /api/health、/api/version 与 remoteEntry.js...
          </div>
        ) : probeReport ? (
          <div className="mod-mgmt-probe-list">
            <div style={{ display: 'flex', alignItems: 'center', gap: '0.6rem', marginBottom: '0.25rem' }}>
              <StatusTag
                status={probeReport.ok ? 'success' : 'failed'}
                text={probeReport.ok ? '综合结果：通过，可接入' : '综合结果：存在异常，请检查下方详情'}
              />
            </div>
            {renderProbeRow('1. 健康探针 (/api/health)', probeReport.health)}
            {renderProbeRow('2. 版本探针 (/api/version)', probeReport.version)}
            {renderProbeRow('3. 联邦入口 (/assets/remoteEntry.js + CORS)', probeReport.remote_entry)}
          </div>
        ) : null}
      </Modal>
    </div>
  );
}
