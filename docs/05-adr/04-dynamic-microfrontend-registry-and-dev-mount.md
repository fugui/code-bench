# ADR-04: 动态微前端注册中心与开发态调试挂载架构

- **文档编号**：`04-dynamic-microfrontend-registry-and-dev-mount.md`
- **日期**：2026-12-21
- **状态**：`Accepted（已评审定稿 — v1.1）`
- **主责仓库**：`code-bench`（`portal_modules` 表与唯一 DDL 归口、无锁热更新动态反向代理网关、可选鉴权 `/api/modules`、后台微应用管理 UI、前端本地调试挂载面板）、`code-common`（`frontend/src/utils/fetchInterceptor.ts` 动态前缀注册、本地调试 API 改写与 Dev `401` 登出隔离）
- **兼容/零破坏核查仓库**：`code-shield`、`code-pipeline`、`code-pdm`、`code-archdoc`、`code-contract`、`code-markdocx`、`code-template`
- **关联文档**：[01-子系统微前端插件化开发接入指南.md](../01-子系统微前端插件化开发接入指南.md)、[ADR-03 代码仓单向治理流与三端架构关联联动](03-repo-unidirectional-sync-and-arch-linkage.md)

### 修订记录

| 版本 | 日期 | 修订说明 |
| :--- | :--- | :--- |
| **v1.0** | 2026-12-21 | 初稿提案（`Proposed`）：针对「正式应用免改配置持续展示」与「开发期间个人挂载调试」双轨需求，提出 `portal_modules` 动态注册中心 + `ExtraNoRoute` 无锁热更新网关 + 前端 Dev Override（含 `401` 登出隔离）与服务端 `draft/beta` 双模式互补方案，明确 SSRF 防护、保留路径与 SPA 刷新边界，列出跨仓影响与待评审决策项。 |
| **v1.1** | 2026-12-21 | **合入评审决议定稿（`Accepted`）**：Q-1 ~ Q-5 全部按提案推荐结论拍板定稿，确立 Phase 1 / Phase 2 实施基线（生产环境默认关闭普通开发者服务端草稿代理、以 DB 为唯一事实源并提供「恢复基线」入口、生产环境 Dev Override 按研发角色或 `?dev=1`/快捷键显式触发、服务端 `key` 全局唯一禁建同名草稿、Phase 2 后单拆 ADR-05 推进 `RS256 + JWKS`）。 |

---

## 1. 背景与现状基线 (Context)

CodeBench 当前是一个基于 **Vite Module Federation + Go Gin 反向代理**的微前端宿主门户。目前所有子系统只能通过人工编辑 `code-bench/config.yaml` 中的 `gateways` 节点并重启主门户进程来静态挂载。

随着接入子系统数量与并行研发频率持续增长，静态配置模式已无法满足以下两类核心业务诉求：

1. **需求一（正式应用持续展示）**：应用开发验收完成后，能够通过管理界面持续、稳定地作为微前端挂载展示，支持**免改 `config.yaml`、免重启上下线、灰度发布、排序/钉选控制以及健康状态与版本可见**。
2. **需求二（开发期个人挂载调试）**：应用开发期间（同时覆盖**全新开发中应用**与**迭代存量已上线应用**两类场景），开发人员希望能够先把自己的服务挂到门户容器中联调自测，**仅对自己可见、零污染线上其他用户**，且在需要拉测试/产品验收时能平滑过渡到多人灰度与正式上线。

### 1.1 现有代码基线盘点

| 组件 / 文件路径 | 现状实现 | 关键制约或可复用能力 |
| :--- | :--- | :--- |
| `code-bench/models/config.go` | `AppConfig.Gateways` 在启动时从 YAML 一次性加载；`knownModules` 提供内置模块（`shield`/`pipeline`/`pdm`/`gate`/`proto`）默认元数据 | 缺少持久化注册表、生命周期状态、可见性白名单与健康巡检字段 |
| `code-bench/main.go:85-113` | 启动时遍历 `AppConfig.Gateways`，向 Gin 静态注册 `/<p>/api`、`/<p>/api/*path`、`/<p>/v1`、`/<p>/v1/*path`、`/<p>/assets/*path`、`/<p>/remoteEntry.js` 反向代理，并在转发时调用 `commonAudit.Skip(c)` | **必须重启进程**才能新增、修改或下线网关代理 |
| `code-bench/handlers/modules.go` & `code-bench/frontend/src/App.tsx:1251-1253` | `GET /api/modules` 未接入鉴权，直接返回 `models.GetActiveModules()`；前端仅在应用挂载时无 Token 调用一次 `fetchActiveModules()` | 无法按当前登录用户身份过滤个人草稿（`draft`）或灰度（`beta`）模块；登录态变化（`auth-change`）后未重新拉取模块列表 |
| `code-common/backend/server/server.go:34, 38-51, 88, 223-254` | ① 已预留 `Options.ExtraNoRoute func(c *gin.Context) bool`（L34/L88）；<br>② 默认启用 `DefaultCORSMiddleware()`（L38-L51）；<br>③ `registerBuiltinMetaRoutes` 为所有子应用兜底注册免密 `/api/health` 与 `/api/version`（L223-L254） | **高度利好**：可直接承接免重启的动态反向代理、浏览器直连跨域加载，以及后台一键连通性与版本自检 |
| `code-bench/frontend/src/utils/moduleLoader.ts:61-62, 71` | 使用原生动态 `import(/* @vite-ignore */ entryUrl)` 加载远程 `remoteEntry.js`，内存维护 `containerCache` 与 `moduleCache` | 天然支持加载任意合法远程 URL，但缺少**单模块清缓存重载**与开发态防缓存（时间戳参数）能力 |
| `code-common/frontend/src/utils/fetchInterceptor.ts:11, 129-135` | ① `registeredPrefixes` 硬编码默认值为 `['shield', 'pipeline', 'pdm', 'proto']`（L11）；<br>② 任意 URL 包含 `/api` 的请求返回 `401` 时，无条件清除 `localStorage` 中的 `code_shield_token` 并派发 `auth-change`（L129-L135） | **两个必须修复的卡点**：<br>① 新动态模块无法自动获得 `/api -> /<key>/api` 前缀重写；<br>② 开发态子应用若因配置错误（如 `jwt_secret` 不一致）返回 `401`，将**误杀整个门户登录态** |

