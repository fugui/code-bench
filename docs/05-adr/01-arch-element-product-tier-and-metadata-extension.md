# ADR-01: 架构元素四级层级演进（引入产品/系统层）与工程构建/职能域元数据扩展

- **文档编号**：`01-arch-element-product-tier-and-metadata-extension.md`
- **日期**：2026-12-01
- **状态**：`Proposed（提案待评审）`
- **主责仓库**：`code-bench`（`architecture_elements` 唯一真实源 SSOT）
- **联动仓库**：`code-archdoc`（只读共享消费架构树与参考文档继承）、`code-pipeline`（只读共享消费子系统候选项）
- **关联输入**：存量架构表 `archinfo.xlsx`（1100 行 × 9 列数据分析报告 [`archinfo.md`](file:///home/ubuntu/codes/archinfo.md)）

---

## 1. 背景与问题陈述 (Context & Problem Statement)

### 1.1 现状实现基线与跨模块消费拓扑

当前平台在 `code-bench` 中通过单表自引用模型 `architecture_elements` 维护全平台“架构元素”主数据，并由多个下游子系统共享直读或间接消费。经全工作区代码基线核查，各模块与架构元素的耦合拓扑如下：

```mermaid
flowchart LR
    Bench["code-bench（SSOT 主数据）<br/>architecture_elements + repositories"] -->|"共享库直读 architecture_elements"| Archdoc["code-archdoc（架构文档反推）<br/>/arch-tree 全景 + RefDocs 上下文注入 + RBAC"]
    Bench -->|"共享库直读 architecture_elements"| Pipeline["code-pipeline（流水线治理）<br/>GetSystemOptions 子系统下拉"]
    Bench -->|"仅同步 repositories.service_group"| Shield["code-shield & code-common<br/>代码仓归属标识消费"]
    Contract["code-contract（活体契约治理）<br/>独立 contract_* 三级物理表"] -.-x|"物理隔离，未读取 architecture_elements"| Bench
```

| 仓库 | 数据源与核心文件 | 当前假设与依赖细节 |
| :--- | :--- | :--- |
| **`code-bench`** | `models/models.go` (`ArchitectureElement`)、`handlers/arch.go`、`handlers/repo.go`、`frontend/src/pages/ArchitectureTab.tsx` | 采用 `ParentID *uint` 邻接表，但 `CreateArchElement` / `UpdateArchElement` 硬编码 `Type ∈ {"subsystem", "group", "module"}`；`resolveSubsystem` 按 `type = "subsystem"` 匹配代码仓 `ServiceGroup` 并反写 `RepoID`；前端将 `subsystem` 强制锁定为顶层根节点（`parent_id = NULL`）。 |
| **`code-archdoc`** | `models/shared.go` (`ArchitectureElement`)、`models/enums.go`、`services/repo_service.go`、`services/ref_doc_service.go`、`services/rbac.go`、`frontend/src/components/coverage/ArchTreeView.tsx` | 树构建（`GetArchTree`）、覆盖率向上汇总（`aggregateArchTreeStats`）、祖先链提取（`resolveHierarchy`）与 16 层权限回溯（`CheckArchScopeWritePermission`）均已实现通用递归；但架构参考文档（RefDocs）作用域 `RefDocScopeRank` 与前端类型/徽章/行样式仅覆盖 `subsystem / group / module`，且 **`"system"` 已被占用为全平台全局作用域**。 |
| **`code-pipeline`** | `models/models.go` (`Subsystem`)、`handlers/system_options.go` (`GetSystemOptions`) | `Subsystem.TableName()` 映射 `architecture_elements`；`GetSystemOptions` 使用 `Where("parent_id IS NULL OR type = ?", "subsystem")` 拉取子系统下拉候选项。 |
| **`code-common` / `code-shield`** | `code-common/backend/models/repository.go` 等 | 仅消费 `repositories.service_group` 字符串，不直接查询 `architecture_elements`。 |
| **`code-contract`** | `internal/server/topology/tree.go`、自有 `contract_subsystems` / `contract_functional_groups` / `contract_modules` | 独立维护运行时/契约三级物理表，与 `architecture_elements` 物理隔离，无直接耦合。 |

### 1.2 核心痛点与根因剖析 (`P-1` ~ `P-5`)

结合业务向多产品线演进以及 `archinfo.xlsx`（sheet「系统软件架构」，1100 行 × 9 列）批量落库诉求，现状模型与跨模块实现暴露出 **5 项核心痛点**：

| 编号 | 问题现象 | 严重度 | 根因分析 |
| :---: | :--- | :---: | :--- |
| **P-1** | **缺少顶层“产品/系统”聚合层级** | 🔴 | 仅单份 `archinfo.xlsx` 即包含 33 个子系统（SS）、336 个功能组（FG）、1100 个功能模块（FM）。随着多产品/多系统并入，顶层 `subsystem` 列表扁平膨胀，缺少“产品/系统”层级的顶层收口、责任归属及跨子系统架构参考文档统一继承能力。 |
| **P-2** | **工程构建与职能域关键元数据缺失** | 🔴 | `archinfo.xlsx` 中包含但现有 `ArchitectureElement` 缺失 3 项关键属性：**代码目录**（`build_dir`，77% 填充，最长 127 字符，含 14 行分号分隔多路径）、**构建产物**（`artifacts`，69% 填充，最长 870 字符，含 `SCH/LCH/MCH/DHH` 后缀及 20 行 `SCH,LCH` 复合写法）、**所属 FD**（`fd_code`，22 个唯一值如 `FD0102`）。现有 `Subdirectory` 语义偏“源码单子目录”，无法直接承接多构建路径与产物清单。 |
| **P-3** | **跨模块保留字冲突与静默数据污染隐患** | 🔴 | 1) `code-archdoc` 的 `models/enums.go` 已将 `RefDocScopeSystem = "system"` 定义为“无 `arch_element_id` 的全平台全局级作用域（仅管理员可写）”，若新顶层节点类型取名 `"system"` 会导致参考文档绑定校验与 RBAC 语义冲突；<br>2) `code-pipeline` 在 `handlers/system_options.go` 中使用 `parent_id IS NULL OR type = 'subsystem'`，一旦新增 `parent_id IS NULL` 的顶层产品节点，产品节点将直接污染各业务方的“归属子系统”下拉框。 |
| **P-4** | **批量导入顺序死锁与单仓多模块 `Subdirectory` 割裂** | 🟠 | 1) `code-bench/handlers/repo.go` 的 `CreateRepo` 调用 `resolveSubsystem` 强校验子系统必须已存在，若按“先导 267 个代码仓、再导 33 个子系统”的顺序执行将全部报错阻断；且 1 个子系统平均对应 8.1 个仓库，`CreateRepo`/`UpdateRepo`/`ImportRepos` 中对子系统反写 `matchedArchElem.RepoID = &repo.ID` 会造成同子系统下多个仓库相互覆盖 `repo_id`；<br>2) 267 个仓库承载 1100 个功能模块（平均 4.1 个模块/仓），`code-archdoc` 高度依赖 `module.subdirectory` 切分单仓多模块源码范围；若导入时仅写 `build_dir` 而留空 `subdirectory`，会导致同仓多个模块全部退化为整仓根目录绑定。 |
| **P-5** | **存量表格脏数据与 CRUD 治理缺口** | 🟠 | `archinfo.xlsx` 存在首尾空格（31 行）、带 `./` 或 `/` 前缀目录（232 行）、`tbd`/`xx` 占位符（23 行，含 4 行 FM 含小写 `xx`）等质量问题；同时 `code-bench/handlers/arch.go` 当前未接入 `code-common/backend/audit` 审计日志，缺乏后端父子类型合法性强制校验，且缺少 `handlers/arch_test.go` 单元测试。 |

