package models

import (
	"code-common/backend/configutil"
	commonModels "code-common/backend/models"
	"log"
	"os"
	"sort"
	"strings"
	"time"

	"gopkg.in/yaml.v3"
)

type FieldMappingConfig = commonModels.FieldMappingConfig
type OAuth2Config = commonModels.OAuth2Config
type DatabaseConfig = commonModels.DatabaseConfig

type SyncConfig struct {
	Targets       []string `yaml:"targets"` // Endpoints to sync to, e.g. ["http://127.0.0.1:8080"]
	RepoDetailURL string   `yaml:"repo_detail_url"`
}

type DocsConfig struct {
	Path        string `yaml:"path"`
	UploadsPath string `yaml:"uploads_path"`
}

// OrgAuthConfig iData (APIG 网关) 组织人事接口配置，
// 用于 SSO 登录时按 uid 反查 HR 部门并自动同步到本地 departments 表。
type OrgAuthConfig struct {
	Enabled             bool          `yaml:"enabled"`               // 是否启用 iData 部门自动同步
	SyncOnLogin         *bool         `yaml:"sync_on_login"`         // 登录时是否触发同步（默认 nil 等效 true）
	BaseURL             string        `yaml:"base_url"`              // APIG 网关基地址，如 https://apig.hieds.net/api/
	PersonInfoPath      string        `yaml:"person_info_path"`      // 人员信息接口路径，含 {projectId} 占位符
	ProjectID           string        `yaml:"project_id"`            // APIG 项目 ID (X-HW-ID)
	TenantID            string        `yaml:"tenant_id"`             // 租户 ID (tenant_id)
	AppID               string        `yaml:"app_id"`                // 应用 ID（预留，当前接口未使用）
	AppKey              string        `yaml:"app_key"`               // 接口授权 Key (X-HW-APPKEY)，敏感信息建议用 app_key_env 注入
	AppKeyEnv           string        `yaml:"app_key_env"`           // 存放 AppKey 的环境变量名，非空时优先于 app_key
	Lang                string        `yaml:"lang"`                  // 语言，如 zh_CN
	UIDSource           string        `yaml:"uid_source"`            // iData 查询标识取自哪个本地字段: unique_id | employee_id | email
	SystemPersonType    string        `yaml:"system_person_type"`    // 请求过滤参数，如 "1"
	FormalTypeValues    []string      `yaml:"formal_type_values"`    // 响应 system_person_type 白名单（为空时不限制）
	FormalType2Values   []string      `yaml:"formal_type2_values"`   // 响应 system_person_type2 白名单（为空时不限制）
	ExcludeStatusValues []string      `yaml:"exclude_status_values"` // 响应 person_status 排除名单（P0-V1 已核实默认空）
	PageSize            int           `yaml:"page_size"`
	CurPage             int           `yaml:"cur_page"`
	ConnectTimeout      time.Duration `yaml:"connect_timeout"`     // 建立连接超时，默认 5s
	ReadTimeout         time.Duration `yaml:"read_timeout"`        // 响应读取超时，默认 30s
	SyncWaitTimeout     time.Duration `yaml:"sync_wait_timeout"`   // 登录回调同步等待上限，默认 1500ms
	ResolveLeader       *bool         `yaml:"resolve_leader"`      // 是否按 org_manager_number 自动覆盖部门负责人（默认 nil 等效 true）
	AutoReassignRepos   bool          `yaml:"auto_reassign_repos"` // 登录同步后是否自动补救同名空部门仓库（默认 false）
}

// ShouldSyncOnLogin 返回是否在登录时触发同步（默认 nil 等效 true）。
func (o OrgAuthConfig) ShouldSyncOnLogin() bool {
	return o.SyncOnLogin == nil || *o.SyncOnLogin
}

// ShouldResolveLeader 返回是否按 org_manager_number 自动覆盖部门负责人（默认 nil 等效 true）。
func (o OrgAuthConfig) ShouldResolveLeader() bool {
	return o.ResolveLeader == nil || *o.ResolveLeader
}