### 1.2 关键架构与安全约束

1. **网络可达性物理死结**：部署在远程服务器上的门户后端**无法访问**开发者个人电脑上的 `127.0.0.1`；单纯靠服务端反代无法覆盖本地开发自测场景。
2. **ESM 联邦入口无鉴权头**：浏览器原生 `import(entryUrl)` 拉取 `remoteEntry.js` 时**不会携带 `Authorization: Bearer <token>`** 请求头，静态资产与模块入口本身属于公开资源（业务数据与 API 仍由 JWT 严格保护）。
3. **SPA 子路由刷新边界**：绝不能将 `/<key>/*` 全量反代至子应用。当用户在 `/<key>/dashboard` 按 F5 刷新页面时，必须回退至门户的 `index.html` 由 React Router 接管。
4. **开放代理的 SSRF 风险**：一旦允许通过管理界面或用户接口动态填写上游反代 `url`，必须建立严格的网段/端口白名单与协议校验，防止 `code-bench` 沦为内网穿透跳板（如探测数据库端口或云元数据 `169.254.169.254`）。
5. **对称 JWT 密钥边界**：当前门户与子应用共享 `HS256` 密钥（`jwt_secret`）。持有对称密钥的服务端具备签发任意角色 Token 的能力，须明确生产与开发环境的隔离边界。

---

## 2. 目标与非目标 (Goals / Non-Goals)

### 目标

- **G-1 零重启正式接入**：在 `code-bench` 建立数据库驱动的微前端模块注册中心与无锁热更新反向代理网关，新增、编辑、启停子应用均即时生效，无需修改 `config.yaml` 或重启门户。
- **G-2 完整生命周期与灰度治理**：支持 `draft`（个人草稿）→ `beta`（白名单灰度/提测）→ `published`（全员正式上线）→ `disabled`（维护/下线）状态流转，并提供上线前一键连通性/版本/CORS 探测。
- **G-3 开发者无干扰本机调试与 `401` 隔离**：提供纯前端本地调试覆盖机制（Dev Override），支持挂载全新开发应用与临时劫持存量正式应用，100% 仅对当前开发者浏览器生效；开发态子应用返回 `401` 时**绝不清空门户登录态**。
- **G-4 内网测试机多人验收与转正闭环**：支持在内网测试机/开发机部署的开发中应用以 `draft` / `beta` 形态走门户同源反代（规避 HTTPS Mixed Content），验收通过后由管理员一键转正为 `published`。
- **G-5 安全与路由兜底**：严格落地保留路径黑名单、精确子路径转发白名单（保护 SPA F5 刷新）、SSRF 网段/端口校验及关键操作审计（`commonAudit`）。
- **G-6 存量业务子系统零改造兼容**：既有 `config.yaml` `gateways` 配置平滑导入兼容；`code-shield`、`code-pipeline`、`code-pdm`、`code-archdoc`、`code-contract`、`code-markdocx` 均无需改代码即可继续正常运行。

### 非目标

- **N-1 不引入独立服务注册中心**：本期不接入 K8s Service Discovery、Consul 或 etcd 自动心跳注销（表结构预留 `source='registry'` 供未来按需扩展）。
- **N-2 本期不改造 JWT 签名算法**：本期延续 `HS256` 共享密钥体系，不在本 ADR 实施范围改动全平台鉴权协议；长期演进（`RS256` / `EdDSA` + JWKS 公钥端点）建议后续单独拆 ADR 推进。
- **N-3 不做服务端按 Cookie/Header 劫持同名正式模块反代**：开发期覆盖存量正式模块统一在客户端（模式 2A）完成，避免服务端路由表复杂化及多租户串流风险。
- **N-4 不更换微前端底层协议**：延续 `@originjs/vite-plugin-federation` 与原生动态 ESM `import()` 方案，保持既有子系统契约（`./App` 与 `./menu`）不变。

---

## 3. 方案选型 (Options Considered)

### 3.1 正式应用动态化方案对比

| 候选方案 | 核心做法 | 优点 | 缺点与风险 | 结论 |
| :--- | :--- | :--- | :--- | :---: |
| **A. `config.yaml` + `fsnotify` 热重载** | 监听本地配置文件变化并重建反向代理 | 无需建表与管理页面 | 仍需 SSH 上机改文件，无审批/审计/灰度/健康探测能力，多实例部署配置易漂移 | ❌ **否决** |
| **B. 引入独立注册中心（Consul / etcd）** | 子应用向外部注册中心注册实例，门户实时订阅 | 支持多副本负载均衡与自动摘除 | 运维复杂度高，当前规模过重，额外引入基础设施故障点 | ❌ **否决** |
| **C. PostgreSQL `portal_modules` 表 + `ExtraNoRoute` 内存热更新反代 + `config.yaml` 基线种子** | 模块元数据入主库，写操作实时替换 `atomic.Pointer` 代理快照；启动时兼容导入存量 `config.yaml` | **零新增外部中间件**；完全复用既有 DB / 审计 / 鉴权体系；天然支持生命周期、灰度与健康探测；多实例未来可通过轮询版本号同步 | 需新增管理页面、动态反代引擎及 SSRF 校验 | ✅ **采纳** |