---

## 2. 方案选型评估 (Options Considered)

### 2.1 顶层“产品/系统”建模方案选型

| 候选方案 | 核心做法 | 优点 | 缺点与风险 | 结论 |
| :--- | :--- | :--- | :--- | :---: |
| **方案 A：单表自引用扩展第四级（枚举定名 `"product"`）** | 复用 `architecture_elements` 表 `parent_id` 邻接表结构，新增类型 `"product"`（UI 展示为“产品/系统”）；`code-bench` + `code-archdoc` + `code-pipeline` 三仓同步联动适配；过渡期兼容存量 `parent_id IS NULL` 子系统；保持 `code-contract` 物理隔离。 | **零破坏性 DDL**；完全保留 `code-archdoc` 通用树聚合、`resolveHierarchy` 与 16 层祖先 RBAC 算法；彻底规避 `"system"` 保留字冲突。 | 需同步发布三仓代码并清洗/归拢存量顶层子系统；需规范不同产品下 `subsystem.identifier` 的唯一性边界。 | ✅ **提议采纳** |
| **方案 B：新建独立 `products` 物理表并增加外键** | 拆分出 `products` 表，在 `architecture_elements` 上增加 `product_id` 外键列。 | 产品维表字段独立性强。 | 破坏 `architecture_elements` 树节点同构性，导致 `code-bench` 前端树组件与 `code-archdoc` 全套递归聚合/参考文档继承/RBAC 算法必须按两套实体重写，工作量翻倍。 | ❌ **放弃** |
| **方案 C：枚举取名 `"system"` 并同期改造 `code-contract`** | 新层级类型使用 `"system"`，同时重构 `code-contract` 三张独立物理表为四级。 | 字面直译“系统”。 | `"system"` 与 `code-archdoc` 全局作用域直接冲突；`code-contract` 三级模型深度绑定 ELK 单层下钻与物理进程映射，强行耦合改造将引入极高回归风险。 | ❌ **放弃** |

