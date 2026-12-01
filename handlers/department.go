package handlers

import (
	"bytes"
	commonAudit "code-common/backend/audit"
	"code-common/backend/depttree"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"net/http"
	"strconv"
	"strings"
	"unicode/utf8"

	"code-bench/database"
	"code-bench/models"

	"github.com/gin-gonic/gin"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
	"gorm.io/gorm"
)

var (
	// ErrAmbiguousDepartment 表示存在多个同名部门且未提供完整路径或 ID 消歧。
	ErrAmbiguousDepartment = errors.New("存在多个同名部门，请提供完整部门路径或部门 ID")
)

func deptDisplayPath(d *models.Department) string {
	if d == nil {
		return ""
	}
	if strings.TrimSpace(d.DeptPath) != "" {
		return d.DeptPath
	}
	return d.Name
}

// resolveDepartmentByNameOrPath 优先按完整 dept_path 精确匹配，其次按唯一 name 匹配；
// 同名命中多条时返回 ErrAmbiguousDepartment，未命中返回 gorm.ErrRecordNotFound。
func resolveDepartmentByNameOrPath(db *gorm.DB, input string) (*models.Department, error) {
	trimmed := strings.TrimSpace(input)
	if trimmed == "" {
		return nil, gorm.ErrRecordNotFound
	}

	var byPath models.Department
	if err := db.Where("dept_path = ?", trimmed).First(&byPath).Error; err == nil {
		return &byPath, nil
	} else if !errors.Is(err, gorm.ErrRecordNotFound) {
		return nil, err
	}

	var matches []models.Department
	if err := db.Where("name = ?", trimmed).Find(&matches).Error; err != nil {
		return nil, err
	}
	if len(matches) == 1 {
		return &matches[0], nil
	}
	if len(matches) > 1 {
		return nil, ErrAmbiguousDepartment
	}
	return nil, gorm.ErrRecordNotFound
}

// ensureDepartmentPathTx 按 "/" 分割的部门路径逐级查找或创建本地部门，并维护 parent_id / level / id_path / dept_path。
func ensureDepartmentPathTx(tx *gorm.DB, pathOrName string, leaderID *uint) (*models.Department, error) {
	rawParts := strings.Split(pathOrName, "/")
	parts := make([]string, 0, len(rawParts))
	for _, p := range rawParts {
		clean := strings.TrimSpace(p)
		if clean != "" {
			parts = append(parts, clean)
		}
	}
	if len(parts) == 0 {
		return nil, errors.New("部门名称不能为空")
	}

	var parentID *uint
	parentIDPath := ""
	parentDeptPath := ""
	var leaf *models.Department
	multiTier := len(parts) > 1

	for idx, seg := range parts {
		parentVal := uint(0)
		if parentID != nil {
			parentVal = *parentID
		}
		var dept models.Department
		err := tx.Where("COALESCE(parent_id, 0) = ? AND name = ?", parentVal, seg).First(&dept).Error
		if err != nil {
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, err
			}
			level := 0
			if multiTier {
				level = idx + 1
			}
			dept = models.Department{
				Name:     seg,
				ParentID: parentID,
				Level:    level,
			}
			_ = tx.SavePoint("sp_local_dept").Error
			if cErr := tx.Create(&dept).Error; cErr != nil {
				_ = tx.RollbackTo("sp_local_dept").Error
				if rErr := tx.Where("COALESCE(parent_id, 0) = ? AND name = ?", parentVal, seg).First(&dept).Error; rErr != nil {
					return nil, cErr
				}
			} else {
				idPath := depttree.BuildIDPath(parentIDPath, dept.ID)
				deptPath := depttree.BuildDeptPath(parentDeptPath, seg)
				if uErr := tx.Model(&models.Department{}).Where("id = ?", dept.ID).Updates(map[string]interface{}{
					"id_path":   idPath,
					"dept_path": deptPath,
				}).Error; uErr != nil {
					return nil, uErr
				}
				dept.IDPath = idPath
				dept.DeptPath = deptPath
			}
		} else {
			expectedIDPath := depttree.BuildIDPath(parentIDPath, dept.ID)
			expectedDeptPath := depttree.BuildDeptPath(parentDeptPath, dept.Name)
			if dept.IDPath == "" || dept.DeptPath == "" {
				if dept.IDPath == "" {
					dept.IDPath = expectedIDPath
				}
				if dept.DeptPath == "" {
					dept.DeptPath = expectedDeptPath
				}
				_ = tx.Model(&models.Department{}).Where("id = ?", dept.ID).Updates(map[string]interface{}{
					"id_path":   dept.IDPath,
					"dept_path": dept.DeptPath,
				}).Error
			}
		}

		idCopy := dept.ID
		parentID = &idCopy
		parentIDPath = dept.IDPath
		parentDeptPath = dept.DeptPath
		deptCopy := dept
		leaf = &deptCopy
	}

	if leaderID != nil && leaf != nil {
		if err := tx.Model(&models.Department{}).Where("id = ?", leaf.ID).Update("leader_id", leaderID).Error; err != nil {
			return nil, err
		}
		leaf.LeaderID = leaderID
	}
	return leaf, nil
}

