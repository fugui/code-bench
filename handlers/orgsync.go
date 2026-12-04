package handlers

import (
	"context"
	"errors"
	"fmt"
	"log"
	"net/http"
	"strconv"
	"strings"
	"sync"
	"time"

	"code-common/backend/depttree"

	"code-bench/database"
	"code-bench/models"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

// OrgSyncResult 描述单次 iData 部门同步的执行结果。
type OrgSyncResult struct {
	Synced        bool   `json:"synced"`
	SkippedReason string `json:"skipped_reason,omitempty"`
	OldDeptPath   string `json:"old_dept_path,omitempty"`
	NewDeptPath   string `json:"new_dept_path,omitempty"`
	DepartmentID  *uint  `json:"department_id,omitempty"`
	LeaderUpdated bool   `json:"leader_updated,omitempty"`
	LeaderID      *uint  `json:"leader_id,omitempty"`
	Truncated     bool   `json:"truncated,omitempty"`
}

// shouldResolveDepartmentLeader 根据 P0-V2 与 Q-4 决议判断是否需要触发部门负责人解析：
//   - resolveLeader=false 或 org_manager_number 为空串时返回 false（保持原 leader_id 不清空）；
//   - 当 dept.LeaderID == nil 或 dept.ManagerEmpNo != org_manager_number 时返回 true。
func shouldResolveDepartmentLeader(orgManagerEmpNo string, dept models.Department, resolveLeader bool) bool {
	if !resolveLeader {
		return false
	}
	mgr := strings.TrimSpace(orgManagerEmpNo)
	if mgr == "" {
		return false
	}
	return dept.LeaderID == nil || strings.TrimSpace(dept.ManagerEmpNo) != mgr
}

// normalizeEmployeeNoCandidates 生成用于匹配本地 users.employee_id 的工号候选集（含原值、去前导零、8位补零）。
func normalizeEmployeeNoCandidates(empNo string) []string {
	clean := strings.TrimSpace(empNo)
	if clean == "" {
		return nil
	}
	seen := make(map[string]struct{}, 3)
	out := make([]string, 0, 3)
	add := func(v string) {
		if v == "" {
			return
		}
		if _, ok := seen[v]; ok {
			return
		}
		seen[v] = struct{}{}
		out = append(out, v)
	}

	add(clean)
	trimmedZero := strings.TrimLeft(clean, "0")
	if trimmedZero != "" {
		add(trimmedZero)
		if isAllDigits(trimmedZero) && len(trimmedZero) < 8 {
			add(fmt.Sprintf("%08s", trimmedZero))
		}
	}
	return out
}

func isAllDigits(s string) bool {
	if s == "" {
		return false
	}
	for _, r := range s {
		if r < '0' || r > '9' {
			return false
		}
	}
	return true
}

// syncDepartmentWithWait 在独立 goroutine（带 panic recover）中执行部门同步，
// 主流程最多等待 timeout；若超时内完成返回 true，否则立即返回 false 让后台继续完成。
func syncDepartmentWithWait(timeout time.Duration, fn func()) bool {
	done := make(chan struct{})
	go func() {
		defer close(done)
		defer func() {
			if r := recover(); r != nil {
				log.Printf("[OrgAuth] department sync panic recovered: %v", r)
			}
		}()
		fn()
	}()

	if timeout <= 0 {
		return false
	}
	timer := time.NewTimer(timeout)
	defer timer.Stop()
	select {
	case <-done:
		return true
	case <-timer.C:
		return false
	}
}

var deptChainWriteMu sync.Mutex

// syncDepartmentFromOrgAuth SSO 登录成功后自动同步用户部门（兼容既有调用入口）。
func syncDepartmentFromOrgAuth(userID uint, employeeID, uniqueID, email string) {
	if _, err := syncUserDepartmentWithConfig(database.DB, models.AppConfig.Auth.OrgAuth, userID, employeeID, uniqueID, email, false); err != nil {
		log.Printf("[OrgAuth] syncDepartmentFromOrgAuth user=%d error: %v", userID, err)
	}
}

func syncUserDepartmentWithConfig(
	db *gorm.DB,
	cfg models.OrgAuthConfig,
	userID uint,
	employeeID, uniqueID, email string,
	force bool,
) (*OrgSyncResult, error) {
	return syncUserDepartmentWithContext(context.Background(), db, cfg, userID, employeeID, uniqueID, email, force)
}

func syncUserDepartmentWithContext(
	parentCtx context.Context,
	db *gorm.DB,
	cfg models.OrgAuthConfig,
	userID uint,
	employeeID, uniqueID, email string,
	force bool,
) (*OrgSyncResult, error) {
	if db == nil {
		return nil, errors.New("database is not initialized")
	}
	if !cfg.Enabled {
		return &OrgSyncResult{Synced: false, SkippedReason: "org_auth disabled"}, nil
	}
	if !force && !cfg.ShouldSyncOnLogin() {
		return &OrgSyncResult{Synced: false, SkippedReason: "sync_on_login disabled"}, nil
	}

	var user models.User
	if err := db.Preload("Department").First(&user, userID).Error; err != nil {
		return nil, fmt.Errorf("user %d not found: %w", userID, err)
	}
	if employeeID == "" {
		employeeID = user.EmployeeID
	}
	if uniqueID == "" && user.UniqueID != nil {
		uniqueID = *user.UniqueID
	}
	if email == "" {
		email = user.Email
	}

	idField, idValue := resolveOrgAuthIdentity(cfg.UIDSource, employeeID, uniqueID, email)
	if idValue == "" {
		return &OrgSyncResult{Synced: false, SkippedReason: "empty user identity"}, nil
	}

	timeout := cfg.ConnectTimeout + cfg.ReadTimeout
	if timeout <= 0 {
		timeout = 35 * time.Second
	}
	parentBase := parentCtx
	if parentBase == nil {
		parentBase = context.Background()
	}
	ctx, cancel := context.WithTimeout(parentBase, timeout)
	defer cancel()

	auditName := user.Name
	if auditName == "" {
		auditName = user.Email
	}
	if auditName == "" {
		auditName = idValue
	}

	client := NewIdataClient(cfg)
	result, err := client.QueryPerson(ctx, idField, idValue)
	if err != nil {
		log.Printf("[OrgAuth] iData query failed for %s=%s: %v", idField, idValue, err)
		writeOrgAuthAudit(userID, auditName, "iData 查询失败: "+err.Error())
		return nil, err
	}
	if len(result.Records) == 0 && idField == "person_mail" {
		if empNum := extractEmployeeNumber(employeeID); empNum != "" {
			if fallbackRes, fbErr := client.QueryPerson(ctx, "employee_number", empNum); fbErr == nil && len(fallbackRes.Records) > 0 {
				result = fallbackRes
				idField, idValue = "employee_number", empNum
			} else if fbErr != nil {
				log.Printf("[OrgAuth] iData fallback query employee_number=%s failed: %v", empNum, fbErr)
			}
		}
	}
	if len(result.Records) == 0 && idField != "uid" {
		if w3 := extractW3Account(employeeID); w3 != "" {
			if fallbackRes, fbErr := client.QueryPerson(ctx, "uid", w3); fbErr == nil && len(fallbackRes.Records) > 0 {
				result = fallbackRes
				idField, idValue = "uid", w3
			} else if fbErr != nil {
				log.Printf("[OrgAuth] iData fallback query uid=%s failed: %v", w3, fbErr)
			}
		}
	}
	if len(result.Records) == 0 {
		log.Printf("[OrgAuth] iData returned no records for %s=%s traceId=%s", idField, idValue, result.TraceID)
		return &OrgSyncResult{Synced: false, SkippedReason: "idata returned 0 records"}, nil
	}

	record := result.Records[0]
	// 人员类型白名单与可选排除名单过滤（P0-V1 已核实离职人员接口不返回）
	if !matchAny(record.SystemPersonType, cfg.FormalTypeValues) ||
		!matchAny(record.SystemPersonType2, cfg.FormalType2Values) ||
		matchExcluded(record.PersonStatus, cfg.ExcludeStatusValues) {
		log.Printf("[OrgAuth] person filtered out (type=%s/%s status=%s) for %s=%s, skip sync",
			record.SystemPersonType, record.SystemPersonType2, record.PersonStatus, idField, idValue)
		return &OrgSyncResult{Synced: false, SkippedReason: "person type/status filtered"}, nil
	}

	chain := record.DepartmentChain()
	if len(chain) == 0 {
		log.Printf("[OrgAuth] iData record has no department chain, traceId=%s", result.TraceID)
		return &OrgSyncResult{Synced: false, SkippedReason: "empty department chain"}, nil
	}

	now := time.Now()
	var leafDept *models.Department
	var truncated bool
	var txErr error
	func() {
		deptChainWriteMu.Lock()
		defer deptChainWriteMu.Unlock()
		txErr = db.Transaction(func(tx *gorm.DB) error {
			var innerErr error
			leafDept, truncated, innerErr = upsertDepartmentChainTx(tx, chain, now)
			return innerErr
		})
	}()
	if txErr != nil {
		return nil, fmt.Errorf("upsert department chain: %w", txErr)
	}

	oldDeptPath := user.DeptPath
	if oldDeptPath == "" && user.Department != nil {
		if user.Department.DeptPath != "" {
			oldDeptPath = user.Department.DeptPath
		} else {
			oldDeptPath = user.Department.Name
		}
	}

	deptChanged := user.DepartmentID == nil || *user.DepartmentID != leafDept.ID
	pathChanged := user.IDPath != leafDept.IDPath || user.DeptPath != leafDept.DeptPath

	if err := db.Model(&models.User{}).Where("id = ?", user.ID).Updates(map[string]interface{}{
		"department_id":  leafDept.ID,
		"id_path":        leafDept.IDPath,
		"dept_path":      leafDept.DeptPath,
		"dept_synced_at": &now,
	}).Error; err != nil {
		return nil, fmt.Errorf("update user %d department: %w", user.ID, err)
	}

	// 若链路在归并节点处被截断，org_manager_number 仍是原始叶子部门主管，禁止回写覆盖上级归并节点负责人
	var leaderUpdated bool
	var leaderID *uint
	if !truncated {
		leaderUpdated, leaderID = resolveAndUpdateDepartmentLeader(ctx, db, client, leafDept, record.OrgManagerNumber, cfg.ShouldResolveLeader())
	}

	if deptChanged || pathChanged {
		oldDisplay := oldDeptPath
		if oldDisplay == "" {
			oldDisplay = "未分配"
		}
		log.Printf("[OrgAuth] synced department for user %d: %q -> %q (source=iData, truncated=%v)", userID, oldDisplay, leafDept.DeptPath, truncated)
		writeOrgAuthAudit(userID, auditName, fmt.Sprintf("%s -> %s", oldDisplay, leafDept.DeptPath))
	}

	return &OrgSyncResult{
		Synced:        true,
		OldDeptPath:   oldDeptPath,
		NewDeptPath:   leafDept.DeptPath,
		DepartmentID:  &leafDept.ID,
		LeaderUpdated: leaderUpdated,
		LeaderID:      leaderID,
		Truncated:     truncated,
	}, nil
}

// upsertDepartmentChainTx 在单事务内按 L1→最深层并发安全构建或更新部门树并维护 id_path / dept_path。
// 若命中开启 CollapseChildren 的归并节点，则在该节点处截断停止向下创建子部门，并返回 truncated=true（若仍有后续层级）。
func upsertDepartmentChainTx(tx *gorm.DB, chain []IdataDeptNode, now time.Time) (*models.Department, bool, error) {
	nodes := make([]IdataDeptNode, 0, len(chain))
	for _, node := range chain {
		if strings.TrimSpace(node.Name) != "" {
			nodes = append(nodes, node)
		}
	}
	if len(nodes) == 0 {
		return nil, false, errors.New("empty department chain")
	}

	var parentID *uint
	parentIDPath := ""
	parentDeptPath := ""
	var leafDept *models.Department

	for idx, node := range nodes {
		name := strings.TrimSpace(node.Name)
		code := strings.TrimSpace(node.DeptCode)
		parentVal := uint(0)
		if parentID != nil {
			parentVal = *parentID
		}

		var dept models.Department
		found := false
		if code != "" {
			if err := tx.Where("dept_code = ?", code).First(&dept).Error; err == nil {
				found = true
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, false, err
			}
		}
		if !found {
			if err := tx.Where("COALESCE(parent_id, 0) = ? AND name = ?", parentVal, name).First(&dept).Error; err == nil {
				found = true
			} else if !errors.Is(err, gorm.ErrRecordNotFound) {
				return nil, false, err
			}
		}

		if !found {
			newDept := models.Department{
				Name:      name,
				DeptCode:  code,
				ParentID:  parentID,
				Level:     node.Level,
				ExtSource: "idata",
				SyncedAt:  &now,
			}
			// 使用 SAVEPOINT 包裹并发写入，避免 PG 唯一索引冲突污染外层事务
			_ = tx.SavePoint("sp_idata_dept").Error
			if err := tx.Create(&newDept).Error; err != nil {
				_ = tx.RollbackTo("sp_idata_dept").Error
				if !retryLookupDeptTx(tx, code, parentVal, name, &dept) {
					return nil, false, fmt.Errorf("create department %q (%s): %w", name, code, err)
				}
				found = true
			} else {
				newIDPath := depttree.BuildIDPath(parentIDPath, newDept.ID)
				newDeptPath := depttree.BuildDeptPath(parentDeptPath, name)
				if err := tx.Model(&models.Department{}).Where("id = ?", newDept.ID).Updates(map[string]interface{}{
					"id_path":   newIDPath,
					"dept_path": newDeptPath,
				}).Error; err != nil {
					return nil, false, err
				}
				newDept.IDPath = newIDPath
				newDept.DeptPath = newDeptPath
				dept = newDept
			}
		}

		if found {
			oldIDPath := dept.IDPath
			newIDPath := depttree.BuildIDPath(parentIDPath, dept.ID)
			newDeptPath := depttree.BuildDeptPath(parentDeptPath, name)
			needCascade := dept.Name != name ||
				!equalUintPtr(dept.ParentID, parentID) ||
				dept.IDPath != newIDPath ||
				dept.DeptPath != newDeptPath

			updates := map[string]interface{}{
				"synced_at": &now,
			}
			if dept.Name != name {
				updates["name"] = name
				dept.Name = name
			}
			if code != "" && dept.DeptCode != code {
				updates["dept_code"] = code
				dept.DeptCode = code
			}
			if !equalUintPtr(dept.ParentID, parentID) {
				updates["parent_id"] = parentID
				dept.ParentID = parentID
			}
			if dept.Level != node.Level {
				updates["level"] = node.Level
				dept.Level = node.Level
			}
			if dept.ExtSource != "idata" {
				updates["ext_source"] = "idata"
				dept.ExtSource = "idata"
			}
			if dept.IDPath != newIDPath {
				updates["id_path"] = newIDPath
				dept.IDPath = newIDPath
			}
			if dept.DeptPath != newDeptPath {
				updates["dept_path"] = newDeptPath
				dept.DeptPath = newDeptPath
			}

			if err := tx.Model(&models.Department{}).Where("id = ?", dept.ID).Updates(updates).Error; err != nil {
				return nil, false, err
			}
			if needCascade {
				if err := cascadeRefreshSubtreePathsTx(tx, &dept, oldIDPath); err != nil {
					return nil, false, err
				}
			}
		}

		if dept.CollapseChildren {
			deptCopy := dept
			return &deptCopy, idx < len(nodes)-1, nil
		}

		idCopy := dept.ID
		parentID = &idCopy
		parentIDPath = dept.IDPath
		parentDeptPath = dept.DeptPath
		deptCopy := dept
		leafDept = &deptCopy
	}

	if leafDept == nil {
		return nil, false, errors.New("empty department chain")
	}
	return leafDept, false, nil
}

func retryLookupDeptTx(tx *gorm.DB, code string, parentVal uint, name string, out *models.Department) bool {
	if code != "" {
		if err := tx.Where("dept_code = ?", code).First(out).Error; err == nil {
			return true
		}
	}
	if err := tx.Where("COALESCE(parent_id, 0) = ? AND name = ?", parentVal, name).First(out).Error; err == nil {
		return true
	}
	return false
}

// cascadeRefreshSubtreePathsTx 在节点改名或变更父节点后，在事务内级联更新自身/后代部门及关联用户的 id_path 与 dept_path。
func cascadeRefreshSubtreePathsTx(tx *gorm.DB, root *models.Department, oldIDPath string) error {
	if root == nil || root.ID == 0 {
		return nil
	}

	// 确保 root 自身用户路径同步
	if err := tx.Model(&models.User{}).Where("department_id = ?", root.ID).Updates(map[string]interface{}{
		"id_path":   root.IDPath,
		"dept_path": root.DeptPath,
	}).Error; err != nil {
		return err
	}

	// 收集所有可能需要刷新的后代部门
	var allDepts []models.Department
	if oldIDPath != "" {
		prefix := oldIDPath
		if !strings.HasSuffix(prefix, "/") {
			prefix += "/"
		}
		if err := tx.Where("id_path LIKE ? ESCAPE '\\' OR parent_id = ?", depttree.EscapeLikeLiteral(prefix)+"%", root.ID).
			Find(&allDepts).Error; err != nil {
			return err
		}
	} else {
		if err := tx.Find(&allDepts).Error; err != nil {
			return err
		}
	}

	childrenMap := make(map[uint][]models.Department)
	for _, d := range allDepts {
		if d.ID == root.ID || d.ParentID == nil {
			continue
		}
		childrenMap[*d.ParentID] = append(childrenMap[*d.ParentID], d)
	}

	visited := map[uint]struct{}{root.ID: {}}
	queue := []models.Department{*root}
	for len(queue) > 0 {
		parent := queue[0]
		queue = queue[1:]

		for _, child := range childrenMap[parent.ID] {
			if _, seen := visited[child.ID]; seen {
				continue
			}
			visited[child.ID] = struct{}{}

			child.IDPath = depttree.BuildIDPath(parent.IDPath, child.ID)
			child.DeptPath = depttree.BuildDeptPath(parent.DeptPath, child.Name)
			if parent.Level > 0 || child.Level > 0 {
				child.Level = parent.Level + 1
			}
			if err := tx.Model(&models.Department{}).Where("id = ?", child.ID).Updates(map[string]interface{}{
				"id_path":   child.IDPath,
				"dept_path": child.DeptPath,
				"level":     child.Level,
			}).Error; err != nil {
				return err
			}
			if err := tx.Model(&models.User{}).Where("department_id = ?", child.ID).Updates(map[string]interface{}{
				"id_path":   child.IDPath,
				"dept_path": child.DeptPath,
			}).Error; err != nil {
				return err
			}
			queue = append(queue, child)
		}
	}
	return nil
}

func resolveAndUpdateDepartmentLeader(
	ctx context.Context,
	db *gorm.DB,
	client *IdataClient,
	dept *models.Department,
	orgManagerNumber string,
	resolveLeader bool,
) (bool, *uint) {
	if dept == nil || !shouldResolveDepartmentLeader(orgManagerNumber, *dept, resolveLeader) {
		return false, nil
	}
	mgrNo := strings.TrimSpace(orgManagerNumber)
	candidates := normalizeEmployeeNoCandidates(mgrNo)

	var leader models.User
	found := false
	if len(candidates) > 0 {
		if err := db.Where("employee_id IN ?", candidates).First(&leader).Error; err == nil {
			found = true
		} else {
			// 兼容 SSO 写入格式 "姓名 00001683"
			var activeUsers []models.User
			if err := db.Select("id, employee_id, email, name").Where("employee_id <> ''").Find(&activeUsers).Error; err == nil {
				candSet := make(map[string]struct{}, len(candidates))
				for _, c := range candidates {
					candSet[c] = struct{}{}
				}
				for _, u := range activeUsers {
					extracted := extractEmployeeNumber(u.EmployeeID)
					if extracted == "" {
						continue
					}
					if _, ok := candSet[extracted]; ok {
						leader = u
						found = true
						break
					}
					if _, ok := candSet[strings.TrimLeft(extracted, "0")]; ok {
						leader = u
						found = true
						break
					}
				}
			}
		}
	}

	if !found && client != nil {
		res, err := client.QueryPerson(ctx, "employee_number", mgrNo)
		if err == nil && len(res.Records) > 0 {
			rec := res.Records[0]
			if strings.TrimSpace(rec.UUID) != "" {
				if err := db.Where("unique_id = ?", strings.TrimSpace(rec.UUID)).First(&leader).Error; err == nil {
					found = true
				}
			}
			if !found && strings.TrimSpace(rec.PersonMail) != "" {
				if err := db.Where("LOWER(email) = LOWER(?)", strings.TrimSpace(rec.PersonMail)).First(&leader).Error; err == nil {
					found = true
				}
			}
		}
	}

	if !found || leader.ID == 0 {
		// 负责人尚未登录本地系统：不写入 manager_emp_no，留待下次任一成员登录时重试
		return false, nil
	}

	if err := db.Model(&models.Department{}).Where("id = ?", dept.ID).Updates(map[string]interface{}{
		"leader_id":      leader.ID,
		"manager_emp_no": mgrNo,
	}).Error; err != nil {
		log.Printf("[OrgAuth] failed to update leader for dept %d: %v", dept.ID, err)
		return false, nil
	}
	dept.LeaderID = &leader.ID
	dept.ManagerEmpNo = mgrNo
	return true, &leader.ID
}

func equalUintPtr(a, b *uint) bool {
	if a == nil && b == nil {
		return true
	}
	if a == nil || b == nil {
		return false
	}
	return *a == *b
}

// SyncUserDepartmentWithDB 供离线迁移工具（--mode=rebuild）复用与 SSO 登录一致的 iData 多级同步与主管解析逻辑。
func SyncUserDepartmentWithDB(db *gorm.DB, cfg models.OrgAuthConfig, user models.User) (*OrgSyncResult, error) {
	uniqueID := ""
	if user.UniqueID != nil {
		uniqueID = *user.UniqueID
	}
	return syncUserDepartmentWithConfig(db, cfg, user.ID, user.EmployeeID, uniqueID, user.Email, true)
}

// SyncUserDepartment 管理员单用户触发一次 iData 组织同步（POST /api/users/:id/sync-department）。
func SyncUserDepartment(c *gin.Context) {
	id, err := strconv.Atoi(c.Param("id"))
	if err != nil || id <= 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的用户 ID"})
		return
	}

	cfg := models.AppConfig.Auth.OrgAuth
	if !cfg.Enabled {
		c.JSON(http.StatusBadRequest, gin.H{"error": "当前未启用 iData 组织同步 (auth.org_auth.enabled=false)"})
		return
	}

	var user models.User
	if err := database.DB.First(&user, id).Error; err != nil {
		if errors.Is(err, gorm.ErrRecordNotFound) {
			c.JSON(http.StatusNotFound, gin.H{"error": "用户不存在"})
			return
		}
		c.JSON(http.StatusInternalServerError, gin.H{"error": "查询用户失败"})
		return
	}

	uniqueID := ""
	if user.UniqueID != nil {
		uniqueID = *user.UniqueID
	}
	result, err := syncUserDepartmentWithContext(c.Request.Context(), database.DB, cfg, user.ID, user.EmployeeID, uniqueID, user.Email, true)
	if err != nil {
		c.JSON(http.StatusBadGateway, gin.H{"error": "iData 同步失败: " + err.Error()})
		return
	}

	var reloaded models.User
	if err := database.DB.Preload("Department").First(&reloaded, user.ID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "加载用户最新信息失败"})
		return
	}
	reloaded.Password = ""

	c.JSON(http.StatusOK, gin.H{
		"user":   reloaded,
		"result": result,
	})
}

