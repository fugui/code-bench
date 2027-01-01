package handlers

import (
	"encoding/json"
	"io"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"code-bench/database"
	"code-bench/gateway"
	"code-bench/models"
	commonAudit "code-common/backend/audit"
	commonAuth "code-common/backend/auth"

	"github.com/gin-gonic/gin"
	"gorm.io/datatypes"
)

const (
	maxProbeBodyBytes = 64 * 1024
	probeHTTPTimeout  = 3 * time.Second
)

func uintToString(id uint) string {
	return strconv.FormatUint(uint64(id), 10)
}

func isPortalModuleAdmin(uc *commonAuth.UserContext) bool {
	if uc == nil {
		return false
	}
	for _, r := range uc.Roles {
		if r == commonAuth.RoleSuperAdmin || r == commonAuth.RoleBenchAdmin {
			return true
		}
	}
	return false
}

func isValidModuleStage(stage string) bool {
	switch stage {
	case models.ModuleStageDraft, models.ModuleStageBeta, models.ModuleStagePublished, models.ModuleStageDisabled:
		return true
	default:
		return false
	}
}

func isValidModuleVisibility(vis string) bool {
	switch vis {
	case models.ModuleVisibilityOwnerOnly, models.ModuleVisibilityWhitelist, models.ModuleVisibilityPublic:
		return true
	default:
		return false
	}
}

func marshalUintSlice(ids []uint) datatypes.JSON {
	clean := make([]uint, 0, len(ids))
	seen := make(map[uint]struct{}, len(ids))
	for _, id := range ids {
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		clean = append(clean, id)
	}
	b, _ := json.Marshal(clean)
	return datatypes.JSON(b)
}

func hasConfigBaseline(key string) bool {
	if models.AppConfig.Gateways == nil {
		return false
	}
	item, ok := models.AppConfig.Gateways[key]
	return ok && strings.TrimSpace(item.URL) != ""
}

type adminModuleDTO struct {
	models.PortalModule
	AllowedUserIDs []uint `json:"allowed_user_ids"`
	AllowedDeptIDs []uint `json:"allowed_dept_ids"`
	HasBaseline    bool   `json:"has_baseline"`
}

func toAdminModuleDTO(m *models.PortalModule) adminModuleDTO {
	return adminModuleDTO{
		PortalModule:   *m,
		AllowedUserIDs: m.GetAllowedUserIDs(),
		AllowedDeptIDs: m.GetAllowedDeptIDs(),
		HasBaseline:    hasConfigBaseline(m.Key),
	}
}

// ListAdminModules 获取管理端完整模块列表（含 url、白名单、来源、健康状态与 has_baseline 标识）。
// 管理员可查看全部；普通登录用户仅可通过 ?mine=true 查看本人创建的模块。
func ListAdminModules(c *gin.Context) {
	uc := commonAuth.GetUserContext(c)
	if uc == nil || uc.UserID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	isAdmin := isPortalModuleAdmin(uc)
	mineOnly := strings.EqualFold(c.Query("mine"), "true") || c.Query("mine") == "1"

	if !isAdmin && !mineOnly {
		c.JSON(http.StatusForbidden, gin.H{"error": "Admin privileges required"})
		return
	}

	query := database.DB.Model(&models.PortalModule{}).Preload("Owner")
	if mineOnly || !isAdmin {
		query = query.Where("owner_id = ?", uc.UserID)
	}

	if stage := strings.TrimSpace(c.Query("stage")); stage != "" && stage != "all" {
		query = query.Where("stage = ?", stage)
	}
	if source := strings.TrimSpace(c.Query("source")); source != "" && source != "all" {
		query = query.Where("source = ?", source)
	}
	if search := strings.TrimSpace(c.Query("search")); search != "" {
		like := "%" + search + "%"
		query = query.Where("key LIKE ? OR title LIKE ? OR description LIKE ? OR url LIKE ?", like, like, like, like)
	}

	var rows []models.PortalModule
	if err := query.Order("sort_order ASC, key ASC").Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to query portal modules"})
		return
	}

	items := make([]adminModuleDTO, 0, len(rows))
	for i := range rows {
		items = append(items, toAdminModuleDTO(&rows[i]))
	}

	c.JSON(http.StatusOK, gin.H{
		"items":                 items,
		"total":                 len(items),
		"allow_dev_draft_proxy": models.AppConfig.GatewaySecurity.AllowDevDraftProxy,
	})
}