func GetDepartments(c *gin.Context) {
	var depts []models.Department
	if err := database.DB.Preload("Leader").Order("level ASC, id ASC").Find(&depts).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	type deptCountRow struct {
		DepartmentID uint  `gorm:"column:department_id"`
		Cnt          int64 `gorm:"column:cnt"`
	}

	directUsers := make(map[uint]int64, len(depts))
	var userRows []deptCountRow
	if err := database.DB.Model(&models.User{}).
		Select("department_id, COUNT(*) AS cnt").
		Where("department_id IS NOT NULL").
		Group("department_id").
		Scan(&userRows).Error; err == nil {
		for _, row := range userRows {
			directUsers[row.DepartmentID] = row.Cnt
		}
	}

	directRepos := make(map[uint]int64, len(depts))
	var repoRows []deptCountRow
	if err := database.DB.Model(&models.Repository{}).
		Select("department_id, COUNT(*) AS cnt").
		Where("department_id IS NOT NULL").
		Group("department_id").
		Scan(&repoRows).Error; err == nil {
		for _, row := range repoRows {
			directRepos[row.DepartmentID] = row.Cnt
		}
	}

	depttree.RollupCounts(depts, directUsers, directRepos)
	c.JSON(http.StatusOK, depts)
}

func CreateDepartment(c *gin.Context) {
	var req struct {
		Name     string `json:"name" binding:"required"`
		ParentID *uint  `json:"parent_id"`
		LeaderID *uint  `json:"leader_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	name := strings.TrimSpace(req.Name)
	if name == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "部门名称不能为空"})
		return
	}

	var parent *models.Department
	parentVal := uint(0)
	var parentIDPtr *uint
	parentIDPath := ""
	parentDeptPath := ""
	level := 0

	if req.ParentID != nil && *req.ParentID > 0 {
		var p models.Department
		if err := database.DB.First(&p, *req.ParentID).Error; err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "上级部门不存在"})
			return
		}
		parent = &p
		if parent.CollapseChildren {
			c.JSON(http.StatusBadRequest, gin.H{"error": "目标上级部门已开启「归并下级」，请先取消归并后再添加子部门"})
			return
		}
		parentVal = p.ID
		parentIDPtr = &p.ID
		parentIDPath = p.IDPath
		parentDeptPath = deptDisplayPath(&p)
		if p.Level > 0 {
			level = p.Level + 1
		}
	}

	var dupCount int64
	database.DB.Model(&models.Department{}).
		Where("COALESCE(parent_id, 0) = ? AND name = ?", parentVal, name).
		Count(&dupCount)
	if dupCount > 0 {
		c.JSON(http.StatusConflict, gin.H{"error": "同级目录下已存在同名部门"})
		return
	}

	dept := models.Department{
		Name:     name,
		ParentID: parentIDPtr,
		Level:    level,
		LeaderID: req.LeaderID,
	}
	if err := database.DB.Transaction(func(tx *gorm.DB) error {
		if err := tx.Create(&dept).Error; err != nil {
			return err
		}
		dept.IDPath = depttree.BuildIDPath(parentIDPath, dept.ID)
		dept.DeptPath = depttree.BuildDeptPath(parentDeptPath, dept.Name)
		if parent != nil && parent.IDPath == "" {
			// 兼容父节点尚未补全 id_path 的旧数据
			dept.IDPath = depttree.BuildIDPath(depttree.BuildIDPath("", parent.ID), dept.ID)
		}
		return tx.Model(&models.Department{}).Where("id = ?", dept.ID).Updates(map[string]interface{}{
			"id_path":   dept.IDPath,
			"dept_path": dept.DeptPath,
		}).Error
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	commonAudit.SetAuditContext(c, "department", "create", models.AuditLevelP1,
		fmt.Sprintf("创建了部门: %s", deptDisplayPath(&dept)),
		"department", fmt.Sprintf("%d", dept.ID), dept.Name,
		nil, dept)

	c.JSON(http.StatusCreated, dept)
}

func UpdateDepartment(c *gin.Context) {
	id := c.Param("id")
	var req struct {
		Name     string `json:"name"`
		ParentID *uint  `json:"parent_id"`
		LeaderID *uint  `json:"leader_id"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var dept models.Department
	if err := database.DB.First(&dept, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Department not found"})
		return
	}

	oldDept := dept
	newName := strings.TrimSpace(req.Name)
	var targetParentID *uint = dept.ParentID
	parentChanged := false
	if req.ParentID != nil {
		if *req.ParentID == 0 {
			targetParentID = nil
		} else {
			p := *req.ParentID
			targetParentID = &p
		}
		parentChanged = !equalUintPtr(targetParentID, dept.ParentID)
	}

	if dept.ExtSource == "idata" {
		if (newName != "" && newName != dept.Name) || parentChanged {
			c.JSON(http.StatusBadRequest, gin.H{"error": "iData 自动同步部门不允许修改名称或上级部门，仅允许应急调整负责人"})
			return
		}
	}

	if newName != "" {
		dept.Name = newName
	}

	parentIDPath := ""
	parentDeptPath := ""
	if targetParentID != nil && *targetParentID > 0 {
		if *targetParentID == dept.ID {
			c.JSON(http.StatusBadRequest, gin.H{"error": "上级部门不能设为自身"})
			return
		}
		subIDs, err := depttree.ResolveSubtreeIDs(database.DB, dept.ID)
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "校验部门树环路失败"})
			return
		}
		for _, sid := range subIDs {
			if sid == *targetParentID {
				c.JSON(http.StatusBadRequest, gin.H{"error": "不能将部门移动到自身或下级子部门下"})
				return
			}
		}
		var parent models.Department
		if err := database.DB.First(&parent, *targetParentID).Error; err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "目标上级部门不存在"})
			return
		}
		if parent.CollapseChildren {
			c.JSON(http.StatusBadRequest, gin.H{"error": "目标上级部门已开启「归并下级」，请先取消归并后再移入子部门"})
			return
		}
		parentIDPath = parent.IDPath
		if parentIDPath == "" {
			parentIDPath = depttree.BuildIDPath("", parent.ID)
		}
		parentDeptPath = deptDisplayPath(&parent)
		if parent.Level > 0 {
			dept.Level = parent.Level + 1
		}
	} else if parentChanged {
		dept.Level = 0
	}
	dept.ParentID = targetParentID

	if req.LeaderID != nil {
		if *req.LeaderID == 0 {
			dept.LeaderID = nil
		} else {
			dept.LeaderID = req.LeaderID
		}
	}

	if err := database.DB.Transaction(func(tx *gorm.DB) error {
		oldIDPath := dept.IDPath
		if dept.ExtSource != "idata" || parentChanged || newName != "" || dept.IDPath == "" || dept.DeptPath == "" {
			dept.IDPath = depttree.BuildIDPath(parentIDPath, dept.ID)
			dept.DeptPath = depttree.BuildDeptPath(parentDeptPath, dept.Name)
		}
		if err := tx.Save(&dept).Error; err != nil {
			return err
		}
		if (newName != "" && newName != oldDept.Name) || parentChanged || oldIDPath != dept.IDPath || oldDept.DeptPath != dept.DeptPath {
			return cascadeRefreshSubtreePathsTx(tx, &dept, oldIDPath)
		}
		return nil
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update department: " + err.Error()})
		return
	}

	commonAudit.SetAuditContext(c, "department", "update", models.AuditLevelP1,
		fmt.Sprintf("修改了部门: %s", deptDisplayPath(&dept)),
		"department", fmt.Sprintf("%d", dept.ID), dept.Name,
		oldDept, dept)

	c.JSON(http.StatusOK, dept)
}

