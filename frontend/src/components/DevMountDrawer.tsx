import React, { useMemo, useState } from 'react';
import { Drawer, Switch, useConfirm } from '@code/common';
import { AlertTriangle, Plus, RefreshCw, Trash2, Edit3, PowerOff, Wand2 } from 'lucide-react';
import {
  type DevModuleOverride,
  validateDevOverride,
} from '../utils/devOverrides';
import type { ModuleMeta } from '../utils/moduleLoader';
import './DevMountDrawer.css';

export const SUPPORTED_ICON_OPTIONS = [
  'Code2',
  'Layers',
  'Shield',
  'Activity',
  'ClipboardList',
  'FileCode',
  'Bot',
  'Brain',
  'Cpu',
  'Database',
  'Terminal',
  'FolderGit2',
  'Box',
  'Wrench',
  'Server',
  'Gauge',
  'Workflow',
  'Globe',
  'Bell',
  'Package',
  'ScrollText',
];

interface DevMountDrawerProps {
  open: boolean;
  onClose: () => void;
  overrides: DevModuleOverride[];
  serverModules: ModuleMeta[];
  onUpsert: (item: DevModuleOverride) => void;
  onToggle: (key: string, enabled: boolean) => void;
  onRemove: (key: string) => void;
  onDisableAll: () => void;
  onClearAll: () => void;
  onReloadModule: (item: DevModuleOverride) => void;
  onReloadAll: () => void;
}

const EMPTY_FORM: DevModuleOverride = {
  key: '',
  title: '',
  icon: 'Code2',
  description: '',
  entryUrl: '',
  apiBaseUrl: 'http://127.0.0.1:8090',
  enabled: true,
  cacheBust: true,
};

