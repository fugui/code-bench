# CodeBench 开发者文档中心 (Documentation Center) 📚

欢迎查阅 CodeBench 开发者技术指导文档库。本目录收录 CodeBench 门户平台的核心架构规范、官方模板脚手架文档与微前端集成说明，旨在帮助全团队工程师基于统一资产库 `code-common` 与模板工程 `code-template` 快速构建并接入高质量业务子系统。

---

## 🗺️ 文档知识地图与索引

```text
code-bench/docs/
├── README.md                                             # 📖 本文档：文档中心索引与全景概览
├── 01-子系统微前端插件化开发接入指南.md                      # 🚀 架构手册：微前端动态联邦架构机制与接入规范总览
├── 02-业务模块模板工程文档/                                # 🧩 实战指南（软链接至 code-template/docs）：从脚手架初始化到上线自检全流程
│   ├── README.md
│   ├── 01-快速开始与脚手架初始化.md
│   ├── 02-微前端契约与双模运行机制.md
│   ├── 03-后端开发与公共能力集成指南.md
│   ├── 04-前端组件复用与双模主题规范.md
│   ├── 05-联调构建与生产部署指南.md
│   └── 06-上线前自检清单与常见问题排查.md
└── 05-adr/                                               # 📐 架构决策记录（Architecture Decision Records）
    ├── 01-arch-element-product-tier-and-metadata-extension.md  # ADR-01：架构元素四级层级演进、外键消歧与元数据扩展（Accepted）
    ├── 02-department-tree-and-idata-sync.md                    # ADR-02：部门表树化与 iData 组织人事自动同步（Accepted）
    ├── 02-department-tree-tasks.md                             # ADR-02 详细设计与四阶段 TDD 实施任务分解
    ├── 03-repo-unidirectional-sync-and-arch-linkage.md         # ADR-03：代码仓单向治理流与三端架构关联联动（Accepted）
    ├── 03-repo-unidirectional-sync-tasks.md                    # ADR-03 详细设计与五阶段 TDD 实施任务分解
    └── 04-dynamic-microfrontend-registry-and-dev-mount.md      # ADR-04：动态微前端注册中心与开发态调试挂载架构（Proposed）
```

---

## 📑 核心技术文档导读

### 1. [01-子系统微前端插件化开发接入指南.md](./01-子系统微前端插件化开发接入指南.md)
* **面向读者**：架构师、微前端集成工程师。
* **核心内容**：CodeBench 运行时动态加载机制、数据交互时序、网关反向代理与权限体系全景说明。

### 2. `02-业务模块模板工程文档/`（推荐新模块研发优先阅读 ⭐）
* **面向读者**：基于 `code-template` 自研扩展业务功能模块的研发团队。
* **核心内容**：
  * **3 分钟起步**：使用 `scripts/init-module.sh` 一键派生新模块并挂载至 CodeBench。
  * **全栈规范实战**：Go 后端表名前缀隔离、JWT/RBAC、操作审计 Diff、隔离测试库；React 前端 `@code/common` 组件矩阵与亮/暗双模 Design Tokens 规范。
  * **交付与排错**：单二进制 `go:embed` 打包、端口分配建议、上线前 15 项必过自检表与高频排障手册。

### 3. `05-adr/`（架构决策记录 ADR）
* **面向读者**：平台架构师、主数据与下游子系统研发负责人。
* **核心内容**：
  * [ADR-01: 架构元素四级层级演进（引入产品/系统层）与工程构建/职能域元数据扩展](./05-adr/01-arch-element-product-tier-and-metadata-extension.md)（`Accepted`）：明确 `product`（产品/系统）严格四级演进与「产品 A」自动收拢、跨产品同名子系统下的 `repositories.subsystem_id` 外键消歧、`artifacts` / `fd_code` / `related_developers` / `created_by` / `updated_by` 元数据扩展（统一收口使用 `subdirectory` 表达代码子目录，移除冗余 `build_dir`）、`archinfo.xlsx` 六阶段幂等导入，以及 `code-bench` / `code-shield` / `code-archdoc` / `code-pipeline` 全平台「先选产品、再选子系统」两级级联筛选方案。
  * [ADR-02: 部门表树化（支持多级部门）与 iData 组织人事自动同步](./05-adr/02-department-tree-and-idata-sync.md)（`Accepted`）：规划部门表邻接树化（`dept_code`/`parent_id`/`id_path`/`dept_path`）、SSO 登录驱动的 iData 多级部门与负责人自动同步、全工作区去多头 DDL 收口，以及存量 5 表平滑迁移方案；配套任务分解见 [02-department-tree-tasks.md](./05-adr/02-department-tree-tasks.md)。
  * [ADR-03: 代码仓单向治理流（`code-pipeline -> code-bench`）与三端架构关联联动](./05-adr/03-repo-unidirectional-sync-and-arch-linkage.md)（`Accepted`）：确立 `Git 托管平台 -> code-pipeline -> code-bench -> 下游消费方` 严格单向流与零反向依赖原则，规划服务端内部 Upsert API 同步、M-0 存量基线双模式回迁、`code-bench` 修订权限收口与超管兜底，以及被管大盘 / 代码仓台账 / 架构元素树三端关联展示与互操作闭环；配套任务分解见 [03-repo-unidirectional-sync-tasks.md](./05-adr/03-repo-unidirectional-sync-tasks.md)。
  * [ADR-04: 动态微前端注册中心与开发态调试挂载架构](./05-adr/04-dynamic-microfrontend-registry-and-dev-mount.md)（`Proposed`）：针对正式微应用免改配置/免重启持续展示与开发期个人无干扰调试两大需求，提出 `portal_modules` 动态注册中心 + `ExtraNoRoute` 无锁热更新网关（含精确子路径白名单与 SSRF 防护）+ 前端 Dev Override（含动态前缀注册与 `401` 登出隔离）与服务端 `draft/beta` 双模式互补方案。

---

## 🔗 相关工程与公共基础库
* **标准模块模板仓库**：`code-template`（一键派生业务微前端子系统）
* **公共基础资产库**：`code-common`（统一 Go 后端鉴权/模型与 React 前端规范组件库）
* **宿主配置文件示例**：`code-bench/config.yaml.example`
* **团队通用开发规范**：`code-common/rules/AGENTS.md`