func DeleteDepartment(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID format"})
		return
	}

	var dept models.Department
	if err := database.DB.First(&dept, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "部门不存在"})
		return
	}

	var childCount int64
	database.DB.Model(&models.Department{}).Where("parent_id = ?", dept.ID).Count(&childCount)
	if childCount > 0 {
		c.JSON(http.StatusConflict, gin.H{
			"error": fmt.Sprintf("该部门下仍有 %d 个子部门，请先移除或调整子部门后再删除。", childCount),
		})
		return
	}

	var repoCount int64
	database.DB.Model(&models.Repository{}).Where("department_id = ?", dept.ID).Count(&repoCount)
	if repoCount > 0 {
		c.JSON(http.StatusConflict, gin.H{
			"error": fmt.Sprintf("该部门下仍有 %d 个代码仓，请先移除或转移后再删除部门。", repoCount),
		})
		return
	}

	var userCount int64
	database.DB.Model(&models.User{}).Where("department_id = ?", dept.ID).Count(&userCount)
	if userCount > 0 {
		c.JSON(http.StatusConflict, gin.H{
			"error": fmt.Sprintf("该部门下仍有 %d 名人员，请先移除或转移后再删除部门。", userCount),
		})
		return
	}

	if err := checkCrossModuleDepartmentReferences(database.DB, dept.ID); err != nil {
		c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
		return
	}

	if err := database.DB.Delete(&dept).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "删除部门失败"})
		return
	}

	commonAudit.SetAuditContext(c, "department", "delete", models.AuditLevelP1,
		fmt.Sprintf("删除了部门: %s", deptDisplayPath(&dept)),
		"department", fmt.Sprintf("%d", dept.ID), dept.Name,
		dept, nil)

	c.JSON(http.StatusOK, gin.H{"message": "部门已删除"})
}

