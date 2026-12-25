package handlers

import (
	"encoding/json"
	"fmt"
	"net/http"
	"strconv"
	"strings"
	"time"

	"code-bench/database"
	"code-bench/models"
	commonAudit "code-common/backend/audit"
	commonAuth "code-common/backend/auth"

	"github.com/gin-gonic/gin"
	"gorm.io/datatypes"
	"gorm.io/gorm"
)

const maxSyncBatchSize = 200

// ManagedRepoExistingArchBind 表示绑定既有架构节点入参。
type ManagedRepoExistingArchBind struct {
	ElementID    uint   `json:"element_id"`
	Subdirectory string `json:"subdirectory,omitempty"`
}

// ManagedRepoArchBindingInput 表示代码仓单向同步携带的架构元素绑定指令（仅支持已有节点）。
type ManagedRepoArchBindingInput struct {
	Mode     string                        `json:"mode"` // "existing"
	Bindings []ManagedRepoExistingArchBind `json:"bindings,omitempty"`
}

// ManagedRepoSyncItem 表示由 code-pipeline 单向推送过来的单条代码仓同步数据。
type ManagedRepoSyncItem struct {
	ProjectID        string                       `json:"project_id"`
	Name             string                       `json:"name"`
	URL              string                       `json:"url"`
	HTTPURL          string                       `json:"http_url"`
	Branch           *string                      `json:"branch"`
	OwnerID          *uint                        `json:"owner_id"`
	DepartmentID     *uint                        `json:"department_id"`
	SubsystemID      *uint                        `json:"subsystem_id"`
	RelatedMembers   *[]string                    `json:"related_members"`
	ManagedGroupPath *string                      `json:"managed_group_path"`
	IsArchived       *bool                        `json:"is_archived"`
	IsActive         *bool                        `json:"is_active"`
	ArchBinding      *ManagedRepoArchBindingInput `json:"arch_binding,omitempty"`
}

// SyncReposFromManagedRequest 表示批量/单条单向同步请求体。
type SyncReposFromManagedRequest struct {
	Items []ManagedRepoSyncItem `json:"items"`
}

// ManagedRepoSyncResult 表示单条代码仓同步的处理结果。
type ManagedRepoSyncResult struct {
	ProjectID           string `json:"project_id"`
	BenchRepoID         uint   `json:"bench_repo_id,omitempty"`
	Action              string `json:"action"` // "created" | "updated" | "conflict" | "error"
	Error               string `json:"error,omitempty"`
	BoundArchElementIDs []uint `json:"bound_arch_element_ids,omitempty"`
}

// SyncReposSummary 汇总一次同步请求的各结果计数。
type SyncReposSummary struct {
	Created  int `json:"created"`
	Updated  int `json:"updated"`
	Conflict int `json:"conflict"`
	Error    int `json:"error"`
}

// SyncReposFromManagedResponse 表示同步接口响应。
type SyncReposFromManagedResponse struct {
	Results []ManagedRepoSyncResult `json:"results"`
	Summary SyncReposSummary        `json:"summary"`
}

// DeactivateReposFromManagedRequest 表示取消纳管软停用请求体。
type DeactivateReposFromManagedRequest struct {
	ProjectIDs   []string        `json:"project_ids"`
	BenchRepoIDs map[string]uint `json:"bench_repo_ids,omitempty"`
	Reason       string          `json:"reason"`
}

// DeactivateRepoResult 表示单条软停用处理结果。
type DeactivateRepoResult struct {
	ProjectID         string `json:"project_id"`
	BenchRepoID       uint   `json:"bench_repo_id,omitempty"`
	AffectedArchCount int64  `json:"affected_arch_count"`
	Action            string `json:"action"` // "deactivated" | "not_found" | "error"
	Error             string `json:"error,omitempty"`
}