// EffectiveSyncWaitTimeout 返回登录回调同步等待上限，默认 1500ms。
func (o OrgAuthConfig) EffectiveSyncWaitTimeout() time.Duration {
	if o.SyncWaitTimeout <= 0 {
		return 1500 * time.Millisecond
	}
	return o.SyncWaitTimeout
}

// ResolveAppKey 返回实际生效的 AppKey：优先取环境变量，其次取配置明文。
func (o OrgAuthConfig) ResolveAppKey() string {
	if o.AppKeyEnv != "" {
		if v := os.Getenv(o.AppKeyEnv); v != "" {
			return v
		}
	}
	return o.AppKey
}

type GatewayItem struct {
	URL            string `yaml:"url" json:"url"`
	Title          string `yaml:"title" json:"title"`
	Icon           string `yaml:"icon" json:"icon"`
	Description    string `yaml:"description" json:"description"`
	SuperAdminOnly bool   `yaml:"super_admin_only" json:"superAdminOnly,omitempty"`
	Order          int    `yaml:"order" json:"order,omitempty"`
	DefaultPinned  *bool  `yaml:"default_pinned" json:"defaultPinned,omitempty"`
}

// UnmarshalYAML 支持字符串格式 ("http://...") 和对象格式 ({ url: "...", title: "..." })
func (g *GatewayItem) UnmarshalYAML(value *yaml.Node) error {
	if value.Kind == yaml.ScalarNode {
		g.URL = value.Value
		return nil
	}
	type rawGateway GatewayItem
	var raw rawGateway
	if err := value.Decode(&raw); err != nil {
		return err
	}
	*g = GatewayItem(raw)
	return nil
}

type ModuleMeta struct {
	Key               string `json:"key"`
	Path              string `json:"path"`
	Entry             string `json:"entry"`
	Title             string `json:"title"`
	Icon              string `json:"icon"`
	Description       string `json:"description"`
	SuperAdminOnly    bool   `json:"superAdminOnly,omitempty"`
	Order             int    `json:"order"`
	DefaultPinned     bool   `json:"defaultPinned,omitempty"`
	Stage             string `json:"stage,omitempty"`
	Visibility        string `json:"visibility,omitempty"`
	IsOwner           bool   `json:"isOwner,omitempty"`
	LastHealthStatus  string `json:"lastHealthStatus,omitempty"`
	LastHealthVersion string `json:"lastHealthVersion,omitempty"`
}

// DefaultBlockedPorts 动态反向代理与连通性探测默认封禁的高危基础设施端口
var DefaultBlockedPorts = []int{22, 23, 25, 3306, 5432, 6379, 27017, 9200}

// GatewaySecurityConfig 动态网关与探测 SSRF 安全策略配置
type GatewaySecurityConfig struct {
	AllowDevDraftProxy      bool     `yaml:"allow_dev_draft_proxy"`       // Q-1 已定稿：生产环境默认 false，仅管理员操作服务端代理
	DenyLoopbackForNonAdmin *bool    `yaml:"deny_loopback_for_non_admin"` // 默认 true：非管理员禁止提交回环地址作为服务端上游
	AllowedSchemes          []string `yaml:"allowed_schemes"`             // 默认 ["http", "https"]
	AllowedCIDRs            []string `yaml:"allowed_cidrs"`               // 可选：限制允许的内网网段 CIDR
	AllowedHosts            []string `yaml:"allowed_hosts"`               // 可选：显式允许的域名白名单（支持精确或 *.domain）
	BlockedPorts            []int    `yaml:"blocked_ports"`               // 默认封禁高危数据库/运维端口
}

func (g GatewaySecurityConfig) ShouldDenyLoopbackForNonAdmin() bool {
	return g.DenyLoopbackForNonAdmin == nil || *g.DenyLoopbackForNonAdmin
}

