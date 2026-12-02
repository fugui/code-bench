package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"testing"

	"code-bench/models"
	commonAudit "code-common/backend/audit"
	commonAuth "code-common/backend/auth"

	"github.com/gin-gonic/gin"
)

func buildGuardTestRouter(secret string, auditLevelOut *models.AuditLevel) *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	if auditLevelOut != nil {
		r.Use(func(c *gin.Context) {
			*auditLevelOut = ""
			c.Next()
			if val, exists := c.Get(commonAudit.ContextAuditLevel); exists {
				if lvl, ok := val.(models.AuditLevel); ok {
					*auditLevelOut = lvl
				} else if lvlStr, ok := val.(string); ok {
					*auditLevelOut = models.AuditLevel(lvlStr)
				}
			}
		})
	}
	api := r.Group("/api")
	api.Use(commonAuth.AuthMiddleware(commonAuth.AuthConfig{
		JWTSecretGetter: func() string { return secret },
	}))
	{
		api.GET("/repos", GetRepos)
		superRepos := api.Group("/repos")
		superRepos.Use(commonAuth.RequireAdmin())
		{
			superRepos.POST("", CreateRepo)
			superRepos.PATCH("/:id", UpdateRepo)
			superRepos.DELETE("/:id", DeleteRepo)
			superRepos.POST("/import", ImportRepos)
		}

		api.GET("/arch-elements", GetArchElements)
		adminArch := api.Group("/arch-elements")
		adminArch.Use(commonAuth.RequireAdmin(commonAuth.RoleBenchAdmin))
		{
			adminArch.POST("", CreateArchElement)
			adminArch.PATCH("/:id", UpdateArchElement)
			adminArch.DELETE("/:id", DeleteArchElement)
		}
	}
	return r
}

