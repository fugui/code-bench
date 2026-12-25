package handlers

import (
	"bytes"
	"encoding/csv"
	"encoding/json"
	"errors"
	"fmt"
	"io"
	"log"
	"net/http"
	"net/url"
	"regexp"
	"strconv"
	"strings"
	"sync"
	"time"
	"unicode/utf8"

	"code-bench/database"
	"code-bench/models"
	commonAudit "code-common/backend/audit"
	"code-common/backend/depttree"

	"github.com/gin-gonic/gin"
	"golang.org/x/text/encoding/simplifiedchinese"
	"golang.org/x/text/transform"
	"gorm.io/datatypes"
)

var syncingProjectIDs sync.Map
var lastSyncFailedTimes sync.Map
var projectIDSyncSem = make(chan struct{}, 5)
var validBranchRegex = regexp.MustCompile(`^[a-zA-Z0-9_\-\./]+$`)

// isValidBranchName 校验 Git 分支名是否合法（不允许包含中文、空格及非法特殊字符）
func isValidBranchName(branch string) bool {
	branch = strings.TrimSpace(branch)
	if branch == "" || len(branch) > 255 {
		return false
	}
	if !validBranchRegex.MatchString(branch) {
		return false
	}
	if strings.HasPrefix(branch, "/") || strings.HasSuffix(branch, "/") ||
		strings.HasPrefix(branch, ".") || strings.HasSuffix(branch, ".") ||
		strings.Contains(branch, "..") || strings.Contains(branch, "//") ||
		strings.Contains(branch, "@{") {
		return false
	}
	return true
}

// prepareRequestHeaders 透传 Cookie, cftk 和 x-requested-with Header
func prepareRequestHeaders(c *gin.Context) map[string]string {
	headers := make(map[string]string)
	if cookie := c.GetHeader("Cookie"); cookie != "" {
		headers["Cookie"] = cookie
	}
	cftk := c.GetHeader("cftk")
	if cftk == "" {
		cftk, _ = c.Cookie("prod_cftk")
	}
	if cftk != "" {
		headers["cftk"] = cftk
	}
	headers["x-requested-with"] = "XMLHttpRequest"
	return headers
}

// formatURLToHTTPS 转换代码仓 URL 到 HTTPS 格式
func formatURLToHTTPS(rawURL string) string {
	rawURL = strings.TrimSpace(rawURL)
	if rawURL == "" {
		return ""
	}

	rawURL = strings.TrimPrefix(rawURL, "ssh://")

	if strings.Contains(rawURL, "git@") {
		parts := strings.SplitN(rawURL, "git@", 2)
		afterGit := parts[1]

		// 匹配第一个 ":"，如果它后面跟着的不是数字，就把它换成 "/"
		reg := regexp.MustCompile(`:([^0-9])`)
		afterGit = reg.ReplaceAllString(afterGit, "/$1")

		return "https://" + afterGit
	}

	if strings.HasPrefix(rawURL, "http://") {
		return "https://" + strings.TrimPrefix(rawURL, "http://")
	}

	if strings.HasPrefix(rawURL, "https://") {
		return rawURL
	}

	return "https://" + rawURL
}

// extractRepoPath 提取不含协议、host 与末尾 .git 的仓库路径
func extractRepoPath(repoURL string) string {
	httpsURL := formatURLToHTTPS(repoURL)
	if httpsURL == "" {
		return ""
	}

	pathPart := strings.TrimPrefix(httpsURL, "https://")
	firstSlash := strings.Index(pathPart, "/")
	if firstSlash == -1 {
		return ""
	}
	pathPart = pathPart[firstSlash+1:]
	pathPart = strings.TrimSuffix(pathPart, ".git")
	return strings.Trim(pathPart, "/")
}

// extractRepoGroupPath 提取代码仓所属代码组路径（优先使用 managed_group_path，否则从 URL 路径中截取最后一段仓名之前的部分）。
func extractRepoGroupPath(managedGroupPath, repoURL, httpURL string) string {
	if gp := strings.Trim(strings.TrimSpace(managedGroupPath), "/"); gp != "" {
		return gp
	}
	repoPath := extractRepoPath(repoURL)
	if repoPath == "" && httpURL != "" {
		repoPath = extractRepoPath(httpURL)
	}
	lastSlash := strings.LastIndex(repoPath, "/")
	if lastSlash <= 0 {
		return ""
	}
	return strings.Trim(repoPath[:lastSlash], "/")
}

// extractURLSegments 提取 URL 中所有路径段（用于子系统推断）
func extractURLSegments(rawURL string) []string {
	path := extractRepoPath(rawURL)
	if path == "" {
		return nil
	}
	parts := strings.Split(path, "/")
	var segments []string
	for _, p := range parts {
		p = strings.TrimSpace(p)
		if p != "" {
			segments = append(segments, p)
		}
	}
	return segments
}

var ErrAmbiguousSubsystem = errors.New("ambiguous subsystem")