func (g GatewaySecurityConfig) EffectiveAllowedSchemes() []string {
	if len(g.AllowedSchemes) > 0 {
		return g.AllowedSchemes
	}
	return []string{"http", "https"}
}

func (g GatewaySecurityConfig) EffectiveBlockedPorts() []int {
	if len(g.BlockedPorts) > 0 {
		return g.BlockedPorts
	}
	return DefaultBlockedPorts
}

type Config struct {
	Server struct {
		Port              string        `yaml:"port"`
		GinLog            bool          `yaml:"gin_log"`
		ReadTimeout       time.Duration `yaml:"read_timeout"`
		ReadHeaderTimeout time.Duration `yaml:"read_header_timeout"`
		WriteTimeout      time.Duration `yaml:"write_timeout"`
		IdleTimeout       time.Duration `yaml:"idle_timeout"`
		MaxHeaderBytes    int           `yaml:"max_header_bytes"`
		ExternalURL       string        `yaml:"external_url"`
	} `yaml:"server"`
	Auth struct {
		JWTSecret            string        `yaml:"jwt_secret"`
		PasswordLoginEnabled bool          `yaml:"password_login_enabled"`
		OAuth2               OAuth2Config  `yaml:"oauth2"`
		OrgAuth              OrgAuthConfig `yaml:"org_auth"`
	} `yaml:"auth"`
	Database        DatabaseConfig         `yaml:"database"`
	Sync            SyncConfig             `yaml:"sync"`
	Docs            DocsConfig             `yaml:"docs"`
	Gateways        map[string]GatewayItem `yaml:"gateways"`
	GatewaySecurity GatewaySecurityConfig  `yaml:"gateway_security"`
}

var AppConfig Config

func LoadConfig(filename string) error {
	data, err := os.ReadFile(filename)
	if err != nil {
		// If config.yaml is not found, we can try using default configuration
		if os.IsNotExist(err) {
			log.Println("[Config] config.yaml not found. Using defaults.")
			applyDefaults()
			return nil
		}
		return err
	}
	if err := yaml.Unmarshal(data, &AppConfig); err != nil {
		return err
	}

	applyDefaults()
	return nil
}