func TestRepoWriteGuard_SuperAdminOnlyAndForceOverride(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	oldSyncURL := models.AppConfig.Sync.RepoDetailURL
	models.AppConfig.Sync.RepoDetailURL = ""
	t.Cleanup(func() { models.AppConfig.Sync.RepoDetailURL = oldSyncURL })

	owner := models.User{EmployeeID: "E901", Username: "guardowner", Email: "guard@example.com", Name: "Guard", IsActive: true}
	db.Create(&owner)

	managedRepo := models.Repository{
		Name:             "managed-guard-repo",
		ProjectID:        "9101",
		URL:              "git@example.com:g/managed-guard.git",
		OwnerID:          owner.ID,
		Branch:           "master",
		IsActive:         true,
		SourceType:       "managed",
		ManagedGroupPath: "g",
	}
	manualRepo := models.Repository{
		Name:       "manual-guard-repo",
		ProjectID:  "",
		URL:        "git@example.com:g/manual-guard.git",
		OwnerID:    owner.ID,
		Branch:     "master",
		IsActive:   true,
		SourceType: "manual",
	}
	db.Create(&managedRepo)
	db.Create(&manualRepo)

	secret := "test-guard-secret"
	var capturedAuditLevel models.AuditLevel
	r := buildGuardTestRouter(secret, &capturedAuditLevel)

	// 1. 非 super_admin 角色调用写接口全部 403
	nonSuperCases := []struct {
		name  string
		roles []string
	}{
		{"normal user", []string{}},
		{"bench_admin", []string{commonAuth.RoleBenchAdmin}},
		{"pipeline_admin", []string{commonAuth.RolePipelineAdmin}},
	}
	for _, tc := range nonSuperCases {
		t.Run(tc.name, func(t *testing.T) {
			tok := makeTestJWT(t, secret, owner.ID, tc.roles)

			reqs := []struct {
				method string
				path   string
				body   string
			}{
				{"POST", "/api/repos", `{"name":"x","url":"git@example.com:x/y.git"}`},
				{"PATCH", "/api/repos/" + strconv.Itoa(int(manualRepo.ID)), `{"branch":"main"}`},
				{"DELETE", "/api/repos/" + strconv.Itoa(int(manualRepo.ID)), ``},
				{"POST", "/api/repos/import", ``},
			}
			for _, rq := range reqs {
				w := httptest.NewRecorder()
				req, _ := http.NewRequest(rq.method, rq.path, bytes.NewBufferString(rq.body))
				req.Header.Set("Content-Type", "application/json")
				req.Header.Set("Authorization", "Bearer "+tok)
				r.ServeHTTP(w, req)
				if w.Code != http.StatusForbidden {
					t.Fatalf("%s %s %s expected 403, got %d (%s)", tc.name, rq.method, rq.path, w.Code, w.Body.String())
				}
			}
		})
	}

	// 2. super_admin 创建兜底仓，即使传 source_type=managed 仍强制落库 manual
	superTok := makeTestJWT(t, secret, owner.ID, []string{commonAuth.RoleSuperAdmin})
	createBody, _ := json.Marshal(map[string]interface{}{
		"name":         "super-manual-created",
		"url":          "git@example.com:code-bench/super-manual-created.git",
		"owner_id":     owner.ID,
		"subsystem_id": 1,
		"source_type":  "managed",
	})
	wCreate := httptest.NewRecorder()
	reqCreate, _ := http.NewRequest("POST", "/api/repos", bytes.NewReader(createBody))
	reqCreate.Header.Set("Content-Type", "application/json")
	reqCreate.Header.Set("Authorization", "Bearer "+superTok)
	r.ServeHTTP(wCreate, reqCreate)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("super_admin create expected 201, got %d: %s", wCreate.Code, wCreate.Body.String())
	}
	var createdOut models.Repository
	_ = json.Unmarshal(wCreate.Body.Bytes(), &createdOut)
	if createdOut.SourceType != "manual" {
		t.Fatalf("expected forced SourceType=manual, got %q", createdOut.SourceType)
	}

	// 3. super_admin 修改 manual 仓直接返回 200
	wPatchManual := httptest.NewRecorder()
	reqPatchManual, _ := http.NewRequest("PATCH", "/api/repos/"+strconv.Itoa(int(manualRepo.ID)), bytes.NewBufferString(`{"branch":"main"}`))
	reqPatchManual.Header.Set("Content-Type", "application/json")
	reqPatchManual.Header.Set("Authorization", "Bearer "+superTok)
	r.ServeHTTP(wPatchManual, reqPatchManual)
	if wPatchManual.Code != http.StatusOK {
		t.Fatalf("super_admin patch manual expected 200, got %d: %s", wPatchManual.Code, wPatchManual.Body.String())
	}

	// 4. super_admin 修改 managed 仓：无 force_override -> 409；有 force_override=true -> 200 且 P0 审计
	wPatchManaged409 := httptest.NewRecorder()
	reqPatchManaged409, _ := http.NewRequest("PATCH", "/api/repos/"+strconv.Itoa(int(managedRepo.ID)), bytes.NewBufferString(`{"branch":"main"}`))
	reqPatchManaged409.Header.Set("Content-Type", "application/json")
	reqPatchManaged409.Header.Set("Authorization", "Bearer "+superTok)
	r.ServeHTTP(wPatchManaged409, reqPatchManaged409)
	if wPatchManaged409.Code != http.StatusConflict {
		t.Fatalf("expected 409 without force_override on managed repo, got %d: %s", wPatchManaged409.Code, wPatchManaged409.Body.String())
	}

	wPatchManagedOK := httptest.NewRecorder()
	reqPatchManagedOK, _ := http.NewRequest("PATCH", "/api/repos/"+strconv.Itoa(int(managedRepo.ID)), bytes.NewBufferString(`{"branch":"main","force_override":true}`))
	reqPatchManagedOK.Header.Set("Content-Type", "application/json")
	reqPatchManagedOK.Header.Set("Authorization", "Bearer "+superTok)
	r.ServeHTTP(wPatchManagedOK, reqPatchManagedOK)
	if wPatchManagedOK.Code != http.StatusOK {
		t.Fatalf("expected 200 with force_override=true, got %d: %s", wPatchManagedOK.Code, wPatchManagedOK.Body.String())
	}
	if capturedAuditLevel != models.AuditLevelP0 {
		t.Fatalf("expected AuditLevelP0 on force_override patch, got %q", capturedAuditLevel)
	}

	// 5. super_admin 删除 managed 仓：无 force_override=true -> 409；带 ?force_override=true -> 200 且 P0 审计
	wDel409 := httptest.NewRecorder()
	reqDel409, _ := http.NewRequest("DELETE", "/api/repos/"+strconv.Itoa(int(managedRepo.ID)), nil)
	reqDel409.Header.Set("Authorization", "Bearer "+superTok)
	r.ServeHTTP(wDel409, reqDel409)
	if wDel409.Code != http.StatusConflict {
		t.Fatalf("expected 409 delete without force_override, got %d: %s", wDel409.Code, wDel409.Body.String())
	}

	wDelOK := httptest.NewRecorder()
	reqDelOK, _ := http.NewRequest("DELETE", "/api/repos/"+strconv.Itoa(int(managedRepo.ID))+"?force_override=true", nil)
	reqDelOK.Header.Set("Authorization", "Bearer "+superTok)
	r.ServeHTTP(wDelOK, reqDelOK)
	if wDelOK.Code != http.StatusOK {
		t.Fatalf("expected 200 delete with force_override=true, got %d: %s", wDelOK.Code, wDelOK.Body.String())
	}
	if capturedAuditLevel != models.AuditLevelP0 {
		t.Fatalf("expected AuditLevelP0 on force_override delete, got %q", capturedAuditLevel)
	}
}