const (
	batchOrgSyncMaxUsers          = 200
	batchOrgSyncDefaultStaleHours = 24
	batchOrgSyncWorkers           = 5
)

// BatchOrgSyncRequest 批量触发用户 iData 部门同步入参。
type BatchOrgSyncRequest struct {
	UserIDs         []uint `json:"user_ids"`
	Force           bool   `json:"force"`
	StaleAfterHours int    `json:"stale_after_hours"`
}

// BatchOrgSyncItemResult 单用户的批量部门同步结果。
type BatchOrgSyncItemResult struct {
	UserID        uint   `json:"user_id"`
	Synced        bool   `json:"synced"`
	Skipped       bool   `json:"skipped,omitempty"`
	SkippedReason string `json:"skipped_reason,omitempty"`
	DepartmentID  *uint  `json:"department_id,omitempty"`
	NewDeptPath   string `json:"new_dept_path,omitempty"`
	Error         string `json:"error,omitempty"`
}

// BatchOrgSyncResponse 批量部门同步聚合响应。
type BatchOrgSyncResponse struct {
	Enabled bool                     `json:"enabled"`
	Total   int                      `json:"total"`
	Synced  int                      `json:"synced"`
	Skipped int                      `json:"skipped"`
	Failed  int                      `json:"failed"`
	Results []BatchOrgSyncItemResult `json:"results,omitempty"`
}

