package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"code-bench/models"
	commonAudit "code-common/backend/audit"
	commonAuth "code-common/backend/auth"

	"github.com/gin-gonic/gin"
	"gorm.io/datatypes"
)

func buildRepoSyncRouter(jwtSecret string, dbOnly bool) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	api := r.Group("/api")
	api.Use(commonAuth.AuthMiddleware(commonAuth.AuthConfig{
		JWTSecretGetter: func() string { return jwtSecret },
	}))
	{
		api.GET("/repos", GetRepos)
		syncGroup := api.Group("/repos")
		syncGroup.Use(commonAuth.RequireAdmin(commonAuth.RoleBenchAdmin, commonAuth.RolePipelineAdmin))
		{
			syncGroup.POST("/sync-from-managed", SyncReposFromManaged)
			syncGroup.POST("/deactivate-from-managed", DeactivateReposFromManaged)
		}
	}
	_ = dbOnly
	return r
}

func makeTestJWT(t *testing.T, secret string, userID uint, roles []string) string {
	t.Helper()
	tok, err := commonAuth.GenerateToken(userID, "user"+strconv.Itoa(int(userID)), "u"+strconv.Itoa(int(userID))+"@example.com", "测试用户", false, roles, secret, time.Hour)
	if err != nil {
		t.Fatalf("failed to generate jwt: %v", err)
	}
	return tok
}

func TestSyncReposFromManaged_UpsertAndStableID(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	dept := models.Department{Name: "研发中心"}
	if err := db.Create(&dept).Error; err != nil {
		t.Fatalf("create dept: %v", err)
	}
	deptID := dept.ID
	owner := models.User{
		EmployeeID:   "E1001",
		Username:     "zhangsan",
		Email:        "zhangsan@example.com",
		Name:         "张三",
		DepartmentID: &deptID,
		IsActive:     true,
	}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatalf("create owner: %v", err)
	}

	prodID := uint(100)
	sub2 := models.ArchitectureElement{
		Identifier: "SUB_TWO",
		NameCn:     "子系统二",
		NameEn:     "Subsystem Two",
		Type:       models.ArchTypeSubsystem,
		ParentID:   &prodID,
	}
	if err := db.Create(&sub2).Error; err != nil {
		t.Fatalf("create sub2: %v", err)
	}

	secret := "test-secret-repo-sync"
	r := buildRepoSyncRouter(secret, false)
	token := makeTestJWT(t, secret, owner.ID, []string{commonAuth.RolePipelineAdmin})

	// 1. 首次按 project_id 同步创建
	sub1ID := uint(1)
	payload1 := map[string]interface{}{
		"items": []map[string]interface{}{
			{
				"project_id":         "2001",
				"name":               "svc-alpha",
				"url":                "git@example.com:tech/infra/svc-alpha.git",
				"http_url":           "https://example.com/tech/infra/svc-alpha.git",
				"branch":             "main",
				"owner_id":           owner.ID,
				"department_id":      dept.ID,
				"subsystem_id":       sub1ID,
				"related_members":    []string{"u1", "u2"},
				"managed_group_path": "tech/infra",
				"is_archived":        false,
				"is_active":          true,
			},
		},
	}
	b1, _ := json.Marshal(payload1)
	w1 := httptest.NewRecorder()
	req1, _ := http.NewRequest("POST", "/api/repos/sync-from-managed", bytes.NewReader(b1))
	req1.Header.Set("Content-Type", "application/json")
	req1.Header.Set("Authorization", "Bearer "+token)
	r.ServeHTTP(w1, req1)

	if w1.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d, body: %s", w1.Code, w1.Body.String())
	}

	var resp1 struct {
		Results []struct {
			ProjectID   string `json:"project_id"`
			BenchRepoID uint   `json:"bench_repo_id"`
			Action      string `json:"action"`
			Error       string `json:"error"`
		} `json:"results"`
		Summary struct {
			Created int `json:"created"`
			Updated int `json:"updated"`
		} `json:"summary"`
	}
	if err := json.Unmarshal(w1.Body.Bytes(), &resp1); err != nil {
		t.Fatalf("unmarshal resp1: %v", err)
	}
	if len(resp1.Results) != 1 || resp1.Results[0].Action != "created" || resp1.Results[0].BenchRepoID == 0 || resp1.Summary.Created != 1 {
		t.Fatalf("unexpected resp1: %+v", resp1)
	}

	var createdRepo models.Repository
	if err := db.First(&createdRepo, resp1.Results[0].BenchRepoID).Error; err != nil {
		t.Fatalf("load created repo: %v", err)
	}
	if createdRepo.SourceType != "managed" || createdRepo.ManagedGroupPath != "tech/infra" || createdRepo.IsArchived || !createdRepo.IsActive || createdRepo.SourceSyncedAt == nil {
		t.Fatalf("unexpected createdRepo metadata: %+v", createdRepo)
	}
	if createdRepo.ServiceGroup != "code-bench" {
		t.Fatalf("expected ServiceGroup=code-bench, got %q", createdRepo.ServiceGroup)
	}

	// 2. 二次同 project_id 推送改名、改分组、改子系统并清空 related_members，校验 ID 不变
	payload2 := map[string]interface{}{
		"items": []map[string]interface{}{
			{
				"project_id":         "2001",
				"name":               "svc-alpha-v2",
				"url":                "git@example.com:tech/core/svc-alpha-v2.git",
				"http_url":           "https://example.com/tech/core/svc-alpha-v2.git",
				"branch":             "master",
				"subsystem_id":       sub2.ID,
				"related_members":    []string{},
				"managed_group_path": "tech/core",
				"is_archived":        false,
				"is_active":          true,
			},
		},
	}
	b2, _ := json.Marshal(payload2)
	w2 := httptest.NewRecorder()
	req2, _ := http.NewRequest("POST", "/api/repos/sync-from-managed", bytes.NewReader(b2))
	req2.Header.Set("Content-Type", "application/json")
	req2.Header.Set("Authorization", "Bearer "+token)
	r.ServeHTTP(w2, req2)

	if w2.Code != http.StatusOK {
		t.Fatalf("expected 200 on update, got %d, body: %s", w2.Code, w2.Body.String())
	}
	var resp2 struct {
		Results []struct {
			BenchRepoID uint   `json:"bench_repo_id"`
			Action      string `json:"action"`
		} `json:"results"`
		Summary struct {
			Updated int `json:"updated"`
		} `json:"summary"`
	}
	_ = json.Unmarshal(w2.Body.Bytes(), &resp2)
	if resp2.Results[0].Action != "updated" || resp2.Results[0].BenchRepoID != createdRepo.ID || resp2.Summary.Updated != 1 {
		t.Fatalf("expected stable ID %d with action=updated, got %+v", createdRepo.ID, resp2)
	}

	var updatedRepo models.Repository
	if err := db.First(&updatedRepo, createdRepo.ID).Error; err != nil {
		t.Fatalf("load updatedRepo: %v", err)
	}
	if updatedRepo.Name != "svc-alpha-v2" || updatedRepo.ManagedGroupPath != "tech/core" || updatedRepo.SubsystemID == nil || *updatedRepo.SubsystemID != sub2.ID || updatedRepo.ServiceGroup != "SUB_TWO" {
		t.Fatalf("unexpected updatedRepo fields: %+v", updatedRepo)
	}
	if len(updatedRepo.RelatedMembers) != 0 && string(updatedRepo.RelatedMembers) != "null" && string(updatedRepo.RelatedMembers) != "[]" {
		t.Fatalf("expected cleared related_members, got %s", string(updatedRepo.RelatedMembers))
	}

	// 3. 历史无 project_id 仓库按标准化 URL 路径命中并自动回填 project_id，且 ID 保持稳定
	legacy := models.Repository{
		Name:       "legacy-foo",
		ProjectID:  "",
		URL:        "ssh://git@example.com/legacy/foo.git",
		OwnerID:    owner.ID,
		Branch:     "master",
		IsActive:   true,
		SourceType: "manual",
	}
	if err := db.Create(&legacy).Error; err != nil {
		t.Fatalf("create legacy repo: %v", err)
	}

	payload3 := map[string]interface{}{
		"items": []map[string]interface{}{
			{
				"project_id":         "3001",
				"name":               "legacy-foo",
				"url":                "git@example.com:legacy/foo.git",
				"http_url":           "https://example.com/legacy/foo",
				"managed_group_path": "legacy",
				"is_active":          true,
			},
		},
	}
	b3, _ := json.Marshal(payload3)
	w3 := httptest.NewRecorder()
	req3, _ := http.NewRequest("POST", "/api/repos/sync-from-managed", bytes.NewReader(b3))
	req3.Header.Set("Content-Type", "application/json")
	req3.Header.Set("Authorization", "Bearer "+token)
	r.ServeHTTP(w3, req3)

	if w3.Code != http.StatusOK {
		t.Fatalf("expected 200 on legacy match, got %d, body: %s", w3.Code, w3.Body.String())
	}
	var resp3 struct {
		Results []struct {
			BenchRepoID uint   `json:"bench_repo_id"`
			Action      string `json:"action"`
		} `json:"results"`
	}
	_ = json.Unmarshal(w3.Body.Bytes(), &resp3)
	if resp3.Results[0].Action != "updated" || resp3.Results[0].BenchRepoID != legacy.ID {
		t.Fatalf("expected legacy repo %d updated, got %+v", legacy.ID, resp3)
	}

	var matchedLegacy models.Repository
	db.First(&matchedLegacy, legacy.ID)
	if matchedLegacy.ProjectID != "3001" || matchedLegacy.SourceType != "managed" {
		t.Fatalf("expected legacy project_id=3001 and source_type=managed, got %+v", matchedLegacy)
	}
}