func checkCrossModuleDepartmentReferences(db *gorm.DB, deptID uint) error {
	if db.Migrator().HasTable("managed_repositories") {
		var managedRepoCount int64
		if err := db.Table("managed_repositories").Where("department_id = ?", deptID).Count(&managedRepoCount).Error; err != nil {
			return fmt.Errorf("检查托管代码仓引用失败: %w", err)
		}
		if managedRepoCount > 0 {
			return fmt.Errorf("该部门下仍有 %d 个持续构建托管代码仓，请先转移后再删除部门。", managedRepoCount)
		}
	}

	if db.Migrator().HasTable("managed_repo_approvals") {
		var approvalCount int64
		if err := db.Table("managed_repo_approvals").Where("department_id = ?", deptID).Count(&approvalCount).Error; err != nil {
			return fmt.Errorf("检查托管仓审批引用失败: %w", err)
		}
		if approvalCount > 0 {
			return fmt.Errorf("该部门下仍有 %d 条托管仓审批记录，请先处理后再删除部门。", approvalCount)
		}
	}

	if db.Migrator().HasTable("schedule_configs") {
		type scheduleTargetRow struct {
			ID           uint   `gorm:"column:id"`
			TargetValues string `gorm:"column:target_values"`
		}
		var rows []scheduleTargetRow
		if err := db.Table("schedule_configs").
			Select("id, target_values").
			Where("target_mode = ?", "team").
			Scan(&rows).Error; err != nil {
			return fmt.Errorf("检查定时扫描配置引用失败: %w", err)
		}
		refCount := 0
		for _, row := range rows {
			ids, ok := parseScheduleTargetIDs(row.TargetValues)
			if !ok {
				continue
			}
			for _, tid := range ids {
				if tid == deptID {
					refCount++
					break
				}
			}
		}
		if refCount > 0 {
			return fmt.Errorf("该部门仍被 %d 条定时扫描配置引用，请先调整配置后再删除部门。", refCount)
		}
	}
	return nil
}