type createModuleReq struct {
	Key            string `json:"key"`
	URL            string `json:"url"`
	Title          string `json:"title"`
	Icon           string `json:"icon"`
	Description    string `json:"description"`
	Order          *int   `json:"order"`
	DefaultPinned  bool   `json:"defaultPinned"`
	SuperAdminOnly bool   `json:"superAdminOnly"`
	Stage          string `json:"stage"`
	Visibility     string `json:"visibility"`
	AllowedUserIDs []uint `json:"allowed_user_ids"`
	AllowedDeptIDs []uint `json:"allowed_dept_ids"`
}

// CreateAdminModule 新增动态微应用模块（遵循 Q-1 生产草稿开关与 Q-4 全局唯一 key 约束）。
func CreateAdminModule(c *gin.Context) {
	uc := commonAuth.GetUserContext(c)
	if uc == nil || uc.UserID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	isAdmin := isPortalModuleAdmin(uc)
	if !isAdmin && !models.AppConfig.GatewaySecurity.AllowDevDraftProxy {
		c.JSON(http.StatusForbidden, gin.H{"error": "当前环境已关闭普通开发者服务端草稿代理，请使用前端开发者调试挂载（模式 2A）"})
		return
	}

	var req createModuleReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式非法: " + err.Error()})
		return
	}

	key := strings.TrimSpace(strings.ToLower(req.Key))
	if err := gateway.ValidateModuleKey(key); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	// Q-4：全局唯一性检查，严禁创建同名草稿
	var existCount int64
	if err := database.DB.Model(&models.PortalModule{}).Where("key = ?", key).Count(&existCount).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Database error checking module key"})
		return
	}
	if existCount > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "模块 key \"" + key + "\" 已存在；如需调试存量上线模块，请使用浏览器本地调试挂载（模式 2A）"})
		return
	}

	parsedURL, err := gateway.ValidateUpstreamURL(req.URL, models.AppConfig.GatewaySecurity, isAdmin)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	title := strings.TrimSpace(req.Title)
	if title == "" {
		title = strings.ToUpper(key[:1]) + key[1:]
	}
	icon := strings.TrimSpace(req.Icon)
	if icon == "" {
		icon = "Layers"
	}
	order := 100
	if req.Order != nil {
		order = *req.Order
	}

	stage := strings.TrimSpace(req.Stage)
	visibility := strings.TrimSpace(req.Visibility)
	superAdminOnly := req.SuperAdminOnly
	if !isAdmin {
		// 非管理员强制创建个人草稿
		stage = models.ModuleStageDraft
		visibility = models.ModuleVisibilityOwnerOnly
		superAdminOnly = false
	} else {
		if stage == "" {
			stage = models.ModuleStageDraft
		}
		if !isValidModuleStage(stage) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "非法的模块生命周期状态: " + stage})
			return
		}
		if visibility == "" {
			if stage == models.ModuleStagePublished {
				visibility = models.ModuleVisibilityPublic
			} else if stage == models.ModuleStageBeta {
				visibility = models.ModuleVisibilityWhitelist
			} else {
				visibility = models.ModuleVisibilityOwnerOnly
			}
		}
		if !isValidModuleVisibility(visibility) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "非法的可见性策略: " + visibility})
			return
		}
	}

	ownerID := uc.UserID
	mod := models.PortalModule{
		Key:            key,
		URL:            strings.TrimRight(parsedURL.String(), "/"),
		Title:          title,
		Icon:           icon,
		Description:    strings.TrimSpace(req.Description),
		SortOrder:      order,
		DefaultPinned:  req.DefaultPinned,
		SuperAdminOnly: superAdminOnly,
		Stage:          stage,
		Visibility:     visibility,
		AllowedUserIDs: marshalUintSlice(req.AllowedUserIDs),
		AllowedDeptIDs: marshalUintSlice(req.AllowedDeptIDs),
		OwnerID:        &ownerID,
		Source:         models.ModuleSourceUI,
	}

	if err := database.DB.Create(&mod).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "创建微应用模块失败: " + err.Error()})
		return
	}

	reloadGatewaySnapshot()

	commonAudit.SetAuditContext(
		c,
		"portal_module",
		"create",
		models.AuditLevelP1,
		"创建微应用模块: "+mod.Key+" ("+mod.Title+")",
		"portal_module",
		uintToString(mod.ID),
		mod.Key,
		nil,
		toAdminModuleDTO(&mod),
	)

	c.JSON(http.StatusCreated, toAdminModuleDTO(&mod))
}