func TestSyncReposFromManaged_ConflictAndArchiveAndValidation(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	owner := models.User{EmployeeID: "E2001", Username: "lisi", Email: "lisi@example.com", Name: "李四", IsActive: true}
	db.Create(&owner)

	existing := models.Repository{
		Name:       "existing-name",
		ProjectID:  "9001",
		URL:        "git@example.com:a/existing-name.git",
		HTTPURL:    "https://example.com/a/existing-name.git",
		OwnerID:    owner.ID,
		Branch:     "master",
		IsActive:   true,
		SourceType: "managed",
	}
	db.Create(&existing)

	secret := "test-secret-conflict"
	gin.SetMode(gin.TestMode)
	var capturedModule, capturedAction string
	r := gin.New()
	r.Use(func(c *gin.Context) {
		c.Next()
		capturedModule = c.GetString(commonAudit.ContextAuditModule)
		capturedAction = c.GetString(commonAudit.ContextAuditAction)
	})
	api := r.Group("/api")
	api.Use(commonAuth.AuthMiddleware(commonAuth.AuthConfig{
		JWTSecretGetter: func() string { return secret },
	}))
	api.POST("/repos/sync-from-managed", commonAuth.RequireAdmin(commonAuth.RoleBenchAdmin, commonAuth.RolePipelineAdmin), SyncReposFromManaged)

	token := makeTestJWT(t, secret, owner.ID, []string{commonAuth.RoleBenchAdmin})

	// 1. 空批次 & 超 200 条返回 400
	wEmpty := httptest.NewRecorder()
	reqEmpty, _ := http.NewRequest("POST", "/api/repos/sync-from-managed", bytes.NewBufferString(`{"items":[]}`))
	reqEmpty.Header.Set("Content-Type", "application/json")
	reqEmpty.Header.Set("Authorization", "Bearer "+token)
	r.ServeHTTP(wEmpty, reqEmpty)
	if wEmpty.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for empty items, got %d", wEmpty.Code)
	}

	tooMany := make([]map[string]interface{}, 201)
	for i := range tooMany {
		tooMany[i] = map[string]interface{}{"project_id": strconv.Itoa(10000 + i), "name": "n", "url": "git@example.com:g/n.git"}
	}
	bTooMany, _ := json.Marshal(map[string]interface{}{"items": tooMany})
	wTooMany := httptest.NewRecorder()
	reqTooMany, _ := http.NewRequest("POST", "/api/repos/sync-from-managed", bytes.NewReader(bTooMany))
	reqTooMany.Header.Set("Content-Type", "application/json")
	reqTooMany.Header.Set("Authorization", "Bearer "+token)
	r.ServeHTTP(wTooMany, reqTooMany)
	if wTooMany.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >200 items, got %d", wTooMany.Code)
	}

	// 2. 混合批次：同组同名冲突 + 同路径不同 project_id 冲突 + 归档软停用 + 非法分支 + 非法子系统 + 正常创建 + 跨组同名创建
	batch := map[string]interface{}{
		"items": []map[string]interface{}{
			{
				"project_id":         "9002",
				"name":               "existing-name",
				"url":                "git@example.com:a/other-path.git",
				"managed_group_path": "a",
			},
			{
				"project_id": "9003",
				"name":       "new-name-same-path",
				"url":        "https://example.com/a/existing-name.git",
			},
			{
				"project_id":  "9001",
				"name":        "existing-name",
				"url":         "git@example.com:a/existing-name.git",
				"is_archived": true,
				"is_active":   true, // 归档应强制 is_active=false
			},
			{
				"project_id": "9004",
				"name":       "bad-branch-repo",
				"url":        "git@example.com:c/bad-branch.git",
				"branch":     "非法分支",
			},
			{
				"project_id":   "9005",
				"name":         "bad-subsys-repo",
				"url":          "git@example.com:c/bad-subsys.git",
				"subsystem_id": 999999,
			},
			{
				"project_id": "9006",
				"name":       "good-repo",
				"url":        "git@example.com:c/good-repo.git",
				"is_active":  true,
			},
			{
				"project_id":         "9007",
				"name":               "existing-name",
				"url":                "git@example.com:b/existing-name.git",
				"managed_group_path": "b",
				"is_active":          true,
			},
		},
	}
	bBatch, _ := json.Marshal(batch)
	wBatch := httptest.NewRecorder()
	reqBatch, _ := http.NewRequest("POST", "/api/repos/sync-from-managed", bytes.NewReader(bBatch))
	reqBatch.Header.Set("Content-Type", "application/json")
	reqBatch.Header.Set("Authorization", "Bearer "+token)
	r.ServeHTTP(wBatch, reqBatch)

	if wBatch.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d, body: %s", wBatch.Code, wBatch.Body.String())
	}

	var resp struct {
		Results []struct {
			ProjectID string `json:"project_id"`
			Action    string `json:"action"`
		} `json:"results"`
		Summary struct {
			Created  int `json:"created"`
			Updated  int `json:"updated"`
			Conflict int `json:"conflict"`
			Error    int `json:"error"`
		} `json:"summary"`
	}
	_ = json.Unmarshal(wBatch.Body.Bytes(), &resp)
	if resp.Summary.Conflict != 2 || resp.Summary.Updated != 1 || resp.Summary.Error != 2 || resp.Summary.Created != 2 {
		t.Fatalf("unexpected batch summary: %+v, results: %+v", resp.Summary, resp.Results)
	}
	if resp.Results[0].Action != "conflict" || resp.Results[1].Action != "conflict" || resp.Results[2].Action != "updated" ||
		resp.Results[3].Action != "error" || resp.Results[4].Action != "error" || resp.Results[5].Action != "created" ||
		resp.Results[6].Action != "created" {
		t.Fatalf("unexpected action breakdown: %+v", resp.Results)
	}

	var archivedRepo models.Repository
	if err := db.First(&archivedRepo, existing.ID).Error; err != nil {
		t.Fatalf("existing repo should still exist: %v", err)
	}
	if !archivedRepo.IsArchived || archivedRepo.IsActive {
		t.Fatalf("expected archivedRepo IsArchived=true and IsActive=false, got %+v", archivedRepo)
	}
	if capturedModule != "repo" || capturedAction == "" {
		t.Fatalf("expected audit context set on sync, got module=%q action=%q", capturedModule, capturedAction)
	}
}