export const DevMountDrawer: React.FC<DevMountDrawerProps> = ({
  open,
  onClose,
  overrides,
  serverModules,
  onUpsert,
  onToggle,
  onRemove,
  onDisableAll,
  onClearAll,
  onReloadModule,
  onReloadAll,
}) => {
  const confirm = useConfirm();
  const [form, setForm] = useState<DevModuleOverride>(EMPTY_FORM);
  const [editingKey, setEditingKey] = useState<string | null>(null);
  const [errors, setErrors] = useState<string[]>([]);

  const serverKeySet = useMemo(() => new Set(serverModules.map((m) => m.key)), [serverModules]);

  const resetForm = () => {
    setForm(EMPTY_FORM);
    setEditingKey(null);
    setErrors([]);
  };

  const handleAutoFillEntry = () => {
    const cleanKey = form.key.trim().toLowerCase();
    const cleanOrigin = form.apiBaseUrl.trim().replace(/\/+$/g, '');
    if (!cleanKey || !cleanOrigin) {
      setErrors(['请先填写模块 key 和 API 基准地址，再自动生成 remoteEntry.js 地址']);
      return;
    }
    setErrors([]);
    setForm((prev) => ({
      ...prev,
      entryUrl: `${cleanOrigin}/${cleanKey}/assets/remoteEntry.js`,
    }));
  };

  const handleSubmit = (e: React.FormEvent) => {
    e.preventDefault();
    const validation = validateDevOverride(form);
    if (!validation.valid || !validation.normalized) {
      setErrors(validation.errors);
      return;
    }
    setErrors([]);
    onUpsert(validation.normalized);
    resetForm();
  };

  const handleEdit = (item: DevModuleOverride) => {
    setEditingKey(item.key);
    setErrors([]);
    setForm({
      key: item.key,
      title: item.title || '',
      icon: item.icon || 'Code2',
      description: item.description || '',
      entryUrl: item.entryUrl,
      apiBaseUrl: item.apiBaseUrl,
      enabled: item.enabled,
      cacheBust: item.cacheBust !== false,
    });
  };

  const handleDelete = async (key: string) => {
    const ok = await confirm({
      title: '移除本地调试挂载',
      message: `确认移除模块 "${key}" 的本地调试配置吗？移除后将自动恢复服务端默认状态。`,
      confirmText: '确认移除',
      cancelText: '取消',
    });
    if (ok) {
      if (editingKey === key) resetForm();
      onRemove(key);
    }
  };

  const handleClear = async () => {
    const ok = await confirm({
      title: '清空全部本地调试挂载',
      message: '确认清空当前浏览器保存的全部本地调试配置吗？',
      confirmText: '确认清空',
      cancelText: '取消',
    });
    if (ok) {
      resetForm();
      onClearAll();
    }
  };

  const activeCount = overrides.filter((o) => o.enabled).length;

  return (
    <Drawer
      open={open}
      onClose={onClose}
      title="开发者调试挂载（模式 2A / Dev Override）"
      subtitle="纯前端本地浏览器调试覆盖：支持挂载全新开发模块或临时覆盖线上同名模块"
      width="md"
      footer={
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', width: '100%' }}>
          <span style={{ fontSize: '0.78rem', color: 'var(--text-secondary)' }}>
            当前已保存 {overrides.length} 条 · 已启用 {activeCount} 条
          </span>
          <div style={{ display: 'flex', gap: '0.5rem' }}>
            {activeCount > 0 && (
              <>
                <button type="button" className="dev-mount-btn" onClick={onReloadAll}>
                  <RefreshCw size={13} />
                  重载全部
                </button>
                <button type="button" className="dev-mount-btn" onClick={onDisableAll}>
                  <PowerOff size={13} />
                  全部停用
                </button>
              </>
            )}
            <button type="button" className="dev-mount-btn" onClick={onClose}>
              关闭
            </button>
          </div>
        </div>
      }
    >
      <div className="dev-mount-callout">
        <div style={{ display: 'flex', alignItems: 'center', gap: '0.45rem' }}>
          <AlertTriangle size={15} color="#d97706" />
          <strong>仅当前浏览器生效，完全不影响他人</strong>
        </div>
        <div>
          配置保存在当前浏览器 <code>localStorage (code_bench_dev_overrides_v1)</code>，零服务端写入。
          开发期目标服务需开启 CORS；若返回 <code>401</code>，门户将保留当前登录态并弹出告警提示。
        </div>
        <div>
          <strong>安全提醒：</strong>日常调试请仅连接开发/测试环境服务，<strong>严禁向个人电脑分发生产环境 <code>jwt_secret</code></strong>。
        </div>
      </div>

      <h4 className="dev-mount-section-title">
        <span>{editingKey ? `编辑调试配置：${editingKey}` : '新增 / 覆盖调试模块'}</span>
        {editingKey && (
          <button type="button" className="dev-mount-btn" onClick={resetForm}>
            取消编辑
          </button>
        )}
      </h4>

      <form className="dev-mount-form" onSubmit={handleSubmit}>
        {errors.length > 0 && (
          <div className="dev-mount-errors">
            {errors.map((err, i) => (
              <div key={i}>• {err}</div>
            ))}
          </div>
        )}

        <div className="dev-mount-grid">
          <div className="dev-mount-field">
            <label className="dev-mount-label">模块 Key *</label>
            <input
              type="text"
              className="dev-mount-input dev-mount-mono"
              placeholder="如 monitor 或 shield"
              value={form.key}
              disabled={Boolean(editingKey)}
              onChange={(e) => setForm((prev) => ({ ...prev, key: e.target.value }))}
            />
          </div>
          <div className="dev-mount-field">
            <label className="dev-mount-label">API 基准地址 (apiBaseUrl) *</label>
            <input
              type="text"
              className="dev-mount-input dev-mount-mono"
              placeholder="http://127.0.0.1:8090"
              value={form.apiBaseUrl}
              onChange={(e) => setForm((prev) => ({ ...prev, apiBaseUrl: e.target.value }))}
            />
          </div>
        </div>

        <div className="dev-mount-field">
          <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
            <label className="dev-mount-label">联邦入口地址 (entryUrl) *</label>
            <button
              type="button"
              className="dev-mount-btn"
              style={{ padding: '0.2rem 0.5rem', fontSize: '0.72rem' }}
              onClick={handleAutoFillEntry}
            >
              <Wand2 size={12} />
              自动填充
            </button>
          </div>
          <input
            type="text"
            className="dev-mount-input dev-mount-mono"
            placeholder="http://127.0.0.1:8090/monitor/assets/remoteEntry.js"
            value={form.entryUrl}
            onChange={(e) => setForm((prev) => ({ ...prev, entryUrl: e.target.value }))}
          />
        </div>

        <div className="dev-mount-grid">
          <div className="dev-mount-field">
            <label className="dev-mount-label">显示名称（可选）</label>
            <input
              type="text"
              className="dev-mount-input"
              placeholder="留空则沿用线上名称或 Key"
              value={form.title || ''}
              onChange={(e) => setForm((prev) => ({ ...prev, title: e.target.value }))}
            />
          </div>
          <div className="dev-mount-field">
            <label className="dev-mount-label">图标（Lucide）</label>
            <select
              className="dev-mount-select"
              value={form.icon || 'Code2'}
              onChange={(e) => setForm((prev) => ({ ...prev, icon: e.target.value }))}
            >
              {SUPPORTED_ICON_OPTIONS.map((name) => (
                <option key={name} value={name}>
                  {name}
                </option>
              ))}
            </select>
          </div>
        </div>

        <div className="dev-mount-field">
          <label className="dev-mount-label">简介说明（可选）</label>
          <input
            type="text"
            className="dev-mount-input"
            placeholder="卡片展示描述信息"
            value={form.description || ''}
            onChange={(e) => setForm((prev) => ({ ...prev, description: e.target.value }))}
          />
        </div>

        <div style={{ display: 'flex', alignItems: 'center', justifyContent: 'space-between', flexWrap: 'wrap', gap: '0.75rem' }}>
          <div style={{ display: 'flex', gap: '1.25rem', flexWrap: 'wrap' }}>
            <Switch
              checked={form.enabled}
              onChange={(checked) => setForm((prev) => ({ ...prev, enabled: checked }))}
              label="保存后立即启用"
            />
            <Switch
              checked={form.cacheBust !== false}
              onChange={(checked) => setForm((prev) => ({ ...prev, cacheBust: checked }))}
              label="防缓存时间戳 (cacheBust)"
            />
          </div>

          <button type="submit" className="dev-mount-btn dev-mount-btn--primary">
            <Plus size={14} />
            {editingKey ? '保存修改' : '添加挂载'}
          </button>
        </div>
      </form>

      <h4 className="dev-mount-section-title">
        <span>已配置的本地调试模块</span>
        {overrides.length > 0 && (
          <button type="button" className="dev-mount-btn dev-mount-btn--danger" onClick={handleClear}>
            <Trash2 size={12} />
            清空全部
          </button>
        )}
      </h4>

      {overrides.length === 0 ? (
        <div className="dev-mount-empty">
          暂未添加任何本地调试挂载配置。填写上方表单即可挂载新应用或覆盖存量模块。
        </div>
      ) : (
        <div className="dev-mount-list">
          {overrides.map((item) => {
            const isOverride = serverKeySet.has(item.key);
            return (
              <div
                key={item.key}
                className={`dev-mount-item ${item.enabled ? 'dev-mount-item--active' : ''}`}
              >
                <div className="dev-mount-item-header">
                  <div className="dev-mount-item-title">
                    <strong style={{ fontSize: '0.92rem', color: 'var(--text-color)' }}>
                      {item.title || item.key}
                    </strong>
                    <code style={{ fontSize: '0.74rem', color: 'var(--text-secondary)' }}>
                      /{item.key}
                    </code>
                    <span className={`dev-mount-badge ${isOverride ? 'dev-mount-badge--override' : 'dev-mount-badge--virtual'}`}>
                      {isOverride ? 'DEV 覆盖存量' : 'DEV 虚拟模块'}
                    </span>
                  </div>
                  <Switch
                    checked={item.enabled}
                    onChange={(checked) => onToggle(item.key, checked)}
                    ariaLabel={`切换 ${item.key} 调试挂载`}
                  />
                </div>

                <div className="dev-mount-meta">
                  <div>entry: {item.entryUrl}</div>
                  <div>api: {item.apiBaseUrl}</div>
                </div>

                <div className="dev-mount-item-footer">
                  <span style={{ fontSize: '0.74rem', color: 'var(--text-secondary)' }}>
                    防缓存：{item.cacheBust !== false ? '已开启' : '关闭'}
                  </span>
                  <div style={{ display: 'flex', gap: '0.45rem' }}>
                    {item.enabled && (
                      <button
                        type="button"
                        className="dev-mount-btn"
                        onClick={() => onReloadModule(item)}
                      >
                        <RefreshCw size={12} />
                        重载
                      </button>
                    )}
                    <button
                      type="button"
                      className="dev-mount-btn"
                      onClick={() => handleEdit(item)}
                    >
                      <Edit3 size={12} />
                      编辑
                    </button>
                    <button
                      type="button"
                      className="dev-mount-btn dev-mount-btn--danger"
                      onClick={() => handleDelete(item.key)}
                    >
                      <Trash2 size={12} />
                      删除
                    </button>
                  </div>
                </div>
              </div>
            );
          })}
        </div>
      )}
    </Drawer>
  );
};
