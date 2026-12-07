package handlers

import (
	"bytes"
	"encoding/json"
	"fmt"
	"net/http"
	"regexp"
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

// optionalUint 区分 JSON 请求中“字段未传入”、“显式传 null（清空）”与“传入非空 uint”三种状态。
type optionalUint struct {
	Set   bool
	Value *uint
}

// UnmarshalJSON 解析可空无符号整数并记录字段是否显式出现。
func (o *optionalUint) UnmarshalJSON(data []byte) error {
	o.Set = true
	trimmed := bytes.TrimSpace(data)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		o.Value = nil
		return nil
	}
	var v uint
	if err := json.Unmarshal(trimmed, &v); err != nil {
		return err
	}
	o.Value = &v
	return nil
}

var (
	archIdentifierRegex = regexp.MustCompile(`^[A-Z0-9_-]+$`)
	archArtifactSegRe   = regexp.MustCompile(`^[A-Za-z0-9_.\-]+:(SCH|LCH|MCH|DHH)(,(SCH|LCH|MCH|DHH))*$`)
	archFDCodeRegex     = regexp.MustCompile(`^FD\d{4}$`)
)

func isValidArchType(t string) bool {
	switch t {
	case models.ArchTypeProduct, models.ArchTypeSubsystem, models.ArchTypeGroup, models.ArchTypeModule:
		return true
	default:
		return false
	}
}

func cleanRelPathSegment(seg string) (string, error) {
	s := strings.TrimSpace(seg)
	for strings.HasPrefix(s, "./") || strings.HasPrefix(s, "/") {
		s = strings.TrimPrefix(s, "./")
		s = strings.TrimPrefix(s, "/")
		s = strings.TrimSpace(s)
	}
	if s == "." {
		return "", nil
	}
	if s == "" {
		return "", nil
	}
	for _, part := range strings.Split(s, "/") {
		if part == ".." {
			return "", fmt.Errorf("路径不允许包含 '..' 上级跳转")
		}
	}
	return strings.TrimSuffix(s, "/"), nil
}

const maxRelatedDevelopers = 50

func extractCurrentUserID(c *gin.Context) *uint {
	if c == nil {
		return nil
	}
	if uc := commonAuth.GetUserContext(c); uc != nil && uc.UserID > 0 {
		id := uc.UserID
		return &id
	}
	raw, exists := c.Get("userID")
	if !exists || raw == nil {
		return nil
	}
	switch v := raw.(type) {
	case uint:
		if v > 0 {
			return &v
		}
	case int:
		if v > 0 {
			id := uint(v)
			return &id
		}
	case int64:
		if v > 0 {
			id := uint(v)
			return &id
		}
	case float64:
		if v > 0 {
			id := uint(v)
			return &id
		}
	}
	return nil
}

func normalizeRelatedDevelopersList(list []string) (datatypes.JSON, error) {
	if len(list) == 0 {
		return nil, nil
	}
	seen := make(map[string]bool, len(list))
	deduped := make([]string, 0, len(list))
	for _, item := range list {
		trimmed := strings.TrimSpace(item)
		if trimmed == "" || seen[trimmed] {
			continue
		}
		seen[trimmed] = true
		deduped = append(deduped, trimmed)
		if len(deduped) > maxRelatedDevelopers {
			return nil, fmt.Errorf("相关开发人员最多不能超过 %d 人", maxRelatedDevelopers)
		}
	}
	if len(deduped) == 0 {
		return nil, nil
	}
	raw, err := json.Marshal(deduped)
	if err != nil {
		return nil, fmt.Errorf("相关开发人员序列化失败: %w", err)
	}
	return datatypes.JSON(raw), nil
}

func normalizeRelatedDevelopersJSON(raw datatypes.JSON) (datatypes.JSON, error) {
	trimmed := bytes.TrimSpace(raw)
	if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
		return nil, nil
	}
	var list []string
	if err := json.Unmarshal(trimmed, &list); err != nil {
		return nil, fmt.Errorf("相关开发人员格式非法，应为字符串数组")
	}
	return normalizeRelatedDevelopersList(list)
}