func TestSyncReposFromManaged_RBAC(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	secret := "test-secret-rbac"
	r := buildRepoSyncRouter(secret, false)

	cases := []struct {
		name     string
		roles    []string
		wantCode int
	}{
		{"normal user denied", []string{}, http.StatusForbidden},
		{"shield_admin denied", []string{commonAuth.RoleShieldAdmin}, http.StatusForbidden},
		{"pipeline_admin allowed", []string{commonAuth.RolePipelineAdmin}, http.StatusOK},
		{"bench_admin allowed", []string{commonAuth.RoleBenchAdmin}, http.StatusOK},
		{"super_admin allowed", []string{commonAuth.RoleSuperAdmin}, http.StatusOK},
	}

	for _, tc := range cases {
		t.Run(tc.name, func(t *testing.T) {
			tok := makeTestJWT(t, secret, 1, tc.roles)

			b1, _ := json.Marshal(map[string]interface{}{
				"items": []map[string]interface{}{
					{"project_id": "7701", "name": "rbac-repo", "url": "git@example.com:r/rbac-repo.git"},
				},
			})
			w1 := httptest.NewRecorder()
			req1, _ := http.NewRequest("POST", "/api/repos/sync-from-managed", bytes.NewReader(b1))
			req1.Header.Set("Content-Type", "application/json")
			req1.Header.Set("Authorization", "Bearer "+tok)
			r.ServeHTTP(w1, req1)
			if w1.Code != tc.wantCode {
				t.Fatalf("sync-from-managed %s: expected %d, got %d (%s)", tc.name, tc.wantCode, w1.Code, w1.Body.String())
			}

			b2, _ := json.Marshal(map[string]interface{}{
				"project_ids": []string{"7701"},
			})
			w2 := httptest.NewRecorder()
			req2, _ := http.NewRequest("POST", "/api/repos/deactivate-from-managed", bytes.NewReader(b2))
			req2.Header.Set("Content-Type", "application/json")
			req2.Header.Set("Authorization", "Bearer "+tok)
			r.ServeHTTP(w2, req2)
			if w2.Code != tc.wantCode {
				t.Fatalf("deactivate-from-managed %s: expected %d, got %d (%s)", tc.name, tc.wantCode, w2.Code, w2.Body.String())
			}
		})
	}
}