func applyDefaults() {
	serverCfg := configutil.ServerConfig{
		Port:              AppConfig.Server.Port,
		GinLog:            AppConfig.Server.GinLog,
		ReadTimeout:       AppConfig.Server.ReadTimeout,
		ReadHeaderTimeout: AppConfig.Server.ReadHeaderTimeout,
		WriteTimeout:      AppConfig.Server.WriteTimeout,
		IdleTimeout:       AppConfig.Server.IdleTimeout,
		MaxHeaderBytes:    AppConfig.Server.MaxHeaderBytes,
		ExternalURL:       AppConfig.Server.ExternalURL,
	}
	configutil.ApplyServerDefaults(&serverCfg, ":8000")
	AppConfig.Server.Port = serverCfg.Port
	AppConfig.Server.ExternalURL = serverCfg.ExternalURL
	AppConfig.Server.ReadTimeout = serverCfg.ReadTimeout
	AppConfig.Server.ReadHeaderTimeout = serverCfg.ReadHeaderTimeout
	AppConfig.Server.WriteTimeout = serverCfg.WriteTimeout
	AppConfig.Server.IdleTimeout = serverCfg.IdleTimeout
	AppConfig.Server.MaxHeaderBytes = serverCfg.MaxHeaderBytes

	configutil.EnsureJWTSecret(&AppConfig.Auth.JWTSecret, "Bench-Auth")

	if AppConfig.Auth.OrgAuth.Enabled {
		orgCfg := &AppConfig.Auth.OrgAuth
		if strings.TrimSpace(orgCfg.PersonInfoPath) == "" {
			orgCfg.PersonInfoPath = "/idata/hr/v2/projects/{projectId}/getBatchPersonInfo"
		}
		if strings.TrimSpace(orgCfg.Lang) == "" {
			orgCfg.Lang = "zh_CN"
		}
		if strings.TrimSpace(orgCfg.UIDSource) == "" {
			orgCfg.UIDSource = "unique_id"
		}
		if orgCfg.SystemPersonType == "" {
			orgCfg.SystemPersonType = "1"
		}
		if orgCfg.PageSize <= 0 {
			orgCfg.PageSize = 20
		}
		if orgCfg.CurPage <= 0 {
			orgCfg.CurPage = 1
		}
		if orgCfg.ConnectTimeout <= 0 {
			orgCfg.ConnectTimeout = 5 * time.Second
		}
		if orgCfg.ReadTimeout <= 0 {
			orgCfg.ReadTimeout = 30 * time.Second
		}
		if orgCfg.SyncWaitTimeout <= 0 {
			orgCfg.SyncWaitTimeout = 1500 * time.Millisecond
		}
	}

	if !AppConfig.Auth.OAuth2.Enabled && !AppConfig.Auth.PasswordLoginEnabled {
		AppConfig.Auth.PasswordLoginEnabled = true
	}

	if strings.TrimSpace(AppConfig.Docs.UploadsPath) == "" {
		AppConfig.Docs.UploadsPath = "./uploads"
	}

	if AppConfig.Auth.OAuth2.Enabled {
		if len(AppConfig.Auth.OAuth2.Scopes) == 0 {
			AppConfig.Auth.OAuth2.Scopes = []string{"openid", "profile", "email"}
		}
		if AppConfig.Auth.OAuth2.FieldMapping.Username == "" {
			AppConfig.Auth.OAuth2.FieldMapping.Username = "preferred_username"
		}
		if AppConfig.Auth.OAuth2.FieldMapping.Email == "" {
			AppConfig.Auth.OAuth2.FieldMapping.Email = "email"
		}
		if AppConfig.Auth.OAuth2.FieldMapping.Name == "" {
			AppConfig.Auth.OAuth2.FieldMapping.Name = "name"
		}
		if AppConfig.Auth.OAuth2.FieldMapping.EmployeeID == "" {
			AppConfig.Auth.OAuth2.FieldMapping.EmployeeID = "employee_id"
		}
		if AppConfig.Auth.OAuth2.FieldMapping.UniqueID == "" {
			AppConfig.Auth.OAuth2.FieldMapping.UniqueID = "unique_id"
		}
		if AppConfig.Auth.OAuth2.FieldMapping.EmployeeType == "" {
			AppConfig.Auth.OAuth2.FieldMapping.EmployeeType = "employee_type"
		}
		if AppConfig.Auth.OAuth2.RedirectURL == "" {
			AppConfig.Auth.OAuth2.RedirectURL = strings.TrimRight(AppConfig.Server.ExternalURL, "/") + "/api/oauth2/callback"
		}
	}

	if AppConfig.Gateways == nil {
		AppConfig.Gateways = make(map[string]GatewayItem)
	}
	if _, ok := AppConfig.Gateways["shield"]; !ok {
		shieldTargetURL := "http://127.0.0.1:8080"
		if len(AppConfig.Sync.Targets) > 0 {
			shieldTargetURL = AppConfig.Sync.Targets[0]
		}
		AppConfig.Gateways["shield"] = GatewayItem{URL: shieldTargetURL}
	}

	// 动态网关安全默认值（Q-1：生产环境默认 allow_dev_draft_proxy=false）
	if AppConfig.GatewaySecurity.DenyLoopbackForNonAdmin == nil {
		denyLoopback := true
		AppConfig.GatewaySecurity.DenyLoopbackForNonAdmin = &denyLoopback
	}
	if len(AppConfig.GatewaySecurity.AllowedSchemes) == 0 {
		AppConfig.GatewaySecurity.AllowedSchemes = []string{"http", "https"}
	}
	if len(AppConfig.GatewaySecurity.BlockedPorts) == 0 {
		AppConfig.GatewaySecurity.BlockedPorts = append([]int(nil), DefaultBlockedPorts...)
	}
}