### 3.2 开发期个人调试挂载方案对比

| 候选方案 | 核心做法 | 优点 | 缺点与风险 | 结论 |
| :--- | :--- | :--- | :--- | :---: |
| **A. 仅服务端反代按人隔离** | 所有开发期调试都注册到服务端，按用户 ID 返回 | 统一同源，无 CORS 或 Mixed Content 问题 | 门户部署在远端时**无法访问开发者本机 `127.0.0.1`**；覆盖同名线上模块实现复杂且易误影响他人 | ❌ **否决** |
| **B. 仅前端浏览器直连（Dev Override）** | 配置存 `localStorage`，浏览器直连本地 `remoteEntry.js` 和 API | 零服务端权限、零影响他人、支持覆盖线上同名模块 | HTTPS 门户直连内网 HTTP 测试机时触发浏览器 Mixed Content 拦截；无法直接拉产品/测试多人共同验收 | ⚠️ **不完整** |
| **C. 双模式互补（2A 前端 Dev Override + 2B 服务端 `draft/beta`）** | 本机开发自测与老应用覆盖用 **2A（浏览器直连）**；内网测试机联调、提测验收与转正上线用 **2B（复用 `portal_modules` 动态网关）** | 覆盖全部研发场景且职责正交；2A 可先行快赢上线，2B 与正式注册中心共用一套模型与代码，**无重复建设** | 需清晰界定两种模式的入口与安全边界（特别是 2B 的 SSRF 防护与生产开关） | ✅ **采纳** |

---

## 4. 详细设计 (Detailed Design)

### 4.1 整体架构与双轨闭环

```mermaid
flowchart LR
    DEV_LOCAL["开发者本机 (127.0.0.1)\n模式 2A: 调试新应用或覆盖存量模块"]
    DEV_SERVER["内网开发/测试机\n模式 2B: draft -> beta -> published"]
    PROD_SVC["正式生产子应用\n(shield / pipeline / pdm / ...)"]

    subgraph BENCH["CodeBench 门户服务"]
        CONFIG["config.yaml\n(基线种子 + gateway_security)"]
        DB["PostgreSQL: portal_modules\n(模块注册唯一事实源)"]
        MOD_API["GET /api/modules (可选 JWT)\nPOST/PATCH /api/admin/modules"]
        PROXY["gateway.Router (ExtraNoRoute)\natomic.Pointer 无锁快照反代"]
    end

    BROWSER["浏览器 (CodeBench Portal UI)\nlocalStorage Dev Override 合并层\n+ @code/common Fetch 拦截器"]

    CONFIG -- "启动幂等导入基线" --> DB
    DB -- "增删改实时重建快照" --> PROXY
    DB --> MOD_API
    MOD_API -- "按用户可见性返回模块清单\n(不含上游内网 URL)" --> BROWSER

    BROWSER -- "同源访问 /<key>/api/* 与 remoteEntry.js" --> PROXY
    PROXY -- "SSRF 校验 + 精确子路径白名单" --> DEV_SERVER
    PROXY -- "SSRF 校验 + 精确子路径白名单" --> PROD_SVC

    BROWSER -. "模式 2A 直连 + CORS + Dev 401 隔离" .-> DEV_LOCAL
```

### 4.2 数据模型与 `config.yaml` 兼容策略

> 延续 ADR-02 / ADR-03 确立的规范：共享主库表 DDL 唯一归口 `code-bench`，新增表 `portal_modules` 仅由 `code-bench/database/db.go` 执行 `AutoMigrate`，且**禁止使用 PostgreSQL 专属 GORM struct tag**，确保 SQLite 单测隔离库兼容。

#### 4.2.1 `PortalModule` 模型（`code-bench/models/portal_module.go`）

```go
const (
	ModuleStageDraft     = "draft"     // 个人开发草稿
	ModuleStageBeta      = "beta"      // 灰度 / 提测验收
	ModuleStagePublished = "published" // 正式全员展示
	ModuleStageDisabled  = "disabled"  // 下线 / 维护中

	ModuleVisibilityOwnerOnly = "owner_only" // 仅创建者可见
	ModuleVisibilityWhitelist = "whitelist"  // 指定用户或部门（含子树）可见
	ModuleVisibilityPublic    = "public"     // 全员可见

	ModuleSourceConfig   = "config"   // 来自 config.yaml 基线种子
	ModuleSourceUI       = "ui"       // 通过管理界面 / 草稿入口创建
	ModuleSourceRegistry = "registry" // 预留：未来自动注册 API 写入
)

type PortalModule struct {
	ID                uint           `gorm:"primaryKey" json:"id"`
	Key               string         `gorm:"size:32;uniqueIndex;not null" json:"key"` // 全局唯一路由标识（Q-4 已定稿：严禁创建同名草稿），正则 ^[a-z][a-z0-9_-]{1,31}$
	URL               string         `gorm:"size:512;not null" json:"url"`            // 上游基准地址，如 http://127.0.0.1:8090
	Title             string         `gorm:"size:128;not null" json:"title"`
	Icon              string         `gorm:"size:64;default:'Layers'" json:"icon"`
	Description       string         `gorm:"type:text;default:''" json:"description"`
	SortOrder         int            `gorm:"default:100" json:"order"`
	DefaultPinned     bool           `gorm:"default:false" json:"defaultPinned"`
	SuperAdminOnly    bool           `gorm:"default:false" json:"superAdminOnly"`
	Stage             string         `gorm:"size:20;default:'draft';index;not null" json:"stage"`
	Visibility        string         `gorm:"size:20;default:'owner_only';index;not null" json:"visibility"`
	AllowedUserIDs    datatypes.JSON `json:"allowed_user_ids,omitempty"`    // []uint 白名单用户 ID
	AllowedDeptIDs    datatypes.JSON `json:"allowed_dept_ids,omitempty"`    // []uint 白名单部门 ID（匹配部门子树）
	OwnerID           *uint          `gorm:"index" json:"owner_id,omitempty"`
	Source            string         `gorm:"size:20;default:'ui';not null" json:"source"`
	LastHealthStatus  string         `gorm:"size:20;default:''" json:"last_health_status"` // "healthy" | "unhealthy" | ""
	LastHealthVersion string         `gorm:"size:255;default:''" json:"last_health_version"`
	LastCheckedAt     *time.Time     `json:"last_checked_at,omitempty"`
	CreatedAt         time.Time      `json:"created_at"`
	UpdatedAt         time.Time      `json:"updated_at"`
}

func (PortalModule) TableName() string {
	return "portal_modules"
}
```