func populateRelatedDeveloperUsers(db *gorm.DB, elements []models.ArchitectureElement) {
	if db == nil || len(elements) == 0 {
		return
	}
	parsedKeys := make([][]string, len(elements))
	var numericIDs []uint
	var empIDs []string
	seenNumeric := make(map[uint]bool)
	seenEmp := make(map[string]bool)

	for idx, el := range elements {
		trimmed := bytes.TrimSpace(el.RelatedDevelopers)
		if len(trimmed) == 0 || bytes.Equal(trimmed, []byte("null")) {
			continue
		}
		var keys []string
		if err := json.Unmarshal(trimmed, &keys); err != nil || len(keys) == 0 {
			continue
		}
		parsedKeys[idx] = keys
		for _, k := range keys {
			k = strings.TrimSpace(k)
			if k == "" {
				continue
			}
			if num, err := strconv.ParseUint(k, 10, 64); err == nil && num > 0 {
				uid := uint(num)
				if !seenNumeric[uid] {
					seenNumeric[uid] = true
					numericIDs = append(numericIDs, uid)
				}
			}
			if !seenEmp[k] {
				seenEmp[k] = true
				empIDs = append(empIDs, k)
			}
		}
	}

	if len(numericIDs) == 0 && len(empIDs) == 0 {
		return
	}

	var users []models.User
	q := db.Model(&models.User{})
	switch {
	case len(numericIDs) > 0 && len(empIDs) > 0:
		q = q.Where("id IN ? OR employee_id IN ?", numericIDs, empIDs)
	case len(numericIDs) > 0:
		q = q.Where("id IN ?", numericIDs)
	default:
		q = q.Where("employee_id IN ?", empIDs)
	}
	if err := q.Find(&users).Error; err != nil {
		return
	}

	byID := make(map[string]models.User, len(users))
	byEmp := make(map[string]models.User, len(users))
	for _, u := range users {
		byID[strconv.FormatUint(uint64(u.ID), 10)] = u
		if u.EmployeeID != "" {
			byEmp[u.EmployeeID] = u
		}
	}

	for idx := range elements {
		keys := parsedKeys[idx]
		if len(keys) == 0 {
			continue
		}
		matched := make([]models.User, 0, len(keys))
		addedID := make(map[uint]bool, len(keys))
		for _, rawKey := range keys {
			k := strings.TrimSpace(rawKey)
			if k == "" {
				continue
			}
			var found models.User
			ok := false
			if u, exists := byID[k]; exists {
				found = u
				ok = true
			} else if u, exists := byEmp[k]; exists {
				found = u
				ok = true
			}
			if ok && !addedID[found.ID] {
				addedID[found.ID] = true
				matched = append(matched, found)
			}
		}
		if len(matched) > 0 {
			elements[idx].RelatedDeveloperUsers = matched
		}
	}
}

func normalizeSubdirField(raw string) (string, error) {
	seg, err := cleanRelPathSegment(raw)
	if err != nil {
		return "", fmt.Errorf("子目录路径不允许包含 '..' 路径跳转")
	}
	return seg, nil
}

func normalizeAndValidateArtifacts(raw string) (string, error) {
	raw = strings.TrimSpace(raw)
	if raw == "" {
		return "", nil
	}
	parts := strings.Split(raw, ";")
	cleaned := make([]string, 0, len(parts))
	for _, p := range parts {
		seg := strings.TrimSpace(p)
		if seg == "" {
			continue
		}
		if !archArtifactSegRe.MatchString(seg) {
			return "", fmt.Errorf("构建产物格式非法，应为 名称:SCH/LCH/MCH/DHH（多项以分号分隔）")
		}
		colonIdx := strings.Index(seg, ":")
		arches := strings.Split(seg[colonIdx+1:], ",")
		seen := make(map[string]bool, len(arches))
		for _, a := range arches {
			if seen[a] {
				return "", fmt.Errorf("构建产物 %q 存在重复的硬件架构后缀 %s", seg, a)
			}
			seen[a] = true
		}
		cleaned = append(cleaned, seg)
	}
	return strings.Join(cleaned, ";"), nil
}