// resolveSubsystemWithContext 校验并解析子系统架构元素：
// 1. 若明确指定 subsystemID，直接精确校验该子系统（及可选 productID 归属关系）；
// 2. 若指定 productID 或 productStr，先锁定所属产品节点再在产品子树下解析 subsystemStr；
// 3. 若未指定产品上下文，跨产品命中超过 1 个同名子系统时返回 ErrAmbiguousSubsystem 拦截；
// 4. 若仍未命中且提供 repoURL，尝试从 URL 路径段推导匹配（可利用前序路径段命中产品辅助消歧）。
func resolveSubsystemWithContext(productID *uint, productStr string, subsystemID *uint, subsystemStr string, repoURL string) (*models.ArchitectureElement, error) {
	if subsystemID != nil && *subsystemID > 0 {
		var elem models.ArchitectureElement
		if err := database.DB.Where("id = ? AND type = ?", *subsystemID, models.ArchTypeSubsystem).First(&elem).Error; err != nil {
			return nil, fmt.Errorf("所选子系统不存在")
		}
		if productID != nil && *productID > 0 && (elem.ParentID == nil || *elem.ParentID != *productID) {
			return nil, fmt.Errorf("所选子系统与归属产品/系统不匹配")
		}
		return &elem, nil
	}

	var targetProductID *uint
	if productID != nil && *productID > 0 {
		var prod models.ArchitectureElement
		if err := database.DB.Where("id = ? AND type = ?", *productID, models.ArchTypeProduct).First(&prod).Error; err != nil {
			return nil, fmt.Errorf("归属产品/系统不存在")
		}
		targetProductID = &prod.ID
	} else if trimmedProd := strings.TrimSpace(productStr); trimmedProd != "" {
		var prod models.ArchitectureElement
		if err := database.DB.Where(
			"type = ? AND (LOWER(identifier) = LOWER(?) OR LOWER(name_cn) = LOWER(?) OR LOWER(name_en) = LOWER(?))",
			models.ArchTypeProduct, trimmedProd, trimmedProd, trimmedProd,
		).First(&prod).Error; err != nil {
			return nil, fmt.Errorf("归属产品/系统 %q 不存在", trimmedProd)
		}
		targetProductID = &prod.ID
	}

	findSubsystemMatches := func(key string, prodID *uint) ([]models.ArchitectureElement, error) {
		var matches []models.ArchitectureElement
		q := database.DB.Where(
			"type = ? AND (LOWER(identifier) = LOWER(?) OR LOWER(name_cn) = LOWER(?) OR LOWER(name_en) = LOWER(?))",
			models.ArchTypeSubsystem, key, key, key,
		)
		if prodID != nil {
			q = q.Where("parent_id = ?", *prodID)
		}
		if err := q.Order("id ASC").Find(&matches).Error; err != nil {
			return nil, err
		}
		return matches, nil
	}

	subsystemStr = strings.TrimSpace(subsystemStr)
	if subsystemStr != "" {
		matches, err := findSubsystemMatches(subsystemStr, targetProductID)
		if err != nil {
			return nil, err
		}
		if len(matches) == 1 {
			return &matches[0], nil
		}
		if len(matches) > 1 {
			return nil, fmt.Errorf("%w: 归属子系统 '%s' 在多个产品/系统下重名，请明确指定归属产品/系统", ErrAmbiguousSubsystem, subsystemStr)
		}
	}

	segments := extractURLSegments(repoURL)
	if len(segments) > 0 {
		var urlProductID *uint
		if targetProductID == nil {
			for _, seg := range segments {
				var prodMatches []models.ArchitectureElement
				if err := database.DB.Where(
					"type = ? AND (LOWER(identifier) = LOWER(?) OR LOWER(name_cn) = LOWER(?) OR LOWER(name_en) = LOWER(?))",
					models.ArchTypeProduct, seg, seg, seg,
				).Find(&prodMatches).Error; err == nil && len(prodMatches) == 1 {
					id := prodMatches[0].ID
					urlProductID = &id
					break
				}
			}
		}

		var candidates []string
		if len(segments) >= 2 {
			candidates = append(candidates, segments[len(segments)-2])
		}
		for i := len(segments) - 1; i >= 0; i-- {
			if len(segments) >= 2 && i == len(segments)-2 {
				continue
			}
			candidates = append(candidates, segments[i])
		}

		for _, cand := range candidates {
			matches, err := findSubsystemMatches(cand, targetProductID)
			if err != nil {
				return nil, err
			}
			if len(matches) == 1 {
				return &matches[0], nil
			}
			if len(matches) > 1 {
				if urlProductID != nil {
					var filtered []models.ArchitectureElement
					for _, m := range matches {
						if m.ParentID != nil && *m.ParentID == *urlProductID {
							filtered = append(filtered, m)
						}
					}
					if len(filtered) == 1 {
						return &filtered[0], nil
					}
				}
				return nil, fmt.Errorf("%w: URL 推导的子系统 '%s' 在多个产品/系统下重名，请明确指定归属产品/系统", ErrAmbiguousSubsystem, cand)
			}
		}
	}

	return nil, fmt.Errorf("no matching subsystem architecture element found for %q (or extracted from URL %q)", subsystemStr, repoURL)
}

// fetchRepoDetailRemote 调用三方接口获取代码仓详情（ID、SSH URL、HTTP URL）
func fetchRepoDetailRemote(repoURL string, headers map[string]string) (string, string, string, error) {
	apiURL := models.AppConfig.Sync.RepoDetailURL
	if apiURL == "" {
		return "", "", "", fmt.Errorf("repo_detail_url not configured")
	}

	repoPath := extractRepoPath(repoURL)
	if repoPath == "" {
		return "", "", "", fmt.Errorf("invalid repository URL: %s", repoURL)
	}

	reqURL := fmt.Sprintf("%s?path=%s", apiURL, url.QueryEscape(repoPath))

	req, err := http.NewRequest("GET", reqURL, nil)
	if err != nil {
		return "", "", "", err
	}

	for k, v := range headers {
		req.Header.Set(k, v)
	}

	client := &http.Client{Timeout: 5 * time.Second}
	resp, err := client.Do(req)
	if err != nil {
		return "", "", "", err
	}
	defer resp.Body.Close()

	if resp.StatusCode != http.StatusOK {
		return "", "", "", fmt.Errorf("remote API returned status code: %d", resp.StatusCode)
	}

	body, err := io.ReadAll(resp.Body)
	if err != nil {
		return "", "", "", err
	}

	trimmedBody := strings.TrimSpace(string(body))
	if trimmedBody == "" || trimmedBody == "null" {
		return "", "", "", fmt.Errorf("repository not found (empty response)")
	}

	// 响应数据中 { "id", "ssh_url_to_repo", "http_url_to_repo"}
	var result struct {
		ID            int    `json:"id"`
		SSHURLToRepo  string `json:"ssh_url_to_repo"`
		HTTPURLToRepo string `json:"http_url_to_repo"`
	}
	if err := json.Unmarshal(body, &result); err != nil {
		log.Printf("[ProjectIDSync] JSON unmarshal failed. URL: %s, Response Body: %s, Error: %v", reqURL, string(body), err)
		return "", "", "", fmt.Errorf("failed to parse JSON response: %w", err)
	}

	return strconv.Itoa(result.ID), result.SSHURLToRepo, result.HTTPURLToRepo, nil
}

