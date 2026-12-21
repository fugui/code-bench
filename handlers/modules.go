package handlers

import (
	"log"
	"net/http"
	"strings"

	"code-bench/database"
	"code-bench/gateway"
	"code-bench/models"
	commonAuth "code-common/backend/auth"
	"code-common/backend/depttree"

	"github.com/gin-gonic/gin"
)

var activeGatewayRouter *gateway.Router

// SetGatewayRouter 注入全局无锁动态反向代理路由器，供模块管理写操作热更新快照。
func SetGatewayRouter(r *gateway.Router) {
	activeGatewayRouter = r
}

func reloadGatewaySnapshot() {
	if activeGatewayRouter == nil || database.DB == nil {
		return
	}
	if err := activeGatewayRouter.ReloadFromDB(database.DB); err != nil {
		log.Printf("[Modules] Failed to reload dynamic gateway snapshot: %v", err)
	}
}

type optionalViewer struct {
	user         *models.User
	userID       uint
	roles        []string
	isSuperAdmin bool
	isBenchAdmin bool
}

func resolveOptionalViewer(c *gin.Context) *optionalViewer {
	token := commonAuth.ExtractToken(c)
	if token == "" {
		return nil
	}
	claims, err := commonAuth.ParseToken(token, models.AppConfig.Auth.JWTSecret)
	if err != nil || claims == nil || claims.UserID == 0 {
		return nil
	}

	viewer := &optionalViewer{
		userID: claims.UserID,
		roles:  claims.Roles,
	}

	if database.DB != nil {
		var u models.User
		if err := database.DB.Preload("Department").First(&u, claims.UserID).Error; err == nil {
			if !u.IsActive {
				return nil
			}
			viewer.user = &u
			viewer.userID = u.ID
			viewer.roles = u.GetRoles()
		}
	}

	for _, r := range viewer.roles {
		if r == commonAuth.RoleSuperAdmin {
			viewer.isSuperAdmin = true
		}
		if r == commonAuth.RoleBenchAdmin {
			viewer.isBenchAdmin = true
		}
	}
	if viewer.user != nil && viewer.user.IsSuperAdmin() {
		viewer.isSuperAdmin = true
	}
	return viewer
}

func containsUint(slice []uint, target uint) bool {
	for _, v := range slice {
		if v == target {
			return true
		}
	}
	return false
}

// isModuleInWhitelist 检查用户是否命中模块的用户白名单或部门（含子树）白名单。
func isModuleInWhitelist(mod *models.PortalModule, viewer *optionalViewer, subtreeCache map[uint][]uint) bool {
	if viewer == nil {
		return false
	}
	if containsUint(mod.GetAllowedUserIDs(), viewer.userID) {
		return true
	}
	allowedDepts := mod.GetAllowedDeptIDs()
	if len(allowedDepts) == 0 || viewer.user == nil {
		return false
	}

	// 优先使用 user.IDPath / department.IDPath 做子树前缀匹配
	idPath := strings.TrimSpace(viewer.user.IDPath)
	if idPath == "" && viewer.user.Department != nil {
		idPath = strings.TrimSpace(viewer.user.Department.IDPath)
	}
	if idPath != "" {
		if !strings.HasPrefix(idPath, "/") {
			idPath = "/" + idPath
		}
		if !strings.HasSuffix(idPath, "/") {
			idPath += "/"
		}
		for _, deptID := range allowedDepts {
			needle := "/" + uintToString(deptID) + "/"
			if strings.Contains(idPath, needle) {
				return true
			}
		}
	}

	// 回退：使用 depttree.ResolveSubtreeIDsMulti 解析部门子树 ID
	if viewer.user.DepartmentID == nil || *viewer.user.DepartmentID == 0 || database.DB == nil {
		return false
	}
	userDeptID := *viewer.user.DepartmentID
	for _, deptID := range allowedDepts {
		subIDs, cached := subtreeCache[deptID]
		if !cached {
			resolved, err := depttree.ResolveSubtreeIDsMulti(database.DB, []uint{deptID})
			if err != nil {
				continue
			}
			subIDs = resolved
			subtreeCache[deptID] = subIDs
		}
		if containsUint(subIDs, userDeptID) {
			return true
		}
	}
	return false
}

func isModuleVisibleToViewer(mod *models.PortalModule, viewer *optionalViewer, subtreeCache map[uint][]uint) bool {
	if mod.Stage == models.ModuleStageDisabled {
		return false
	}

	// 匿名态仅可见 published + public + 非 super_admin_only 模块
	if viewer == nil {
		return mod.Stage == models.ModuleStagePublished &&
			mod.Visibility == models.ModuleVisibilityPublic &&
			!mod.SuperAdminOnly
	}

	isOwner := mod.OwnerID != nil && *mod.OwnerID == viewer.userID
	if mod.SuperAdminOnly && !viewer.isSuperAdmin {
		return false
	}

	switch mod.Stage {
	case models.ModuleStagePublished:
		if mod.Visibility == models.ModuleVisibilityPublic {
			return true
		}
		if viewer.isSuperAdmin || viewer.isBenchAdmin || isOwner {
			return true
		}
		if mod.Visibility == models.ModuleVisibilityWhitelist {
			return isModuleInWhitelist(mod, viewer, subtreeCache)
		}
		return false

	case models.ModuleStageBeta:
		if viewer.isSuperAdmin || viewer.isBenchAdmin || isOwner {
			return true
		}
		if mod.Visibility == models.ModuleVisibilityPublic {
			return true
		}
		if mod.Visibility == models.ModuleVisibilityWhitelist {
			return isModuleInWhitelist(mod, viewer, subtreeCache)
		}
		return false

	case models.ModuleStageDraft:
		// ADR-04 4.4.1：个人工作台默认仅向 Owner 展示自己的草稿（管理员在 /admin/modules 后台查看全部草稿）
		return isOwner

	default:
		return false
	}
}

// GetModules 返回当前请求者可见的微前端模块列表（支持可选 JWT，严禁泄露上游内网 url）。
func GetModules(c *gin.Context) {
	if database.DB == nil {
		modules := models.GetActiveModules()
		c.JSON(http.StatusOK, gin.H{"modules": modules})
		return
	}

	viewer := resolveOptionalViewer(c)
	var rows []models.PortalModule
	if err := database.DB.Where("stage <> ?", models.ModuleStageDisabled).
		Order("sort_order ASC, key ASC").
		Find(&rows).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load portal modules"})
		return
	}

	subtreeCache := make(map[uint][]uint)
	result := make([]models.ModuleMeta, 0, len(rows))
	for i := range rows {
		mod := &rows[i]
		if !isModuleVisibleToViewer(mod, viewer, subtreeCache) {
			continue
		}
		isOwner := viewer != nil && mod.OwnerID != nil && *mod.OwnerID == viewer.userID
		result = append(result, mod.ToModuleMeta(isOwner))
	}

	c.JSON(http.StatusOK, gin.H{
		"modules": result,
	})
}