### 2.2 三项扩展元数据存储方案选型

| 候选方案 | 核心做法 | 优点 | 缺点与风险 | 结论 |
| :--- | :--- | :--- | :--- | :---: |
| **方案 A：`architecture_elements` 直接扩展强类型列** | 在 `ArchitectureElement` 新增 `build_dir` (`varchar(255)`)、`artifacts` (`text`)、`fd_code` (`varchar(10)`) 三列，随 `AutoMigrate` 自动加列。 | **零 JOIN 开销**，前后端 API 契约清晰；GORM 忽略未知列，对只读消费方平滑兼容。 | 单段多产物以分号分隔存储，若未来需基于单个产物做 CI 触发外键关联，需再做维表拆分。 | ✅ **提议采纳** |
| **方案 B：拆分 `arch_artifacts` / `fd_domains` 子表或存入 `JSONB`** | 立即拆分多张关联表或使用非结构化扩展 JSON 列。 | 范式化程度高或无需加列。 | 当前阶段尚无 CI/CD 产物外键联动需求，拆表属于过度设计；`JSONB` 丧失列级类型与长度显式约束。 | ❌ **放弃** |

---

## 3. 核心架构决策详解 (`D-1` ~ `D-7`)

### 3.1 决策 D-1：四级架构元素类型体系、父子层级矩阵与唯一性契约

1. **四级节点类型枚举**：
   `ArchitectureElement.Type` 允许值扩展为 4 类：`product`（产品/系统） | `subsystem`（子系统） | `group`（功能组） | `module`（功能模块）。

```mermaid
flowchart TB
    P["产品/系统 (product)<br/>parent_id = NULL"] -->|"1 : N"| S["子系统 (subsystem)<br/>parent_id -> product.ID（兼容过渡期 NULL）"]
    S -->|"1 : N"| G["功能组 (group)<br/>支持 group 自嵌套"]
    G -->|"1 : N"| G
    G -->|"1 : N"| M["功能模块 (module)<br/>叶节点，挂载代码仓与构建元数据"]
    S -.->|"允许跨级直挂"| M
```

2. **后端父子层级强校验矩阵**（在 `code-bench/handlers/arch.go` `CreateArchElement` / `UpdateArchElement` 统一落地，替代原有纯前端 `disabled` 防呆）：