func normalizeAndValidateFDCode(raw string) (string, error) {
	code := strings.ToUpper(strings.TrimSpace(raw))
	if code == "" {
		return "", nil
	}
	if !archFDCodeRegex.MatchString(code) {
		return "", fmt.Errorf("所属FD格式非法，应为 FD 加 4 位数字（如 FD0102）")
	}
	return code, nil
}

func validateArchHierarchy(db *gorm.DB, selfID uint, nodeType string, parentID *uint) error {
	if selfID > 0 && parentID != nil {
		if *parentID == selfID {
			return fmt.Errorf("架构元素不能将自身设置为父节点")
		}
		if isDescendantOf(*parentID, selfID) {
			return fmt.Errorf("检测到循环引用：父节点不能是该节点自身的子孙节点")
		}
	}

	var parent models.ArchitectureElement
	if parentID != nil {
		if err := db.First(&parent, *parentID).Error; err != nil {
			return fmt.Errorf("父级架构元素不存在")
		}
	}

	switch nodeType {
	case models.ArchTypeProduct:
		if parentID != nil {
			return fmt.Errorf("产品/系统节点必须作为顶层节点，不能设置父节点")
		}
		if selfID > 0 {
			var badChildCount int64
			if err := db.Model(&models.ArchitectureElement{}).
				Where("parent_id = ? AND type != ?", selfID, models.ArchTypeSubsystem).
				Count(&badChildCount).Error; err != nil {
				return err
			}
			if badChildCount > 0 {
				return fmt.Errorf("产品/系统节点下的直接子节点必须全部为子系统")
			}
		}
	case models.ArchTypeSubsystem:
		if parentID == nil {
			return fmt.Errorf("子系统必须指定所属的产品/系统节点")
		}
		if parent.Type != models.ArchTypeProduct {
			return fmt.Errorf("子系统的父节点类型必须为产品/系统")
		}
		if selfID > 0 {
			var badChildCount int64
			if err := db.Model(&models.ArchitectureElement{}).
				Where("parent_id = ? AND type IN ?", selfID, []string{models.ArchTypeProduct, models.ArchTypeSubsystem}).
				Count(&badChildCount).Error; err != nil {
				return err
			}
			if badChildCount > 0 {
				return fmt.Errorf("子系统下不能挂载产品或子系统节点")
			}
		}
	case models.ArchTypeGroup:
		if parentID == nil {
			return fmt.Errorf("功能组必须指定父级子系统或上级功能组")
		}
		if parent.Type != models.ArchTypeSubsystem && parent.Type != models.ArchTypeGroup {
			return fmt.Errorf("功能组的父节点类型必须为子系统或功能组")
		}
		if selfID > 0 {
			var badChildCount int64
			if err := db.Model(&models.ArchitectureElement{}).
				Where("parent_id = ? AND type IN ?", selfID, []string{models.ArchTypeProduct, models.ArchTypeSubsystem}).
				Count(&badChildCount).Error; err != nil {
				return err
			}
			if badChildCount > 0 {
				return fmt.Errorf("功能组下不能挂载产品或子系统节点")
			}
		}
	case models.ArchTypeModule:
		if parentID == nil {
			return fmt.Errorf("功能模块必须指定父级功能组或子系统")
		}
		if parent.Type != models.ArchTypeGroup && parent.Type != models.ArchTypeSubsystem {
			return fmt.Errorf("功能模块的父节点类型必须为功能组或子系统")
		}
		if selfID > 0 {
			var childCount int64
			if err := db.Model(&models.ArchitectureElement{}).Where("parent_id = ?", selfID).Count(&childCount).Error; err != nil {
				return err
			}
			if childCount > 0 {
				return fmt.Errorf("该节点下存在子架构元素，不能修改为功能模块")
			}
		}
	default:
		return fmt.Errorf("无效的节点类型")
	}
	return nil
}