// SyncRepoProjectIDAsync 异步查询外部接口并更新数据库中的 project_id 和 URL 详情
func SyncRepoProjectIDAsync(repoID uint, repoURL string, headers map[string]string) {
	if _, loaded := syncingProjectIDs.LoadOrStore(repoID, true); loaded {
		return
	}

	go func() {
		defer syncingProjectIDs.Delete(repoID)

		// 过滤冷却期内的失败同步请求，避免高频重复调用
		if val, ok := lastSyncFailedTimes.Load(repoID); ok {
			if lastFailed, ok := val.(time.Time); ok {
				if time.Since(lastFailed) < 10*time.Minute {
					return
				}
			}
		}

		// 申请并发名额（通道缓冲上限 5）
		projectIDSyncSem <- struct{}{}
		defer func() { <-projectIDSyncSem }()

		projectID, sshURL, httpURL, err := fetchRepoDetailRemote(repoURL, headers)
		if err != nil {
			// 记录失败时间，进入 10 分钟冷却期
			lastSyncFailedTimes.Store(repoID, time.Now())

			if strings.Contains(err.Error(), "repository not found") {
				log.Printf("[ProjectIDSync] Repo %d (%s) not found in remote codehub", repoID, repoURL)
			} else {
				log.Printf("[ProjectIDSync] Failed to fetch repo details for repo %d: %v", repoID, err)
			}
			return
		}

		// 同步成功，清除冷却记录
		lastSyncFailedTimes.Delete(repoID)

		if projectID != "" {
			updates := map[string]interface{}{
				"project_id": projectID,
			}
			if sshURL != "" {
				updates["url"] = sshURL
			}
			if httpURL != "" {
				updates["http_url"] = httpURL
			}
			if err := database.DB.Model(&models.Repository{}).Where("id = ?", repoID).Updates(updates).Error; err != nil {
				log.Printf("[ProjectIDSync] Failed to update repo details in db for repo %d: %v", repoID, err)
			} else {
				log.Printf("[ProjectIDSync] Successfully updated project_id %s, ssh_url %s, http_url %s for repo %d", projectID, sshURL, httpURL, repoID)
				var updatedRepo models.Repository
				if err := database.DB.Preload("Department").Preload("Owner").First(&updatedRepo, repoID).Error; err == nil {
				}
			}
		}
	}()
}

func GetRepos(c *gin.Context) {
	page, _ := strconv.Atoi(c.DefaultQuery("page", "1"))
	pageSize, _ := strconv.Atoi(c.DefaultQuery("pageSize", "15"))
	deptID := c.Query("department_id")
	if deptID == "" {
		deptID = c.Query("team_id")
	}
	productID := strings.TrimSpace(c.Query("product_id"))
	subsystemID := strings.TrimSpace(c.Query("subsystem_id"))
	serviceGroup := c.Query("service_group")
	owner := c.Query("owner")
	repoName := c.Query("name")
	repoIDStr := strings.TrimSpace(c.Query("repo_id"))
	projectIDStr := strings.TrimSpace(c.Query("project_id"))
	sourceType := strings.TrimSpace(c.Query("source_type"))
	isArchivedStr := strings.TrimSpace(c.Query("is_archived"))
	hasArchModules := strings.TrimSpace(c.Query("has_arch_modules"))

	if page < 1 {
		page = 1
	}
	if pageSize < 1 {
		pageSize = 15
	}
	if pageSize > 10000 {
		pageSize = 10000
	}

	query := database.DB.Model(&models.Repository{})

	deptID = strings.TrimSpace(deptID)
	if deptID != "" {
		if deptID == "0" || strings.EqualFold(deptID, "unassigned") {
			query = query.Where("repositories.department_id IS NULL")
		} else if parsedDeptID, err := strconv.Atoi(deptID); err == nil && parsedDeptID > 0 {
			subIDs, subErr := depttree.ResolveSubtreeIDs(database.DB, uint(parsedDeptID))
			if subErr != nil {
				c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to resolve department subtree"})
				return
			}
			if len(subIDs) == 0 {
				c.JSON(http.StatusOK, gin.H{
					"items":      []models.Repository{},
					"total":      0,
					"page":       page,
					"pageSize":   pageSize,
					"totalPages": 0,
				})
				return
			}
			query = query.Where("repositories.department_id IN ?", subIDs)
		} else {
			query = query.Where("repositories.department_id = ?", deptID)
		}
	}
	if subsystemID != "" {
		query = query.Where("repositories.subsystem_id = ?", subsystemID)
	} else if productID != "" {
		subQuery := database.DB.Model(&models.ArchitectureElement{}).
			Select("id").
			Where("type = ? AND parent_id = ?", models.ArchTypeSubsystem, productID)
		query = query.Where("repositories.subsystem_id IN (?)", subQuery)
	}
	if serviceGroup != "" {
		query = query.Where("repositories.service_group = ?", serviceGroup)
	}
	if owner != "" {
		query = query.Joins("LEFT JOIN users ON repositories.owner_id = users.id").
			Where("users.name LIKE ? OR users.employee_id LIKE ? OR users.email LIKE ?", "%"+owner+"%", "%"+owner+"%", "%"+owner+"%")
	}
	if repoName != "" {
		query = query.Where("repositories.name LIKE ?", "%"+repoName+"%")
	}
	if repoIDStr != "" {
		if parsedRepoID, err := strconv.Atoi(repoIDStr); err == nil && parsedRepoID > 0 {
			query = query.Where("repositories.id = ?", parsedRepoID)
		} else {
			query = query.Where("1 = 0")
		}
	}
	if projectIDStr != "" {
		query = query.Where("repositories.project_id = ?", projectIDStr)
	}
	if sourceType != "" {
		query = query.Where("repositories.source_type = ?", sourceType)
	}
	if isArchivedStr == "true" || isArchivedStr == "false" {
		query = query.Where("repositories.is_archived = ?", isArchivedStr == "true")
	}
	if hasArchModules == "true" {
		query = query.Where("repositories.id IN (SELECT DISTINCT repo_id FROM architecture_elements WHERE repo_id IS NOT NULL)")
	} else if hasArchModules == "false" {
		query = query.Where("repositories.id NOT IN (SELECT DISTINCT repo_id FROM architecture_elements WHERE repo_id IS NOT NULL)")
	}

	var total int64
	query.Count(&total)

	var repos []models.Repository
	offset := (page - 1) * pageSize
	if err := query.Preload("Department").Preload("Owner").Preload("Subsystem").Preload("Subsystem.Parent").
		Order("repositories.id ASC").Offset(offset).Limit(pageSize).Find(&repos).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to fetch repositories"})
		return
	}
	if err := populateRepoArchModules(database.DB, repos); err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to load repository architecture bindings"})
		return
	}

	totalPages := int((total + int64(pageSize) - 1) / int64(pageSize))

	c.JSON(http.StatusOK, gin.H{
		"items":      repos,
		"total":      total,
		"page":       page,
		"pageSize":   pageSize,
		"totalPages": totalPages,
	})
}