var knownModules = map[string]ModuleMeta{
	"shield": {
		Key:           "shield",
		Path:          "/shield",
		Title:         "代码质量 (Code Shield)",
		Icon:          "Shield",
		Description:   "码盾守护代码质量与资产安全。支持自动化代码评审、敏感信息扫描、合规性审计等功能。",
		Order:         10,
		DefaultPinned: true,
	},
	"pipeline": {
		Key:           "pipeline",
		Path:          "/pipeline",
		Title:         "持续构建 (Code Pipeline)",
		Icon:          "Activity",
		Description:   "自动化持续构建与流水线管理。支持代码仓同步、流水线配置、多方案执行以及看板状态大屏呈现。",
		Order:         20,
		DefaultPinned: true,
	},
	"pdm": {
		Key:           "pdm",
		Path:          "/pdm",
		Title:         "产品数据管理 (PDM)",
		Icon:          "ClipboardList",
		Description:   "规范物理产品大类与设备ID档案。支持按规则下拉过滤、设备ID首字母/后缀拼合生成及资产数据导出。",
		Order:         30,
		DefaultPinned: true,
	},
	"gate": {
		Key:            "gate",
		Path:           "/gate",
		Title:          "AI 网关 (Code Gate)",
		Icon:           "Bot",
		Description:    "企业大模型统一接入网关，支持协议感知直通路由、Prompt KV Cache 亲和加速与 Credits 双周期算力治理。",
		SuperAdminOnly: true,
		Order:          40,
		DefaultPinned:  false,
	},
	"proto": {
		Key:           "proto",
		Path:          "/proto",
		Title:         "接口文稿 (Code Proto)",
		Icon:          "FileCode",
		Description:   "接口规范与协议文稿管理，支持在线编辑与协作沉淀。",
		Order:         50,
		DefaultPinned: false,
	},
}

func GetActiveModules() []ModuleMeta {
	modules := make([]ModuleMeta, 0, len(AppConfig.Gateways))
	for key, item := range AppConfig.Gateways {
		modules = append(modules, buildModuleMeta(key, item))
	}

	sort.SliceStable(modules, func(i, j int) bool {
		if modules[i].Order != modules[j].Order {
			return modules[i].Order < modules[j].Order
		}
		return modules[i].Key < modules[j].Key
	})

	return modules
}

// BuildModuleMeta 根据 gateway key 与 YAML 配置补全默认元数据，供基线种子导入与恢复基线复用。
func BuildModuleMeta(key string, item GatewayItem) ModuleMeta {
	return buildModuleMeta(key, item)
}

func buildModuleMeta(key string, item GatewayItem) ModuleMeta {
	meta := ModuleMeta{
		Key:   key,
		Path:  "/" + key,
		Entry: "/" + key + "/assets/remoteEntry.js",
		Order: 100,
	}
	known, isKnown := knownModules[key]
	if isKnown {
		meta.Title = known.Title
		meta.Icon = known.Icon
		meta.Description = known.Description
		meta.SuperAdminOnly = known.SuperAdminOnly
		meta.DefaultPinned = known.DefaultPinned
		if known.Order > 0 {
			meta.Order = known.Order
		}
	} else {
		meta.Title = strings.ToUpper(key[:1]) + key[1:]
		meta.Icon = "Layers"
		meta.Description = "微前端应用系统"
	}

	if item.Title != "" {
		meta.Title = item.Title
	}
	if item.Icon != "" {
		meta.Icon = item.Icon
	}
	if item.Description != "" {
		meta.Description = item.Description
	}
	if item.SuperAdminOnly {
		meta.SuperAdminOnly = true
	}
	if item.Order != 0 {
		meta.Order = item.Order
	}
	if item.DefaultPinned != nil {
		meta.DefaultPinned = *item.DefaultPinned
	}

	return meta
}