| 当前节点 `type` | `parent_id` 约束 | 允许的父节点 `type` | 子节点约束与改型保护 |
| :--- | :--- | :--- | :--- |
| **`product`** | 必须为 `NULL` | 无（强制顶层根节点） | 仅允许挂载 `subsystem` 子节点。 |
| **`subsystem`** | 推荐非空；过渡期允许为 `NULL` | 仅允许 `product` | 若已存在下级节点，禁止改型为 `module`。 |
| **`group`** | **必填（不可为 `NULL`）** | `subsystem` 或 `group` | 支持功能组自嵌套（防环检测复用 `isDescendantOf`）。 |
| **`module`** | **必填（不可为 `NULL`）** | `group` 或 `subsystem` | **严格叶节点**：禁止在其下创建子节点；编辑节点将 `type` 改为 `module` 时，若已有子节点返回 `400 Bad Request`。 |

3. **`identifier` 格式与作用域唯一性契约**：
   - **格式约束**：统一 `strings.ToUpper(strings.TrimSpace(identifier))` 并校验匹配 `^[A-Z0-9_-]+$`（针对 `archinfo.xlsx` 中 4 行含小写 `xx` 的占位符，导入脚本阶段即拦截分流至待补录清单，不破坏主库格式基线）。
   - **唯一性规则**：
     - `product`：`type = 'product'` 下全平台大小写不敏感唯一；
     - `subsystem`：**继续保持 `type = 'subsystem'` 下全平台大小写不敏感唯一**（如跨产品存在近似模块时通过产品前缀区分，例如 `LTXY_AUTH`），从而确保 `repositories.service_group` 关联、`resolveSubsystem` 与 `code-archdoc` 的 `subsystemByKey` 索引零歧义且零迁移风险；
     - `group`：同一 `parent_id`（父节点）下大小写不敏感唯一（允许不同子系统各自拥有 `COMMON`、`CONFIG` 等通用功能组）；
     - `module`：`type = 'module'` 下全表唯一（与 `archinfo.xlsx` 1100 行 FM 全表无重复的特征完全一致）。

### 3.2 决策 D-2：三项扩展字段定义、规范化校验规则与 `Subdirectory` 协同契约

1. **模型扩展定义（`code-bench/models/models.go`）**：

```go
const (
	ArchTypeProduct   = "product"
	ArchTypeSubsystem = "subsystem"
	ArchTypeGroup     = "group"
	ArchTypeModule    = "module"

	ArtifactArchSCH = "SCH"
	ArtifactArchLCH = "LCH"
	ArtifactArchMCH = "MCH"
	ArtifactArchDHH = "DHH"
)

type ArchitectureElement struct {
	ID           uint                 `gorm:"primaryKey" json:"id"`
	Identifier   string               `gorm:"not null" json:"identifier"`
	NameCn       string               `gorm:"not null" json:"name_cn"`
	NameEn       string               `gorm:"not null" json:"name_en"`
	Type         string               `gorm:"not null" json:"type"` // "product" | "subsystem" | "group" | "module"
	ParentID     *uint                `json:"parent_id"`
	Parent       *ArchitectureElement `gorm:"foreignKey:ParentID" json:"parent,omitempty"`
	OwnerID      *uint                `json:"owner_id"`
	Owner        *User                `gorm:"foreignKey:OwnerID" json:"owner,omitempty"`
	RepoID       *uint                `json:"repo_id"`
	Repo         *Repository          `gorm:"foreignKey:RepoID" json:"repo,omitempty"`
	BuildDir     string               `gorm:"size:255;default:''" json:"build_dir"`    // 代码构建目录（已清洗 ./ 与 / 前缀）
	Artifacts    string               `gorm:"type:text;default:''" json:"artifacts"`   // 构建产物列表（分号分隔 name:ARCH）
	FDCode       string               `gorm:"size:10;default:''" json:"fd_code"`       // 所属职能域编码（如 FD0102）
	Subdirectory string               `gorm:"default:''" json:"subdirectory"`          // 源码分析单子目录（供 code-archdoc 使用）
	Description  string               `gorm:"default:''" json:"description"`
	CreatedAt    time.Time            `json:"created_at"`
	UpdatedAt    time.Time            `json:"updated_at"`
}
```

2. **统一清洗与校验规则（API 写入与导入脚本复用同一语义）**：