type lightArchNode struct {
	ID         uint
	Type       string
	ParentID   *uint
	Identifier string
}

func resolveRootProductIDFromMap(startParentID *uint, nodeMap map[uint]lightArchNode) uint {
	if startParentID == nil {
		return 0
	}
	visited := make(map[uint]bool, 8)
	currID := *startParentID
	for currID > 0 && !visited[currID] {
		visited[currID] = true
		n, ok := nodeMap[currID]
		if !ok {
			return 0
		}
		if n.Type == models.ArchTypeProduct {
			return n.ID
		}
		if n.ParentID == nil {
			return 0
		}
		currID = *n.ParentID
	}
	return 0
}

func validateArchUniqueness(db *gorm.DB, excludeID uint, nodeType string, identifier string, parentID *uint) error {
	switch nodeType {
	case models.ArchTypeProduct:
		q := db.Model(&models.ArchitectureElement{}).
			Where("type = ? AND UPPER(identifier) = UPPER(?)", models.ArchTypeProduct, identifier)
		if excludeID > 0 {
			q = q.Where("id != ?", excludeID)
		}
		var cnt int64
		if err := q.Count(&cnt).Error; err != nil {
			return err
		}
		if cnt > 0 {
			return fmt.Errorf("产品/系统标识 %q 已存在", identifier)
		}
	case models.ArchTypeSubsystem:
		if parentID == nil {
			return nil
		}
		q := db.Model(&models.ArchitectureElement{}).
			Where("type = ? AND parent_id = ? AND UPPER(identifier) = UPPER(?)", models.ArchTypeSubsystem, *parentID, identifier)
		if excludeID > 0 {
			q = q.Where("id != ?", excludeID)
		}
		var cnt int64
		if err := q.Count(&cnt).Error; err != nil {
			return err
		}
		if cnt > 0 {
			return fmt.Errorf("同一产品/系统下已存在相同标识的子系统 %q", identifier)
		}
	case models.ArchTypeGroup:
		if parentID == nil {
			return nil
		}
		q := db.Model(&models.ArchitectureElement{}).
			Where("type = ? AND parent_id = ? AND UPPER(identifier) = UPPER(?)", models.ArchTypeGroup, *parentID, identifier)
		if excludeID > 0 {
			q = q.Where("id != ?", excludeID)
		}
		var cnt int64
		if err := q.Count(&cnt).Error; err != nil {
			return err
		}
		if cnt > 0 {
			return fmt.Errorf("同一父节点下已存在相同标识的功能组 %q", identifier)
		}
	case models.ArchTypeModule:
		var nodes []lightArchNode
		if err := db.Model(&models.ArchitectureElement{}).
			Select("id, type, parent_id, identifier").
			Find(&nodes).Error; err != nil {
			return err
		}
		nodeMap := make(map[uint]lightArchNode, len(nodes))
		for _, n := range nodes {
			nodeMap[n.ID] = n
		}
		targetRootProductID := resolveRootProductIDFromMap(parentID, nodeMap)
		for _, n := range nodes {
			if n.ID == excludeID || n.Type != models.ArchTypeModule {
				continue
			}
			if !strings.EqualFold(n.Identifier, identifier) {
				continue
			}
			if resolveRootProductIDFromMap(n.ParentID, nodeMap) == targetRootProductID {
				return fmt.Errorf("同一产品/系统下已存在相同标识的功能模块 %q", identifier)
			}
		}
	}
	return nil
}

// GetArchElements returns all architecture elements
func GetArchElements(c *gin.Context) {
	var elements []models.ArchitectureElement
	if err := database.DB.Preload("Repo").Preload("Owner").Preload("Creator").Preload("Updater").Order("id ASC").Find(&elements).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch architecture elements: " + err.Error()})
		return
	}
	populateRelatedDeveloperUsers(database.DB, elements)
	c.JSON(http.StatusOK, elements)
}