// SyncReposFromManaged 接收来自 code-pipeline 的代码仓单向 Upsert 同步（保持 repositories.id 稳定）。
func SyncReposFromManaged(c *gin.Context) {
	var req SyncReposFromManagedRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if len(req.Items) == 0 || len(req.Items) > maxSyncBatchSize {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("items 数量必须在 1 到 %d 之间", maxSyncBatchSize)})
		return
	}

	uc := commonAuth.GetUserContext(c)
	actorID := uc.UserID
	now := time.Now()

	results := make([]ManagedRepoSyncResult, 0, len(req.Items))
	var summary SyncReposSummary
	var singleBefore, singleAfter *models.Repository

	for _, item := range req.Items {
		res, beforeRepo, afterRepo := syncSingleManagedRepoItem(database.DB, item, actorID, now)
		results = append(results, res)
		switch res.Action {
		case "created":
			summary.Created++
		case "updated":
			summary.Updated++
		case "conflict":
			summary.Conflict++
		default:
			summary.Error++
		}
		if len(req.Items) == 1 {
			singleBefore = beforeRepo
			singleAfter = afterRepo
		}
	}

	if len(req.Items) == 1 && singleAfter != nil {
		action := "update"
		desc := fmt.Sprintf("从托管平台同步更新代码仓: %s (ProjectID: %s)", singleAfter.Name, singleAfter.ProjectID)
		if results[0].Action == "created" {
			action = "create"
			desc = fmt.Sprintf("从托管平台同步纳管代码仓: %s (ProjectID: %s)", singleAfter.Name, singleAfter.ProjectID)
		}
		commonAudit.SetAuditContext(c, "repo", action, models.AuditLevelP1, desc,
			"repository", strconv.FormatUint(uint64(singleAfter.ID), 10), singleAfter.Name,
			singleBefore, singleAfter)
	} else {
		commonAudit.SetAuditContext(c, "repo", "sync", models.AuditLevelP1,
			fmt.Sprintf("从托管平台批量同步代码仓: 新增 %d, 更新 %d, 冲突 %d, 失败 %d",
				summary.Created, summary.Updated, summary.Conflict, summary.Error),
			"repository", fmt.Sprintf("batch=%d", len(req.Items)), "批量代码仓同步",
			nil, map[string]interface{}{"summary": summary, "results": results})
	}

	c.JSON(http.StatusOK, SyncReposFromManagedResponse{
		Results: results,
		Summary: summary,
	})
}

func syncSingleManagedRepoItem(db *gorm.DB, item ManagedRepoSyncItem, actorID uint, now time.Time) (ManagedRepoSyncResult, *models.Repository, *models.Repository) {
	if item.ArchBinding == nil {
		return upsertManagedRepoItem(db, item, actorID, now)
	}

	var finalRes ManagedRepoSyncResult
	var finalBefore, finalAfter *models.Repository
	err := db.Transaction(func(tx *gorm.DB) error {
		res, beforeRepo, afterRepo := upsertManagedRepoItem(tx, item, actorID, now)
		if res.Action != "created" && res.Action != "updated" {
			finalRes = res
			return fmt.Errorf("%s", res.Error)
		}

		boundIDs, bindAction, bindErr := applyArchBindingTx(tx, afterRepo.ID, item.ArchBinding, actorID, now)
		if bindErr != nil {
			finalRes = ManagedRepoSyncResult{
				ProjectID: res.ProjectID,
				Action:    bindAction,
				Error:     bindErr.Error(),
			}
			return bindErr
		}
		res.BoundArchElementIDs = boundIDs
		finalRes = res
		finalBefore = beforeRepo
		finalAfter = afterRepo
		return nil
	})
	if err != nil {
		if finalRes.Action == "" {
			finalRes = ManagedRepoSyncResult{
				ProjectID: strings.TrimSpace(item.ProjectID),
				Action:    "error",
				Error:     err.Error(),
			}
		}
		return finalRes, nil, nil
	}
	return finalRes, finalBefore, finalAfter
}

type archBindingTarget struct {
	element models.ArchitectureElement
	updates map[string]interface{}
}

