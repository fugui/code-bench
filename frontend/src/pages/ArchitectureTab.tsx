import React, { useEffect, useMemo, useRef, useState } from 'react';
import { useSearchParams, useNavigate } from 'react-router-dom';
import { useToast } from '../components/Toast';
import { Drawer, useConfirm } from '@code/common';
import MemberSearchSelect from '../components/MemberSearchSelect';
import MultiMemberSearchSelect from '../components/MultiMemberSearchSelect';
import { resolveRepoWebUrl } from '../utils/urlUtils';
import { fetchActiveModules } from '../utils/moduleLoader';
import {
  collectAncestorIds,
  computeOwnedReposForArchNode,
  findAncestorSubsystem,
  groupReposForArchSelector,
  parseArchElementDeepLink,
} from '../utils/repoLinkage';
import './ArchitectureTab.css';

import { AUTH_TOKEN_KEY } from '../config';
import {
  ChevronRight,
  ChevronDown,
  Plus,
  Edit,
  Trash2,
  Folder,
  FolderOpen,
  FileCode,
  Cpu,
  Layers,
  Search,
  User,
  GitBranch,
  BookOpen,
  CheckCircle2,
  AlertTriangle,
  CircleDashed,
  ExternalLink,
  Database
} from 'lucide-react';

interface UserItem {
  id: number;
  username: string;
  name: string;
  role: string;
  employee_id?: string;
}

interface Repository {
  id: number;
  name: string;
  url: string;
  http_url?: string;
  description?: string;
  last_commit_hash?: string;
  project_id?: string;
  subsystem_id?: number | null;
  service_group?: string;
  is_active?: boolean;
  is_archived?: boolean;
  managed_group_path?: string;
  source_type?: string;
  branch?: string;
  owner?: { id: number; name: string; employee_id?: string };
}

type ArchNodeType = 'product' | 'subsystem' | 'group' | 'module';

interface ArchElement {
  id: number;
  identifier: string;
  name_cn: string;
  name_en: string;
  type: ArchNodeType;
  parent_id: number | null;
  owner_id: number | null;
  repo_id: number | null;
  artifacts: string;
  fd_code: string;
  subdirectory: string;
  related_developers?: string[] | null;
  related_developer_users?: UserItem[];
  description: string;
  created_by?: number | null;
  creator?: UserItem | null;
  updated_by?: number | null;
  updater?: UserItem | null;
  created_at?: string;
  updated_at?: string;
  owner?: UserItem;
  repo?: Repository;
  children?: ArchElement[];
}

function formatArchDateTime(iso?: string): string {
  if (!iso) return '—';
  const d = new Date(iso);
  if (Number.isNaN(d.getTime())) return '—';
  return d.toLocaleString('zh-CN', { hour12: false });
}

function formatArchActor(u?: UserItem | null): string {
  if (!u) return '—';
  return `${u.name} (${u.employee_id || u.id})`;
}

function getTypeLabel(type: ArchNodeType | string): string {
  switch (type) {
    case 'product':
      return '产品/系统';
    case 'subsystem':
      return '子系统';
    case 'group':
      return '功能组';
    case 'module':
      return '功能模块';
    default:
      return type;
  }
}