func TestDeactivateReposFromManaged_WithArchCount(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	owner := models.User{EmployeeID: "E3001", Username: "wangwu", Email: "wangwu@example.com", Name: "王五", IsActive: true}
	db.Create(&owner)

	repo := models.Repository{
		Name:       "deact-repo",
		ProjectID:  "4001",
		URL:        "git@example.com:d/deact-repo.git",
		OwnerID:    owner.ID,
		Branch:     "master",
		IsActive:   true,
		SourceType: "managed",
	}
	db.Create(&repo)

	subID := uint(1)
	repoID := repo.ID
	grp := models.ArchitectureElement{
		Identifier: "GRP_DEACT",
		NameCn:     "停用测试组",
		NameEn:     "Deact Group",
		Type:       models.ArchTypeGroup,
		ParentID:   &subID,
		RepoID:     &repoID,
	}
	db.Create(&grp)
	grpID := grp.ID
	mod := models.ArchitectureElement{
		Identifier: "MOD_DEACT",
		NameCn:     "停用测试模块",
		NameEn:     "Deact Mod",
		Type:       models.ArchTypeModule,
		ParentID:   &grpID,
		RepoID:     &repoID,
	}
	db.Create(&mod)

	secret := "test-secret-deact"
	r := buildRepoSyncRouter(secret, false)
	token := makeTestJWT(t, secret, owner.ID, []string{commonAuth.RolePipelineAdmin})

	b, _ := json.Marshal(map[string]interface{}{
		"project_ids": []string{"4001", "99999"},
		"reason":      "offboard from hub",
	})
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("POST", "/api/repos/deactivate-from-managed", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+token)
	r.ServeHTTP(w, req)

	if w.Code != http.StatusOK {
		t.Fatalf("expected 200, got %d: %s", w.Code, w.Body.String())
	}

	var resp struct {
		Results []struct {
			ProjectID         string `json:"project_id"`
			BenchRepoID       uint   `json:"bench_repo_id"`
			AffectedArchCount int64  `json:"affected_arch_count"`
			Action            string `json:"action"`
		} `json:"results"`
	}
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if len(resp.Results) != 2 {
		t.Fatalf("expected 2 results, got %+v", resp.Results)
	}
	if resp.Results[0].Action != "deactivated" || resp.Results[0].BenchRepoID != repo.ID || resp.Results[0].AffectedArchCount != 2 {
		t.Fatalf("unexpected first result: %+v", resp.Results[0])
	}
	if resp.Results[1].Action != "not_found" {
		t.Fatalf("expected second result not_found, got %+v", resp.Results[1])
	}

	var reloaded models.Repository
	if err := db.First(&reloaded, repo.ID).Error; err != nil {
		t.Fatalf("repo should not be deleted: %v", err)
	}
	if reloaded.IsActive || reloaded.SourceSyncedAt == nil {
		t.Fatalf("expected IsActive=false and SourceSyncedAt set, got %+v", reloaded)
	}

	// 验证 bench_repo_ids 兜底停用 project_id 为空的存量仓，且不误停用已被其他 project_id 占用的记录
	legacyEmpty := models.Repository{
		Name:       "legacy-empty-pid",
		ProjectID:  "",
		URL:        "git@example.com:org/legacy-empty-pid.git",
		OwnerID:    owner.ID,
		Branch:     "master",
		IsActive:   true,
		SourceType: "manual",
	}
	otherOwned := models.Repository{
		Name:       "other-owned-pid",
		ProjectID:  "8888",
		URL:        "git@example.com:org/other-owned-pid.git",
		OwnerID:    owner.ID,
		Branch:     "master",
		IsActive:   true,
		SourceType: "managed",
	}
	db.Create(&legacyEmpty)
	db.Create(&otherOwned)

	fbBody, _ := json.Marshal(map[string]interface{}{
		"project_ids": []string{"4002", "4003"},
		"bench_repo_ids": map[string]uint{
			"4002": legacyEmpty.ID,
			"4003": otherOwned.ID,
		},
		"reason": "offboard legacy",
	})
	wFb := httptest.NewRecorder()
	reqFb, _ := http.NewRequest("POST", "/api/repos/deactivate-from-managed", bytes.NewReader(fbBody))
	reqFb.Header.Set("Content-Type", "application/json")
	reqFb.Header.Set("Authorization", "Bearer "+token)
	r.ServeHTTP(wFb, reqFb)
	if wFb.Code != http.StatusOK {
		t.Fatalf("expected 200 for fallback deactivate, got %d: %s", wFb.Code, wFb.Body.String())
	}

	var respFb struct {
		Results []struct {
			ProjectID   string `json:"project_id"`
			BenchRepoID uint   `json:"bench_repo_id"`
			Action      string `json:"action"`
		} `json:"results"`
	}
	_ = json.Unmarshal(wFb.Body.Bytes(), &respFb)
	if len(respFb.Results) != 2 {
		t.Fatalf("expected 2 fallback results, got %+v", respFb.Results)
	}
	if respFb.Results[0].Action != "deactivated" || respFb.Results[0].BenchRepoID != legacyEmpty.ID {
		t.Fatalf("expected legacy empty pid repo deactivated, got %+v", respFb.Results[0])
	}
	if respFb.Results[1].Action != "not_found" {
		t.Fatalf("expected other-owned repo protected from wrong pid deactivate, got %+v", respFb.Results[1])
	}

	var reloadedLegacy, reloadedOther models.Repository
	db.First(&reloadedLegacy, legacyEmpty.ID)
	db.First(&reloadedOther, otherOwned.ID)
	if reloadedLegacy.IsActive || reloadedLegacy.ProjectID != "4002" {
		t.Fatalf("expected legacyEmpty deactivated with project_id=4002, got %+v", reloadedLegacy)
	}
	if !reloadedOther.IsActive || reloadedOther.ProjectID != "8888" {
		t.Fatalf("expected otherOwned untouched, got %+v", reloadedOther)
	}
}