func applyArchBindingTx(tx *gorm.DB, benchRepoID uint, binding *ManagedRepoArchBindingInput, actorID uint, now time.Time) ([]uint, string, error) {
	if binding == nil {
		return nil, "", nil
	}
	if binding.Mode != "existing" {
		return nil, "error", fmt.Errorf("不支持的架构绑定模式 %q：请先在架构元素管理中创建节点后再申请绑定", binding.Mode)
	}
	if len(binding.Bindings) == 0 {
		return nil, "error", fmt.Errorf("existing 模式至少需要绑定一个架构元素")
	}

	seen := make(map[uint]bool, len(binding.Bindings))
	targets := make([]archBindingTarget, 0, len(binding.Bindings))
	selectedMap := make(map[uint]models.ArchitectureElement, len(binding.Bindings))

	for _, b := range binding.Bindings {
		if b.ElementID == 0 {
			return nil, "error", fmt.Errorf("架构元素 ID 不能为空")
		}
		if seen[b.ElementID] {
			continue
		}
		seen[b.ElementID] = true

		var el models.ArchitectureElement
		if err := tx.First(&el, b.ElementID).Error; err != nil {
			return nil, "error", fmt.Errorf("架构元素 ID %d 不存在", b.ElementID)
		}
		if el.Type != models.ArchTypeGroup && el.Type != models.ArchTypeModule {
			return nil, "error", fmt.Errorf("架构元素 %s [%s] 类型为 %s，仅支持绑定功能组或功能模块", el.NameCn, el.Identifier, el.Type)
		}
		if el.RepoID != nil && *el.RepoID != 0 && *el.RepoID != benchRepoID {
			return nil, "conflict", fmt.Errorf("架构元素 %s [%s] 已绑定其他代码仓", el.NameCn, el.Identifier)
		}

		updates := map[string]interface{}{
			"repo_id":    benchRepoID,
			"updated_at": now,
		}
		if actorID > 0 {
			updates["updated_by"] = actorID
		}
		if strings.TrimSpace(b.Subdirectory) != "" {
			subdir, err := normalizeSubdirField(b.Subdirectory)
			if err != nil {
				return nil, "error", err
			}
			updates["subdirectory"] = subdir
		}

		selectedMap[el.ID] = el
		targets = append(targets, archBindingTarget{element: el, updates: updates})
	}

	// 父子互斥校验：不允许同时绑定功能组及其下属节点
	if len(targets) > 1 {
		var allNodes []models.ArchitectureElement
		if err := tx.Select("id, parent_id, name_cn, identifier").Find(&allNodes).Error; err != nil {
			return nil, "error", fmt.Errorf("校验架构父子互斥失败: %w", err)
		}
		nodeMap := make(map[uint]models.ArchitectureElement, len(allNodes))
		for _, n := range allNodes {
			nodeMap[n.ID] = n
		}
		for _, t := range targets {
			visited := map[uint]bool{t.element.ID: true}
			curr := t.element.ParentID
			for curr != nil && *curr > 0 && !visited[*curr] {
				visited[*curr] = true
				if ancestor, ok := selectedMap[*curr]; ok {
					return nil, "error", fmt.Errorf("架构元素 %s [%s] 与其父级功能组 %s [%s] 不能同时绑定到同一代码仓",
						t.element.NameCn, t.element.Identifier, ancestor.NameCn, ancestor.Identifier)
				}
				parentNode, ok := nodeMap[*curr]
				if !ok {
					break
				}
				curr = parentNode.ParentID
			}
		}
	}

	boundIDs := make([]uint, 0, len(targets))
	for _, t := range targets {
		el := t.element
		if err := tx.Model(&el).Updates(t.updates).Error; err != nil {
			return nil, "error", fmt.Errorf("绑定架构元素 %d 失败: %w", el.ID, err)
		}
		boundIDs = append(boundIDs, el.ID)
	}
	return boundIDs, "", nil
}