// CreateArchElement creates a new architecture element
func CreateArchElement(c *gin.Context) {
	var element models.ArchitectureElement
	if err := c.ShouldBindJSON(&element); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	element.Identifier = strings.ToUpper(strings.TrimSpace(element.Identifier))
	element.NameCn = strings.TrimSpace(element.NameCn)
	element.NameEn = strings.TrimSpace(element.NameEn)
	element.Type = strings.TrimSpace(element.Type)
	element.Description = strings.TrimSpace(element.Description)

	if element.Identifier == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "标识名称不能为空"})
		return
	}
	if !archIdentifierRegex.MatchString(element.Identifier) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "标识名称必须由大写英文字母、数字、下划线或连字符组成"})
		return
	}
	if element.NameCn == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "中文名称不能为空"})
		return
	}
	if element.NameEn == "" {
		c.JSON(http.StatusBadRequest, gin.H{"error": "英文名称不能为空"})
		return
	}
	if !isValidArchType(element.Type) {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的节点类型"})
		return
	}

	artifacts, err := normalizeAndValidateArtifacts(element.Artifacts)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	element.Artifacts = artifacts

	fdCode, err := normalizeAndValidateFDCode(element.FDCode)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	element.FDCode = fdCode

	subdir, err := normalizeSubdirField(element.Subdirectory)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	if subdir != "" && element.RepoID == nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "未关联代码仓时不能设置子目录路径"})
		return
	}
	element.Subdirectory = subdir

	relatedDevs, err := normalizeRelatedDevelopersJSON(element.RelatedDevelopers)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}
	element.RelatedDevelopers = relatedDevs

	actorID := extractCurrentUserID(c)
	element.CreatedBy = actorID
	element.UpdatedBy = actorID

	if err := validateArchHierarchy(database.DB, 0, element.Type, element.ParentID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if err := validateArchUniqueness(database.DB, 0, element.Type, element.Identifier, element.ParentID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if element.OwnerID != nil {
		var owner models.User
		if err := database.DB.First(&owner, *element.OwnerID).Error; err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "所选责任人不存在"})
			return
		}
	}

	if element.RepoID != nil {
		var repo models.Repository
		if err := database.DB.First(&repo, *element.RepoID).Error; err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "关联代码仓不存在"})
			return
		}
	}

	if err := database.DB.Create(&element).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "创建架构元素失败: " + err.Error()})
		return
	}

	if err := database.DB.Preload("Repo").Preload("Owner").Preload("Creator").Preload("Updater").First(&element, element.ID).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "获取新增架构元素失败: " + err.Error()})
		return
	}
	elems := []models.ArchitectureElement{element}
	populateRelatedDeveloperUsers(database.DB, elems)
	element = elems[0]

	commonAudit.SetAuditContext(c, "arch", "create", models.AuditLevelP1,
		fmt.Sprintf("创建了架构元素: %s [%s]", element.NameCn, element.Identifier),
		"architecture_element", fmt.Sprintf("%d", element.ID), element.NameCn,
		nil, element)

	c.JSON(http.StatusCreated, element)
}