type updateModuleReq struct {
	URL            *string `json:"url"`
	Title          *string `json:"title"`
	Icon           *string `json:"icon"`
	Description    *string `json:"description"`
	Order          *int    `json:"order"`
	DefaultPinned  *bool   `json:"defaultPinned"`
	SuperAdminOnly *bool   `json:"superAdminOnly"`
	Stage          *string `json:"stage"`
	Visibility     *string `json:"visibility"`
	AllowedUserIDs *[]uint `json:"allowed_user_ids"`
	AllowedDeptIDs *[]uint `json:"allowed_dept_ids"`
}

// UpdateAdminModule 编辑微应用模块配置（变更 URL 再次执行 SSRF 校验，严禁越权改 stage）。
func UpdateAdminModule(c *gin.Context) {
	uc := commonAuth.GetUserContext(c)
	if uc == nil || uc.UserID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "非法的模块 ID"})
		return
	}

	var mod models.PortalModule
	if err := database.DB.First(&mod, uint(id)).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "未找到目标模块"})
		return
	}

	isAdmin := isPortalModuleAdmin(uc)
	isOwner := mod.OwnerID != nil && *mod.OwnerID == uc.UserID
	if !isAdmin {
		if !models.AppConfig.GatewaySecurity.AllowDevDraftProxy || !isOwner || mod.Stage != models.ModuleStageDraft {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权编辑该模块"})
			return
		}
	}

	var req updateModuleReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式非法: " + err.Error()})
		return
	}

	before := toAdminModuleDTO(&mod)

	if req.URL != nil {
		parsedURL, urlErr := gateway.ValidateUpstreamURL(*req.URL, models.AppConfig.GatewaySecurity, isAdmin)
		if urlErr != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": urlErr.Error()})
			return
		}
		mod.URL = strings.TrimRight(parsedURL.String(), "/")
	}
	if req.Title != nil {
		t := strings.TrimSpace(*req.Title)
		if t == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "模块标题不能为空"})
			return
		}
		mod.Title = t
	}
	if req.Icon != nil {
		ic := strings.TrimSpace(*req.Icon)
		if ic != "" {
			mod.Icon = ic
		}
	}
	if req.Description != nil {
		mod.Description = strings.TrimSpace(*req.Description)
	}
	if req.Order != nil {
		mod.SortOrder = *req.Order
	}
	if req.DefaultPinned != nil {
		mod.DefaultPinned = *req.DefaultPinned
	}
	if req.AllowedUserIDs != nil {
		mod.AllowedUserIDs = marshalUintSlice(*req.AllowedUserIDs)
	}
	if req.AllowedDeptIDs != nil {
		mod.AllowedDeptIDs = marshalUintSlice(*req.AllowedDeptIDs)
	}

	if isAdmin {
		if req.SuperAdminOnly != nil {
			mod.SuperAdminOnly = *req.SuperAdminOnly
		}
		if req.Stage != nil {
			s := strings.TrimSpace(*req.Stage)
			if !isValidModuleStage(s) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "非法的模块状态: " + s})
				return
			}
			mod.Stage = s
		}
		if req.Visibility != nil {
			v := strings.TrimSpace(*req.Visibility)
			if !isValidModuleVisibility(v) {
				c.JSON(http.StatusBadRequest, gin.H{"error": "非法的可见性策略: " + v})
				return
			}
			mod.Visibility = v
		}
	} else {
		if req.Stage != nil && strings.TrimSpace(*req.Stage) != mod.Stage {
			c.JSON(http.StatusForbidden, gin.H{"error": "不允许通过编辑接口越权修改模块生命周期状态"})
			return
		}
		if req.Visibility != nil && strings.TrimSpace(*req.Visibility) != mod.Visibility {
			c.JSON(http.StatusForbidden, gin.H{"error": "非管理员无权修改模块可见性策略"})
			return
		}
		if req.SuperAdminOnly != nil && *req.SuperAdminOnly != mod.SuperAdminOnly {
			c.JSON(http.StatusForbidden, gin.H{"error": "非管理员无权修改 superAdminOnly 标记"})
			return
		}
	}

	if err := database.DB.Save(&mod).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "更新模块失败: " + err.Error()})
		return
	}

	reloadGatewaySnapshot()

	after := toAdminModuleDTO(&mod)
	commonAudit.SetAuditContext(
		c,
		"portal_module",
		"update",
		models.AuditLevelP1,
		"更新微应用模块: "+mod.Key+" ("+mod.Title+")",
		"portal_module",
		uintToString(mod.ID),
		mod.Key,
		before,
		after,
	)

	c.JSON(http.StatusOK, after)
}