func parseScheduleTargetIDs(raw string) ([]uint, bool) {
	trimmed := strings.TrimSpace(raw)
	if trimmed == "" || trimmed == "null" {
		return nil, false
	}
	var numIDs []uint
	if err := json.Unmarshal([]byte(trimmed), &numIDs); err == nil {
		return numIDs, true
	}
	var strIDs []string
	if err := json.Unmarshal([]byte(trimmed), &strIDs); err == nil {
		out := make([]uint, 0, len(strIDs))
		for _, s := range strIDs {
			v, convErr := strconv.ParseUint(strings.TrimSpace(s), 10, 64)
			if convErr == nil && v > 0 {
				out = append(out, uint(v))
			}
		}
		return out, true
	}
	return nil, false
}

func rewriteScheduleTargetIDs(raw string, descendantSet map[uint]bool, targetID uint) (string, bool) {
	ids, ok := parseScheduleTargetIDs(raw)
	if !ok || len(ids) == 0 || len(descendantSet) == 0 {
		return raw, false
	}
	changed := false
	seen := make(map[uint]struct{}, len(ids))
	out := make([]uint, 0, len(ids))
	for _, id := range ids {
		mapped := id
		if descendantSet[id] {
			mapped = targetID
			changed = true
		}
		if _, exists := seen[mapped]; exists {
			continue
		}
		seen[mapped] = struct{}{}
		out = append(out, mapped)
	}
	if !changed {
		return raw, false
	}
	encoded, err := json.Marshal(out)
	if err != nil {
		return raw, false
	}
	return string(encoded), true
}