// UpdateArchElement updates an architecture element
func UpdateArchElement(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的ID格式"})
		return
	}

	var element models.ArchitectureElement
	if err := database.DB.Preload("Repo").Preload("Owner").Preload("Creator").Preload("Updater").First(&element, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "架构元素不存在"})
		return
	}
	before := element

	var input struct {
		Identifier        *string      `json:"identifier"`
		NameCn            *string      `json:"name_cn"`
		NameEn            *string      `json:"name_en"`
		Type              *string      `json:"type"`
		ParentID          optionalUint `json:"parent_id"`
		OwnerID           optionalUint `json:"owner_id"`
		RepoID            optionalUint `json:"repo_id"`
		Artifacts         *string      `json:"artifacts"`
		FDCode            *string      `json:"fd_code"`
		Subdirectory      *string      `json:"subdirectory"`
		RelatedDevelopers *[]string    `json:"related_developers"`
		Description       *string      `json:"description"`
	}

	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	updates := map[string]interface{}{}
	targetIdentifier := element.Identifier
	targetType := element.Type
	targetParentID := element.ParentID
	targetRepoID := element.RepoID

	if input.Identifier != nil {
		cleanedID := strings.ToUpper(strings.TrimSpace(*input.Identifier))
		if cleanedID == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "标识名称不能为空"})
			return
		}
		if !archIdentifierRegex.MatchString(cleanedID) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "标识名称必须由大写英文字母、数字、下划线或连字符组成"})
			return
		}
		targetIdentifier = cleanedID
		updates["identifier"] = cleanedID
	}
	if input.NameCn != nil {
		trimmed := strings.TrimSpace(*input.NameCn)
		if trimmed == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "中文名称不能为空"})
			return
		}
		updates["name_cn"] = trimmed
	}
	if input.NameEn != nil {
		trimmed := strings.TrimSpace(*input.NameEn)
		if trimmed == "" {
			c.JSON(http.StatusBadRequest, gin.H{"error": "英文名称不能为空"})
			return
		}
		updates["name_en"] = trimmed
	}
	if input.Type != nil {
		trimmed := strings.TrimSpace(*input.Type)
		if !isValidArchType(trimmed) {
			c.JSON(http.StatusBadRequest, gin.H{"error": "无效的节点类型"})
			return
		}
		targetType = trimmed
		updates["type"] = trimmed
	}
	if input.ParentID.Set {
		if input.ParentID.Value == nil {
			targetParentID = nil
			updates["parent_id"] = nil
		} else {
			newParentID := *input.ParentID.Value
			targetParentID = &newParentID
			updates["parent_id"] = newParentID
		}
	}

	if err := validateArchHierarchy(database.DB, uint(id), targetType, targetParentID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if err := validateArchUniqueness(database.DB, uint(id), targetType, targetIdentifier, targetParentID); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if input.OwnerID.Set {
		if input.OwnerID.Value == nil {
			updates["owner_id"] = nil
		} else {
			newOwnerID := *input.OwnerID.Value
			var owner models.User
			if err := database.DB.First(&owner, newOwnerID).Error; err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "所选责任人不存在"})
				return
			}
			updates["owner_id"] = newOwnerID
		}
	}
	if input.RepoID.Set {
		if input.RepoID.Value == nil {
			targetRepoID = nil
			updates["repo_id"] = nil
		} else {
			newRepoID := *input.RepoID.Value
			var repo models.Repository
			if err := database.DB.First(&repo, newRepoID).Error; err != nil {
				c.JSON(http.StatusBadRequest, gin.H{"error": "关联代码仓不存在"})
				return
			}
			targetRepoID = &newRepoID
			updates["repo_id"] = newRepoID
		}
	}
	if input.Artifacts != nil {
		art, err := normalizeAndValidateArtifacts(*input.Artifacts)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		updates["artifacts"] = art
	}
	if input.FDCode != nil {
		fd, err := normalizeAndValidateFDCode(*input.FDCode)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		updates["fd_code"] = fd
	}
	if input.Subdirectory != nil {
		sd, err := normalizeSubdirField(*input.Subdirectory)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if sd != "" && targetRepoID == nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": "未关联代码仓时不能设置子目录路径"})
			return
		}
		updates["subdirectory"] = sd
	} else if input.RepoID.Set && input.RepoID.Value == nil && element.Subdirectory != "" {
		updates["subdirectory"] = ""
	}
	if input.RelatedDevelopers != nil {
		relJSON, err := normalizeRelatedDevelopersList(*input.RelatedDevelopers)
		if err != nil {
			c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
			return
		}
		if len(relJSON) == 0 {
			updates["related_developers"] = nil
		} else {
			updates["related_developers"] = relJSON
		}
	}
	if input.Description != nil {
		updates["description"] = strings.TrimSpace(*input.Description)
	}

	if len(updates) > 0 {
		if actorID := extractCurrentUserID(c); actorID != nil {
			updates["updated_by"] = *actorID
		}
		updates["updated_at"] = time.Now()
		err = database.DB.Transaction(func(tx *gorm.DB) error {
			if err := tx.Model(&models.ArchitectureElement{}).Where("id = ?", element.ID).Updates(updates).Error; err != nil {
				return err
			}
			if before.Type == models.ArchTypeSubsystem && targetType == models.ArchTypeSubsystem && targetIdentifier != before.Identifier {
				if err := tx.Model(&models.Repository{}).
					Where("subsystem_id = ?", before.ID).
					Update("service_group", targetIdentifier).Error; err != nil {
					return err
				}
			}
			return nil
		})
		if err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "更新架构元素失败: " + err.Error()})
			return
		}
	}

	var updated models.ArchitectureElement
	if err := database.DB.Preload("Repo").Preload("Owner").Preload("Creator").Preload("Updater").First(&updated, id).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "获取更新后的架构元素失败: " + err.Error()})
		return
	}
	updatedElems := []models.ArchitectureElement{updated}
	populateRelatedDeveloperUsers(database.DB, updatedElems)
	updated = updatedElems[0]

	commonAudit.SetAuditContext(c, "arch", "update", models.AuditLevelP1,
		fmt.Sprintf("修改了架构元素: %s [%s]", updated.NameCn, updated.Identifier),
		"architecture_element", fmt.Sprintf("%d", updated.ID), updated.NameCn,
		before, updated)

	c.JSON(http.StatusOK, updated)
}