// findExistingRepo 检查系统是否已存在相同托管平台项目 (ProjectID)、相同 URL 或同代码组内相同名称的代码仓
// 优先以托管平台信息（ProjectID）与代码仓 URL（及标准化路径）为准，次之检查同代码组内代码仓名称
func findExistingRepo(name, repoURL, httpURL, projectID, managedGroupPath string, excludeID uint) (*models.Repository, string) {
	name = strings.TrimSpace(name)
	repoURL = strings.TrimSpace(repoURL)
	httpURL = strings.TrimSpace(httpURL)
	projectID = strings.TrimSpace(projectID)

	// 1. 优先按托管平台 ProjectID 检查（若存在且非空）
	if projectID != "" && projectID != "0" {
		var existing models.Repository
		query := database.DB.Where("project_id = ? AND project_id != ''", projectID)
		if excludeID > 0 {
			query = query.Where("id != ?", excludeID)
		}
		if err := query.First(&existing).Error; err == nil {
			return &existing, fmt.Sprintf("托管平台项目 (ProjectID: %s) 已存在于代码仓 '%s' 中，请勿重复添加", projectID, existing.Name)
		}
	}

	// 2. 按仓库 URL 与规范化变体检查
	var candidateURLs []string
	addCandidate := func(u string) {
		u = strings.TrimSpace(u)
		if u == "" {
			return
		}
		candidateURLs = append(candidateURLs, u)
		if strings.HasSuffix(u, ".git") {
			candidateURLs = append(candidateURLs, strings.TrimSuffix(u, ".git"))
		} else {
			candidateURLs = append(candidateURLs, u+".git")
		}
		httpsU := formatURLToHTTPS(u)
		if httpsU != "" {
			candidateURLs = append(candidateURLs, httpsU)
			if strings.HasSuffix(httpsU, ".git") {
				candidateURLs = append(candidateURLs, strings.TrimSuffix(httpsU, ".git"))
			} else {
				candidateURLs = append(candidateURLs, httpsU+".git")
			}
		}
	}

	addCandidate(repoURL)
	addCandidate(httpURL)

	uniqueCandidates := make([]string, 0, len(candidateURLs))
	candidateMap := make(map[string]bool)
	for _, u := range candidateURLs {
		if !candidateMap[u] {
			candidateMap[u] = true
			uniqueCandidates = append(uniqueCandidates, u)
		}
	}

	if len(uniqueCandidates) > 0 {
		var existing models.Repository
		query := database.DB.Where("url IN (?) OR http_url IN (?)", uniqueCandidates, uniqueCandidates)
		if excludeID > 0 {
			query = query.Where("id != ?", excludeID)
		}
		if err := query.First(&existing).Error; err == nil {
			return &existing, fmt.Sprintf("代码仓地址已存在于已有仓库 '%s' (URL: %s) 中，请勿重复添加", existing.Name, existing.URL)
		}
	}

	// 3. 基于标准化仓库路径对比（避免端口号或协议差异未命中）
	targetPath := extractRepoPath(repoURL)
	if targetPath == "" && httpURL != "" {
		targetPath = extractRepoPath(httpURL)
	}
	if targetPath != "" {
		var repos []models.Repository
		query := database.DB.Select("id, name, url, http_url, project_id")
		if excludeID > 0 {
			query = query.Where("id != ?", excludeID)
		}
		query.Find(&repos)
		for _, r := range repos {
			if r.URL != "" && strings.EqualFold(extractRepoPath(r.URL), targetPath) {
				return &r, fmt.Sprintf("代码仓路径 '%s' 已存在于已有仓库 '%s' 中，请勿重复添加", targetPath, r.Name)
			}
			if r.HTTPURL != "" && strings.EqualFold(extractRepoPath(r.HTTPURL), targetPath) {
				return &r, fmt.Sprintf("代码仓路径 '%s' 已存在于已有仓库 '%s' 中，请勿重复添加", targetPath, r.Name)
			}
		}
	}

	// 4. 检查同代码组内代码仓名称 (Name) 是否重复（允许跨组同名）
	if name != "" {
		targetGroupPath := extractRepoGroupPath(managedGroupPath, repoURL, httpURL)
		var sameNameRepos []models.Repository
		query := database.DB.Select("id, name, url, http_url, managed_group_path").Where("LOWER(name) = LOWER(?)", name)
		if excludeID > 0 {
			query = query.Where("id != ?", excludeID)
		}
		if err := query.Find(&sameNameRepos).Error; err == nil {
			for i := range sameNameRepos {
				cand := sameNameRepos[i]
				candGroupPath := extractRepoGroupPath(cand.ManagedGroupPath, cand.URL, cand.HTTPURL)
				if strings.EqualFold(candGroupPath, targetGroupPath) {
					if targetGroupPath != "" {
						return &cand, fmt.Sprintf("代码组 '%s' 下已存在同名代码仓 '%s'，请勿重复添加", targetGroupPath, name)
					}
					return &cand, fmt.Sprintf("代码仓名称 '%s' 已存在，请勿重复添加", name)
				}
			}
		}
	}

	return nil, ""
}