type updateStageReq struct {
	Stage          string  `json:"stage"`
	Visibility     string  `json:"visibility"`
	AllowedUserIDs *[]uint `json:"allowed_user_ids"`
	AllowedDeptIDs *[]uint `json:"allowed_dept_ids"`
}

// UpdateAdminModuleStage 执行模块生命周期流转（draft -> beta -> published -> disabled）。
func UpdateAdminModuleStage(c *gin.Context) {
	uc := commonAuth.GetUserContext(c)
	if uc == nil || uc.UserID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "非法的模块 ID"})
		return
	}

	var mod models.PortalModule
	if err := database.DB.First(&mod, uint(id)).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "未找到目标模块"})
		return
	}

	var req updateStageReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式非法: " + err.Error()})
		return
	}

	targetStage := strings.TrimSpace(req.Stage)
	if !isValidModuleStage(targetStage) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "非法的目标状态: " + targetStage})
		return
	}

	isAdmin := isPortalModuleAdmin(uc)
	isOwner := mod.OwnerID != nil && *mod.OwnerID == uc.UserID

	if !isAdmin {
		// 仅管理员可发布上线或停用；草稿 Owner 仅在允许模式 2B 时可提交 draft -> beta（且禁止设为 public）
		allowOwnerSubmit := models.AppConfig.GatewaySecurity.AllowDevDraftProxy &&
			isOwner &&
			mod.Stage == models.ModuleStageDraft &&
			targetStage == models.ModuleStageBeta
		if !allowOwnerSubmit {
			c.JSON(http.StatusForbidden, gin.H{"error": "仅 bench_admin / super_admin 可执行该状态流转"})
			return
		}
		if req.Visibility == models.ModuleVisibilityPublic {
			c.JSON(http.StatusForbidden, gin.H{"error": "非管理员不可将灰度模块设为全员可见"})
			return
		}
	}

	before := toAdminModuleDTO(&mod)
	mod.Stage = targetStage

	targetVis := strings.TrimSpace(req.Visibility)
	if targetVis != "" {
		if !isValidModuleVisibility(targetVis) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "非法的可见性策略: " + targetVis})
			return
		}
		mod.Visibility = targetVis
	} else {
		switch targetStage {
		case models.ModuleStagePublished:
			mod.Visibility = models.ModuleVisibilityPublic
		case models.ModuleStageBeta:
			if mod.Visibility == models.ModuleVisibilityOwnerOnly {
				mod.Visibility = models.ModuleVisibilityWhitelist
			}
		case models.ModuleStageDraft:
			mod.Visibility = models.ModuleVisibilityOwnerOnly
		}
	}

	if req.AllowedUserIDs != nil {
		mod.AllowedUserIDs = marshalUintSlice(*req.AllowedUserIDs)
	}
	if req.AllowedDeptIDs != nil {
		mod.AllowedDeptIDs = marshalUintSlice(*req.AllowedDeptIDs)
	}

	if err := database.DB.Save(&mod).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "更新模块状态失败: " + err.Error()})
		return
	}

	reloadGatewaySnapshot()

	level := models.AuditLevelP1
	if targetStage == models.ModuleStagePublished || targetStage == models.ModuleStageDisabled {
		level = models.AuditLevelP0
	}
	after := toAdminModuleDTO(&mod)
	commonAudit.SetAuditContext(
		c,
		"portal_module",
		"stage_change",
		level,
		"微应用状态流转: "+mod.Key+" "+before.Stage+" -> "+mod.Stage,
		"portal_module",
		uintToString(mod.ID),
		mod.Key,
		before,
		after,
	)

	c.JSON(http.StatusOK, after)
}