func batchSyncUserDepartmentsWithConfig(
	ctx context.Context,
	db *gorm.DB,
	cfg models.OrgAuthConfig,
	req BatchOrgSyncRequest,
) *BatchOrgSyncResponse {
	uniqueIDs := make([]uint, 0, len(req.UserIDs))
	seen := make(map[uint]struct{}, len(req.UserIDs))
	for _, id := range req.UserIDs {
		if id == 0 {
			continue
		}
		if _, ok := seen[id]; ok {
			continue
		}
		seen[id] = struct{}{}
		uniqueIDs = append(uniqueIDs, id)
	}

	if !cfg.Enabled {
		return &BatchOrgSyncResponse{
			Enabled: false,
			Total:   len(uniqueIDs),
			Skipped: len(uniqueIDs),
		}
	}
	if len(uniqueIDs) == 0 || db == nil {
		return &BatchOrgSyncResponse{Enabled: true}
	}

	var users []models.User
	if err := db.WithContext(ctx).Where("id IN ?", uniqueIDs).Find(&users).Error; err != nil {
		results := make([]BatchOrgSyncItemResult, len(uniqueIDs))
		for i, uid := range uniqueIDs {
			results[i] = BatchOrgSyncItemResult{UserID: uid, Error: err.Error()}
		}
		return &BatchOrgSyncResponse{
			Enabled: true,
			Total:   len(uniqueIDs),
			Failed:  len(uniqueIDs),
			Results: results,
		}
	}

	userMap := make(map[uint]models.User, len(users))
	for _, u := range users {
		userMap[u.ID] = u
	}

	staleHours := req.StaleAfterHours
	if staleHours <= 0 {
		staleHours = batchOrgSyncDefaultStaleHours
	}
	cutoff := time.Now().Add(-time.Duration(staleHours) * time.Hour)

	type syncTask struct {
		idx  int
		user models.User
	}
	results := make([]BatchOrgSyncItemResult, len(uniqueIDs))
	tasks := make([]syncTask, 0, len(uniqueIDs))

	for i, uid := range uniqueIDs {
		u, exists := userMap[uid]
		if !exists {
			results[i] = BatchOrgSyncItemResult{
				UserID:        uid,
				Skipped:       true,
				SkippedReason: "user_not_found",
			}
			continue
		}
		if !req.Force &&
			u.DepartmentID != nil && *u.DepartmentID > 0 &&
			u.DeptSyncedAt != nil && u.DeptSyncedAt.After(cutoff) {
			results[i] = BatchOrgSyncItemResult{
				UserID:        uid,
				Skipped:       true,
				SkippedReason: "fresh_department",
				DepartmentID:  u.DepartmentID,
				NewDeptPath:   u.DeptPath,
			}
			continue
		}
		tasks = append(tasks, syncTask{idx: i, user: u})
	}

	if len(tasks) > 0 {
		workerCount := batchOrgSyncWorkers
		if len(tasks) < workerCount {
			workerCount = len(tasks)
		}
		taskCh := make(chan syncTask, len(tasks))
		for _, t := range tasks {
			taskCh <- t
		}
		close(taskCh)

		var wg sync.WaitGroup
		for w := 0; w < workerCount; w++ {
			wg.Add(1)
			go func() {
				defer wg.Done()
				for t := range taskCh {
					func(task syncTask) {
						defer func() {
							if r := recover(); r != nil {
								results[task.idx] = BatchOrgSyncItemResult{
									UserID: task.user.ID,
									Error:  fmt.Sprintf("panic: %v", r),
								}
							}
						}()
						uniqueID := ""
						if task.user.UniqueID != nil {
							uniqueID = *task.user.UniqueID
						}
						res, syncErr := syncUserDepartmentWithContext(ctx, db, cfg, task.user.ID, task.user.EmployeeID, uniqueID, task.user.Email, true)
						if syncErr != nil {
							results[task.idx] = BatchOrgSyncItemResult{
								UserID: task.user.ID,
								Error:  syncErr.Error(),
							}
							return
						}
						if res != nil && res.Synced {
							results[task.idx] = BatchOrgSyncItemResult{
								UserID:       task.user.ID,
								Synced:       true,
								DepartmentID: res.DepartmentID,
								NewDeptPath:  res.NewDeptPath,
							}
							return
						}
						reason := "skipped"
						if res != nil && res.SkippedReason != "" {
							reason = res.SkippedReason
						}
						results[task.idx] = BatchOrgSyncItemResult{
							UserID:        task.user.ID,
							Skipped:       true,
							SkippedReason: reason,
						}
					}(t)
				}
			}()
		}
		wg.Wait()
	}

	resp := &BatchOrgSyncResponse{
		Enabled: true,
		Total:   len(uniqueIDs),
		Results: results,
	}
	for _, r := range results {
		switch {
		case r.Error != "":
			resp.Failed++
		case r.Synced:
			resp.Synced++
		default:
			resp.Skipped++
		}
	}
	return resp
}

// BatchSyncUserDepartments 批量触发用户 iData 部门同步（POST /api/users/sync-departments，支持 bench_admin / pipeline_admin）。
func BatchSyncUserDepartments(c *gin.Context) {
	var req BatchOrgSyncRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "请求参数无效: " + err.Error()})
		return
	}
	if len(req.UserIDs) > batchOrgSyncMaxUsers {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("单次最多支持 %d 个用户", batchOrgSyncMaxUsers)})
		return
	}

	resp := batchSyncUserDepartmentsWithConfig(c.Request.Context(), database.DB, models.AppConfig.Auth.OrgAuth, req)
	c.JSON(http.StatusOK, resp)
}