func CreateRepo(c *gin.Context) {
	var repo models.Repository
	if err := c.ShouldBindJSON(&repo); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	repo.Branch = strings.TrimSpace(repo.Branch)
	if repo.Branch == "" {
		repo.Branch = "master"
	} else if !isValidBranchName(repo.Branch) {
		c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("分支名称 '%s' 不合法，不允许包含中文或特殊字符，仅支持英文字母、数字、点(.)、下划线(_)及横线(-)", repo.Branch)})
		return
	}

	// 校验并匹配归属子系统架构元素（支持跨产品消歧）
	hasExplicitSubsys := (repo.SubsystemID != nil && *repo.SubsystemID > 0) || strings.TrimSpace(repo.ServiceGroup) != ""
	if hasExplicitSubsys || repo.URL != "" {
		if elem, err := resolveSubsystemWithContext(repo.ProductID, "", repo.SubsystemID, repo.ServiceGroup, repo.URL); err == nil {
			repo.SubsystemID = &elem.ID
			repo.ServiceGroup = elem.Identifier
		} else if hasExplicitSubsys || errors.Is(err, ErrAmbiguousSubsystem) {
			if errors.Is(err, ErrAmbiguousSubsystem) || (repo.SubsystemID != nil && *repo.SubsystemID > 0) || (repo.ProductID != nil && *repo.ProductID > 0) {
				c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
				return
			}
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("归属子系统 '%s' 在架构元素中不存在，且无法从 URL 自动识别匹配", repo.ServiceGroup)})
			return
		}
	}

	headers := prepareRequestHeaders(c)
	apiURL := models.AppConfig.Sync.RepoDetailURL
	if apiURL != "" {
		projectID, sshURL, httpURL, err := fetchRepoDetailRemote(repo.URL, headers)
		if err != nil {
			// 如果明确是未找到仓库或 URL 不合法，进行强校验拦截
			if strings.Contains(err.Error(), "repository not found") || strings.Contains(err.Error(), "invalid repository URL") {
				c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("无法在托管平台找到该代码仓，请检查 URL 是否正确。错误: %v", err)})
				return
			}
			// 临时/环境网络错误判定
			if repo.ProjectID == "" {
				c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("无法连接托管平台查询项目详情，请确认三方服务状态或稍后重试。错误: %v", err)})
				return
			}
			log.Printf("[CreateRepo] Warning: Failed to query remote detail, but user provided project_id. Error: %v", err)
		} else {
			if projectID != "" {
				repo.ProjectID = projectID
			}
			if sshURL != "" {
				repo.URL = sshURL
			}
			if httpURL != "" {
				repo.HTTPURL = httpURL
			}
		}
	}

	if repo.HTTPURL == "" && repo.URL != "" {
		repo.HTTPURL = formatURLToHTTPS(repo.URL)
	}

	// 全面防重校验（优先托管平台 ProjectID 与 URL，次之同代码组内 Name）
	if existing, reason := findExistingRepo(repo.Name, repo.URL, repo.HTTPURL, repo.ProjectID, repo.ManagedGroupPath, 0); existing != nil {
		c.JSON(http.StatusConflict, gin.H{"error": reason})
		return
	}

	if repo.DepartmentID != nil && *repo.DepartmentID == 0 {
		repo.DepartmentID = nil
	}
	repo.SourceType = "manual"

	if err := database.DB.Create(&repo).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": err.Error()})
		return
	}

	// Reload with associations to get Owner, Department, and Subsystem/Product details
	database.DB.Preload("Department").Preload("Owner").Preload("Subsystem").Preload("Subsystem.Parent").First(&repo, repo.ID)

	commonAudit.SetAuditContext(c, "repo", "create", models.AuditLevelP1,
		fmt.Sprintf("接入了代码仓: %s (%s)", repo.Name, repo.URL),
		"repository", fmt.Sprintf("%d", repo.ID), repo.Name,
		nil, repo)

	c.JSON(http.StatusCreated, repo)
}

func DeleteRepo(c *gin.Context) {
	idStr := c.Param("id")
	id, err := strconv.Atoi(idStr)
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Invalid ID format"})
		return
	}

	var repo models.Repository
	if err := database.DB.First(&repo, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Repository not found"})
		return
	}

	forceOverride := c.Query("force_override") == "true"
	if repo.SourceType == "managed" && !forceOverride {
		c.JSON(http.StatusConflict, gin.H{
			"error": "该代码仓由 Code-Pipeline 托管大盘同步维护，请前往被管代码仓大盘操作；如需超管应急删除请显式传入 force_override=true",
		})
		return
	}

	if err := database.DB.Delete(&repo).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to delete repository"})
		return
	}

	auditLevel := models.AuditLevelP1
	summary := fmt.Sprintf("删除了代码仓: %s", repo.Name)
	if repo.SourceType == "managed" && forceOverride {
		auditLevel = models.AuditLevelP0
		summary = fmt.Sprintf("[超管强制覆盖] 删除了托管代码仓: %s", repo.Name)
	}

	commonAudit.SetAuditContext(c, "repo", "delete", auditLevel,
		summary,
		"repository", fmt.Sprintf("%d", repo.ID), repo.Name,
		repo, nil)

	c.JSON(http.StatusOK, gin.H{"message": "Repository correctly deleted"})
}