#### 4.2.2 `config.yaml` 平滑迁移与种子策略

1. **启动幂等导入基线**：服务启动完成 `AutoMigrate` 后，遍历 `AppConfig.Gateways`；对 DB 中**尚未存在相同 `key`** 的记录，补全 `knownModules` 默认元数据后写入 `portal_modules`（`source='config'`, `stage='published'`, `visibility='public'`）。
2. **DB 为唯一事实源（Q-2 已定稿）**：若 DB 中已存在该 `key`，启动时**绝不覆盖** DB 记录（避免重启回滚管理员在 UI 中所做的启停、改地址或排序调整）。如需强制将某项配置重置回 `config.yaml`，管理界面提供显式「恢复基线」按钮（触发 `POST` / 审计记录，不做静默覆盖）。
3. **零配置兜底**：存量环境升级无需手工写 SQL 或改 `config.yaml` 即可无缝过渡。

---

### 4.3 动态反向代理引擎与安全边界（`code-bench/gateway/`）

#### 4.3.1 无锁热更新架构

移除 `code-bench/main.go:85-113` 在启动阶段遍历 `AppConfig.Gateways` 注册静态路由的逻辑，替换为独立的 `gateway.Router` 组件：

```go
type moduleProxyEntry struct {
	key    string
	target *url.URL
	proxy  *httputil.ReverseProxy
	stage  string
}

type gatewaySnapshot struct {
	byKey map[string]*moduleProxyEntry
}

type Router struct {
	snapshot atomic.Pointer[gatewaySnapshot]
}
```

- **读取热路径**：每次代理请求仅执行一次 `r.snapshot.Load()` 与 map 查找，**零 DB 查询、零锁竞争**。
- **变更刷新**：每次管理 API 完成增删改或状态流转（`published` / `beta` / `draft` / `disabled`）后，从 DB 加载全部 `stage != 'disabled'` 的记录，构造新 `gatewaySnapshot` 并原子替换（`r.snapshot.Store(next)`）。
- **审计跳过**：代理命中转发时延续 `commonAudit.Skip(c)`，避免重复审计子服务请求。

#### 4.3.2 挂载点与精确子路径转发白名单（保护 SPA F5 刷新）

将 `gatewayRouter.HandleNoRoute` 挂载至 `commonServer.Options.ExtraNoRoute`（`code-common/backend/server/server.go:34, 88`）。由于 `ExtraNoRoute` 在 `r.NoRoute` 阶段执行，门户自身注册的 `/api/*` 等静态路由天然优先匹配，不会被动态规则劫持。

进入 `HandleNoRoute(c)` 后按以下严格逻辑匹配：

1. 解析 `path := c.Request.URL.Path`，拆分首段 `key` 与剩余 `rest`（如 `/monitor/api/tasks` → `key="monitor"`, `rest="/api/tasks"`）。
2. 若 `key` 未命中当前活跃 `gatewaySnapshot`，立即返回 `false`（交由 `server.go` 执行静态文件或 SPA `index.html` 回退）。
3. **精确子路径白名单匹配**：仅当 `rest` 满足以下规则之一时执行反向代理并返回 `true`：
   - `rest == "/api"` 或 `strings.HasPrefix(rest, "/api/")`
   - `rest == "/v1"` 或 `strings.HasPrefix(rest, "/v1/")`
   - `strings.HasPrefix(rest, "/assets/")`
   - `rest == "/remoteEntry.js"`
4. **其余路径**（如 `/monitor`、`/monitor/dashboard`、`/monitor/settings`）一律返回 `false`，交由 `server.go` 回退到门户 `index.html` 由前端路由接管，确保 F5 刷新正常。

#### 4.3.3 保留路径黑名单

创建或编辑模块 `key` 时，除校验正则 `^[a-z][a-z0-9_-]{1,31}$` 外，强制拦截以下门户保留字：

```
api, admin, docs, feedback, uploads, oauth2, assets, modelgate,
login, logout, health, version, static, public, favicon.svg, version.json
```

#### 4.3.4 SSRF 防护与 `gateway_security` 配置段

在 `code-bench/config.yaml` 新增可选安全策略配置段（未显式配置时启用保守安全默认值）：