func upsertManagedRepoItem(db *gorm.DB, item ManagedRepoSyncItem, actorID uint, now time.Time) (ManagedRepoSyncResult, *models.Repository, *models.Repository) {
	projectID := strings.TrimSpace(item.ProjectID)
	res := ManagedRepoSyncResult{ProjectID: projectID}

	if projectID == "" || projectID == "0" {
		res.Action = "error"
		res.Error = "project_id 不能为空"
		return res, nil, nil
	}

	name := strings.TrimSpace(item.Name)
	sshURL := strings.TrimSpace(item.URL)
	httpURL := strings.TrimSpace(item.HTTPURL)
	if sshURL == "" && httpURL != "" {
		sshURL = httpURL
	}
	if httpURL == "" && sshURL != "" {
		httpURL = formatURLToHTTPS(sshURL)
	}

	var validatedBranch *string
	if item.Branch != nil {
		b := strings.TrimSpace(*item.Branch)
		if b == "" {
			b = "master"
		} else if !isValidBranchName(b) {
			res.Action = "error"
			res.Error = fmt.Sprintf("分支名称 '%s' 不合法", b)
			return res, nil, nil
		}
		validatedBranch = &b
	}

	if item.OwnerID != nil && *item.OwnerID > 0 {
		var owner models.User
		if err := db.Select("id").First(&owner, *item.OwnerID).Error; err != nil {
			res.Action = "error"
			res.Error = fmt.Sprintf("责任人用户 ID %d 不存在", *item.OwnerID)
			return res, nil, nil
		}
	}
	if item.DepartmentID != nil && *item.DepartmentID > 0 {
		var dept models.Department
		if err := db.Select("id").First(&dept, *item.DepartmentID).Error; err != nil {
			res.Action = "error"
			res.Error = fmt.Sprintf("部门 ID %d 不存在", *item.DepartmentID)
			return res, nil, nil
		}
	}

	var resolvedSubsysIdentifier string
	if item.SubsystemID != nil && *item.SubsystemID > 0 {
		var sub models.ArchitectureElement
		if err := db.Select("id, identifier, type").Where("id = ? AND type = ?", *item.SubsystemID, models.ArchTypeSubsystem).First(&sub).Error; err != nil {
			res.Action = "error"
			res.Error = fmt.Sprintf("子系统 ID %d 不存在", *item.SubsystemID)
			return res, nil, nil
		}
		resolvedSubsysIdentifier = sub.Identifier
	}

	var relatedJSON *datatypes.JSON
	if item.RelatedMembers != nil {
		if len(*item.RelatedMembers) == 0 {
			var empty datatypes.JSON
			relatedJSON = &empty
		} else {
			raw, err := json.Marshal(*item.RelatedMembers)
			if err != nil {
				res.Action = "error"
				res.Error = fmt.Sprintf("related_members 序列化失败: %v", err)
				return res, nil, nil
			}
			j := datatypes.JSON(raw)
			relatedJSON = &j
		}
	}

	// 1. 主匹配：按 project_id 查找
	var existing models.Repository
	matched := false
	if err := db.Where("project_id = ?", projectID).First(&existing).Error; err == nil {
		matched = true
	}

	// 2. 兜底匹配：按标准化仓库路径查找历史未回填 project_id 的仓库
	if !matched {
		targetPath := extractRepoPath(sshURL)
		if targetPath == "" && httpURL != "" {
			targetPath = extractRepoPath(httpURL)
		}
		if targetPath != "" {
			var allRepos []models.Repository
			if err := db.Select("id, name, url, http_url, project_id").Find(&allRepos).Error; err == nil {
				for _, r := range allRepos {
					pathMatch := (r.URL != "" && strings.EqualFold(extractRepoPath(r.URL), targetPath)) ||
						(r.HTTPURL != "" && strings.EqualFold(extractRepoPath(r.HTTPURL), targetPath))
					if !pathMatch {
						continue
					}
					if strings.TrimSpace(r.ProjectID) != "" && strings.TrimSpace(r.ProjectID) != projectID {
						res.Action = "conflict"
						res.BenchRepoID = r.ID
						res.Error = fmt.Sprintf("代码仓路径 '%s' 已被其他项目 (ProjectID: %s) 占用", targetPath, r.ProjectID)
						return res, nil, nil
					}
					if err := db.First(&existing, r.ID).Error; err == nil {
						matched = true
					}
					break
				}
			}
		}
	}

	if matched {
		effectiveGroupPath := existing.ManagedGroupPath
		if item.ManagedGroupPath != nil {
			effectiveGroupPath = strings.TrimSpace(*item.ManagedGroupPath)
		}
		effectiveSSHURL := existing.URL
		if sshURL != "" {
			effectiveSSHURL = sshURL
		}
		effectiveHTTPURL := existing.HTTPURL
		if httpURL != "" {
			effectiveHTTPURL = httpURL
		}
		targetPath := extractRepoPath(effectiveSSHURL)
		if targetPath == "" && effectiveHTTPURL != "" {
			targetPath = extractRepoPath(effectiveHTTPURL)
		}
		targetGroupPath := extractRepoGroupPath(effectiveGroupPath, effectiveSSHURL, effectiveHTTPURL)

		// 路径冲突校验（防止更新后与既有其他仓库指向同一物理路径）
		if targetPath != "" && (sshURL != "" || httpURL != "") {
			var otherRepos []models.Repository
			if err := db.Select("id, url, http_url").Where("id != ?", existing.ID).Find(&otherRepos).Error; err == nil {
				for _, r := range otherRepos {
					if (r.URL != "" && strings.EqualFold(extractRepoPath(r.URL), targetPath)) ||
						(r.HTTPURL != "" && strings.EqualFold(extractRepoPath(r.HTTPURL), targetPath)) {
						res.Action = "conflict"
						res.BenchRepoID = r.ID
						res.Error = fmt.Sprintf("代码仓路径 '%s' 与既有仓库 (ID: %d) 冲突", targetPath, r.ID)
						return res, nil, nil
					}
				}
			}
		}

		// 同组改名查重（允许跨代码组同名仓并存）
		if name != "" && !strings.EqualFold(name, existing.Name) {
			var sameNameRepos []models.Repository
			if err := db.Select("id, name, url, http_url, managed_group_path").
				Where("LOWER(name) = LOWER(?) AND id != ?", name, existing.ID).
				Find(&sameNameRepos).Error; err == nil {
				for _, cand := range sameNameRepos {
					candGroupPath := extractRepoGroupPath(cand.ManagedGroupPath, cand.URL, cand.HTTPURL)
					if strings.EqualFold(candGroupPath, targetGroupPath) {
						res.Action = "conflict"
						res.BenchRepoID = cand.ID
						if targetGroupPath != "" {
							res.Error = fmt.Sprintf("代码组 '%s' 下代码仓名称 '%s' 与既有仓库 (ID: %d) 冲突", targetGroupPath, name, cand.ID)
						} else {
							res.Error = fmt.Sprintf("代码仓名称 '%s' 与既有仓库 (ID: %d) 冲突", name, cand.ID)
						}
						return res, nil, nil
					}
				}
			}
		}

		beforeSnap := existing
		effectiveArchived := existing.IsArchived
		if item.IsArchived != nil {
			effectiveArchived = *item.IsArchived
		}
		desiredActive := existing.IsActive
		if item.IsActive != nil {
			desiredActive = *item.IsActive
		} else if item.IsArchived != nil && !*item.IsArchived {
			desiredActive = true
		}
		effectiveActive := !effectiveArchived && desiredActive

		updates := map[string]interface{}{
			"project_id":       projectID,
			"source_type":      "managed",
			"is_archived":      effectiveArchived,
			"is_active":        effectiveActive,
			"source_synced_at": &now,
		}
		if name != "" {
			updates["name"] = name
		}
		if sshURL != "" {
			updates["url"] = sshURL
		}
		if httpURL != "" {
			updates["http_url"] = httpURL
		}
		if validatedBranch != nil {
			updates["branch"] = *validatedBranch
		}
		if item.OwnerID != nil && *item.OwnerID > 0 {
			updates["owner_id"] = *item.OwnerID
		}
		if item.DepartmentID != nil {
			if *item.DepartmentID == 0 {
				updates["department_id"] = nil
			} else {
				updates["department_id"] = *item.DepartmentID
			}
		}
		if item.SubsystemID != nil {
			if *item.SubsystemID == 0 {
				updates["subsystem_id"] = nil
				updates["service_group"] = ""
			} else {
				updates["subsystem_id"] = *item.SubsystemID
				updates["service_group"] = resolvedSubsysIdentifier
			}
		}
		if relatedJSON != nil {
			if len(*relatedJSON) == 0 {
				updates["related_members"] = nil
			} else {
				updates["related_members"] = *relatedJSON
			}
		}
		if item.ManagedGroupPath != nil {
			updates["managed_group_path"] = strings.TrimSpace(*item.ManagedGroupPath)
		}

		if err := db.Model(&existing).Updates(updates).Error; err != nil {
			res.Action = "error"
			res.Error = fmt.Sprintf("更新仓库失败: %v", err)
			return res, nil, nil
		}

		var afterSnap models.Repository
		if err := db.First(&afterSnap, existing.ID).Error; err != nil {
			res.Action = "error"
			res.Error = fmt.Sprintf("回查更新后仓库失败: %v", err)
			return res, nil, nil
		}
		res.Action = "updated"
		res.BenchRepoID = afterSnap.ID
		return res, &beforeSnap, &afterSnap
	}

	// 3. 新建分支：校验必填与同代码组内同名冲突（允许跨组同名仓并存）
	if name == "" || sshURL == "" {
		res.Action = "error"
		res.Error = "新建仓库时 name 与 url 不能为空"
		return res, nil, nil
	}
	groupPath := ""
	if item.ManagedGroupPath != nil {
		groupPath = strings.TrimSpace(*item.ManagedGroupPath)
	}
	targetGroupPath := extractRepoGroupPath(groupPath, sshURL, httpURL)
	var sameNameRepos []models.Repository
	if err := db.Select("id, name, url, http_url, managed_group_path").
		Where("LOWER(name) = LOWER(?)", name).
		Find(&sameNameRepos).Error; err == nil {
		for _, cand := range sameNameRepos {
			candGroupPath := extractRepoGroupPath(cand.ManagedGroupPath, cand.URL, cand.HTTPURL)
			if strings.EqualFold(candGroupPath, targetGroupPath) {
				res.Action = "conflict"
				res.BenchRepoID = cand.ID
				if targetGroupPath != "" {
					res.Error = fmt.Sprintf("代码组 '%s' 下代码仓名称 '%s' 已存在于仓库 (ID: %d)", targetGroupPath, name, cand.ID)
				} else {
					res.Error = fmt.Sprintf("代码仓名称 '%s' 已存在于仓库 (ID: %d)", name, cand.ID)
				}
				return res, nil, nil
			}
		}
	}

	branch := "master"
	if validatedBranch != nil {
		branch = *validatedBranch
	}
	ownerID := actorID
	if item.OwnerID != nil && *item.OwnerID > 0 {
		ownerID = *item.OwnerID
	}
	var deptID *uint
	if item.DepartmentID != nil && *item.DepartmentID > 0 {
		v := *item.DepartmentID
		deptID = &v
	}
	var subsysID *uint
	if item.SubsystemID != nil && *item.SubsystemID > 0 {
		v := *item.SubsystemID
		subsysID = &v
	}
	effectiveArchived := item.IsArchived != nil && *item.IsArchived
	desiredActive := true
	if item.IsActive != nil {
		desiredActive = *item.IsActive
	}
	effectiveActive := !effectiveArchived && desiredActive

	newRepo := models.Repository{
		DepartmentID:     deptID,
		Name:             name,
		ProjectID:        projectID,
		URL:              sshURL,
		HTTPURL:          httpURL,
		OwnerID:          ownerID,
		Branch:           branch,
		SubsystemID:      subsysID,
		ServiceGroup:     resolvedSubsysIdentifier,
		IsActive:         effectiveActive,
		SourceType:       "managed",
		ManagedGroupPath: groupPath,
		IsArchived:       effectiveArchived,
		SourceSyncedAt:   &now,
	}
	if relatedJSON != nil && len(*relatedJSON) > 0 {
		newRepo.RelatedMembers = *relatedJSON
	}

	if err := db.Create(&newRepo).Error; err != nil {
		res.Action = "error"
		res.Error = fmt.Sprintf("创建仓库失败: %v", err)
		return res, nil, nil
	}

	res.Action = "created"
	res.BenchRepoID = newRepo.ID
	return res, nil, &newRepo
}