| 字段 | 规范化清洗规则 | 校验规则与错误拦截 |
| :--- | :--- | :--- |
| **`build_dir`** | 按 `;` 分段 → 逐段 `TrimSpace` → 循环剥离前缀 `./` 与 `/` → 过滤空段并按 `;` 重组。 | 任一段禁止包含 `..` 路径穿越；重组后总长 `<= 255` 字符。 |
| **`artifacts`** | 按 `;` 分段 → 逐段 `TrimSpace` → 去除尾部分号与内部多余空格 → 过滤空段重组。 | 允许空串；非空时每段必须匹配 **`^[A-Za-z0-9_.\-]+:(SCH|LCH|MCH|DHH)(,(SCH|LCH|MCH|DHH))*$`** 且逗号后缀不重复（显式兼容 `archinfo.xlsx` 中 20 行 `SCH,LCH`、`SCH,MCH` 复合写法，规避单后缀正则误杀）。 |
| **`fd_code`** | `strings.ToUpper(strings.TrimSpace(val))`。 | 允许空串（兼容存量 725 行待补齐数据）；非空时必须匹配 **`^FD\d{4}$`**。 |

3. **`build_dir` 与 `subdirectory` 双字段协同规则**：
   - `Subdirectory` 继续保留作为**单路径规范化源码目录**，支撑 `code-archdoc` 的沙箱代码提取与 `SC-12` 子目录级写权限鉴权；`BuildDir` 保留完整工程构建目录（允许分号多值，如 14 行复合路径数据）。
   - **自动回填约定**：在创建、更新或导入 `module` 时，若 `subdirectory` 显式传入为空，且清洗后的 `build_dir` 非空、**不包含分号 `;`（单一路径）** 且非 `.`，系统自动将 `subdirectory` 同步填充为清洗后的 `build_dir`；若 `build_dir` 包含 `;` 多路径，则 `subdirectory` 留空（或由管理员手工指定主源码目录），避免 `code-archdoc` 调用 `sandbox.NormalizeSubdir` 时因分号路径报错。

### 3.3 决策 D-3：`code-bench` 后端接口、操作审计补齐与前端交互升级

1. **API 与审计补齐（`code-bench/handlers/arch.go`）**：
   - `CreateArchElement` / `UpdateArchElement` 支持 `type = "product"` 与 `build_dir` / `artifacts` / `fd_code` 三字段入参，执行 D-1 父子矩阵校验与 D-2 字段清洗校验。
   - 依据工作区 `AGENTS.md` §4 规范，为 `CreateArchElement` / `UpdateArchElement` / `DeleteArchElement` 接入 `code-common/backend/audit`（`commonAudit.SetAuditContext`，模块 `"arch"`，操作 `"create"` / `"update"` / `"delete"`，级别 `AuditLevelP1`），记录变更前后完整快照。
   - 补充 `handlers/arch_test.go`（使用 `code-common/backend/testdb.SetupIsolatedDB(t)`），覆盖四级创建、非法跨级挂载、成环拦截、`module` 禁建子节点、`artifacts`/`fd_code` 校验及审计记录。
2. **解耦子系统 `RepoID` 覆盖副作用（`code-bench/handlers/repo.go`）**：
   - 保持 `resolveSubsystem` 仅按 `type = "subsystem"` 解析 `repositories.service_group`（保障代码仓录入、CSV 导入及 `code-shield` 零回归）。
   - **移除** `CreateRepo`（line 525）、`UpdateRepo`（line 677）与 `ImportRepos`（line 1006）中将代码仓 ID 强行覆写回子系统 `matchedArchElem.RepoID = &repo.ID` 的副作用——在 1 个子系统对应多个仓库（`archinfo.xlsx` 平均 1:8.1）的客观现实下，代码仓归属子系统以 `repositories.service_group` 为唯一准绳，`ArchitectureElement.RepoID` 专用于 `module` 叶节点绑定代码仓。