// DeleteAdminModule 删除模块并即时从动态反代快照摘除。
func DeleteAdminModule(c *gin.Context) {
	uc := commonAuth.GetUserContext(c)
	if uc == nil || uc.UserID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "非法的模块 ID"})
		return
	}

	var mod models.PortalModule
	if err := database.DB.First(&mod, uint(id)).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "未找到目标模块"})
		return
	}

	isAdmin := isPortalModuleAdmin(uc)
	isOwner := mod.OwnerID != nil && *mod.OwnerID == uc.UserID
	if !isAdmin {
		if !models.AppConfig.GatewaySecurity.AllowDevDraftProxy || !isOwner || mod.Stage != models.ModuleStageDraft {
			c.JSON(http.StatusForbidden, gin.H{"error": "无权删除该模块"})
			return
		}
	}

	before := toAdminModuleDTO(&mod)
	if err := database.DB.Delete(&mod).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "删除模块失败: " + err.Error()})
		return
	}

	reloadGatewaySnapshot()

	commonAudit.SetAuditContext(
		c,
		"portal_module",
		"delete",
		models.AuditLevelP0,
		"删除微应用模块: "+mod.Key+" ("+mod.Title+")",
		"portal_module",
		uintToString(mod.ID),
		mod.Key,
		before,
		nil,
	)

	c.JSON(http.StatusOK, gin.H{"deleted": true, "id": mod.ID, "key": mod.Key})
}

// RestoreBaselineModule 遵循 Q-2 决议：显式将指定模块配置恢复为 config.yaml gateways 基线。
func RestoreBaselineModule(c *gin.Context) {
	uc := commonAuth.GetUserContext(c)
	if !isPortalModuleAdmin(uc) {
		c.JSON(http.StatusForbidden, gin.H{"error": "Admin privileges required"})
		return
	}
	id, err := strconv.ParseUint(c.Param("id"), 10, 64)
	if err != nil || id == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "非法的模块 ID"})
		return
	}

	var mod models.PortalModule
	if err := database.DB.First(&mod, uint(id)).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "未找到目标模块"})
		return
	}

	item, ok := models.AppConfig.Gateways[mod.Key]
	if !ok || strings.TrimSpace(item.URL) == "" {
		c.JSON(http.StatusNotFound, gin.H{"error": "config.yaml 中未找到模块 \"" + mod.Key + "\" 的基线配置"})
		return
	}

	before := toAdminModuleDTO(&mod)
	meta := models.BuildModuleMeta(mod.Key, item)
	mod.URL = strings.TrimRight(strings.TrimSpace(item.URL), "/")
	mod.Title = meta.Title
	mod.Icon = meta.Icon
	mod.Description = meta.Description
	mod.SortOrder = meta.Order
	mod.DefaultPinned = meta.DefaultPinned
	mod.SuperAdminOnly = meta.SuperAdminOnly
	mod.Stage = models.ModuleStagePublished
	mod.Visibility = models.ModuleVisibilityPublic
	mod.Source = models.ModuleSourceConfig

	if err := database.DB.Save(&mod).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "恢复基线失败: " + err.Error()})
		return
	}

	reloadGatewaySnapshot()

	after := toAdminModuleDTO(&mod)
	commonAudit.SetAuditContext(
		c,
		"portal_module",
		"restore_baseline",
		models.AuditLevelP0,
		"恢复微应用基线配置: "+mod.Key,
		"portal_module",
		uintToString(mod.ID),
		mod.Key,
		before,
		after,
	)

	c.JSON(http.StatusOK, after)
}