func TestGetRepos_SyncFiltersAndArchModules(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	owner := models.User{EmployeeID: "E4001", Username: "zhaoliu", Email: "zhaoliu@example.com", Name: "赵六", IsActive: true}
	db.Create(&owner)

	r1 := models.Repository{
		Name:             "repo-with-arch",
		ProjectID:        "5001",
		URL:              "git@example.com:g/repo1.git",
		OwnerID:          owner.ID,
		Branch:           "master",
		IsActive:         true,
		SourceType:       "managed",
		ManagedGroupPath: "tech/infra",
		IsArchived:       false,
		RelatedMembers:   datatypes.JSON([]byte(`["u1"]`)),
	}
	r2 := models.Repository{
		Name:       "repo-manual-archived",
		ProjectID:  "",
		URL:        "git@example.com:g/repo2.git",
		OwnerID:    owner.ID,
		Branch:     "master",
		IsActive:   false,
		SourceType: "manual",
		IsArchived: true,
	}
	db.Create(&r1)
	db.Create(&r2)

	subID := uint(1)
	r1ID := r1.ID
	grp := models.ArchitectureElement{
		Identifier: "GRP_NET",
		NameCn:     "网络组",
		NameEn:     "Network",
		Type:       models.ArchTypeGroup,
		ParentID:   &subID,
	}
	db.Create(&grp)
	grpID := grp.ID
	mod := models.ArchitectureElement{
		Identifier:   "MOD_RPC",
		NameCn:       "RPC通信",
		NameEn:       "RPC",
		Type:         models.ArchTypeModule,
		ParentID:     &grpID,
		RepoID:       &r1ID,
		Subdirectory: "pkg/rpc",
		FDCode:       "FD0102",
	}
	db.Create(&mod)

	secret := "test-secret-list"
	r := buildRepoSyncRouter(secret, false)
	token := makeTestJWT(t, secret, owner.ID, []string{})

	queryRepos := func(qs string) ([]models.Repository, int64) {
		w := httptest.NewRecorder()
		req, _ := http.NewRequest("GET", "/api/repos?"+qs, nil)
		req.Header.Set("Authorization", "Bearer "+token)
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/repos?%s failed: %d %s", qs, w.Code, w.Body.String())
		}
		var out struct {
			Items []models.Repository `json:"items"`
			Total int64               `json:"total"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &out); err != nil {
			t.Fatalf("unmarshal: %v", err)
		}
		return out.Items, out.Total
	}

	itemsByID, totalByID := queryRepos("repo_id=" + strconv.Itoa(int(r1.ID)))
	if totalByID != 1 || len(itemsByID) != 1 || itemsByID[0].ID != r1.ID {
		t.Fatalf("expected only r1 by repo_id, got %+v", itemsByID)
	}
	if itemsByID[0].ArchModuleCount != 1 || len(itemsByID[0].ArchModules) != 1 {
		t.Fatalf("expected 1 arch module attached to r1, got %+v", itemsByID[0].ArchModules)
	}
	if itemsByID[0].ArchModules[0].Subdirectory != "pkg/rpc" || itemsByID[0].ArchModules[0].FullPath != "产品 A / 代码度量 / 网络组 / RPC通信" {
		t.Fatalf("unexpected arch module metadata: %+v", itemsByID[0].ArchModules[0])
	}

	itemsByProj, totalByProj := queryRepos("project_id=5001")
	if totalByProj != 1 || itemsByProj[0].Name != "repo-with-arch" {
		t.Fatalf("expected r1 by project_id=5001, got %+v", itemsByProj)
	}

	itemsManaged, totalManaged := queryRepos("source_type=managed")
	if totalManaged != 1 || itemsManaged[0].Name != "repo-with-arch" {
		t.Fatalf("expected r1 by source_type=managed, got %+v", itemsManaged)
	}

	itemsArch, totalArch := queryRepos("is_archived=true")
	if totalArch != 1 || itemsArch[0].Name != "repo-manual-archived" {
		t.Fatalf("expected r2 by is_archived=true, got %+v", itemsArch)
	}

	itemsHasMod, totalHasMod := queryRepos("has_arch_modules=true")
	if totalHasMod != 1 || itemsHasMod[0].Name != "repo-with-arch" {
		t.Fatalf("expected r1 by has_arch_modules=true, got %+v", itemsHasMod)
	}

	itemsNoMod, totalNoMod := queryRepos("has_arch_modules=false")
	if totalNoMod != 1 || itemsNoMod[0].Name != "repo-manual-archived" {
		t.Fatalf("expected r2 by has_arch_modules=false, got %+v", itemsNoMod)
	}
}

func TestSyncReposFromManaged_ArchBindingExistingAndRollback(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	user := models.User{Username: "syncadm", Email: "syncadm@example.com", Name: "SyncAdm", IsActive: true}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}

	prod := models.ArchitectureElement{Identifier: "PROD_B", NameCn: "产品B", NameEn: "ProdB", Type: models.ArchTypeProduct}
	if err := db.Create(&prod).Error; err != nil {
		t.Fatalf("create prod: %v", err)
	}
	sub := models.ArchitectureElement{Identifier: "SUB_B", NameCn: "子系统B", NameEn: "SubB", Type: models.ArchTypeSubsystem, ParentID: &prod.ID}
	if err := db.Create(&sub).Error; err != nil {
		t.Fatalf("create sub: %v", err)
	}
	mod1 := models.ArchitectureElement{Identifier: "MOD_B1", NameCn: "模块B1", NameEn: "ModB1", Type: models.ArchTypeModule, ParentID: &sub.ID}
	mod2 := models.ArchitectureElement{Identifier: "MOD_B2", NameCn: "模块B2", NameEn: "ModB2", Type: models.ArchTypeModule, ParentID: &sub.ID}
	grp := models.ArchitectureElement{Identifier: "GRP_B", NameCn: "功能组B", NameEn: "GrpB", Type: models.ArchTypeGroup, ParentID: &sub.ID}
	otherRepo := models.Repository{Name: "other-repo", ProjectID: "9999", URL: "git@example.com:o/other.git", OwnerID: user.ID, IsActive: true}
	if err := db.Create(&otherRepo).Error; err != nil {
		t.Fatalf("create other repo: %v", err)
	}
	modOccupied := models.ArchitectureElement{Identifier: "MOD_OCC", NameCn: "已占模块", NameEn: "ModOcc", Type: models.ArchTypeModule, ParentID: &sub.ID, RepoID: &otherRepo.ID}
	db.Create(&mod1)
	db.Create(&mod2)
	db.Create(&grp)
	modUnderGrp := models.ArchitectureElement{Identifier: "MOD_UNDER_GRP", NameCn: "组内模块", NameEn: "ModUnderGrp", Type: models.ArchTypeModule, ParentID: &grp.ID}
	db.Create(&modUnderGrp)
	db.Create(&modOccupied)

	secret := "test-secret-arch-existing"
	r := buildRepoSyncRouter(secret, false)
	tok := makeTestJWT(t, secret, user.ID, []string{commonAuth.RolePipelineAdmin})

	postSync := func(item map[string]interface{}) (int, SyncReposFromManagedResponse) {
		b, _ := json.Marshal(map[string]interface{}{"items": []interface{}{item}})
		w := httptest.NewRecorder()
		req, _ := http.NewRequest("POST", "/api/repos/sync-from-managed", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		r.ServeHTTP(w, req)
		var out SyncReposFromManagedResponse
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	// 1. existing 模式绑定已占用的节点 -> 返回 conflict 且回滚仓库创建
	codeConflict, respConflict := postSync(map[string]interface{}{
		"project_id":   "6001",
		"name":         "repo-rollback-existing",
		"url":          "git@example.com:org/repo-rollback-existing.git",
		"owner_id":     user.ID,
		"subsystem_id": sub.ID,
		"arch_binding": map[string]interface{}{
			"mode": "existing",
			"bindings": []map[string]interface{}{
				{"element_id": modOccupied.ID},
			},
		},
	})
	if codeConflict != http.StatusOK || len(respConflict.Results) != 1 || respConflict.Results[0].Action != "conflict" {
		t.Fatalf("expected conflict on occupied element, code=%d resp=%+v", codeConflict, respConflict)
	}
	var cnt int64
	db.Model(&models.Repository{}).Where("project_id = ?", "6001").Count(&cnt)
	if cnt != 0 {
		t.Fatalf("expected repository creation rolled back on conflict, got count=%d", cnt)
	}

	// 2. existing 模式单仓多模块绑定（Monorepo）
	codeOK, respOK := postSync(map[string]interface{}{
		"project_id":   "6002",
		"name":         "repo-monorepo",
		"url":          "git@example.com:org/repo-monorepo.git",
		"owner_id":     user.ID,
		"subsystem_id": sub.ID,
		"arch_binding": map[string]interface{}{
			"mode": "existing",
			"bindings": []map[string]interface{}{
				{"element_id": mod1.ID, "subdirectory": "./pkg/m1/"},
				{"element_id": mod2.ID, "subdirectory": "pkg/m2"},
			},
		},
	})
	if codeOK != http.StatusOK || len(respOK.Results) != 1 || respOK.Results[0].Action != "created" {
		t.Fatalf("expected created, code=%d resp=%+v", codeOK, respOK)
	}
	benchRepoID := respOK.Results[0].BenchRepoID
	if benchRepoID == 0 || len(respOK.Results[0].BoundArchElementIDs) != 2 {
		t.Fatalf("expected bench_repo_id and 2 bound_arch_element_ids, got %+v", respOK.Results[0])
	}

	var updatedM1, updatedM2 models.ArchitectureElement
	db.First(&updatedM1, mod1.ID)
	db.First(&updatedM2, mod2.ID)
	if updatedM1.RepoID == nil || *updatedM1.RepoID != benchRepoID || updatedM1.Subdirectory != "pkg/m1" {
		t.Fatalf("unexpected mod1 after bind: %+v", updatedM1)
	}
	if updatedM2.RepoID == nil || *updatedM2.RepoID != benchRepoID || updatedM2.Subdirectory != "pkg/m2" {
		t.Fatalf("unexpected mod2 after bind: %+v", updatedM2)
	}

	// 3. 重试幂等
	codeRetry, respRetry := postSync(map[string]interface{}{
		"project_id":   "6002",
		"name":         "repo-monorepo",
		"url":          "git@example.com:org/repo-monorepo.git",
		"owner_id":     user.ID,
		"subsystem_id": sub.ID,
		"arch_binding": map[string]interface{}{
			"mode": "existing",
			"bindings": []map[string]interface{}{
				{"element_id": mod1.ID, "subdirectory": "pkg/m1"},
				{"element_id": mod2.ID, "subdirectory": "pkg/m2"},
			},
		},
	})
	if codeRetry != http.StatusOK || len(respRetry.Results) != 1 || respRetry.Results[0].Action != "updated" || respRetry.Results[0].BenchRepoID != benchRepoID {
		t.Fatalf("expected idempotent retry success, code=%d resp=%+v", codeRetry, respRetry)
	}

	// 4. 父子互斥校验：功能组与下属模块不可同时绑定到同一代码仓，且事务整体回滚
	codePC, respPC := postSync(map[string]interface{}{
		"project_id":   "6003",
		"name":         "repo-parent-child-conflict",
		"url":          "git@example.com:org/repo-parent-child-conflict.git",
		"owner_id":     user.ID,
		"subsystem_id": sub.ID,
		"arch_binding": map[string]interface{}{
			"mode": "existing",
			"bindings": []map[string]interface{}{
				{"element_id": grp.ID},
				{"element_id": modUnderGrp.ID},
			},
		},
	})
	if codePC != http.StatusOK || len(respPC.Results) != 1 || respPC.Results[0].Action != "error" || !strings.Contains(respPC.Results[0].Error, "父级功能组") {
		t.Fatalf("expected parent-child conflict error, code=%d resp=%+v", codePC, respPC)
	}
	var cntPC int64
	db.Model(&models.Repository{}).Where("project_id = ?", "6003").Count(&cntPC)
	if cntPC != 0 {
		t.Fatalf("expected repository creation rolled back on parent-child conflict, got count=%d", cntPC)
	}
}

func TestSyncReposFromManaged_ArchBindingRejectsCreateMode(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	user := models.User{Username: "syncadm2", Email: "syncadm2@example.com", Name: "SyncAdm2", IsActive: true}
	db.Create(&user)

	prod := models.ArchitectureElement{Identifier: "PROD_C", NameCn: "产品C", NameEn: "ProdC", Type: models.ArchTypeProduct}
	db.Create(&prod)
	sub := models.ArchitectureElement{Identifier: "SUB_C", NameCn: "子系统C", NameEn: "SubC", Type: models.ArchTypeSubsystem, ParentID: &prod.ID}
	db.Create(&sub)

	secret := "test-secret-arch-create-rejected"
	r := buildRepoSyncRouter(secret, false)
	tok := makeTestJWT(t, secret, user.ID, []string{commonAuth.RolePipelineAdmin})

	b, _ := json.Marshal(map[string]interface{}{
		"items": []interface{}{
			map[string]interface{}{
				"project_id":   "7001",
				"name":         "repo-create-rejected",
				"url":          "git@example.com:org/repo-create-rejected.git",
				"owner_id":     user.ID,
				"subsystem_id": sub.ID,
				"arch_binding": map[string]interface{}{
					"mode": "create",
				},
			},
		},
	})
	w := httptest.NewRecorder()
	req, _ := http.NewRequest("POST", "/api/repos/sync-from-managed", bytes.NewReader(b))
	req.Header.Set("Content-Type", "application/json")
	req.Header.Set("Authorization", "Bearer "+tok)
	r.ServeHTTP(w, req)

	var resp SyncReposFromManagedResponse
	_ = json.Unmarshal(w.Body.Bytes(), &resp)
	if w.Code != http.StatusOK || len(resp.Results) != 1 || resp.Results[0].Action != "error" || !strings.Contains(resp.Results[0].Error, "架构元素管理") {
		t.Fatalf("expected error rejecting create mode, code=%d resp=%+v", w.Code, resp)
	}

	var cnt int64
	db.Model(&models.Repository{}).Where("project_id = ?", "7001").Count(&cnt)
	if cnt != 0 {
		t.Fatalf("expected repo rolled back when create mode rejected, got count=%d", cnt)
	}
}

func TestSyncReposFromManaged_CrossGroupSameNameAndDirtyNameNormalization(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	user := models.User{Username: "approval7", Email: "approval7@example.com", Name: "审批测试员", IsActive: true}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("create user: %v", err)
	}

	prod := models.ArchitectureElement{Identifier: "PROD_M", NameCn: "产品M", NameEn: "ProdM", Type: models.ArchTypeProduct}
	if err := db.Create(&prod).Error; err != nil {
		t.Fatalf("create prod: %v", err)
	}
	sub := models.ArchitectureElement{Identifier: "SUB_M", NameCn: "子系统M", NameEn: "SubM", Type: models.ArchTypeSubsystem, ParentID: &prod.ID}
	if err := db.Create(&sub).Error; err != nil {
		t.Fatalf("create sub: %v", err)
	}
	mod := models.ArchitectureElement{Identifier: "MOD_WSPM", NameCn: "WSPM模块", NameEn: "ModWSPM", Type: models.ArchTypeModule, ParentID: &sub.ID}
	if err := db.Create(&mod).Error; err != nil {
		t.Fatalf("create mod: %v", err)
	}

	// 预置 ID 834 风格合法仓：LT-XY/SW/RSPM/manifest
	repoRSPM := models.Repository{
		Name:             "manifest",
		ProjectID:        "3556030",
		URL:              "git@example.com:LT-XY/SW/RSPM/manifest.git",
		HTTPURL:          "https://example.com/LT-XY/SW/RSPM/manifest.git",
		OwnerID:          user.ID,
		Branch:           "master",
		IsActive:         true,
		SourceType:       "managed",
		ManagedGroupPath: "LT-XY/SW/RSPM",
	}
	if err := db.Create(&repoRSPM).Error; err != nil {
		t.Fatalf("create rspm manifest: %v", err)
	}

	// 预置 ID 835 风格历史脏数据：name 为完整路径 LT-XY/SW/WSPM/manifest
	repoWSPM := models.Repository{
		Name:       "LT-XY/SW/WSPM/manifest",
		ProjectID:  "3540343",
		URL:        "git@example.com:LT-XY/SW/WSPM/manifest.git",
		HTTPURL:    "https://example.com/LT-XY/SW/WSPM/manifest.git",
		OwnerID:    user.ID,
		Branch:     "master",
		IsActive:   true,
		SourceType: "manual",
	}
	if err := db.Create(&repoWSPM).Error; err != nil {
		t.Fatalf("create wspm manifest dirty record: %v", err)
	}

	secret := "test-secret-approval7"
	r := buildRepoSyncRouter(secret, false)
	tok := makeTestJWT(t, secret, user.ID, []string{commonAuth.RolePipelineAdmin})

	postSync := func(item map[string]interface{}) (int, SyncReposFromManagedResponse) {
		b, _ := json.Marshal(map[string]interface{}{"items": []interface{}{item}})
		w := httptest.NewRecorder()
		req, _ := http.NewRequest("POST", "/api/repos/sync-from-managed", bytes.NewReader(b))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+tok)
		r.ServeHTTP(w, req)
		var out SyncReposFromManagedResponse
		_ = json.Unmarshal(w.Body.Bytes(), &out)
		return w.Code, out
	}

	// 1. 复现审批 #7：推送 project_id=3540343, name="manifest" 并绑定架构元素
	code1, resp1 := postSync(map[string]interface{}{
		"project_id":         "3540343",
		"name":               "manifest",
		"url":                "git@example.com:LT-XY/SW/WSPM/manifest.git",
		"http_url":           "https://example.com/LT-XY/SW/WSPM/manifest.git",
		"managed_group_path": "LT-XY/SW/WSPM",
		"subsystem_id":       sub.ID,
		"arch_binding": map[string]interface{}{
			"mode": "existing",
			"bindings": []map[string]interface{}{
				{"element_id": mod.ID},
			},
		},
	})
	if code1 != http.StatusOK || len(resp1.Results) != 1 || resp1.Results[0].Action != "updated" || resp1.Results[0].BenchRepoID != repoWSPM.ID {
		t.Fatalf("expected approval #7 sync updated with stable ID %d, code=%d resp=%+v", repoWSPM.ID, code1, resp1)
	}

	var updatedWSPM models.Repository
	if err := db.First(&updatedWSPM, repoWSPM.ID).Error; err != nil {
		t.Fatalf("reload wspm repo: %v", err)
	}
	if updatedWSPM.Name != "manifest" || updatedWSPM.SourceType != "managed" || updatedWSPM.ManagedGroupPath != "LT-XY/SW/WSPM" {
		t.Fatalf("expected wspm repo normalized, got %+v", updatedWSPM)
	}
	var updatedMod models.ArchitectureElement
	if err := db.First(&updatedMod, mod.ID).Error; err != nil {
		t.Fatalf("reload mod: %v", err)
	}
	if updatedMod.RepoID == nil || *updatedMod.RepoID != repoWSPM.ID {
		t.Fatalf("expected mod bound to wspm repo %d, got %v", repoWSPM.ID, updatedMod.RepoID)
	}

	// 2. 新增第三个代码组下的同名 manifest 仓 -> 应正常创建
	code2, resp2 := postSync(map[string]interface{}{
		"project_id":         "3599999",
		"name":               "manifest",
		"url":                "git@example.com:LT-XY/SW/OTHER/manifest.git",
		"http_url":           "https://example.com/LT-XY/SW/OTHER/manifest.git",
		"managed_group_path": "LT-XY/SW/OTHER",
		"owner_id":           user.ID,
		"is_active":          true,
	})
	if code2 != http.StatusOK || len(resp2.Results) != 1 || resp2.Results[0].Action != "created" {
		t.Fatalf("expected 3rd cross-group manifest created, code=%d resp=%+v", code2, resp2)
	}

	// 3. 同一代码组内再新建同名 manifest -> 应返回 conflict
	code3, resp3 := postSync(map[string]interface{}{
		"project_id":         "3599998",
		"name":               "manifest",
		"url":                "git@example.com:LT-XY/SW/WSPM/manifest-alt.git",
		"http_url":           "https://example.com/LT-XY/SW/WSPM/manifest-alt.git",
		"managed_group_path": "LT-XY/SW/WSPM",
		"owner_id":           user.ID,
	})
	if code3 != http.StatusOK || len(resp3.Results) != 1 || resp3.Results[0].Action != "conflict" {
		t.Fatalf("expected same-group duplicate manifest conflict, code=%d resp=%+v", code3, resp3)
	}
}