```yaml
gateway_security:
  allow_dev_draft_proxy: false       # Q-1 已定稿：生产环境默认 false（仅管理员操作服务端代理，普通开发者用模式 2A）；开发/测试环境显式设为 true 开启模式 2B
  deny_loopback_for_non_admin: true  # 非管理员禁止提交 127.0.0.1 / localhost / ::1 作为服务端上游
  allowed_schemes: ["http", "https"] # 仅允许 http / https 协议
  allowed_cidrs: []                  # 为空表示不额外收窄内网网段（仅拦截危险网段）；生产可收窄至指定 VPC/IDC CIDR
  allowed_hosts: []                  # 可选：显式允许的域名白名单（支持精确匹配或 *.corp.internal）
  blocked_ports: [22, 23, 25, 3306, 5432, 6379, 27017, 9200]
```

**强制安全拦截规则**（创建、编辑与 `POST /api/admin/modules/probe` 探测前统一执行）：
1. 仅允许 `http` / `https` scheme，禁止 URL 内携带 `userinfo`（如 `http://user:pass@...`）。
2. 解析目标 IP（含域名 DNS 解析，防止重绑定或 IPv4-mapped IPv6 绕过）：**无条件拦截**链路本地与云元数据网段（`169.254.0.0/16`、`fe80::/10`、`0.0.0.0/8`）。
3. 拦截 `blocked_ports` 中常见基础设施端口；若非管理员且 `deny_loopback_for_non_admin=true`，额外拦截回环地址（`127.0.0.0/8`、`::1`）。
4. 探测客户端（`/probe`）禁用 HTTP 自动重定向或对重定向目标重新执行上述 SSRF 校验，并设置短超时（如 `3s`）与响应体大小上限（如 `64KB`）。

---

### 4.4 后端 API 契约与权限矩阵

#### 4.4.1 可见模块查询：`GET /api/modules`（支持可选 JWT）

- **鉴权方式**：可选解析 `Authorization: Bearer <token>`（未传或无效时不报 `401`，仅按匿名态处理）。
- **过滤规则**：
  - **匿名态**：仅返回 `stage='published' AND visibility='public'` 且非 `super_admin_only` 的模块（或返回基础空/公开列表，按既有登录门禁策略保持一致）。
  - **已登录态**：返回以下并集（排除 `stage='disabled'`）：
    1. `stage='published'` 且满足 `visibility='public'` 或命中白名单；
    2. `stage='beta'` 且（`isSuperAdmin` / `isBenchAdmin` / `owner_id == me.ID` / `me.ID ∈ allowed_user_ids` / `me.IDPath` 命中 `allowed_dept_ids` 任一部门子树）；
    3. `stage='draft'` 且 `owner_id == me.ID`（`super_admin` 可在管理后台查看全部草稿，但个人工作台默认仅展示自己的草稿或主动筛选）。
- **敏感信息脱敏**：响应 DTO **绝不返回上游真实内网 `url`**，仅返回 `key`、`path`、`entry`、`title`、`icon`、`description`、`order`、`defaultPinned`、`superAdminOnly`、`stage`、`visibility`、`isOwner`、`lastHealthStatus`、`lastHealthVersion`。
- **前端刷新时机**：`code-bench/frontend/src/App.tsx` 需在登录成功及监听到 `auth-change` 事件时，携带最新 Token 重新调用 `fetchActiveModules()` 并同步调用 `@code/common` 的 `registerModulePrefixes()`。

#### 4.4.2 模块管理与自助草稿接口

| 接口 | 方法 | 权限要求 | 说明与审计 |
| :--- | :---: | :--- | :--- |
| `/api/admin/modules` | `GET` | `bench_admin` / `super_admin`（或支持 `?mine=true` 供开发者查看本人草稿） | 返回完整模块配置（含 `url`、白名单、来源、最近探测状态与版本） |
| `/api/admin/modules` | `POST` | 正式/灰度：`bench_admin` / `super_admin`；<br>个人草稿（`stage='draft', visibility='owner_only'`）：受 `gateway_security.allow_dev_draft_proxy` 控制（Q-1 已定稿：生产默认关闭） | 校验 `key` 规则、保留字与全局唯一性（Q-4 已定稿：严禁与正式模块同名草稿，覆盖存量模块统一走模式 2A）；SSRF 校验；落库后原子刷新网关快照；写 `commonAudit` |
| `/api/admin/modules/:id` | `PATCH` | `bench_admin` / `super_admin`；或本人仅可编辑自己的 `draft` | 变更 `url` 前再次执行 SSRF 校验；禁止通过编辑绕过权限直接将 `draft` 改为 `published`；刷新网关快照并记 Diff 审计 |
| `/api/admin/modules/:id/stage` | `PATCH` | `draft -> beta`：`bench_admin` / `super_admin`（可选放开给 Owner）；<br>`beta/draft -> published` 及 `disabled`：**仅 `bench_admin` / `super_admin`** | 生命周期流转与可见性同步更新；流转至 `published` 时建议提示并展示最近一次 `/probe` 探测结果；写 `P0`/`P1` 审计 |
| `/api/admin/modules/:id` | `DELETE` | `bench_admin` / `super_admin`；或本人删除自己的 `draft` | 删除记录并实时从网关快照摘除；记审计 |
| `/api/admin/modules/probe` | `POST` | `bench_admin` / `super_admin`（或草稿 Owner 探测本人目标） | 执行 SSRF 校验后，并行探测：<br>① `GET <url>/api/health`<br>② `GET <url>/api/version`<br>③ `GET <url>/<key>/assets/remoteEntry.js`（校验状态码、JS Content-Type 与 CORS 响应头）<br>可选回写 `last_health_status` / `last_health_version` / `last_checked_at` |

> **安全加固说明**：生产环境代理路由表同步支持**模块级启停隔离**，当模块被置为 `disabled` 时，代理网关立即停止转发并从 `/api/modules` 下架。

---