// DeactivateReposFromManaged 对取消纳管的代码仓执行软停用（保留历史记录与外键引用），并统计受影响的架构元素数。
func DeactivateReposFromManaged(c *gin.Context) {
	var req DeactivateReposFromManagedRequest
	if err := c.ShouldBindJSON(&req); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if len(req.ProjectIDs) == 0 || len(req.ProjectIDs) > maxSyncBatchSize {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("project_ids 数量必须在 1 到 %d 之间", maxSyncBatchSize)})
		return
	}

	now := time.Now()
	results := make([]DeactivateRepoResult, 0, len(req.ProjectIDs))
	deactivatedCount := 0

	for _, rawPID := range req.ProjectIDs {
		pid := strings.TrimSpace(rawPID)
		if pid == "" {
			results = append(results, DeactivateRepoResult{
				ProjectID: pid,
				Action:    "error",
				Error:     "project_id 不能为空",
			})
			continue
		}

		var repo models.Repository
		if err := database.DB.Where("project_id = ?", pid).First(&repo).Error; err != nil {
			fallbackID := uint(0)
			if req.BenchRepoIDs != nil {
				fallbackID = req.BenchRepoIDs[pid]
			}
			if fallbackID == 0 || database.DB.Where("id = ? AND (project_id = '' OR project_id = ?)", fallbackID, pid).First(&repo).Error != nil {
				results = append(results, DeactivateRepoResult{
					ProjectID: pid,
					Action:    "not_found",
				})
				continue
			}
		}

		updates := map[string]interface{}{
			"is_active":        false,
			"source_synced_at": &now,
		}
		if strings.TrimSpace(repo.ProjectID) == "" {
			updates["project_id"] = pid
		}
		if err := database.DB.Model(&repo).Updates(updates).Error; err != nil {
			results = append(results, DeactivateRepoResult{
				ProjectID:   pid,
				BenchRepoID: repo.ID,
				Action:      "error",
				Error:       err.Error(),
			})
			continue
		}

		var archCount int64
		if err := database.DB.Model(&models.ArchitectureElement{}).Where("repo_id = ?", repo.ID).Count(&archCount).Error; err != nil {
			archCount = 0
		}

		deactivatedCount++
		results = append(results, DeactivateRepoResult{
			ProjectID:         pid,
			BenchRepoID:       repo.ID,
			AffectedArchCount: archCount,
			Action:            "deactivated",
		})
	}

	commonAudit.SetAuditContext(c, "repo", "deactivate", models.AuditLevelP1,
		fmt.Sprintf("取消纳管软停用代码仓: 共 %d 个 (原因: %s)", deactivatedCount, strings.TrimSpace(req.Reason)),
		"repository", fmt.Sprintf("batch=%d", len(req.ProjectIDs)), "批量取消纳管",
		nil, map[string]interface{}{"reason": req.Reason, "results": results})

	c.JSON(http.StatusOK, gin.H{
		"results": results,
	})
}