func TestArchElementsWrite_RBAC(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	secret := "test-arch-rbac-secret"
	r := buildGuardTestRouter(secret, nil)

	// 1. 普通用户可读，但普通用户/pipeline_admin/shield_admin 写全部 403
	normalTok := makeTestJWT(t, secret, 1, []string{})
	wGet := httptest.NewRecorder()
	reqGet, _ := http.NewRequest("GET", "/api/arch-elements", nil)
	reqGet.Header.Set("Authorization", "Bearer "+normalTok)
	r.ServeHTTP(wGet, reqGet)
	if wGet.Code != http.StatusOK {
		t.Fatalf("normal user GET /api/arch-elements expected 200, got %d", wGet.Code)
	}

	deniedRoles := [][]string{{}, {commonAuth.RolePipelineAdmin}, {commonAuth.RoleShieldAdmin}}
	for _, roles := range deniedRoles {
		tok := makeTestJWT(t, secret, 1, roles)
		for _, pair := range []struct{ m, p, b string }{
			{"POST", "/api/arch-elements", `{"identifier":"P_X","name_cn":"产品X","name_en":"PX","type":"product"}`},
			{"PATCH", "/api/arch-elements/1", `{"name_cn":"改"}`},
			{"DELETE", "/api/arch-elements/1", ``},
		} {
			w := httptest.NewRecorder()
			req, _ := http.NewRequest(pair.m, pair.p, bytes.NewBufferString(pair.b))
			req.Header.Set("Content-Type", "application/json")
			req.Header.Set("Authorization", "Bearer "+tok)
			r.ServeHTTP(w, req)
			if w.Code != http.StatusForbidden {
				t.Fatalf("roles=%v %s %s expected 403, got %d", roles, pair.m, pair.p, w.Code)
			}
		}
	}

	// 2. bench_admin 与 super_admin 允许增删改
	for idx, role := range []string{commonAuth.RoleBenchAdmin, commonAuth.RoleSuperAdmin} {
		tok := makeTestJWT(t, secret, 1, []string{role})
		ident := "PROD_RBAC_" + strconv.Itoa(idx)
		body, _ := json.Marshal(map[string]interface{}{
			"identifier": ident,
			"name_cn":    "产品" + strconv.Itoa(idx),
			"name_en":    "Product" + strconv.Itoa(idx),
			"type":       "product",
		})
		wPost := httptest.NewRecorder()
		reqPost, _ := http.NewRequest("POST", "/api/arch-elements", bytes.NewReader(body))
		reqPost.Header.Set("Content-Type", "application/json")
		reqPost.Header.Set("Authorization", "Bearer "+tok)
		r.ServeHTTP(wPost, reqPost)
		if wPost.Code != http.StatusCreated {
			t.Fatalf("role=%s POST expected 201, got %d: %s", role, wPost.Code, wPost.Body.String())
		}
		var created models.ArchitectureElement
		_ = json.Unmarshal(wPost.Body.Bytes(), &created)

		wPatch := httptest.NewRecorder()
		reqPatch, _ := http.NewRequest("PATCH", "/api/arch-elements/"+strconv.Itoa(int(created.ID)), bytes.NewBufferString(`{"description":"updated"}`))
		reqPatch.Header.Set("Content-Type", "application/json")
		reqPatch.Header.Set("Authorization", "Bearer "+tok)
		r.ServeHTTP(wPatch, reqPatch)
		if wPatch.Code != http.StatusOK {
			t.Fatalf("role=%s PATCH expected 200, got %d: %s", role, wPatch.Code, wPatch.Body.String())
		}

		wDel := httptest.NewRecorder()
		reqDel, _ := http.NewRequest("DELETE", "/api/arch-elements/"+strconv.Itoa(int(created.ID)), nil)
		reqDel.Header.Set("Authorization", "Bearer "+tok)
		r.ServeHTTP(wDel, reqDel)
		if wDel.Code != http.StatusOK {
			t.Fatalf("role=%s DELETE expected 200, got %d: %s", role, wDel.Code, wDel.Body.String())
		}
	}
}