// DeleteArchElement deletes an architecture element
func DeleteArchElement(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无效的ID格式"})
		return
	}

	var element models.ArchitectureElement
	if err := database.DB.First(&element, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "架构元素不存在"})
		return
	}

	var count int64
	if err := database.DB.Model(&models.ArchitectureElement{}).Where("parent_id = ?", id).Count(&count).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "查询子架构元素失败: " + err.Error()})
		return
	}
	if count > 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "无法删除：该节点下存在子架构元素"})
		return
	}

	if element.Type == models.ArchTypeSubsystem {
		var repoCount int64
		if err := database.DB.Model(&models.Repository{}).Where("subsystem_id = ?", id).Count(&repoCount).Error; err != nil {
			c.JSON(http.StatusInternalServerError, gin.H{"error": "查询关联代码仓失败: " + err.Error()})
			return
		}
		if repoCount > 0 {
			c.JSON(http.StatusBadRequest, gin.H{"error": "无法删除：该子系统下仍有关联代码仓"})
			return
		}
	}

	if err := database.DB.Delete(&models.ArchitectureElement{}, id).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "删除架构元素失败: " + err.Error()})
		return
	}

	commonAudit.SetAuditContext(c, "arch", "delete", models.AuditLevelP1,
		fmt.Sprintf("删除了架构元素: %s [%s]", element.NameCn, element.Identifier),
		"architecture_element", fmt.Sprintf("%d", element.ID), element.NameCn,
		element, nil)

	c.JSON(http.StatusOK, gin.H{"message": "架构元素删除成功"})
}

// isDescendantOf helper to check if nodeID is a descendant of potentialAncestorID
func isDescendantOf(nodeID uint, potentialAncestorID uint) bool {
	currID := nodeID
	visited := make(map[uint]bool, 8)
	for !visited[currID] {
		visited[currID] = true
		var node models.ArchitectureElement
		if err := database.DB.Select("parent_id").First(&node, currID).Error; err != nil {
			return false
		}
		if node.ParentID == nil {
			return false
		}
		if *node.ParentID == potentialAncestorID {
			return true
		}
		currID = *node.ParentID
	}
	return false
}