// populateRepoArchModules 批量查询当前页代码仓绑定的架构元素，并计算各自完整的产品/子系统/模块路径（零 N+1）。
func populateRepoArchModules(db *gorm.DB, repos []models.Repository) error {
	if db == nil || len(repos) == 0 {
		return nil
	}

	repoIDs := make([]uint, 0, len(repos))
	for _, r := range repos {
		repoIDs = append(repoIDs, r.ID)
	}

	var bound []models.ArchitectureElement
	if err := db.Where("repo_id IN ?", repoIDs).Order("id ASC").Find(&bound).Error; err != nil {
		return err
	}
	if len(bound) == 0 {
		return nil
	}

	var allNodes []struct {
		ID         uint
		ParentID   *uint
		NameCn     string
		Identifier string
	}
	if err := db.Model(&models.ArchitectureElement{}).
		Select("id, parent_id, name_cn, identifier").
		Find(&allNodes).Error; err != nil {
		return err
	}

	type lightArchMeta struct {
		ParentID *uint
		Label    string
	}
	nodeMap := make(map[uint]lightArchMeta, len(allNodes))
	for _, n := range allNodes {
		label := n.NameCn
		if label == "" {
			label = n.Identifier
		}
		nodeMap[n.ID] = lightArchMeta{ParentID: n.ParentID, Label: label}
	}

	buildFullPath := func(startID uint) string {
		parts := make([]string, 0, 4)
		visited := make(map[uint]bool, 8)
		currID := startID
		for currID > 0 && !visited[currID] {
			visited[currID] = true
			meta, ok := nodeMap[currID]
			if !ok {
				break
			}
			parts = append(parts, meta.Label)
			if meta.ParentID == nil {
				break
			}
			currID = *meta.ParentID
		}
		for i, j := 0, len(parts)-1; i < j; i, j = i+1, j-1 {
			parts[i], parts[j] = parts[j], parts[i]
		}
		return strings.Join(parts, " / ")
	}

	grouped := make(map[uint][]models.RepoArchBinding, len(repos))
	for _, el := range bound {
		if el.RepoID == nil {
			continue
		}
		grouped[*el.RepoID] = append(grouped[*el.RepoID], models.RepoArchBinding{
			ID:           el.ID,
			Identifier:   el.Identifier,
			NameCn:       el.NameCn,
			NameEn:       el.NameEn,
			Type:         el.Type,
			ParentID:     el.ParentID,
			FDCode:       el.FDCode,
			Subdirectory: el.Subdirectory,
			FullPath:     buildFullPath(el.ID),
		})
	}

	for i := range repos {
		list := grouped[repos[i].ID]
		repos[i].ArchModuleCount = len(list)
		repos[i].ArchModules = list
	}
	return nil
}