type probeModuleReq struct {
	ID         uint   `json:"id"`
	Key        string `json:"key"`
	URL        string `json:"url"`
	SaveResult bool   `json:"save_result"`
}

type probeCheckResult struct {
	URL         string `json:"url"`
	OK          bool   `json:"ok"`
	StatusCode  int    `json:"status_code,omitempty"`
	ContentType string `json:"content_type,omitempty"`
	CORSOrigin  string `json:"cors_origin,omitempty"`
	LatencyMS   int64  `json:"latency_ms"`
	Version     string `json:"version,omitempty"`
	Error       string `json:"error,omitempty"`
}

type probeResponse struct {
	OK          bool             `json:"ok"`
	Health      probeCheckResult `json:"health"`
	Version     probeCheckResult `json:"version"`
	RemoteEntry probeCheckResult `json:"remote_entry"`
	CheckedAt   time.Time        `json:"checked_at"`
	SaveError   string           `json:"save_error,omitempty"`
}

func truncateRunes(s string, maxRunes int) string {
	trimmed := strings.TrimSpace(s)
	if maxRunes <= 0 {
		return ""
	}
	runes := []rune(trimmed)
	if len(runes) > maxRunes {
		return string(runes[:maxRunes])
	}
	return trimmed
}

func readLimitedBody(r io.Reader) ([]byte, error) {
	return io.ReadAll(io.LimitReader(r, maxProbeBodyBytes))
}

func parseVersionFromJSON(body []byte) string {
	var m map[string]any
	if err := json.Unmarshal(body, &m); err != nil {
		return ""
	}
	for _, field := range []string{"full_version", "version"} {
		if v, ok := m[field].(string); ok && strings.TrimSpace(v) != "" {
			return strings.TrimSpace(v)
		}
	}
	return ""
}