### 4.5 客户端「开发者调试挂载（模式 2A / Dev Override）」详细设计

#### 4.5.1 `localStorage` 配置结构与合并规则

存储键：`code_bench_dev_overrides_v1`（仅驻留当前浏览器，零服务端写入）。

```typescript
export interface DevModuleOverride {
  key: string;             // 模块 key（可为全新虚拟模块，也可与线上已存在模块同名覆盖）
  title?: string;          // 可选显示名称
  icon?: string;           // Lucide 图标名，默认 'Code2'
  description?: string;
  entryUrl: string;        // 如 "http://127.0.0.1:8090/monitor/assets/remoteEntry.js"
  apiBaseUrl: string;      // 如 "http://127.0.0.1:8090"（浏览器直连目标基准地址）
  enabled: boolean;        // 单项开关，便于临时对比线上与本地
  cacheBust?: boolean;     // 默认 true，加载 entryUrl 时追加 ?_t=<timestamp>
}
```

**合并规则**：
- 遍历已启用的 `DevModuleOverride`：
  - 若 `key` 已存在于服务端 `/api/modules` 返回列表中：**替换其 `entry`**（若填了 `title`/`icon`/`description` 一并覆盖），并标记 `sourceMode: 'dev-override'`；
  - 若 `key` 不存在于服务端列表中：**追加为虚拟模块**，标记 `sourceMode: 'dev-virtual'`、`defaultPinned: true`，直接出现在工作台与侧边栏。
- 顶部显示轻量、可一键关闭/还原的**「调试模式提示条」**（列出当前生效的本地调试模块数量及「重载模块」「退出调试」快捷操作）。

#### 4.5.2 `@code/common` `fetchInterceptor.ts` 三项精确改造

1. **动态前缀注册（修复 L11 硬编码限制）**：
   ```typescript
   export function registerModulePrefixes(prefixes: string[]): void
   ```
   Portal 每次拉取并合并模块列表后调用该方法，确保所有动态注册的正式模块、草稿模块和 Dev 虚拟模块都能自动将相对 `/api/*` 重写为 `/<key>/api/*`。

2. **本地调试 API 改写与 Token 透传**：
   ```typescript
   export interface DevApiOverrideRule {
     prefix: string;       // 如 "monitor" 或 "shield"
     targetOrigin: string; // 如 "http://127.0.0.1:8090"
   }
   export function setDevApiOverrides(rules: DevApiOverrideRule[]): void
   ```
   当请求处于微前端嵌入式模式且命中某条 `DevApiOverrideRule`（URL 为 `/<prefix>/api...` 或已按当前路由补全为 `/<prefix>/api...`）时：
   - 将请求改写为 `${targetOrigin}/${prefix}${apiPath}`（保留 query 与 `Authorization: Bearer <token>`）；
   - 标记该请求为 `isDevOverrideRequest = true`。

3. **Dev Override `401` 登出隔离（关键稳定性保障）**：
   修改 `fetchInterceptor.ts:129-135`：
   - 若 `res.status === 401 && isDevOverrideRequest`：**严禁清除 `localStorage` 中的 `code_shield_token` 或触发 `auth-change`！** 改为派发 `window.dispatchEvent(new CustomEvent('dev-override-auth-error', { detail: { prefix, url, status: 401 } }))`，由门户弹出非破坏性 Toast 告警（提示“本地调试模块返回 401，请检查本地 `jwt_secret` 是否与当前门户一致”）。
   - 仅当非 Dev Override 请求返回 `401` 时，才维持原有的清理登录态逻辑。

#### 4.5.3 `moduleLoader.ts` 缓存清理与热重载

在 `code-bench/frontend/src/utils/moduleLoader.ts` 新增：
- `invalidateRemoteModule(entryUrl: string)`：按前缀清理 `containerCache` 与 `moduleCache` 中对应条目，支持用户点击「重载模块」后立即重新动态 `import()`；
- 对 `cacheBust=true` 的 Dev 模块，自动拼接 `?_t=${Date.now()}` 绕过浏览器 ESM 缓存，确保每次本地重新构建后刷新即见最新代码。

#### 4.5.4 模式 2A 加载与请求交互时序

```mermaid
sequenceDiagram
    autonumber
    actor Dev as "开发者"
    participant Portal as "CodeBench 前端 (Portal)"
    participant Interceptor as "fetchInterceptor (@code/common)"
    participant Local as "本机服务 (127.0.0.1:8090)"

    Dev->>Portal: "在开发者调试面板启用 monitor\n(entryUrl & apiBaseUrl 存 localStorage)"
    Portal->>Interceptor: "registerModulePrefixes(['monitor'])\nsetDevApiOverrides([{prefix:'monitor', targetOrigin:'http://127.0.0.1:8090'}])"
    Portal->>Local: "动态 import('http://127.0.0.1:8090/monitor/assets/remoteEntry.js?_t=...')"
    Local-->>Portal: "返回 ./menu 与 ./App (需开启 CORS)"
    Dev->>Portal: "访问 /monitor/dashboard 触发业务请求"
    Portal->>Interceptor: "fetch('/api/tasks')"
    Interceptor->>Local: "重写为 http://127.0.0.1:8090/monitor/api/tasks\n携带 Authorization: Bearer <token>"
    alt "本地服务返回 200"
        Local-->>Interceptor: "返回 JSON 数据"
        Interceptor-->>Portal: "正常渲染 DEV 模块"
    else "本地服务返回 401 (如 jwt_secret 不一致)"
        Local-->>Interceptor: "401 Unauthorized"
        Interceptor-->>Portal: "派发 dev-override-auth-error 告警\n(保留门户登录态不退登)"
    end
```