func UpdateRepo(c *gin.Context) {
	id := c.Param("id")

	var repo models.Repository
	if err := database.DB.First(&repo, id).Error; err != nil {
		c.JSON(http.StatusNotFound, gin.H{"error": "Repository not found"})
		return
	}

	oldRepo := repo

	var input struct {
		Name           *string   `json:"name"`
		URL            *string   `json:"url"`
		OwnerID        *uint     `json:"owner_id"`
		Branch         *string   `json:"branch"`
		DepartmentID   *uint     `json:"department_id"`
		TeamID         *uint     `json:"team_id"`
		ProductID      *uint     `json:"product_id"`
		SubsystemID    *uint     `json:"subsystem_id"`
		ServiceGroup   *string   `json:"service_group"`
		RelatedMembers *[]string `json:"related_members"`
		ProjectID      *string   `json:"project_id"`
		HTTPURL        *string   `json:"http_url"`
		ForceOverride  bool      `json:"force_override"`
	}
	if err := c.ShouldBindJSON(&input); err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
		return
	}

	if repo.SourceType == "managed" && !input.ForceOverride {
		c.JSON(http.StatusConflict, gin.H{
			"error": "该代码仓由 Code-Pipeline 托管大盘同步维护，请前往被管代码仓大盘修订；如需超管应急覆盖请显式传入 force_override=true",
		})
		return
	}

	updates := map[string]interface{}{}
	if input.Name != nil {
		updates["name"] = *input.Name
	}

	urlChanged := input.URL != nil && *input.URL != repo.URL
	var syncSuccess bool

	if urlChanged {
		headers := prepareRequestHeaders(c)
		apiURL := models.AppConfig.Sync.RepoDetailURL
		if apiURL != "" {
			projectID, sshURL, httpURL, err := fetchRepoDetailRemote(*input.URL, headers)
			if err != nil {
				// 如果明确是未找到仓库或 URL 不合法，进行强校验拦截
				if strings.Contains(err.Error(), "repository not found") || strings.Contains(err.Error(), "invalid repository URL") {
					c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("无法在托管平台找到该代码仓，请检查 URL 是否正确。错误: %v", err)})
					return
				}
				// 判定是否有可用的 projectID 进行容灾
				targetProjectID := ""
				if input.ProjectID != nil {
					targetProjectID = *input.ProjectID
				} else {
					targetProjectID = repo.ProjectID
				}
				if targetProjectID == "" {
					c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("修改 URL 时无法连接托管平台查询项目详情，且无可用 project_id，请稍后重试。错误: %v", err)})
					return
				}
				log.Printf("[UpdateRepo] Warning: Failed to query remote detail for updated URL %s, but project_id is available. Error: %v", *input.URL, err)
				updates["url"] = *input.URL
			} else {
				syncSuccess = true
				if projectID != "" {
					updates["project_id"] = projectID
				}
				if sshURL != "" {
					updates["url"] = sshURL
				} else {
					updates["url"] = *input.URL
				}
				if httpURL != "" {
					updates["http_url"] = httpURL
				}
			}
		} else {
			updates["url"] = *input.URL
		}
	} else if input.URL != nil {
		updates["url"] = *input.URL
	}

	if input.OwnerID != nil {
		updates["owner_id"] = *input.OwnerID
	}
	if input.Branch != nil {
		branch := strings.TrimSpace(*input.Branch)
		if branch == "" || !isValidBranchName(branch) {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("分支名称 '%s' 不合法，不允许包含中文或特殊字符，仅支持英文字母、数字、点(.)、下划线(_)及横线(-)", *input.Branch)})
			return
		}
		updates["branch"] = branch
	}
	if input.DepartmentID != nil {
		if *input.DepartmentID == 0 {
			updates["department_id"] = nil
		} else {
			updates["department_id"] = *input.DepartmentID
		}
	} else if input.TeamID != nil {
		if *input.TeamID == 0 {
			updates["department_id"] = nil
		} else {
			updates["department_id"] = *input.TeamID
		}
	}
	if input.SubsystemID != nil || input.ServiceGroup != nil {
		targetURL := repo.URL
		if input.URL != nil {
			targetURL = *input.URL
		}
		hasValidSubID := input.SubsystemID != nil && *input.SubsystemID > 0
		sgVal := ""
		if input.ServiceGroup != nil {
			sgVal = strings.TrimSpace(*input.ServiceGroup)
		}
		if hasValidSubID || sgVal != "" {
			elem, err := resolveSubsystemWithContext(input.ProductID, "", input.SubsystemID, sgVal, targetURL)
			if err != nil {
				if errors.Is(err, ErrAmbiguousSubsystem) || hasValidSubID || (input.ProductID != nil && *input.ProductID > 0) {
					c.JSON(http.StatusBadRequest, gin.H{"error": err.Error()})
					return
				}
				c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("归属子系统 '%s' 在架构元素中不存在，且无法从 URL 自动识别匹配", sgVal)})
				return
			}
			updates["subsystem_id"] = elem.ID
			updates["service_group"] = elem.Identifier
		} else {
			updates["subsystem_id"] = nil
			updates["service_group"] = ""
		}
	}

	// 仅在 URL 未改变，或者 URL 改变但同步失败的情况下，才允许手动更新 project_id 和 http_url
	if !syncSuccess {
		if input.ProjectID != nil {
			updates["project_id"] = *input.ProjectID
		}
		if input.HTTPURL != nil {
			updates["http_url"] = *input.HTTPURL
		}
	}
	if input.RelatedMembers != nil {
		if len(*input.RelatedMembers) == 0 {
			updates["related_members"] = nil
		} else {
			b, _ := json.Marshal(*input.RelatedMembers)
			updates["related_members"] = datatypes.JSON(b)
		}
	}

	if len(updates) == 0 {
		c.JSON(http.StatusBadRequest, gin.H{"error": "No fields to update"})
		return
	}

	// 防重校验：排除当前仓库自身
	targetName := repo.Name
	if val, ok := updates["name"].(string); ok && val != "" {
		targetName = val
	}
	targetURL := repo.URL
	if val, ok := updates["url"].(string); ok && val != "" {
		targetURL = val
	}
	targetHTTPURL := repo.HTTPURL
	if val, ok := updates["http_url"].(string); ok && val != "" {
		targetHTTPURL = val
	}
	targetProjectID := repo.ProjectID
	if val, ok := updates["project_id"].(string); ok && val != "" {
		targetProjectID = val
	}

	if existing, reason := findExistingRepo(targetName, targetURL, targetHTTPURL, targetProjectID, repo.ManagedGroupPath, repo.ID); existing != nil {
		c.JSON(http.StatusConflict, gin.H{"error": reason})
		return
	}

	if err := database.DB.Model(&repo).Updates(updates).Error; err != nil {
		c.JSON(http.StatusInternalServerError, gin.H{"error": "Failed to update repository"})
		return
	}

	// Reload with associations
	database.DB.Preload("Department").Preload("Owner").Preload("Subsystem").Preload("Subsystem.Parent").First(&repo, id)

	auditLevel := models.AuditLevelP1
	summary := fmt.Sprintf("修改了代码仓: %s (%s)", repo.Name, repo.URL)
	if repo.SourceType == "managed" && input.ForceOverride {
		auditLevel = models.AuditLevelP0
		summary = fmt.Sprintf("[超管强制覆盖] 修改了托管代码仓: %s (%s)", repo.Name, repo.URL)
	}

	commonAudit.SetAuditContext(c, "repo", "update", auditLevel,
		summary,
		"repository", fmt.Sprintf("%d", repo.ID), repo.Name,
		oldRepo, repo)

	c.JSON(http.StatusOK, repo)
}