function ArchitectureTab() {
  const { showToast } = useToast();
  const confirm = useConfirm();
  const navigate = useNavigate();
  const [searchParams, setSearchParams] = useSearchParams();
  const [elements, setElements] = useState<ArchElement[]>([]);
  const [repos, setRepos] = useState<Repository[]>([]);
  const [hasPipelineModule, setHasPipelineModule] = useState<boolean>(false);
  const [selectedNode, setSelectedNode] = useState<ArchElement | null>(null);
  const [expandedNodes, setExpandedNodes] = useState<Record<number, boolean>>({});
  const [searchQuery, setSearchQuery] = useState('');
  const [detailSubTab, setDetailSubTab] = useState<'children' | 'repos'>('children');
  const [repoSelectSearch, setRepoSelectSearch] = useState('');
  const deepLinkHandledRef = useRef<number | null>(null);

  // Drawer state
  const [drawerMode, setDrawerMode] = useState<'add' | 'edit' | null>(null);
  const [formData, setFormData] = useState({
    identifier: '',
    name_cn: '',
    name_en: '',
    type: 'product' as ArchNodeType,
    parent_id: '' as number | '',
    owner_id: '' as number | '',
    repo_id: '' as number | '',
    artifacts: '',
    fd_code: '',
    subdirectory: '',
    related_developers: [] as string[],
    description: ''
  });
  const [editingId, setEditingId] = useState<number | null>(null);

  const authFetch = (url: string, options: RequestInit = {}) => {
    return fetch(url, {
      ...options,
      headers: {
        ...options.headers,
        'Authorization': `Bearer ${localStorage.getItem(AUTH_TOKEN_KEY)}`
      }
    });
  };

  useEffect(() => {
    fetchData();
    fetchActiveModules()
      .then(mods => setHasPipelineModule(mods.some(m => m.key === 'pipeline')))
      .catch(() => setHasPipelineModule(false));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, []);

  // 深链定位：通过 ?element_id=<id> 自动展开祖先路径并选中目标节点
  useEffect(() => {
    if (elements.length === 0) return;
    const elementId = parseArchElementDeepLink(searchParams);
    if (!elementId || deepLinkHandledRef.current === elementId) return;

    const target = elements.find(el => el.id === elementId);
    if (!target) return;

    const ancestors = collectAncestorIds(elements, elementId);
    if (ancestors.length > 0) {
      setExpandedNodes(prev => {
        const next = { ...prev };
        ancestors.forEach(aid => {
          next[aid] = true;
        });
        return next;
      });
    }
    setSelectedNode(target);
    deepLinkHandledRef.current = elementId;
  }, [elements, searchParams]);

  const fetchData = async () => {
    try {
      const [resElements, resRepos] = await Promise.all([
        authFetch('/api/arch-elements'),
        authFetch('/api/repos?pageSize=1000')
      ]);

      if (resElements.ok) {
        const rawData = await resElements.json();
        setElements(rawData || []);
      }
      if (resRepos.ok) {
        const repoData = await resRepos.json();
        setRepos(repoData.items || []);
      }
    } catch (err) {
      console.error(err);
      showToast('获取架构数据失败', 'error');
    }
  };

  // Build tree hierarchy locally
  const buildTree = (list: ArchElement[]): ArchElement[] => {
    const idMap: Record<number, ArchElement & { children: ArchElement[] }> = {};
    list.forEach(item => {
      idMap[item.id] = { ...item, children: [] };
    });

    const roots: ArchElement[] = [];
    list.forEach(item => {
      const node = idMap[item.id];
      if (item.parent_id && idMap[item.parent_id]) {
        idMap[item.parent_id].children.push(node);
      } else {
        roots.push(node);
      }
    });

    return roots;
  };

  const treeData = buildTree(elements);

  // Auto-expand nodes containing search query match and highlight paths
  useEffect(() => {
    if (!searchQuery.trim()) return;
    const toExpand: Record<number, boolean> = {};
    const q = searchQuery.toLowerCase();

    const findAndExpand = (node: ArchElement, path: number[]): boolean => {
      const match =
        node.name_cn.toLowerCase().includes(q) ||
        node.name_en.toLowerCase().includes(q) ||
        node.identifier.toLowerCase().includes(q) ||
        (node.fd_code || '').toLowerCase().includes(q);

      let childMatch = false;
      if (node.children) {
        node.children.forEach(c => {
          if (findAndExpand(c, [...path, node.id])) {
            childMatch = true;
          }
        });
      }

      if (match || childMatch) {
        path.forEach(id => {
          toExpand[id] = true;
        });
        return true;
      }
      return false;
    };

    treeData.forEach(root => findAndExpand(root, []));
    setExpandedNodes(prev => ({ ...prev, ...toExpand }));
    // eslint-disable-next-line react-hooks/exhaustive-deps
  }, [searchQuery, elements]);

  const toggleExpand = (id: number, e: React.MouseEvent) => {
    e.stopPropagation();
    setExpandedNodes(prev => ({ ...prev, [id]: !prev[id] }));
  };

  const selectNode = (node: ArchElement) => {
    const fresh = elements.find(el => el.id === node.id);
    const nextNode = fresh || node;
    const ancestors = collectAncestorIds(elements, nextNode.id);
    if (ancestors.length > 0) {
      setExpandedNodes(prev => {
        const next = { ...prev };
        ancestors.forEach(aid => {
          next[aid] = true;
        });
        return next;
      });
    }
    setSelectedNode(nextNode);
    if (nextNode.type !== 'product' && nextNode.type !== 'subsystem') {
      setDetailSubTab('children');
    }
    if (searchParams.has('element_id')) {
      const nextParams = new URLSearchParams(searchParams);
      nextParams.set('element_id', String(nextNode.id));
      deepLinkHandledRef.current = nextNode.id;
      setSearchParams(nextParams, { replace: true });
    }
  };

  // Find path from root to current node (breadcrumbs)
  const getBreadcrumb = (node: ArchElement | null): ArchElement[] => {
    if (!node) return [];
    const path: ArchElement[] = [];
    let current: ArchElement | undefined = node;
    const visited = new Set<number>();
    while (current && !visited.has(current.id)) {
      visited.add(current.id);
      path.unshift(current);
      if (current.parent_id) {
        current = elements.find(el => el.id === current!.parent_id);
      } else {
        break;
      }
    }
    return path;
  };

  const breadcrumbs = getBreadcrumb(selectedNode);

  // Delete handler
  const handleDelete = async (id: number, name: string) => {
    const ok = await confirm({
      title: `确定要删除架构元素 "${name}" 吗？`,
      content: '该操作不可恢复，其下属关联关系将同步解除。',
      type: 'danger',
      confirmText: '彻底删除',
    });
    if (!ok) return;

    try {
      const res = await authFetch(`/api/arch-elements/${id}`, { method: 'DELETE' });
      if (res.ok) {
        showToast('架构元素已成功删除', 'success');
        if (selectedNode && selectedNode.id === id) {
          setSelectedNode(null);
        }
        fetchData();
      } else {
        const data = await res.json();
        showToast(data.error || '删除失败', 'error');
      }
    } catch (err) {
      console.error(err);
      showToast('网络错误，删除失败', 'error');
    }
  };

  // Filters for potential parents by target type (and exclude self/descendants)
  const getPotentialParents = (targetType: ArchNodeType, excludeSelfId: number | null = editingId): ArchElement[] => {
    if (targetType === 'product') return [];

    const descendants = new Set<number>();
    if (excludeSelfId) {
      const findDescendants = (id: number) => {
        elements.forEach(el => {
          if (el.parent_id === id && !descendants.has(el.id)) {
            descendants.add(el.id);
            findDescendants(el.id);
          }
        });
      };
      findDescendants(excludeSelfId);
    }

    return elements.filter(el => {
      if (excludeSelfId && (el.id === excludeSelfId || descendants.has(el.id))) {
        return false;
      }
      if (targetType === 'subsystem') return el.type === 'product';
      if (targetType === 'group') return el.type === 'subsystem' || el.type === 'group';
      if (targetType === 'module') return el.type === 'group' || el.type === 'subsystem';
      return false;
    });
  };

  // Form setup for add/edit
  const openAdd = (parentId: number | null = null, typeSuggestion?: ArchNodeType) => {
    let resolvedType: ArchNodeType = 'product';

    if (parentId) {
      const parent = elements.find(el => el.id === parentId);
      if (parent) {
        if (parent.type === 'product') resolvedType = 'subsystem';
        else if (parent.type === 'subsystem') resolvedType = 'group';
        else resolvedType = 'module';
      }
    }

    if (typeSuggestion) {
      resolvedType = typeSuggestion;
    }

    let resolvedParentId: number | '' = parentId || '';
    if (!resolvedParentId && resolvedType !== 'product') {
      const candidates = getPotentialParents(resolvedType, null);
      if (candidates.length === 1) {
        resolvedParentId = candidates[0].id;
      }
    }

    setEditingId(null);
    setRepoSelectSearch('');
    setFormData({
      identifier: '',
      name_cn: '',
      name_en: '',
      type: resolvedType,
      parent_id: resolvedType === 'product' ? '' : resolvedParentId,
      owner_id: '',
      repo_id: '',
      artifacts: '',
      fd_code: '',
      subdirectory: '',
      related_developers: [],
      description: ''
    });
    setDrawerMode('add');
  };

  const openEdit = (node: ArchElement) => {
    setEditingId(node.id);
    setRepoSelectSearch('');
    const relDevs = Array.isArray(node.related_developers)
      ? node.related_developers
      : (Array.isArray(node.related_developer_users)
          ? node.related_developer_users.map(u => String(u.id))
          : []);
    setFormData({
      identifier: node.identifier || '',
      name_cn: node.name_cn || '',
      name_en: node.name_en || '',
      type: node.type,
      parent_id: node.parent_id || '',
      owner_id: node.owner_id || '',
      repo_id: node.repo_id || '',
      artifacts: node.artifacts || '',
      fd_code: node.fd_code || '',
      subdirectory: node.repo_id ? (node.subdirectory || '') : '',
      related_developers: relDevs,
      description: node.description || ''
    });
    setDrawerMode('edit');
  };

  const handleTypeChange = (nextType: ArchNodeType) => {
    if (nextType === 'product') {
      setFormData(prev => ({ ...prev, type: nextType, parent_id: '' }));
      return;
    }
    const candidates = getPotentialParents(nextType);
    const curParentValid = formData.parent_id !== '' && candidates.some(p => p.id === Number(formData.parent_id));
    let nextParentId: number | '' = curParentValid ? formData.parent_id : '';
    if (!curParentValid && candidates.length === 1) {
      nextParentId = candidates[0].id;
    }
    setFormData(prev => ({ ...prev, type: nextType, parent_id: nextParentId }));
  };

  const handleFormSubmit = async (e: React.FormEvent) => {
    e.preventDefault();

    const cleanIdentifier = formData.identifier.trim().toUpperCase();
    if (!/^[A-Z0-9_-]+$/.test(cleanIdentifier)) {
      showToast('标识名称必须由大写英文字母、数字、下划线或连字符组成。', 'error');
      return;
    }

    if (formData.type !== 'product' && !formData.parent_id) {
      showToast(`${getTypeLabel(formData.type)}必须选择父级架构元素。`, 'error');
      return;
    }

    const payload = {
      identifier: cleanIdentifier,
      name_cn: formData.name_cn.trim(),
      name_en: formData.name_en.trim(),
      type: formData.type,
      parent_id: formData.type === 'product' ? null : (formData.parent_id ? Number(formData.parent_id) : null),
      owner_id: formData.owner_id ? Number(formData.owner_id) : null,
      repo_id: formData.repo_id ? Number(formData.repo_id) : null,
      artifacts: formData.artifacts.trim(),
      fd_code: formData.fd_code.trim().toUpperCase(),
      subdirectory: formData.repo_id ? formData.subdirectory.trim() : '',
      related_developers: formData.related_developers,
      description: formData.description.trim()
    };

    const url = editingId ? `/api/arch-elements/${editingId}` : '/api/arch-elements';
    const method = editingId ? 'PATCH' : 'POST';

    try {
      const res = await authFetch(url, {
        method,
        headers: { 'Content-Type': 'application/json' },
        body: JSON.stringify(payload)
      });

      if (res.ok) {
        const data = await res.json();
        showToast(editingId ? '基本信息更新成功' : '新增架构元素成功', 'success');
        setDrawerMode(null);
        fetchData();

        if (editingId) {
          if (selectedNode && selectedNode.id === editingId) {
            setSelectedNode(data);
          }
        } else {
          setSelectedNode(data);
        }
      } else {
        const data = await res.json();
        showToast(data.error || '保存数据失败', 'error');
      }
    } catch (err) {
      console.error(err);
      showToast('保存数据发生网络错误', 'error');
    }
  };

  // Node icon resolver
  const getNodeIcon = (type: ArchNodeType, isExpanded?: boolean) => {
    switch (type) {
      case 'product':
        return <Layers size={16} style={{ color: 'var(--color-primary)', flexShrink: 0 }} />;
      case 'subsystem':
        return <Cpu size={16} style={{ color: 'var(--color-primary)', flexShrink: 0 }} />;
      case 'group':
        return isExpanded
          ? <FolderOpen size={16} style={{ color: 'var(--color-warning)', flexShrink: 0 }} />
          : <Folder size={16} style={{ color: 'var(--color-warning)', flexShrink: 0 }} />;
      case 'module':
        return <FileCode size={16} style={{ color: 'var(--color-success)', flexShrink: 0 }} />;
      default:
        return null;
    }
  };

  // Node type badge translator
  const getTypeBadge = (type: string) => {
    switch (type) {
      case 'product':
        return <span className="code-badge code-badge--purple">产品/系统</span>;
      case 'subsystem':
        return <span className="code-badge code-badge--primary">子系统</span>;
      case 'group':
        return <span className="code-badge code-badge--warning">功能组</span>;
      case 'module':
        return <span className="code-badge code-badge--success">功能模块</span>;
      default:
        return null;
    }
  };

  // Recursive tree node renderer
  const renderTreeNode = (node: ArchElement, depth: number = 0) => {
    const hasChildren = node.children && node.children.length > 0;
    const isExpanded = !!expandedNodes[node.id];
    const isSelected = selectedNode?.id === node.id;
    const q = searchQuery.trim().toLowerCase();

    const match = !q ||
      node.name_cn.toLowerCase().includes(q) ||
      node.name_en.toLowerCase().includes(q) ||
      node.identifier.toLowerCase().includes(q) ||
      (node.fd_code || '').toLowerCase().includes(q);

    const hasMatchingDescendant = (n: ArchElement): boolean => {
      if (!n.children) return false;
      return n.children.some(c =>
        c.name_cn.toLowerCase().includes(q) ||
        c.name_en.toLowerCase().includes(q) ||
        c.identifier.toLowerCase().includes(q) ||
        (c.fd_code || '').toLowerCase().includes(q) ||
        hasMatchingDescendant(c)
      );
    };

    const shouldShow = match || hasMatchingDescendant(node);
    if (!shouldShow) return null;

    const treeBoundRepo = node.repo || (node.repo_id ? repos.find(r => r.id === node.repo_id) : undefined);

    return (
      <div key={node.id} style={{ display: 'flex', flexDirection: 'column' }}>
        <div
          onClick={() => selectNode(node)}
          className={`code-arch-tree-node${isSelected ? ' code-arch-tree-node--selected' : ''}`}
          style={{ paddingLeft: `${depth * 1.25 + 0.75}rem` }}
        >
          <div style={{ display: 'flex', alignItems: 'center', gap: '0.4rem', flex: 1, minWidth: 0 }}>
            <span
              onClick={(e) => toggleExpand(node.id, e)}
              className={`code-arch-tree-toggle${hasChildren ? '' : ' code-arch-tree-toggle--hidden'}`}
            >
              {isExpanded ? <ChevronDown size={14} /> : <ChevronRight size={14} />}
            </span>

            {getNodeIcon(node.type, isExpanded)}

            <span
              className="code-arch-tree-label"
              title={`${node.name_cn} [${node.identifier}]`}
            >
              {node.name_cn}
              <span className="code-arch-tree-identifier">
                [{node.identifier}]
              </span>
            </span>

            {(node.type === 'group' || node.type === 'module') && (
              treeBoundRepo ? (
                treeBoundRepo.is_archived || treeBoundRepo.is_active === false ? (
                  <span
                    className="code-arch-tree-repo-dot code-arch-tree-repo-dot--warn"
                    title={`关联代码仓 ${treeBoundRepo.name} 已归档或停用`}
                  >
                    <AlertTriangle size={12} />
                  </span>
                ) : (
                  <span
                    className="code-arch-tree-repo-dot code-arch-tree-repo-dot--active"
                    title={`已关联代码仓：${treeBoundRepo.name}`}
                  >
                    <CheckCircle2 size={12} />
                  </span>
                )
              ) : (
                <span
                  className="code-arch-tree-repo-dot code-arch-tree-repo-dot--none"
                  title="暂未关联代码仓"
                >
                  <CircleDashed size={12} />
                </span>
              )
            )}
          </div>

          <div className="code-arch-tree-actions">
            {node.type !== 'module' && (
              <button
                type="button"
                title="新增子节点"
                onClick={(e) => { e.stopPropagation(); openAdd(node.id); }}
                className="code-arch-tree-action-btn code-arch-tree-action-btn--add"
              >
                <Plus size={14} />
              </button>
            )}
            <button
              type="button"
              title="编辑"
              onClick={(e) => { e.stopPropagation(); openEdit(node); }}
              className="code-arch-tree-action-btn code-arch-tree-action-btn--edit"
            >
              <Edit size={14} />
            </button>
            <button
              type="button"
              title="删除"
              onClick={(e) => { e.stopPropagation(); handleDelete(node.id, node.name_cn); }}
              className="code-arch-tree-action-btn code-arch-tree-action-btn--delete"
            >
              <Trash2 size={14} />
            </button>
          </div>
        </div>

        {hasChildren && isExpanded && (
          <div style={{ display: 'flex', flexDirection: 'column' }}>
            {node.children!.map(c => renderTreeNode(c, depth + 1))}
          </div>
        )}
      </div>
    );
  };

  // Get direct children of selected node
  const getDirectChildren = (node: ArchElement | null): ArchElement[] => {
    if (!node) return [];
    return elements.filter(el => el.parent_id === node.id);
  };

  const directChildren = getDirectChildren(selectedNode);
  const potentialParents = getPotentialParents(formData.type);
  const ownedReposSummary = useMemo(
    () => computeOwnedReposForArchNode(selectedNode, elements, repos),
    [selectedNode, elements, repos],
  );
  const selectedAncestorSubsystem = useMemo(
    () => findAncestorSubsystem(elements, selectedNode),
    [elements, selectedNode],
  );
  const drawerSubsystemId = useMemo(() => {
    if (formData.type === 'subsystem' && editingId) {
      return editingId;
    }
    const parentNode = formData.parent_id
      ? elements.find(el => el.id === Number(formData.parent_id)) || null
      : null;
    return findAncestorSubsystem(elements, parentNode)?.id ?? null;
  }, [elements, formData.type, formData.parent_id, editingId]);
  const groupedRepoOptions = useMemo(
    () => groupReposForArchSelector(repos, drawerSubsystemId, repoSelectSearch),
    [repos, drawerSubsystemId, repoSelectSearch],
  );
  const artifactItems = (selectedNode?.artifacts || '')
    .split(';')
    .map(s => s.trim())
    .filter(Boolean);

  return (
    <div className="code-arch-workspace">

      {/* LEFT: Arch tree panel */}
      <div className="code-arch-tree-pane">
        <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center' }}>
          <h3 style={{ margin: 0, fontSize: '1.05rem', fontWeight: 600, color: 'var(--color-text-primary)' }}>架构元素树</h3>
          <button
            type="button"
            className="btn btn-primary"
            onClick={() => openAdd(null, 'product')}
            style={{ padding: '0.35rem 0.75rem', fontSize: '0.8rem', display: 'flex', alignItems: 'center', gap: '0.25rem' }}
          >
            <Plus size={14} /> 新建产品/系统
          </button>
        </div>

        {/* Search Input */}
        <div style={{ position: 'relative' }}>
          <input
            type="text"
            placeholder="搜索架构元素或 FD..."
            value={searchQuery}
            onChange={e => setSearchQuery(e.target.value)}
            className="code-input code-arch-search-input"
          />
          <Search size={14} style={{ position: 'absolute', left: '0.6rem', top: '50%', transform: 'translateY(-50%)', color: 'var(--color-text-muted)', pointerEvents: 'none' }} />
        </div>

        {/* Tree Render area */}
        <div className="code-arch-tree-list">
          {treeData.length === 0 ? (
            <div style={{ textAlign: 'center', padding: '2rem', color: 'var(--color-text-muted)', fontSize: '0.85rem' }}>暂无架构数据</div>
          ) : (
            treeData.map(root => renderTreeNode(root))
          )}
        </div>
      </div>

      {/* RIGHT: Detail and Child table panel */}
      <div className="code-arch-detail-pane">

        {/* Breadcrumb path */}
        <div className="code-arch-breadcrumb">
          <span style={{ fontWeight: 500 }}>架构根节点</span>
          {breadcrumbs.map(crumb => (
            <React.Fragment key={crumb.id}>
              <span>/</span>
              <span
                onClick={() => selectNode(crumb)}
                style={{ cursor: 'pointer', color: selectedNode?.id === crumb.id ? 'var(--color-primary)' : 'var(--color-text-muted)', fontWeight: selectedNode?.id === crumb.id ? 600 : 400 }}
              >
                {crumb.name_cn}
              </span>
            </React.Fragment>
          ))}
        </div>

        {selectedNode ? (
          <>
            {/* Card: Details view */}
            <div className="code-arch-detail-card">
              <div style={{ display: 'flex', justifyContent: 'space-between', alignItems: 'center', borderBottom: '1px solid var(--color-border-primary)', paddingBottom: '0.75rem' }}>
                <div style={{ display: 'flex', alignItems: 'center', gap: '0.75rem' }}>
                  <span style={{ fontSize: '1.2rem', fontWeight: 700, color: 'var(--color-text-primary)' }}>
                    {selectedNode.name_cn}
                  </span>
                  <span className="code-arch-identifier-tag">
                    {selectedNode.identifier}
                  </span>
                  {getTypeBadge(selectedNode.type)}
                </div>
                <div style={{ display: 'flex', gap: '0.5rem' }}>
                  <button type="button" className="btn btn-primary" onClick={() => openEdit(selectedNode)} style={{ padding: '0.4rem 0.8rem', fontSize: '0.875rem', display: 'flex', alignItems: 'center', gap: '0.25rem' }}>
                    <Edit size={14} /> 编辑属性
                  </button>
                  <button type="button" className="btn btn-outline code-arch-danger-outline-btn" onClick={() => handleDelete(selectedNode.id, selectedNode.name_cn)} style={{ padding: '0.4rem 0.8rem', fontSize: '0.875rem', display: 'flex', alignItems: 'center', gap: '0.25rem' }}>
                    <Trash2 size={14} /> 删除节点
                  </button>
                </div>
              </div>

              {/* Grid: Properties */}
              <div style={{ display: 'grid', gridTemplateColumns: 'repeat(auto-fit, minmax(220px, 1fr))', gap: '1rem' }}>
                <div>
                  <span style={{ fontSize: '0.8rem', color: 'var(--color-text-secondary)', display: 'block', marginBottom: '0.25rem' }}>中文名称</span>
                  <span style={{ fontSize: '0.9rem', color: 'var(--color-text-primary)', fontWeight: 500 }}>{selectedNode.name_cn}</span>
                </div>
                <div>
                  <span style={{ fontSize: '0.8rem', color: 'var(--color-text-secondary)', display: 'block', marginBottom: '0.25rem' }}>英文名称</span>
                  <span style={{ fontSize: '0.9rem', color: 'var(--color-text-primary)', fontWeight: 500 }}>{selectedNode.name_en || '-'}</span>
                </div>
                <div>
                  <span style={{ fontSize: '0.8rem', color: 'var(--color-text-secondary)', display: 'block', marginBottom: '0.25rem' }}>责任人</span>
                  <span style={{ fontSize: '0.9rem', color: 'var(--color-text-primary)', fontWeight: 500, display: 'inline-flex', alignItems: 'center', gap: '0.3rem' }}>
                    <User size={14} style={{ color: 'var(--color-text-muted)' }} />
                    {selectedNode.owner ? `${selectedNode.owner.name} (${selectedNode.owner.employee_id || selectedNode.owner.id})` : <span style={{ color: 'var(--color-text-muted)', fontStyle: 'italic' }}>未分配</span>}
                  </span>
                </div>
                <div>
                  <span style={{ fontSize: '0.8rem', color: 'var(--color-text-secondary)', display: 'block', marginBottom: '0.25rem' }}>所属 FD</span>
                  <span style={{ fontSize: '0.9rem', color: 'var(--color-text-primary)', fontWeight: 500, fontFamily: 'var(--font-family-mono, monospace)' }}>
                    {selectedNode.fd_code ? selectedNode.fd_code : <span style={{ color: 'var(--color-text-muted)', fontStyle: 'italic' }}>无</span>}
                  </span>
                </div>
                {(() => {
                  const boundRepo = selectedNode.repo || (selectedNode.repo_id ? repos.find(r => r.id === selectedNode.repo_id) : undefined);
                  const repoWebUrl = boundRepo ? resolveRepoWebUrl(boundRepo.http_url, boundRepo.url) : '';
                  const isCrossSubsystem = Boolean(
                    boundRepo?.subsystem_id &&
                    selectedAncestorSubsystem &&
                    boundRepo.subsystem_id !== selectedAncestorSubsystem.id
                  );
                  const repoOwnSub = boundRepo?.subsystem_id
                    ? elements.find(el => el.id === boundRepo.subsystem_id)
                    : undefined;
                  return (
                    <div className="code-arch-detail-repo-row">
                      <div>
                        <span style={{ fontSize: '0.8rem', color: 'var(--color-text-secondary)', display: 'block', marginBottom: '0.25rem' }}>关联代码仓</span>
                        {!boundRepo ? (
                          <span style={{ fontSize: '0.9rem', color: 'var(--color-text-muted)', fontStyle: 'italic' }}>无</span>
                        ) : (
                          <div className="code-arch-repo-capsule">
                            <GitBranch size={14} style={{ color: 'var(--color-primary)' }} />
                            {repoWebUrl ? (
                              <a href={repoWebUrl} target="_blank" rel="noopener noreferrer" className="code-arch-link" title={repoWebUrl}>
                                {boundRepo.name}
                              </a>
                            ) : (
                              <span style={{ fontWeight: 600, color: 'var(--color-text-primary)' }}>{boundRepo.name}</span>
                            )}
                            {boundRepo.is_archived && (
                              <span className="code-arch-status-pill code-arch-status-pill--muted">已归档</span>
                            )}
                            {boundRepo.is_active === false && (
                              <span className="code-arch-status-pill code-arch-status-pill--danger">已停用</span>
                            )}
                            {isCrossSubsystem && (
                              <span
                                className="code-arch-status-pill code-arch-status-pill--warning"
                                title={repoOwnSub ? `该代码仓归属于子系统：${repoOwnSub.name_cn} [${repoOwnSub.identifier}]` : '该代码仓归属于其他子系统'}
                              >
                                跨子系统复用
                              </span>
                            )}
                            <button
                              type="button"
                              onClick={() => navigate(`/admin/teams/repositories?repo_id=${boundRepo.id}`)}
                              className="btn btn-secondary"
                              style={{ padding: '2px 8px', fontSize: '0.75rem', display: 'inline-flex', alignItems: 'center', gap: 3 }}
                              title="在 CodeBench 代码仓台账中查看"
                            >
                              <Database size={12} /> 台账 ↗
                            </button>
                            {hasPipelineModule && boundRepo.project_id && (
                              <button
                                type="button"
                                onClick={() => navigate(`/pipeline/managed-repos/hub?repo_id=${encodeURIComponent(boundRepo.project_id!)}&tab=links`)}
                                className="btn btn-secondary"
                                style={{ padding: '2px 8px', fontSize: '0.75rem', display: 'inline-flex', alignItems: 'center', gap: 3 }}
                                title="前往被管代码仓大盘查看与管控"
                              >
                                <ExternalLink size={12} /> 管控大盘 ↗
                              </button>
                            )}
                          </div>
                        )}
                      </div>
                      {boundRepo && (
                        <div>
                          <span style={{ fontSize: '0.8rem', color: 'var(--color-text-secondary)', display: 'block', marginBottom: '0.25rem' }}>子目录路径</span>
                          <span style={{ fontSize: '0.9rem', color: 'var(--color-text-primary)', fontWeight: 500, fontFamily: 'var(--font-family-mono, monospace)' }}>
                            {selectedNode.subdirectory ? selectedNode.subdirectory : <span style={{ color: 'var(--color-text-muted)', fontStyle: 'italic' }}>无</span>}
                          </span>
                        </div>
                      )}
                    </div>
                  );
                })()}
                <div style={{ gridColumn: 'span 2' }}>
                  <span style={{ fontSize: '0.8rem', color: 'var(--color-text-secondary)', display: 'block', marginBottom: '0.25rem' }}>构建产物</span>
                  {artifactItems.length > 0 ? (
                    <div style={{ display: 'flex', flexWrap: 'wrap', gap: '0.35rem' }}>
                      {artifactItems.map((item, idx) => (
                        <span key={`${item}-${idx}`} className="code-arch-identifier-tag">
                          {item}
                        </span>
                      ))}
                    </div>
                  ) : (
                    <span style={{ fontSize: '0.9rem', color: 'var(--color-text-muted)', fontStyle: 'italic' }}>无</span>
                  )}
                </div>
                <div style={{ gridColumn: 'span 2' }}>
                  <span style={{ fontSize: '0.8rem', color: 'var(--color-text-secondary)', display: 'block', marginBottom: '0.25rem' }}>相关开发人员</span>
                  {selectedNode.related_developer_users && selectedNode.related_developer_users.length > 0 ? (
                    <div className="code-arch-dev-list">
                      {selectedNode.related_developer_users.map(dev => (
                        <span key={dev.id} className="code-arch-dev-pill">
                          <User size={12} />
                          {formatArchActor(dev)}
                        </span>
                      ))}
                    </div>
                  ) : (
                    <span style={{ fontSize: '0.9rem', color: 'var(--color-text-muted)', fontStyle: 'italic' }}>无</span>
                  )}
                </div>
                <div style={{ gridColumn: 'span 2' }}>
                  <span style={{ fontSize: '0.8rem', color: 'var(--color-text-secondary)', display: 'block', marginBottom: '0.25rem' }}>功能描述</span>
                  <span style={{ fontSize: '0.9rem', color: 'var(--color-text-primary)', display: 'block', lineHeight: 1.5 }}>
                    {selectedNode.description || <span style={{ color: 'var(--color-text-muted)', fontStyle: 'italic' }}>暂无描述</span>}
                  </span>
                </div>
              </div>

              <div className="code-arch-audit-meta">
                <div className="code-arch-audit-meta-item">
                  <span className="code-arch-audit-meta-label">创建人</span>
                  <span className="code-arch-audit-meta-value">{formatArchActor(selectedNode.creator)}</span>
                </div>
                <div className="code-arch-audit-meta-item">
                  <span className="code-arch-audit-meta-label">创建日期</span>
                  <span className="code-arch-audit-meta-value">{formatArchDateTime(selectedNode.created_at)}</span>
                </div>
                <div className="code-arch-audit-meta-item">
                  <span className="code-arch-audit-meta-label">更新人</span>
                  <span className="code-arch-audit-meta-value">{formatArchActor(selectedNode.updater)}</span>
                </div>
                <div className="code-arch-audit-meta-item">
                  <span className="code-arch-audit-meta-label">更新日期</span>
                  <span className="code-arch-audit-meta-value">{formatArchDateTime(selectedNode.updated_at)}</span>
                </div>
              </div>
            </div>

            {/* Children elements & Owned Repositories Section */}
            {selectedNode.type !== 'module' && (() => {
              const supportsOwnedReposTab = selectedNode.type === 'product' || selectedNode.type === 'subsystem';
              const activeBottomTab = supportsOwnedReposTab ? detailSubTab : 'children';
              return (
              <div className="code-arch-children-section">
                <div className="code-arch-children-header">
                  {supportsOwnedReposTab ? (
                    <div className="code-arch-subtabs">
                      <button
                        type="button"
                        onClick={() => setDetailSubTab('children')}
                        className={`code-arch-subtab${activeBottomTab === 'children' ? ' code-arch-subtab--active' : ''}`}
                      >
                        下级架构元素 ({directChildren.length})
                      </button>
                      <button
                        type="button"
                        onClick={() => setDetailSubTab('repos')}
                        className={`code-arch-subtab${activeBottomTab === 'repos' ? ' code-arch-subtab--active' : ''}`}
                      >
                        归属代码仓 ({ownedReposSummary.total})
                      </button>
                    </div>
                  ) : (
                    <h4 style={{ margin: 0, fontSize: '0.95rem', fontWeight: 600, color: 'var(--color-text-primary)' }}>
                      下级架构元素 ({directChildren.length})
                    </h4>
                  )}

                  {activeBottomTab === 'children' ? (
                    <button
                      type="button"
                      className="btn btn-primary"
                      onClick={() => openAdd(selectedNode.id)}
                      style={{ padding: '0.4rem 0.8rem', fontSize: '0.8rem', display: 'flex', alignItems: 'center', gap: '0.25rem' }}
                    >
                      <Plus size={14} /> 添加下级元素
                    </button>
                  ) : hasPipelineModule ? (
                    <button
                      type="button"
                      className="btn btn-secondary"
                      onClick={() => navigate('/pipeline/managed-repos/hub')}
                      style={{ padding: '0.4rem 0.8rem', fontSize: '0.8rem', display: 'flex', alignItems: 'center', gap: '0.25rem' }}
                    >
                      <ExternalLink size={14} /> 前往被管代码仓大盘 ↗
                    </button>
                  ) : null}
                </div>

                {activeBottomTab === 'children' ? (
                  <div className="code-arch-children-table-wrap">
                    <table className="table">
                      <thead>
                        <tr>
                          <th>标识</th>
                          <th>中文名称</th>
                          <th>英文名称</th>
                          <th>类型</th>
                          <th>所属FD</th>
                          <th>责任人</th>
                          <th>操作</th>
                        </tr>
                      </thead>
                      <tbody>
                        {directChildren.length === 0 ? (
                          <tr>
                            <td colSpan={7} style={{ textAlign: 'center', padding: '3rem', color: 'var(--color-text-muted)' }}>
                              该架构下暂无子级元素
                            </td>
                          </tr>
                        ) : (
                          directChildren.map(child => (
                            <tr key={child.id}>
                              <td style={{ fontFamily: 'var(--font-family-mono, monospace)', fontWeight: 600 }}>{child.identifier}</td>
                              <td>
                                <span
                                  onClick={() => selectNode(child)}
                                  className="code-arch-link"
                                >
                                  {child.name_cn}
                                </span>
                              </td>
                              <td>{child.name_en}</td>
                              <td>{getTypeBadge(child.type)}</td>
                              <td style={{ fontFamily: 'var(--font-family-mono, monospace)' }}>{child.fd_code || '-'}</td>
                              <td>
                                {child.owner ? (
                                  <span>{child.owner.name} <span style={{ color: 'var(--color-text-muted)', fontSize: '0.75rem' }}>({child.owner.employee_id || child.owner.id})</span></span>
                                ) : '-'}
                              </td>
                              <td>
                                <div style={{ display: 'flex', gap: '0.5rem' }}>
                                  <button type="button" className="btn btn-primary" onClick={() => openEdit(child)} style={{ padding: '0.3rem 0.6rem', fontSize: '0.8rem' }}>编辑</button>
                                  <button type="button" className="btn btn-outline code-arch-danger-outline-btn" onClick={() => handleDelete(child.id, child.name_cn)} style={{ padding: '0.3rem 0.6rem', fontSize: '0.8rem' }}>删除</button>
                                </div>
                              </td>
                            </tr>
                          ))
                        )}
                      </tbody>
                    </table>
                  </div>
                ) : (
                  <>
                    <div className="code-arch-coverage-bar">
                      <span>
                        归属代码仓：<span className="code-arch-coverage-stat">{ownedReposSummary.total}</span>
                      </span>
                      <span>
                        已绑模块：<span className="code-arch-coverage-stat" style={{ color: 'var(--color-success)' }}>{ownedReposSummary.boundCount}</span>
                      </span>
                      <span>
                        待绑模块：<span className="code-arch-coverage-stat" style={{ color: 'var(--color-text-secondary)' }}>{ownedReposSummary.unboundCount}</span>
                      </span>
                      {ownedReposSummary.archivedCount > 0 && (
                        <span>
                          归档/停用预警：<span className="code-arch-coverage-stat" style={{ color: 'var(--color-warning)' }}>{ownedReposSummary.archivedCount}</span>
                        </span>
                      )}
                    </div>

                    <div className="code-arch-children-table-wrap">
                      <table className="table">
                        <thead>
                          <tr>
                            <th>代码仓名称 / 状态</th>
                            <th>嵌套组路径</th>
                            <th>责任人</th>
                            <th>已绑定架构模块</th>
                            <th>操作</th>
                          </tr>
                        </thead>
                        <tbody>
                          {ownedReposSummary.rows.length === 0 ? (
                            <tr>
                              <td colSpan={5} style={{ textAlign: 'center', padding: '3rem', color: 'var(--color-text-muted)' }}>
                                {hasPipelineModule
                                  ? '该架构下暂无归属代码仓，可在“被管代码仓大盘”为仓库指定所属子系统并纳管'
                                  : '该架构下暂无归属代码仓'}
                              </td>
                            </tr>
                          ) : (
                            ownedReposSummary.rows.map(({ repo, boundModules }) => {
                              const webUrl = resolveRepoWebUrl(repo.http_url, repo.url);
                              return (
                                <tr key={repo.id}>
                                  <td>
                                    <div style={{ display: 'flex', flexDirection: 'column', gap: 4 }}>
                                      <div style={{ display: 'flex', alignItems: 'center', gap: 6, flexWrap: 'wrap' }}>
                                        {webUrl ? (
                                          <a href={webUrl} target="_blank" rel="noopener noreferrer" className="code-arch-link" title={webUrl}>
                                            {repo.name}
                                          </a>
                                        ) : (
                                          <span style={{ fontWeight: 600 }}>{repo.name}</span>
                                        )}
                                        {repo.is_archived && <span className="code-arch-status-pill code-arch-status-pill--muted">已归档</span>}
                                        {repo.is_active === false && <span className="code-arch-status-pill code-arch-status-pill--danger">已停用</span>}
                                      </div>
                                    </div>
                                  </td>
                                  <td style={{ fontSize: '0.8rem', color: 'var(--color-text-secondary)' }}>
                                    {repo.managed_group_path || '-'}
                                  </td>
                                  <td>
                                    {repo.owner ? (
                                      <span>{repo.owner.name} <span style={{ color: 'var(--color-text-muted)', fontSize: '0.75rem' }}>({repo.owner.employee_id || repo.owner.id})</span></span>
                                    ) : '-'}
                                  </td>
                                  <td>
                                    {boundModules.length === 0 ? (
                                      <span className="code-arch-status-pill code-arch-status-pill--muted">待绑定模块</span>
                                    ) : (
                                      <div style={{ display: 'flex', flexWrap: 'wrap', gap: 4 }}>
                                        {boundModules.map(mod => (
                                          <button
                                            key={mod.id}
                                            type="button"
                                            onClick={() => {
                                              const targetEl = elements.find(el => el.id === mod.id);
                                              if (targetEl) selectNode(targetEl);
                                            }}
                                            className="btn btn-secondary"
                                            style={{ padding: '2px 6px', fontSize: '0.75rem' }}
                                            title={`点击定位架构节点：${mod.name_cn} [${mod.identifier}]`}
                                          >
                                            {mod.name_cn} [{mod.identifier}]
                                          </button>
                                        ))}
                                      </div>
                                    )}
                                  </td>
                                  <td>
                                    <div style={{ display: 'flex', gap: '0.4rem', flexWrap: 'wrap' }}>
                                      <button
                                        type="button"
                                        className="btn btn-secondary"
                                        onClick={() => navigate(`/admin/teams/repositories?repo_id=${repo.id}`)}
                                        style={{ padding: '0.3rem 0.6rem', fontSize: '0.78rem' }}
                                      >
                                        Bench 台账 ↗
                                      </button>
                                      {hasPipelineModule && repo.project_id && (
                                        <button
                                          type="button"
                                          className="btn btn-primary"
                                          onClick={() => navigate(`/pipeline/managed-repos/hub?repo_id=${encodeURIComponent(repo.project_id!)}&tab=links`)}
                                          style={{ padding: '0.3rem 0.6rem', fontSize: '0.78rem' }}
                                        >
                                          管控大盘 ↗
                                        </button>
                                      )}
                                    </div>
                                  </td>
                                </tr>
                              );
                            })
                          )}
                        </tbody>
                      </table>
                    </div>
                  </>
                )}
              </div>
              );
            })()}
          </>
        ) : (
          <div style={{ flex: 1, display: 'flex', flexDirection: 'column', alignItems: 'center', justifyContent: 'center', padding: '4rem 2rem', color: 'var(--color-text-muted)', gap: '1.25rem', background: 'var(--color-bg-app)', borderRadius: '12px' }}>
            <div className="code-arch-empty-icon">
              <BookOpen size={28} />
            </div>
            <div style={{ textAlign: 'center' }}>
              <h4 style={{ margin: '0 0 0.5rem 0', color: 'var(--color-text-primary)', fontSize: '1.05rem', fontWeight: 600 }}>请在左侧选择或创建一个架构元素</h4>
              <p style={{ margin: 0, fontSize: '0.85rem', color: 'var(--color-text-muted)', maxWidth: '380px', lineHeight: 1.5 }}>
                软件架构由产品/系统、子系统、功能组和功能模块四级构成，您可以通过层级树快速梳理软件体系，并绑定代码仓、构建元数据与责任人。
              </p>
            </div>
            <button type="button" className="btn btn-primary" onClick={() => openAdd(null, 'product')} style={{ padding: '0.5rem 1.25rem', fontSize: '0.85rem' }}>
              新增顶层产品/系统
            </button>
          </div>
        )}
      </div>

      {/* DRAWER: Add/Edit Panel */}
      <Drawer
        open={!!drawerMode}
        onClose={() => setDrawerMode(null)}
        title={drawerMode === 'edit' ? '编辑架构元素' : '新增架构元素'}
        width="xl"
        footer={
          <div style={{ display: 'flex', gap: '0.75rem', width: '100%' }}>
            <button type="button" onClick={() => setDrawerMode(null)} className="btn btn-secondary" style={{ flex: 1, padding: '0.625rem', fontSize: '0.875rem' }}>取消</button>
            <button type="button" onClick={handleFormSubmit} className="btn btn-primary" style={{ flex: 1, padding: '0.625rem', fontSize: '0.875rem' }}>
              {drawerMode === 'edit' ? '保存修改' : '确认新增'}
            </button>
          </div>
        }
      >
        <form
          onSubmit={handleFormSubmit}
          style={{ flex: 1, display: 'flex', flexDirection: 'column', gap: '1.25rem' }}
        >
          <div style={{ display: 'grid', gridTemplateColumns: '1fr 1fr', gap: '1.25rem 1.5rem' }}>
            <div>
              <label className="code-arch-field-label">标识名称 (Identifier)</label>
              <input
                required
                type="text"
                placeholder="例如: PRODUCT_A, AUTH, API (只允许大写字母、数字、连字符、下划线)"
                value={formData.identifier}
                onChange={e => setFormData({ ...formData, identifier: e.target.value })}
                className="code-input w-full"
              />
            </div>

            <div>
              <label className="code-arch-field-label">节点类型 (Node Type)</label>
              <select
                required
                value={formData.type}
                onChange={e => handleTypeChange(e.target.value as ArchNodeType)}
                className="code-select w-full"
                disabled={formData.parent_id === '' && drawerMode === 'add' && formData.type === 'product'}
              >
                <option value="product">产品/系统 (Product)</option>
                <option value="subsystem">子系统 (Subsystem)</option>
                <option value="group">功能组 (Function Group)</option>
                <option value="module">功能模块 (Function Module)</option>
              </select>
            </div>

            <div>
              <label className="code-arch-field-label">中文名称 (Chinese Name)</label>
              <input
                required
                type="text"
                placeholder="例如: 安全管理"
                value={formData.name_cn}
                onChange={e => setFormData({ ...formData, name_cn: e.target.value })}
                className="code-input w-full"
              />
            </div>

            <div>
              <label className="code-arch-field-label">英文名称 (English Name)</label>
              <input
                required
                type="text"
                placeholder="例如: Security Management"
                value={formData.name_en}
                onChange={e => setFormData({ ...formData, name_en: e.target.value })}
                className="code-input w-full"
              />
            </div>

            <div className="code-arch-form-row-3">
              <div>
                <label className="code-arch-field-label">父级架构元素 (Parent Node)</label>
                <select
                  required={formData.type !== 'product'}
                  value={formData.parent_id}
                  onChange={e => setFormData({ ...formData, parent_id: e.target.value ? Number(e.target.value) : '' })}
                  className="code-select w-full"
                  disabled={formData.type === 'product'}
                >
                  {formData.type === 'product' ? (
                    <option value="">-- 顶级根节点 --</option>
                  ) : (
                    <option value="">-- 请选择父级架构元素 --</option>
                  )}
                  {potentialParents.map(parent => (
                    <option key={parent.id} value={parent.id}>
                      {parent.name_cn} [{parent.identifier}] ({getTypeLabel(parent.type)})
                    </option>
                  ))}
                </select>
              </div>

              <div>
                <label className="code-arch-field-label">责任人 (Owner)</label>
                <MemberSearchSelect
                  value={formData.owner_id}
                  onChange={id => setFormData({ ...formData, owner_id: id || '' })}
                />
              </div>

              <div>
                <label className="code-arch-field-label">所属 FD (FD Code)</label>
                <input
                  type="text"
                  placeholder="例如: FD0102"
                  value={formData.fd_code}
                  onChange={e => setFormData({ ...formData, fd_code: e.target.value })}
                  className="code-input w-full"
                />
              </div>
            </div>

            <div className="code-arch-repo-row">
              <div>
                <label className="code-arch-field-label">关联代码仓 (Linked Repo)</label>
                <div style={{ display: 'flex', flexDirection: 'column', gap: '0.4rem' }}>
                  <input
                    type="text"
                    placeholder="输入仓库名 / Project ID / 组路径检索..."
                    value={repoSelectSearch}
                    onChange={e => setRepoSelectSearch(e.target.value)}
                    className="code-input w-full"
                    style={{ fontSize: '0.8rem' }}
                  />
                  <select
                    value={formData.repo_id}
                    onChange={e => {
                      const nextRepoId = e.target.value ? Number(e.target.value) : '';
                      setFormData(prev => ({
                        ...prev,
                        repo_id: nextRepoId,
                        subdirectory: nextRepoId ? prev.subdirectory : '',
                      }));
                    }}
                    className="code-select w-full"
                  >
                    <option value="">-- 不关联代码仓 --</option>
                    {groupedRepoOptions.currentSubsystemRepos.length > 0 && (
                      <optgroup label="当前子系统代码仓（优先）">
                        {groupedRepoOptions.currentSubsystemRepos.map(r => (
                          <option key={r.id} value={r.id}>
                            {r.name}
                            {r.managed_group_path ? ` (${r.managed_group_path})` : ''}
                            {r.is_archived ? ' [已归档]' : r.is_active === false ? ' [已停用]' : ''}
                          </option>
                        ))}
                      </optgroup>
                    )}
                    {groupedRepoOptions.otherRepos.length > 0 && (
                      <optgroup label={groupedRepoOptions.currentSubsystemRepos.length > 0 ? '其他子系统代码仓' : '全部代码仓'}>
                        {groupedRepoOptions.otherRepos.map(r => (
                          <option key={r.id} value={r.id}>
                            {r.name}
                            {r.managed_group_path ? ` (${r.managed_group_path})` : ''}
                            {r.is_archived ? ' [已归档]' : r.is_active === false ? ' [已停用]' : ''}
                          </option>
                        ))}
                      </optgroup>
                    )}
                  </select>
                  {hasPipelineModule && (
                    <button
                      type="button"
                      onClick={() => navigate('/pipeline/managed-repos/hub')}
                      className="btn btn-secondary"
                      style={{ alignSelf: 'flex-start', padding: '2px 8px', fontSize: '0.75rem' }}
                    >
                      未找到目标代码仓？前往被管代码仓大盘纳管 ↗
                    </button>
                  )}
                </div>
              </div>

              {formData.repo_id !== '' && (
                <div>
                  <label className="code-arch-field-label">子目录路径 (Subdirectory Path)</label>
                  <input
                    type="text"
                    placeholder="例如: src/components/security"
                    value={formData.subdirectory}
                    onChange={e => setFormData({ ...formData, subdirectory: e.target.value })}
                    className="code-input w-full"
                  />
                  <p className="code-arch-field-hint">
                    可选，仅在架构元素对应代码仓内某一子目录时填写；留空表示整个代码仓。
                  </p>
                </div>
              )}
            </div>

            <div style={{ gridColumn: 'span 2' }}>
              <label className="code-arch-field-label">相关开发人员 (Related Developers)</label>
              <MultiMemberSearchSelect
                key={editingId ?? 'new'}
                value={formData.related_developers}
                maxSelections={50}
                onChange={ids => setFormData({ ...formData, related_developers: ids })}
              />
            </div>

            <div style={{ gridColumn: 'span 2' }}>
              <label className="code-arch-field-label">构建产物 (Artifacts)</label>
              <textarea
                placeholder="例如: libcsct:SCH;app_main:SCH,LCH（多项用分号分隔）"
                value={formData.artifacts}
                onChange={e => setFormData({ ...formData, artifacts: e.target.value })}
                className="code-textarea w-full"
                style={{ height: '72px', resize: 'vertical', fontFamily: 'var(--font-family-mono, monospace)' }}
              />
            </div>

            <div style={{ gridColumn: 'span 2' }}>
              <label className="code-arch-field-label">功能描述 (Description)</label>
              <textarea
                placeholder="输入此架构元素的详细描述..."
                value={formData.description}
                onChange={e => setFormData({ ...formData, description: e.target.value })}
                className="code-textarea w-full"
                style={{ height: '80px', resize: 'vertical' }}
              />
            </div>
          </div>
        </form>
      </Drawer>
    </div>
  );
}

export default ArchitectureTab;