3. **前端管理界面升级（`code-bench/frontend/src/pages/ArchitectureTab.tsx`）**：
   - **类型与树展示**：`ArchElement.type` 扩展为 `'product' | 'subsystem' | 'group' | 'module'`；为 `'product'` 配置专属图标（如 `Layers` / `Box`）与徽章 `"产品/系统"`；左侧树顶部主按钮更新为「新建产品/系统」（同时保留在产品下新建子系统、空态引导等入口）。
   - **表单防呆修复**：
     - 修复 `openAdd` 类型自动推导：父节点为 `product` → 默认建议 `subsystem`；`subsystem` → `group`；`group` → `module`；
     - 修复 `getPotentialParents`：仅允许合法上层节点作为候选父节点（`product` 无父节点；`subsystem` 仅可选 `product`；`group` 可选 `subsystem` / `group`；`module` 可选 `group` / `subsystem`），并修正第 779 行父节点类型文案三元表达式；
     - 在详情卡片与 `<Drawer>` 表单新增 `build_dir`、`artifacts`（等宽字体按分号分行展示）、`fd_code`（placeholder `FD0102`）；下级元素表格补充「所属 FD」列。

### 3.4 决策 D-4：`archinfo.xlsx` 六阶段无死锁幂等导入流水线

针对 `archinfo.md` 原方案中“先导 267 个代码仓、后建 33 个子系统”会触发 `POST /api/repos` 中 `resolveSubsystem` 校验失败（400）的死锁问题，本 ADR 确定 `code-bench/scripts/import_archinfo.py` 必须按**严格拓扑依赖顺序**分六阶段执行，默认开启 `--dry-run`，校验无误后通过 `--apply` 落库：

```mermaid
flowchart LR
    S1["1. 数据清洗与分流<br/>strip / TrimPrefix / 占位符转 pending_review.csv"] --> S2["2. 锚定顶层 product<br/>幂等 upsert 产品节点"]
    S2 --> S3["3. 导入 33 个 SS<br/>upsert subsystem 挂至 product"]
    S3 --> S4["4. 导入 267 个 Repo<br/>走防重与 URL 规范化<br/>service_group = SS"]
    S4 --> S5["5. 导入 336 个 FG<br/>按 subsystem_id+FG upsert group"]
    S5 --> S6["6. 导入 1100 个 FM<br/>upsert module + 绑 repo_id + 写 3 列扩展属性"]
```

- **异常行分流（不阻塞主流程）**：含 `tbd` / 小写 `xx` 占位符的 23 行（含 4 行 FM 含小写 `xx`）自动输出至 `pending_review.csv` 供人工补录后重跑，其余合规行全量幂等落库。
- **幂等键设计**：`product` 按 `identifier`；`subsystem` 按 `(type='subsystem', identifier)`；`group` 按 `(type='group', parent_id, identifier)`；`module` 按 `(type='module', identifier)`；重复执行不产生脏副本。

### 3.5 决策 D-5：`code-archdoc` 共享模型、参考文档作用域与树表 UI 联动契约

1. **共享只读模型同步（`code-archdoc/models/shared.go`）**：
   - 在 `ArchitectureElement` 结构体中同步补齐 `BuildDir`、`Artifacts`、`FDCode` 只读字段映射（因共享数据库由 `code-bench` 负责 `AutoMigrate`，`code-archdoc` 严格遵守 ADR-01 零 DDL 变更）。
2. **参考文档（RefDocs）作用域演进（`code-archdoc/models/enums.go`、`services/ref_doc_service.go`、`services/rbac.go`）**：
   - 新增常量 `RefDocScopeProduct = "product"`；
   - `RefDocScopeRank` 演进为 6 级有序链：`system(1)` → **`product(2)`** → `subsystem(3)` → `group(4)` → `repo(5)` → `module(6)`；
   - `resolveAndAuthorizeBindingTarget`、`populateArchTreeRefDocCounts`、`ResolveEffectiveRefDocs` 及 `CheckArchScopeWritePermission` 同步放行 `RefDocScopeProduct`，支持在产品/系统节点挂载跨子系统架构规范并自动向下继承至全部子孙模块。