func ExportRepos(c *gin.Context) {
	var repos []models.Repository
	database.DB.Preload("Department").Preload("Owner").Preload("Subsystem").Preload("Subsystem.Parent").Find(&repos)

	c.Header("Content-Type", "text/csv; charset=utf-8")
	c.Header("Content-Disposition", "attachment; filename=repositories.csv")

	c.Writer.Write([]byte{0xEF, 0xBB, 0xBF})

	writer := csv.NewWriter(c.Writer)
	defer writer.Flush()

	writer.Write([]string{"ID", "代码仓名称", "Repo URL", "归属部门", "负责人ID", "负责人姓名", "分支", "归属产品", "服务组", "创建时间"})
	for _, r := range repos {
		deptName := ""
		if r.Department != nil {
			deptName = deptDisplayPath(r.Department)
		}
		ownerIDStr := ""
		ownerName := ""
		if r.Owner.ID != 0 {
			ownerName = r.Owner.Name
			ownerIDStr = r.Owner.EmployeeID
			if ownerIDStr == "" {
				ownerIDStr = r.Owner.Email
			}
		}
		productName := ""
		if r.Subsystem != nil && r.Subsystem.Parent != nil {
			productName = r.Subsystem.Parent.NameCn
			if productName == "" {
				productName = r.Subsystem.Parent.Identifier
			}
		}
		writer.Write([]string{
			fmt.Sprintf("%d", r.ID),
			r.Name,
			r.URL,
			deptName,
			ownerIDStr,
			ownerName,
			r.Branch,
			productName,
			r.ServiceGroup,
			r.CreatedAt.Format("2006-01-02 15:04:05"),
		})
	}
}

func parseRepoNameFromURL(repoURL string) string {
	if repoURL == "" {
		return ""
	}

	// Remove trailing .git
	path := strings.TrimSuffix(repoURL, ".git")

	// Remove common protocol prefixes
	prefixes := []string{"git+ssh://", "ssh://", "https://", "http://"}
	for _, pref := range prefixes {
		if strings.HasPrefix(path, pref) {
			path = strings.TrimPrefix(path, pref)
			break
		}
	}

	// Separate Host and Path
	if idx := strings.Index(path, ":"); idx != -1 {
		afterColon := path[idx+1:]
		slashIdx := strings.Index(afterColon, "/")
		if slashIdx != -1 {
			isPort := true
			portStr := afterColon[:slashIdx]
			if len(portStr) == 0 {
				isPort = false
			}
			for _, r := range portStr {
				if r < '0' || r > '9' {
					isPort = false
					break
				}
			}
			if isPort {
				path = afterColon[slashIdx+1:]
				return strings.Trim(path, "/")
			}
		}

		if !strings.Contains(path[:idx], "/") {
			path = path[idx+1:]
		}
	} else if idx := strings.Index(path, "/"); idx != -1 {
		path = path[idx+1:]
	}

	return strings.Trim(path, "/")
}