// CollapseDepartment 开启或关闭部门「归并下级」模式：
// 开启时将全部后代部门的用户、代码仓及跨模块关联迁移至当前节点并清理后代部门；
// 关闭后恢复按 iData 链路自动展开子部门的能力。
func CollapseDepartment(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID format"})
		return
	}

	var req struct {
		CollapseChildren bool `json:"collapse_children"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	var dept models.Department
	if err := database.DB.First(&dept, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "部门不存在"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "查询部门失败"})
		return
	}

	oldDept := dept
	if !req.CollapseChildren {
		if err := database.DB.Model(&models.Department{}).Where("id = ?", dept.ID).
			Update("collapse_children", false).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "取消归并失败: " + err.Error()})
			return
		}
		dept.CollapseChildren = false
		commonAudit.SetAuditContext(c, "department", "uncollapse", models.AuditLevelP1,
			fmt.Sprintf("取消了部门 [%s] 的下级归并设置", deptDisplayPath(&dept)),
			"department", fmt.Sprintf("%d", dept.ID), dept.Name,
			oldDept, dept)
		c.JSON(http.StatusOK, gin.H{
			"department":          dept,
			"merged_departments":  0,
			"moved_users":         0,
			"moved_repos":         0,
		})
		return
	}

	subIDs, err := depttree.ResolveSubtreeIDs(database.DB, dept.ID)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "解析下级部门树失败: " + err.Error()})
		return
	}

	descendantIDs := make([]uint, 0, len(subIDs))
	descendantSet := make(map[uint]bool, len(subIDs))
	for _, sid := range subIDs {
		if sid != dept.ID {
			descendantIDs = append(descendantIDs, sid)
			descendantSet[sid] = true
		}
	}

	var movedUsers int64
	var movedRepos int64
	targetDeptPath := deptDisplayPath(&dept)
	if err := database.DB.Transaction(func(tx *gorm.DB) error {
		if len(descendantIDs) > 0 {
			userRes := tx.Model(&models.User{}).
				Where("department_id IN ?", descendantIDs).
				Updates(map[string]interface{}{
					"department_id": dept.ID,
					"id_path":       dept.IDPath,
					"dept_path":     targetDeptPath,
				})
			if userRes.Error != nil {
				return userRes.Error
			}
			movedUsers = userRes.RowsAffected

			repoRes := tx.Model(&models.Repository{}).
				Where("department_id IN ?", descendantIDs).
				Update("department_id", dept.ID)
			if repoRes.Error != nil {
				return repoRes.Error
			}
			movedRepos = repoRes.RowsAffected

			if tx.Migrator().HasTable("managed_repositories") {
				if err := tx.Table("managed_repositories").
					Where("department_id IN ?", descendantIDs).
					Update("department_id", dept.ID).Error; err != nil {
					return err
				}
			}
			if tx.Migrator().HasTable("managed_repo_approvals") {
				if err := tx.Table("managed_repo_approvals").
					Where("department_id IN ?", descendantIDs).
					Update("department_id", dept.ID).Error; err != nil {
					return err
				}
			}
			if tx.Migrator().HasTable("schedule_configs") {
				type scheduleTargetRow struct {
					ID           uint   `gorm:"column:id"`
					TargetValues string `gorm:"column:target_values"`
				}
				var schedules []scheduleTargetRow
				if err := tx.Table("schedule_configs").
					Select("id, target_values").
					Where("target_mode = ?", "team").
					Scan(&schedules).Error; err != nil {
					return err
				}
				for _, sc := range schedules {
					nextVals, changed := rewriteScheduleTargetIDs(sc.TargetValues, descendantSet, dept.ID)
					if changed {
						if err := tx.Table("schedule_configs").Where("id = ?", sc.ID).
							Update("target_values", nextVals).Error; err != nil {
							return err
						}
					}
				}
			}

			// 先断开子部门自引用 parent_id 再批量删除，避免外键删除顺序冲突
			if err := tx.Model(&models.Department{}).
				Where("id IN ?", descendantIDs).
				Update("parent_id", nil).Error; err != nil {
				return err
			}
			if err := tx.Where("id IN ?", descendantIDs).Delete(&models.Department{}).Error; err != nil {
				return err
			}
		}

		return tx.Model(&models.Department{}).Where("id = ?", dept.ID).
			Update("collapse_children", true).Error
	}); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "归并下级部门失败: " + err.Error()})
		return
	}

	dept.CollapseChildren = true
	commonAudit.SetAuditContext(c, "department", "collapse", models.AuditLevelP1,
		fmt.Sprintf("归并了部门 [%s] 的下级部门（清理子部门 %d 个，迁移成员 %d 名，迁移代码仓 %d 个）",
			targetDeptPath, len(descendantIDs), movedUsers, movedRepos),
		"department", fmt.Sprintf("%d", dept.ID), dept.Name,
		oldDept, map[string]interface{}{
			"department":         dept,
			"merged_departments": len(descendantIDs),
			"moved_users":        movedUsers,
			"moved_repos":        movedRepos,
		})

	c.JSON(http.StatusOK, gin.H{
		"department":         dept,
		"merged_departments": len(descendantIDs),
		"moved_users":        movedUsers,
		"moved_repos":        movedRepos,
	})
}

func ExportDepartments(c *gin.Context) {
	var depts []models.Department
	database.DB.Preload("Leader").Order("level ASC, id ASC").Find(&depts)

	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", "attachment; filename=departments.csv")

	c.Writer.Write([]byte{0xEF, 0xBB, 0xBF})

	writer := csv.NewWriter(c.Writer)
	defer writer.Flush()

	writer.Write([]string{"ID", "部门名称", "部门路径", "层级", "数据来源", "负责人ID", "负责人姓名", "创建时间"})
	for _, d := range depts {
		leaderIDStr := ""
		leaderName := ""
		if d.Leader != nil {
			leaderIDStr = strconv.Itoa(int(d.Leader.ID))
			leaderName = d.Leader.Name
		}
		writer.Write([]string{
			fmt.Sprintf("%d", d.ID),
			d.Name,
			deptDisplayPath(&d),
			strconv.Itoa(d.Level),
			d.ExtSource,
			leaderIDStr,
			leaderName,
			d.CreatedAt.Format("2006-01-02 15:04:05"),
		})
	}
}

func ImportDepartments(c *gin.Context) {
	file, err := c.FormFile("file")
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No file uploaded"})
		return
	}

	src, err := file.Open()
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to open file"})
		return
	}
	defer src.Close()

	b, err := io.ReadAll(src)
	if err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to read file"})
		return
	}

	var reader *csv.Reader
	if utf8.Valid(b) {
		reader = csv.NewReader(bytes.NewReader(b))
	} else {
		decodedReader := transform.NewReader(bytes.NewReader(b), simplifiedchinese.GB18030.NewDecoder())
		reader = csv.NewReader(decodedReader)
	}
	reader.FieldsPerRecord = -1

	header, err := reader.Read()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Failed to read CSV header"})
		return
	}

	headerMap := make(map[string]int)
	for i, col := range header {
		cleanCol := strings.ReplaceAll(strings.TrimRight(strings.TrimLeft(col, "\xef\xbb\xbf\"' \t\r\n"), "\"' \t\r\n"), " ", "")
		headerMap[cleanCol] = i
	}

	if _, ok := headerMap["部门名称"]; !ok {
		if _, okPath := headerMap["部门路径"]; !okPath {
			c.JSON(http.StatusBadRequest, gin.H{"error": "Missing column: 部门名称 or 部门路径"})
			return
		}
	}

	records, err := reader.ReadAll()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Failed to read records"})
		return
	}

	successCount := 0
	for _, record := range records {
		if len(record) == 0 {
			continue
		}

		getField := func(key string) string {
			idx, ok := headerMap[key]
			if ok && idx < len(record) {
				return strings.TrimSpace(record[idx])
			}
			return ""
		}

		deptPathVal := getField("部门路径")
		name := getField("部门名称")
		target := deptPathVal
		if target == "" {
			target = name
		}
		if target == "" {
			continue
		}

		leaderIDStr := getField("负责人ID")
		if leaderIDStr == "" {
			leaderIDStr = getField("负责人工号")
		}

		var leaderID *uint
		if leaderIDStr != "" {
			var leader models.User
			if err := database.DB.Where("employee_id = ? OR email = ? OR id = ?", leaderIDStr, leaderIDStr, leaderIDStr).First(&leader).Error; err == nil {
				leaderID = &leader.ID
			}
		}

		if err := database.DB.Transaction(func(tx *gorm.DB) error {
			_, txErr := ensureDepartmentPathTx(tx, target, leaderID)
			return txErr
		}); err == nil {
			successCount++
		}
	}

	commonAudit.SetAuditContext(c, "department", "import", models.AuditLevelP1,
		fmt.Sprintf("批量导入/更新了部门组织架构数据，成功处理 %d 个部门", successCount),
		"department", fmt.Sprintf("imported_count=%d", successCount), "部门批量导入",
		nil, map[string]interface{}{"success_count": successCount})

	c.JSON(http.StatusOK, gin.H{"message": fmt.Sprintf("Successfully imported/updated %d departments", successCount)})
}

// UpdateMyDepartment 同步或手工兜底更新当前登录用户的所属部门。
func UpdateMyDepartment(c *gin.Context) {
	userID, exists := c.Get("userID")
	if !exists {
		c.JSON(http.StatusUnauthorized, gin.H{"error": "User context missing"})
		return
	}

	var req struct {
		DepartmentID *uint  `json:"department_id"`
		Department   string `json:"department"`
	}
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	deptName := strings.TrimSpace(req.Department)
	if (req.DepartmentID == nil || *req.DepartmentID == 0) && deptName == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Department name or department_id cannot be empty"})
		return
	}

	var currentUser models.User
	if err := database.DB.Preload("Department").First(&currentUser, userID).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "User not found"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load user info"})
		return
	}

	var dept *models.Department
	if req.DepartmentID != nil && *req.DepartmentID > 0 {
		var byID models.Department
		if err := database.DB.First(&byID, *req.DepartmentID).Error; err != nil {
			if errors.Is(err, gorm.ErrRecordNotFound) {
				c.JSON(http.StatusNotFound, gin.H{"error": "Department not found"})
				return
			}
			c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to query department"})
			return
		}
		dept = &byID
	} else {
		matched, err := resolveDepartmentByNameOrPath(database.DB, deptName)
		if err != nil {
			if errors.Is(err, ErrAmbiguousDepartment) {
				c.JSON(http.StatusConflict, gin.H{"error": err.Error()})
				return
			}
			if !errors.Is(err, gorm.ErrRecordNotFound) {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to query department"})
				return
			}
			if txErr := database.DB.Transaction(func(tx *gorm.DB) error {
				created, createErr := ensureDepartmentPathTx(tx, deptName, nil)
				if createErr != nil {
					return createErr
				}
				dept = created
				return nil
			}); txErr != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to create department"})
				return
			}
		} else {
			dept = matched
		}
	}

	// 若用户当前已归属目标部门且路径一致，则幂等返回
	if currentUser.DepartmentID != nil && *currentUser.DepartmentID == dept.ID &&
		currentUser.IDPath == dept.IDPath && currentUser.DeptPath == deptDisplayPath(dept) {
		c.JSON(http.StatusOK, struct {
			models.User
			Overridden bool `json:"overridden"`
		}{User: currentUser, Overridden: true})
		return
	}

	if err := database.DB.Model(&models.User{}).Where("id = ?", userID).Updates(map[string]interface{}{
		"department_id": dept.ID,
		"id_path":       dept.IDPath,
		"dept_path":     deptDisplayPath(dept),
	}).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update user department"})
		return
	}

	var updatedUser models.User
	if err := database.DB.Preload("Department").First(&updatedUser, userID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load user info"})
		return
	}

	oldDeptName := "未分配"
	if currentUser.Department != nil {
		oldDeptName = deptDisplayPath(currentUser.Department)
	}
	displayName := updatedUser.Name
	if displayName == "" {
		displayName = updatedUser.Email
	}
	commonAudit.SetAuditContext(c, "user", "sync_department", models.AuditLevelP2,
		fmt.Sprintf("用户 [%s] 部门更新: %s -> %s", displayName, oldDeptName, deptDisplayPath(dept)),
		"user", fmt.Sprintf("%d", updatedUser.ID), displayName,
		currentUser, updatedUser)

	c.JSON(http.StatusOK, struct {
		models.User
		Overridden bool `json:"overridden"`
	}{User: updatedUser, Overridden: true})
}
