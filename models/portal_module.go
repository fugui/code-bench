package models

import (
	"encoding/json"
	"time"

	"gorm.io/datatypes"
)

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

	MaxLastHealthVersionLen = 255 // last_health_version 列宽上限（兼容 -dirty 与完整构建指纹）
)

// PortalModule 是微前端动态模块注册表模型（portal_modules）。
// 禁止使用 PostgreSQL 专属 GORM tag，以确保 SQLite 单测隔离库兼容。
type PortalModule struct {
	ID                uint           `gorm:"primaryKey" json:"id"`
	Key               string         `gorm:"size:32;uniqueIndex;not null" json:"key"` // 全局唯一路由标识（Q-4 已定稿：严禁创建同名草稿）
	URL               string         `gorm:"size:512;not null" json:"url"`            // 上游基准地址，如 http://127.0.0.1:8090
	Title             string         `gorm:"size:128;not null" json:"title"`
	Icon              string         `gorm:"size:64;default:'Layers'" json:"icon"`
	Description       string         `gorm:"type:text;default:''" json:"description"`
	SortOrder         int            `gorm:"default:100" json:"order"`
	DefaultPinned     bool           `gorm:"default:false" json:"defaultPinned"`
	SuperAdminOnly    bool           `gorm:"default:false" json:"superAdminOnly"`
	Stage             string         `gorm:"size:20;default:'draft';index;not null" json:"stage"`
	Visibility        string         `gorm:"size:20;default:'owner_only';index;not null" json:"visibility"`
	AllowedUserIDs    datatypes.JSON `json:"allowed_user_ids,omitempty"` // []uint 白名单用户 ID
	AllowedDeptIDs    datatypes.JSON `json:"allowed_dept_ids,omitempty"` // []uint 白名单部门 ID（匹配部门子树）
	OwnerID           *uint          `gorm:"index" json:"owner_id,omitempty"`
	Owner             *User          `gorm:"foreignKey:OwnerID" json:"owner,omitempty"`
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

func (m *PortalModule) GetAllowedUserIDs() []uint {
	var ids []uint
	if len(m.AllowedUserIDs) > 0 {
		_ = json.Unmarshal(m.AllowedUserIDs, &ids)
	}
	return ids
}

func (m *PortalModule) GetAllowedDeptIDs() []uint {
	var ids []uint
	if len(m.AllowedDeptIDs) > 0 {
		_ = json.Unmarshal(m.AllowedDeptIDs, &ids)
	}
	return ids
}

// ToModuleMeta 将持久化记录转换为对外脱敏 DTO，严禁暴露上游内网 URL。
func (m *PortalModule) ToModuleMeta(isOwner bool) ModuleMeta {
	return ModuleMeta{
		Key:               m.Key,
		Path:              "/" + m.Key,
		Entry:             "/" + m.Key + "/assets/remoteEntry.js",
		Title:             m.Title,
		Icon:              m.Icon,
		Description:       m.Description,
		SuperAdminOnly:    m.SuperAdminOnly,
		Order:             m.SortOrder,
		DefaultPinned:     m.DefaultPinned,
		Stage:             m.Stage,
		Visibility:        m.Visibility,
		IsOwner:           isOwner,
		LastHealthStatus:  m.LastHealthStatus,
		LastHealthVersion: m.LastHealthVersion,
	}
}