func ImportRepos(c *gin.Context) {
	headers := prepareRequestHeaders(c)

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

	requiredHeaders := []string{"子系统", "田主", "RepoURL", "分支"}
	for _, req := range requiredHeaders {
		if _, ok := headerMap[req]; !ok {
			c.JSON(http.StatusBadRequest, gin.H{"error": fmt.Sprintf("Missing required column: %s", req)})
			return
		}
	}

	records, err := reader.ReadAll()
	if err != nil {
		c.JSON(http.StatusBadRequest, gin.H{"error": "Failed to read CSV records"})
		return
	}

	successCount := 0
	duplicateCount := 0
	for lineNum, record := range records {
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

		productName := getField("产品")
		if productName == "" {
			productName = getField("归属产品")
		}
		if productName == "" {
			productName = getField("产品/系统")
		}
		subsystem := getField("子系统")
		ownerName := getField("田主")
		repoName := getField("代码仓")
		repoURL := getField("RepoURL")
		branch := getField("分支")
		departmentName := getField("部门名称")

		if repoName == "" && repoURL != "" {
			repoName = parseRepoNameFromURL(repoURL)
		}

		if repoName == "" || repoURL == "" || ownerName == "" {
			continue
		}
		branch = strings.TrimSpace(branch)
		if branch == "" || !isValidBranchName(branch) {
			branch = "master"
		}

		var user models.User
		if err := database.DB.Where("employee_id = ? OR email = ? OR name = ?", ownerName, ownerName, ownerName).First(&user).Error; err != nil {
			log.Printf("Line %d: Owner %s does not exist", lineNum+2, ownerName)
			continue
		}

		var dept models.Department
		deptFound := false

		// 1. 如果 CSV 中指定了部门路径或名称，优先在系统现有部门中消歧查找
		if departmentName != "" {
			matched, resolveErr := resolveDepartmentByNameOrPath(database.DB, departmentName)
			if resolveErr == nil && matched != nil {
				dept = *matched
				deptFound = true
			} else if errors.Is(resolveErr, ErrAmbiguousDepartment) {
				log.Printf("Line %d: Department %q is ambiguous across hierarchy, please use full dept_path. Row skipped.", lineNum+2, departmentName)
				continue
			} else {
				log.Printf("Line %d: Department %q not found in system, falling back to owner %s's department", lineNum+2, departmentName, ownerName)
			}
		}

		// 2. 若未指定部门或指定部门不存在，回退使用田主（责任人）关联的部门，不再自动新增部门
		if !deptFound {
			if user.DepartmentID != nil {
				if err := database.DB.Where("id = ?", *user.DepartmentID).First(&dept).Error; err == nil {
					deptFound = true
				} else {
					log.Printf("Line %d: Failed to find department by owner's department_id %d: %v", lineNum+2, *user.DepartmentID, err)
				}
			} else {
				log.Printf("Line %d: Owner %s has no department associated and CSV department %q not found", lineNum+2, ownerName, departmentName)
			}
		}

		if !deptFound {
			log.Printf("Line %d: No valid department could be resolved for repo %s, row skipped", lineNum+2, repoName)
			continue
		}

		// 校验并匹配归属子系统：支持可选产品列消歧，若不存在或跨产品歧义则拒绝导入
		archElem, err := resolveSubsystemWithContext(nil, productName, nil, subsystem, repoURL)
		if err != nil {
			log.Printf("Line %d: Subsystem validation failed for repo %s (product: %q, subsystem: %q, url: %s): %v. Row rejected/skipped.", lineNum+2, repoName, productName, subsystem, repoURL, err)
			continue
		}
		resolvedSubsystem := archElem.Identifier
		resolvedSubsystemID := archElem.ID

		// 校验远端仓库是否存在，并拉取最新 ProjectID、HTTP URL 等
		projectID, remoteSSHURL, httpURL, err := fetchRepoDetailRemote(repoURL, headers)
		if err != nil {
			log.Printf("Line %d: Failed to check remote repository for URL %s: %v. Row skipped.", lineNum+2, repoURL, err)
			continue
		}

		canonicalURL := repoURL
		if remoteSSHURL != "" {
			canonicalURL = remoteSSHURL
		}
		if httpURL == "" {
			httpURL = formatURLToHTTPS(canonicalURL)
		}

		// 检查代码仓是否已存在（优先托管平台 ProjectID、仓库 URL 及同代码组内名称）
		if existing, reason := findExistingRepo(repoName, canonicalURL, httpURL, projectID, "", 0); existing != nil {
			log.Printf("Line %d: Repository %s (%s) already exists (%s). Skipping duplicate addition.", lineNum+2, repoName, canonicalURL, reason)
			duplicateCount++
			continue
		}

		deptID := dept.ID
		repo := models.Repository{
			DepartmentID: &deptID,
			Name:         repoName,
			URL:          canonicalURL,
			HTTPURL:      httpURL,
			ProjectID:    projectID,
			OwnerID:      user.ID,
			Branch:       branch,
			SubsystemID:  &resolvedSubsystemID,
			ServiceGroup: resolvedSubsystem,
			IsActive:     true,
			SourceType:   "manual",
		}
		if err := database.DB.Create(&repo).Error; err == nil {
			successCount++
		} else {
			log.Printf("Line %d: Failed to create repository %s: %v", lineNum+2, repoName, err)
		}
	}

	msg := fmt.Sprintf("Successfully imported %d repositories", successCount)
	if duplicateCount > 0 {
		msg = fmt.Sprintf("Successfully imported %d repositories (%d duplicate repositories skipped)", successCount, duplicateCount)
	}

	commonAudit.SetAuditContext(c, "repo", "import", models.AuditLevelP1,
		fmt.Sprintf("批量导入代码仓元数据，成功新增 %d 个代码仓，跳过 %d 个已存在代码仓", successCount, duplicateCount),
		"repo", fmt.Sprintf("imported_count=%d, duplicate_count=%d", successCount, duplicateCount), "代码仓批量导入",
		nil, map[string]interface{}{"success_count": successCount, "duplicate_count": duplicateCount})

	c.JSON(http.StatusOK, gin.H{
		"message":         msg,
		"imported_count":  successCount,
		"duplicate_count": duplicateCount,
	})
}