#### 4.5.5 前端交互规范与模板配套

- **用户菜单入口（Q-3 已定稿）**：在右上角用户菜单新增「开发者调试挂载」入口；生产环境默认仅对具备研发角色，或显式通过 URL 参数 `?dev=1` / 快捷键激活的用户显示，避免普通非研发业务用户误触。面板内醒目标注“仅在当前浏览器生效、不影响他人”及调试目标 `jwt_secret` 安全提醒。弹层使用 `@code/common` 的 `<Drawer>` / `<Modal>` 组件（严格遵守仓库 `OverlayGuard` 规范，禁止手写 `position: fixed` 遮罩或硬编码高位 `z-index`）。
- **状态视觉徽标**：侧边栏与首页卡片清晰区分 `DEV`（本地浏览器覆盖/挂载）、`DRAFT`（个人服务端草稿）、`BETA`（灰度验收中）与正式模块。
- **后台管理页面**：在「系统管理」分组下新增 `/admin/modules`（微应用管理），支持列表检索、阶段过滤、新增/编辑抽屉、白名单（用户/部门树）配置、一键连通性探测（展示 `health`、`version`、`remoteEntry.js` 及 CORS 校验结果）与状态流转按钮。
- **开发体验提示**：由于 `@originjs/vite-plugin-federation` 在 `vite dev` 下默认不实时输出 `remoteEntry.js`，建议在 `code-template` 补充 `npm run dev:remote`（`vite build --watch` 并行启动 Go 后端或静态预览服务）说明与脚本，降低本地联调成本。

---

## 5. 跨仓影响矩阵与兼容核查 (Cross-Repo Impact Matrix)

| 仓库 | 影响等级 | 具体变更范围 | 兼容性说明 |
| :--- | :---: | :--- | :--- |
| **`code-bench`** | 🔴 **P0** | 1. 新增 `models/portal_module.go` 与 `database` `AutoMigrate`（`config.yaml` 基线种子导入）；<br>2. 新增 `gateway/` 动态反向代理路由器与 SSRF 校验，挂载至 `ExtraNoRoute` 并移除 `main.go` 静态代理循环；<br>3. 升级 `GET /api/modules` 支持可选 JWT 过滤；新增 `/api/admin/modules*` 与 `/probe`；<br>4. 改造 `App.tsx` 登录态变化重拉模块、`moduleLoader.ts` 清缓存重载；新增「开发者调试挂载」面板与 `/admin/modules` 管理页。 | 100% 兼容存量 `config.yaml` `gateways` 格式；无 `portal_modules` 记录时自动从 YAML 导入，平滑无痛升级。 |
| **`code-common`** | 🟠 **P1** | `frontend/src/utils/fetchInterceptor.ts` 新增 `registerModulePrefixes`、`setDevApiOverrides` 及 Dev Override `401` 登出隔离事件；`frontend/src/index.ts` 导出新增方法。 | 纯增量向后兼容；不调用新 API 时行为与现网完全一致。 |
| **`code-template`** | 🟡 **P2** | 补充 `dev:remote`（`vite build --watch`）推荐脚本及接入文档说明。 | 无运行时破坏性变更。 |
| **`code-shield` / `code-pipeline` / `code-pdm` / `code-archdoc` / `code-contract` / `code-markdocx`** | 🟢 **零改造** | 无需修改业务代码。受益于 `code-common/backend/server` 已内置 `/api/health`、`/api/version` 及 `DefaultCORSMiddleware()`，可直接被动态网关托管与探测。 | 既有 `./App` 与 `./menu` 联邦契约及 `/<key>/api/*` 前缀剥离完全不变。 |

---

## 6. 安全、风险与缓解 (Risks & Mitigation)

| 风险 | 等级 | 缓解措施 |
| :--- | :---: | :--- |
| **开放上游代理 URL 引发 SSRF（探测内网库或云元数据）** | 🔴 | 强制协议/IP/端口校验（拦截 `169.254.0.0/16`、`fe80::/10`、常见数据库端口及非管理员回环地址）；提供 `allowed_cidrs` / `allowed_hosts`；生产环境可通过 `allow_dev_draft_proxy: false` 关闭普通开发者创建服务端草稿代理。 |
| **跨环境调试导致生产 `HS256` `jwt_secret` 泄露** | 🔴 | 规范明确：日常开发调试统一接入**开发/测试环境门户**，严禁向个人电脑分发生产 `jwt_secret`。长期规划独立 ADR 升级为 **`RS256`/`EdDSA` + JWKS 公钥端点**，彻底消除对称密钥分发风险。 |
| **开发态子应用返回 `401` 误杀整个门户登录态** | 🟠 | `@code/common` `fetchInterceptor.ts` 严格区分 `isDevOverrideRequest`：命中本地调试规则的 `401` 仅触发 `dev-override-auth-error` 告警，不清空全局 Token。 |
| **HTTPS 门户浏览器直连内网 HTTP 服务被拦截（Mixed Content）** | 🟠 | 模式 2A 的 `127.0.0.1` / `localhost` 在现代浏览器属于安全上下文（一般豁免拦截）；非回环的内网 HTTP 测试机统一引导使用模式 2B（门户服务端同源反代）。 |
| **动态反代误拦截 SPA 子路由导致 F5 刷新返回 404/子应用空白页** | 🟠 | `ExtraNoRoute` 严格执行精确子路径白名单（仅 `/api`、`/v1`、`/assets`、`/remoteEntry.js`），其余路径一律返回 `false` 走门户 SPA fallback，并补充单测覆盖。 |
| **`config.yaml` 与 DB 状态不一致引发运维困惑** | 🟡 | 启动日志明确输出哪些 `key` 为新导入、哪些以 DB 为准；管理后台列表清晰展示 `source`（`config` / `ui`）徽标，并保留文档说明。 |
| **Vite Module Federation 开发期热更新体验较差** | 🟡 | `moduleLoader.ts` 默认为 Dev 模块启用时间戳防缓存与「一键重载」按钮；在 `code-template` 提供 `vite build --watch` 配套脚本。 |