// ProbeModule 对目标微应用并行探测 /api/health、/api/version 与 /<key>/assets/remoteEntry.js（含 CORS 校验）。
func ProbeModule(c *gin.Context) {
	uc := commonAuth.GetUserContext(c)
	if uc == nil || uc.UserID == 0 {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "Unauthorized"})
		return
	}
	isAdmin := isPortalModuleAdmin(uc)

	var req probeModuleReq
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数格式非法: " + err.Error()})
		return
	}

	var targetMod *models.PortalModule
	if req.ID > 0 {
		var found models.PortalModule
		if err := database.DB.First(&found, req.ID).Error; err != nil {
			c.JSON(http.StatusNotFound, gin.H{"error": "未找到目标模块"})
			return
		}
		targetMod = &found
		if !isAdmin {
			isOwner := found.OwnerID != nil && *found.OwnerID == uc.UserID
			if !isOwner {
				c.JSON(http.StatusForbidden, gin.H{"error": "无权探测他人模块"})
				return
			}
		}
		if strings.TrimSpace(req.Key) == "" {
			req.Key = found.Key
		}
		if strings.TrimSpace(req.URL) == "" {
			req.URL = found.URL
		}
	} else if !isAdmin && !models.AppConfig.GatewaySecurity.AllowDevDraftProxy {
		c.JSON(http.StatusForbidden, gin.H{"error": "Admin privileges required"})
		return
	}

	key := strings.TrimSpace(strings.ToLower(req.Key))
	if key == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "模块 key 不能为空"})
		return
	}

	parsedURL, err := gateway.ValidateUpstreamURL(req.URL, models.AppConfig.GatewaySecurity, isAdmin)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	baseURL := strings.TrimRight(parsedURL.String(), "/")
	client := gateway.NewSafeHTTPClient(models.AppConfig.GatewaySecurity, isAdmin, probeHTTPTimeout)

	var wg sync.WaitGroup
	var healthRes, versionRes, entryRes probeCheckResult
	wg.Add(3)

	go func() {
		defer wg.Done()
		target := baseURL + "/api/health"
		start := time.Now()
		resp, reqErr := client.Get(target)
		latency := time.Since(start).Milliseconds()
		healthRes = probeCheckResult{URL: target, LatencyMS: latency}
		if reqErr != nil {
			healthRes.Error = reqErr.Error()
			return
		}
		defer resp.Body.Close()
		body, _ := readLimitedBody(resp.Body)
		healthRes.StatusCode = resp.StatusCode
		healthRes.ContentType = resp.Header.Get("Content-Type")
		healthRes.CORSOrigin = resp.Header.Get("Access-Control-Allow-Origin")
		healthRes.Version = parseVersionFromJSON(body)
		healthRes.OK = resp.StatusCode >= 200 && resp.StatusCode < 300
		if !healthRes.OK {
			healthRes.Error = "HTTP " + strconv.Itoa(resp.StatusCode)
		}
	}()

	go func() {
		defer wg.Done()
		target := baseURL + "/api/version"
		start := time.Now()
		resp, reqErr := client.Get(target)
		latency := time.Since(start).Milliseconds()
		versionRes = probeCheckResult{URL: target, LatencyMS: latency}
		if reqErr != nil {
			versionRes.Error = reqErr.Error()
			return
		}
		defer resp.Body.Close()
		body, _ := readLimitedBody(resp.Body)
		versionRes.StatusCode = resp.StatusCode
		versionRes.ContentType = resp.Header.Get("Content-Type")
		versionRes.CORSOrigin = resp.Header.Get("Access-Control-Allow-Origin")
		versionRes.Version = parseVersionFromJSON(body)
		versionRes.OK = resp.StatusCode >= 200 && resp.StatusCode < 300
		if !versionRes.OK {
			versionRes.Error = "HTTP " + strconv.Itoa(resp.StatusCode)
		}
	}()

	go func() {
		defer wg.Done()
		target := baseURL + "/" + key + "/assets/remoteEntry.js"
		start := time.Now()
		httpReq, _ := http.NewRequest(http.MethodGet, target, nil)
		if origin := c.GetHeader("Origin"); origin != "" {
			httpReq.Header.Set("Origin", origin)
		}
		resp, reqErr := client.Do(httpReq)
		latency := time.Since(start).Milliseconds()
		entryRes = probeCheckResult{URL: target, LatencyMS: latency}
		if reqErr != nil {
			entryRes.Error = reqErr.Error()
			return
		}
		defer resp.Body.Close()
		_, _ = readLimitedBody(resp.Body)
		ct := resp.Header.Get("Content-Type")
		cors := resp.Header.Get("Access-Control-Allow-Origin")
		entryRes.StatusCode = resp.StatusCode
		entryRes.ContentType = ct
		entryRes.CORSOrigin = cors
		isJS := strings.Contains(strings.ToLower(ct), "javascript") || strings.Contains(strings.ToLower(ct), "ecmascript")
		entryRes.OK = resp.StatusCode >= 200 && resp.StatusCode < 300 && isJS
		if resp.StatusCode < 200 || resp.StatusCode >= 300 {
			entryRes.Error = "HTTP " + strconv.Itoa(resp.StatusCode)
		} else if !isJS {
			entryRes.Error = "响应 Content-Type 非 JavaScript (" + ct + ")"
		}
	}()

	wg.Wait()

	checkedAt := time.Now()
	overallOK := healthRes.OK && entryRes.OK
	var saveErrMsg string

	if req.SaveResult && targetMod != nil {
		status := "unhealthy"
		if overallOK {
			status = "healthy"
		}
		ver := versionRes.Version
		if ver == "" {
			ver = healthRes.Version
		}
		ver = truncateRunes(ver, models.MaxLastHealthVersionLen)
		updates := map[string]any{
			"last_health_status":  status,
			"last_health_version": ver,
			"last_checked_at":     &checkedAt,
		}
		if err := database.DB.Model(targetMod).Updates(updates).Error; err != nil {
			log.Printf("[PortalModules] Failed to persist probe result for module %s (id=%d): %v", targetMod.Key, targetMod.ID, err)
			saveErrMsg = err.Error()
		}
	}

	c.JSON(http.StatusOK, probeResponse{
		OK:          overallOK,
		Health:      healthRes,
		Version:     versionRes,
		RemoteEntry: entryRes,
		CheckedAt:   checkedAt,
		SaveError:   saveErrMsg,
	})
}