3. **树聚合与前端适配**：
   - `services/repo_service.go` 中 `GetArchTree`、`aggregateArchTreeStats`、`resolveHierarchy`（沿任意深度祖先链定位 `cur.Type == "subsystem"`）天然兼容四级树；`pruneArchTreeNode` 与 `ArchTreeQuery` 建议同步支持按 `product_id` 筛选或展示顶层聚合；
   - 更新 `frontend/src/types/domain.ts` (`ArchElementType`)、`frontend/src/types/api.ts` (`RefDocBindingPayload.scope_level`)、`frontend/src/utils/docTypeUtils.ts` (`formatArchElementTypeLabel` 增加 `'product' -> '产品/系统'`)、`frontend/src/components/coverage/ArchTreeView.tsx` 与 `ArchElementBadge.tsx` 的图标、徽章与行样式。

### 3.6 决策 D-6：`code-pipeline` 子系统下拉查询收敛修复

- 修改 `/home/ubuntu/codes/code-pipeline/handlers/system_options.go` 第 78 行：
  - 现行：`Where("parent_id IS NULL OR type = ?", "subsystem")`
  - 修订：`Where("type = ?", "subsystem")`
- 同步更新 `code-pipeline/models/models.go` 第 29 行结构体注释，消除“架构元素第一层级即子系统”的过时表述。

### 3.7 决策 D-7：明确的非目标边界 (Non-Goals)

1. **本期不改造 `code-contract`**：`code-contract` 维护独立物理表 `contract_subsystems` / `contract_functional_groups` / `contract_modules`，与 `architecture_elements` 无数据库读取关联；若后续业务要求契约拓扑画布同步增加“产品/系统”聚合视角，另立二期 ADR 评估。
2. **本期不改动 `code-common` / `code-shield` 代码**：继续沿用 `repositories.service_group` 关联子系统标识的现有契约。
3. **本期不拆分 `arch_artifacts` 与 `fd_domains` 维表**：待后续职能域参与 RBAC 权限控制或产物与 CI/CD 流水线直接联动时再行演进。

---

## 4. 工作量评估与分阶段实施计划 (Effort & Milestones)

合并跨模块层级演进与 `archinfo.xlsx` 元数据扩展及数据导入后，总工作量评估为 **`4.5 ~ 6.5 人日`**：

| 阶段 | 涉及仓库与核心交付物 | 关键工作内容 | 预估工作量 |
| :--- | :--- | :--- | :---: |
| **M1** | **`code-bench`**<br/>模型 / API / 审计 / 前端 / 单测 | 扩展 `ArchitectureElement` 四级类型与 3 列属性；落地父子层级校验、D-2 清洗校验、`commonAudit` P1 审计；移除 `repo.go` 对子系统 `RepoID` 的覆写；改造 `ArchitectureTab.tsx` 四级树与表单；新增 `handlers/arch_test.go`。 | **2.0 ~ 2.5 人日** |
| **M2** | **`code-pipeline` + `code-archdoc`**<br/>查询收敛 + RefDocs 联动 + 树表 UI | 修复 `code-pipeline` `GetSystemOptions` 查询条件；同步 `code-archdoc` `shared.go`、RefDocs 6 级作用域与 RBAC、`ArchTreeView` / `ArchElementBadge` / `docTypeUtils` 样式与枚举；补充相关 Go/TS 单测。 | **1.5 ~ 2.5 人日** |
| **M3** | **`code-bench/scripts/import_archinfo.py`**<br/>干跑清洗 + 六阶段导入 + 数据核验 | 开发幂等导入脚本与 `pending_review.csv` 分流机制；针对 `archinfo.xlsx` 执行 `--dry-run` 核对并完成 `--apply` 落库与全量 SQL 抽样核验。 | **1.0 ~ 1.5 人日** |

---

## 5. 风险矩阵与验收标准 (Risks & Verification)

### 5.1 核心风险与缓解措施