---

## 7. 分阶段实施路线与验证策略 (Phased Rollout & Verification)

### Phase 1：快赢落地 — 前端「开发者调试挂载（模式 2A）」（预计 1~2 天）
- **改动范围**：`code-common/frontend/src/utils/fetchInterceptor.ts`、`code-bench/frontend/src/utils/moduleLoader.ts`、开发者调试挂载面板及 `DEV` 徽标/提示条。
- **验证重点**：
  - 单元测试：前缀动态注册、Dev Override URL 重写幂等性、`isDevOverrideRequest` 返回 `401` 不清 Token 且派发告警事件；
  - 门禁检查：通过 `node ../code-common/scripts/check-overlay-guard.mjs frontend/src`；
  - 人工联调：同时验证“挂载全新本地虚拟模块”与“覆盖线上已有 `shield` 模块”，并模拟 `401` 确认门户保持登录态。

### Phase 2：核心升级 — `portal_modules` 动态注册中心与无锁网关（预计 3~5 天）
- **改动范围**：`code-bench/models/portal_module.go`、`code-bench/gateway/`、`ExtraNoRoute` 替换静态代理、可选鉴权 `GET /api/modules`、`/api/admin/modules*` 与 `/probe`、前端 `/admin/modules` 管理页及 `auth-change` 重拉。
- **验证重点**：
  - 后端单测（SQLite 隔离库）：`config.yaml` 种子幂等导入与不覆盖既有 DB 记录、可见性过滤（匿名/普通用户/白名单用户/部门子树/Owner/`bench_admin`/`super_admin`）、保留字与正则拦截、SSRF 拦截矩阵（元数据地址/禁用端口/重定向绕过/非管理员 loopback）、动态代理子路径白名单与 SPA fallback 边界；
  - 热更新验证：在不重启门户进程的前提下，完成新模块创建（`draft`）→ `/probe` 探测 → 转灰度（`beta`）验证白名单隔离 → 转正式（`published`）全员可见 → 下线（`disabled`）立即停止反代；
  - 前端构建与门禁：`npm run build`、`npm test`、`check-overlay-guard.mjs` 全部通过。

### Phase 3：按需演进（后续独立排期）
- 后台定时健康巡检（周期探测活跃模块状态与版本号并在管理页聚合告警）；
- 子应用启动自动注册与心跳 API（`source='registry'`，适配容器化动态扩缩容）；
- Phase 1/2 沿用 `HS256` 共享密钥体系零改造；Phase 2 完成后**单独拆分 ADR-05** 推进 `RS256` / `EdDSA` + `/.well-known/jwks.json` 非对称 JWT 验签改造（Q-5 已定稿）。

---

## 8. 架构评审决议记录 (Review Decisions)

以下 5 项决策已于 **2026-12-21** 全部按提案推荐结论拍板定稿，作为 Phase 1 / Phase 2 实施基线：

| 编号 | 评审议题 | 拍板结论 | 状态 | 对应章节 |
| :--- | :--- | :--- | :---: | :--- |
| **Q-1** | 生产环境是否允许普通开发者创建服务端 `draft` 代理？ | **否**。生产环境默认 `gateway_security.allow_dev_draft_proxy: false`，仅限 `bench_admin` / `super_admin` 操作服务端代理；普通开发者在生产门户仅使用模式 2A，避免扩大服务端 SSRF 攻击面。开发/测试门户显式设为 `true` 开启模式 2B。 | ✅ 已定稿 | 4.3.4 / 4.4.2 |
| **Q-2** | `config.yaml` 与数据库 `portal_modules` 冲突时的裁决策略？ | **以 DB 为唯一事实源**。`config.yaml` 仅在 DB 缺失对应 `key` 时作基线种子导入，重启绝不覆盖后台变更；如需回滚，在管理界面提供显式「恢复基线」按钮。 | ✅ 已定稿 | 4.2.2 |
| **Q-3** | 前端 Dev Override（模式 2A）调试面板在生产环境的入口暴露策略？ | **受控显式触发**。生产环境仅对研发角色或显式通过 `?dev=1` / 快捷键激活的用户显示，避免非研发用户误触；面板内醒目标注“仅在当前浏览器生效，不影响他人”及 `jwt_secret` 安全提醒。 | ✅ 已定稿 | 4.5.5 |
| **Q-4** | 个人草稿（`draft`）与正式模块同名 `key` 冲突如何处理？ | **全局唯一，严禁创建同名草稿**。`portal_modules.key` 强制唯一；开发者调试存量已上线模块的新代码时，统一使用前端模式 2A（Dev Override）在本地浏览器覆盖，确保服务端路由模型简单且零串流风险。 | ✅ 已定稿 | 4.2.1 / 4.4.2 |
| **Q-5** | 是否在 Phase 2 结束后单独拆分 ADR 推进 `RS256 + JWKS` 非对称验签？ | **是**。Phase 1/2 沿用现有 `HS256` 共享密钥先行落地（开发调试统一接入测试门户）；Phase 2 完成后单独拆分 ADR-05 推进 `RS256` / `EdDSA` + `/.well-known/jwks.json` 非对称验签底座。 | ✅ 已定稿 | 6 / 7 (Phase 3) |