| 风险项 | 风险等级 | 触发场景 | 缓解措施 |
| :--- | :---: | :--- | :--- |
| **`"system"` 枚举命名冲突** | 🔴 高 | 若新层级直接命名 `"system"`，将破坏 `code-archdoc` 全局参考文档作用域语义。 | 强制后端枚举统一采用 `"product"`，前端界面文案展示为“产品/系统”。 |
| **`code-pipeline` 下拉框污染** | 🔴 高 | 未改 `system_options.go` 即落库 `product` 节点，导致创建流水线托管仓时可选中产品节点作为子系统。 | 将 M2 的 `system_options.go` 1 行查询收敛作为上线前强前置门禁。 |
| **跨产品子系统 `Identifier` 重名** | 🟠 中 | 两个不同产品下存在相同 `Identifier` 的子系统，导致 `repositories.service_group` 归属歧义。 | 后端强制 `type = "subsystem"` 下 `identifier` 全局唯一；规范命名可带产品前缀。 |
| **存量 `parent_id = NULL` 子系统编辑受阻** | 🟠 中 | 现网存量子系统暂无父产品节点，若后端强制要求 `subsystem.parent_id` 非空，编辑存量节点时报错。 | 过渡期允许 `subsystem.parent_id IS NULL` 合法保存，前端对未归属产品的子系统提供引导归拢交互。 |
| **多路径 `build_dir` 导致 `Subdirectory` 报错** | 🟡 低 | 14 行含 `;` 多路径的 `build_dir` 若直接写入 `subdirectory`，会破坏 `code-archdoc` 单路径校验。 | 导入脚本与 API 严格遵循 D-2 自动回填规则：仅单一合法相对路径才自动回填 `subdirectory`。 |

### 5.2 验收标准

1. **工程门禁验收**：`code-bench`、`code-archdoc`、`code-pipeline` 三仓按序完成 `make test`、`make lint`、`make build` 全绿零警告。
2. **数据导入验收（针对 `archinfo.xlsx`）**：
   ```sql
   -- 1. 四级节点分布核对（不含 pending_review 中的占位符行）
   SELECT type, COUNT(*) FROM architecture_elements GROUP BY type;
   -- 期望：product >= 1, subsystem = 33, group = 336, module = 1100（扣除占位符后）

   -- 2. 子系统与功能模块全局唯一性核对
   SELECT type, UPPER(identifier), COUNT(*) FROM architecture_elements
   WHERE type IN ('product', 'subsystem', 'module')
   GROUP BY type, UPPER(identifier) HAVING COUNT(*) > 1;
   -- 期望：0 行

   -- 3. 孤儿父引用与非法父子层级核对
   SELECT COUNT(*) FROM architecture_elements e
   WHERE e.parent_id IS NOT NULL
     AND NOT EXISTS (SELECT 1 FROM architecture_elements p WHERE p.id = e.parent_id);
   -- 期望：0
   ```
3. **跨模块联调验收**：
   - `code-pipeline` 新建代码仓页面下拉框仅出现 `subsystem` 节点，无 `product` 节点混入；
   - `code-archdoc` `/arch-tree` 正确渲染“产品/系统 → 子系统 → 功能组 → 功能模块”四级树及统计汇总，且可在 `product` 节点创建并向下继承参考文档。

---

## 6. 待评审拍板确认项 (Open Decisions for Sign-off)

在正式进入 M1 编码实施前，请架构评审确认以下 4 项边界决策：

| # | 待拍板项 | 备选方案 | 推荐默认方案 |
| :---: | :--- | :--- | :--- |
| **1** | **存量顶层 `subsystem` 过渡期策略** | A) 过渡期允许 `subsystem.parent_id = NULL` 与 `product` 并存，逐步人工归拢<br/>B) 迁移脚本自动创建默认 `product` 节点统一挂载存量子系统 | **推荐 A**（平滑零阻断；如需严格四层可再执行批量归拢） |
| **2** | **`archinfo.xlsx` 归属顶层产品定义** | 确认导入 1100 行数据所挂载的 `product` 节点 `identifier`、中英文名称（如由路径首段 `LT-XY` 对应） | 由产品负责人随导入命令参数 `--product-code` 显式指定 |
| **3** | **子系统 `Identifier` 全局唯一约束** | A) 继续保持 `subsystem.identifier` 全平台全局唯一<br/>B) 允许跨产品重名（需重构 `repositories.service_group` 为外键 `subsystem_id`） | **推荐 A**（保护现有代码仓、CSV 导入与 `code-shield` 契约） |
| **4** | **`code-archdoc` `/arch-tree` 顶层筛选增强** | 是否在现有“子系统”筛选框旁同步新增“产品/系统 (`product_id`)”级联筛选器 | **推荐同步支持**（提升多产品接入后的全景树检索效率） |
