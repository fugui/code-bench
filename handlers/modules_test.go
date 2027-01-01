package handlers

import (
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"path/filepath"
	"strconv"
	"strings"
	"testing"
	"time"
	"unicode/utf8"

	"code-bench/database"
	"code-bench/gateway"
	"code-bench/models"
	commonAudit "code-common/backend/audit"
	commonAuth "code-common/backend/auth"

	"github.com/gin-gonic/gin"
	"gorm.io/datatypes"
	"gorm.io/driver/sqlite"
	"gorm.io/gorm"
	"gorm.io/gorm/logger"
)

const testModulesJWTSecret = "test-modules-jwt-secret-key"

func setupModulesTestEnv(t *testing.T) (*gorm.DB, *gin.Engine, *gateway.Router) {
	t.Helper()
	dbPath := filepath.Join(t.TempDir(), "modules_test.db")
	db, err := gorm.Open(sqlite.Open(dbPath), &gorm.Config{
		Logger: logger.Default.LogMode(logger.Silent),
	})
	if err != nil {
		t.Fatalf("failed to open sqlite test db: %v", err)
	}
	if err := db.AutoMigrate(
		&models.User{},
		&models.Department{},
		&models.PortalModule{},
		&models.SysAuditLog{},
	); err != nil {
		t.Fatalf("sqlite AutoMigrate failed (check for PG-only GORM tags!): %v", err)
	}
	database.DB = db

	origSecret := models.AppConfig.Auth.JWTSecret
	origGateways := models.AppConfig.Gateways
	origSecurity := models.AppConfig.GatewaySecurity
	models.AppConfig.Auth.JWTSecret = testModulesJWTSecret
	denyLoopback := true
	models.AppConfig.GatewaySecurity = models.GatewaySecurityConfig{
		AllowDevDraftProxy:      false,
		DenyLoopbackForNonAdmin: &denyLoopback,
		AllowedSchemes:          []string{"http", "https"},
		BlockedPorts:            models.DefaultBlockedPorts,
	}
	models.AppConfig.Gateways = map[string]models.GatewayItem{
		"shield": {
			URL:           "http://127.0.0.1:8080",
			Title:         "基线盾",
			Order:         10,
			Description:   "baseline desc",
			DefaultPinned: boolPtr(true),
		},
	}
	t.Cleanup(func() {
		models.AppConfig.Auth.JWTSecret = origSecret
		models.AppConfig.Gateways = origGateways
		models.AppConfig.GatewaySecurity = origSecurity
		_ = commonAudit.Close(context.Background())
		SetGatewayRouter(nil)
	})

	_ = commonAudit.Close(context.Background())
	commonAudit.Init(db, commonAudit.InitOptions{FlushPeriod: 50 * time.Millisecond})

	gw := gateway.NewRouter(false)
	SetGatewayRouter(gw)

	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(commonAudit.Middleware("bench"))
	r.GET("/api/modules", GetModules)

	protected := r.Group("/api/admin/modules")
	protected.Use(commonAuth.AuthMiddleware(commonAuth.AuthConfig{
		JWTSecretGetter: func() string { return models.AppConfig.Auth.JWTSecret },
		DB:              database.DB,
		PreloadAssocs:   []string{"Department"},
	}))
	{
		protected.GET("", ListAdminModules)
		protected.POST("", CreateAdminModule)
		protected.POST("/probe", ProbeModule)
		protected.PATCH("/:id", UpdateAdminModule)
		protected.PATCH("/:id/stage", UpdateAdminModuleStage)
		protected.DELETE("/:id", DeleteAdminModule)
		protected.POST("/:id/restore-baseline", RestoreBaselineModule)
	}

	return db, r, gw
}

func boolPtr(v bool) *bool { return &v }

func makeTestUser(t *testing.T, db *gorm.DB, email, name string, roles []string, deptID *uint, idPath string) models.User {
	t.Helper()
	roleBytes, _ := json.Marshal(roles)
	u := models.User{
		Email:        email,
		Name:         name,
		EmployeeID:   name,
		Password:     "x",
		Roles:        datatypes.JSON(roleBytes),
		IsActive:     true,
		DepartmentID: deptID,
		IDPath:       idPath,
	}
	if err := db.Create(&u).Error; err != nil {
		t.Fatalf("create user %s failed: %v", email, err)
	}
	return u
}

func makeTestToken(t *testing.T, u models.User) string {
	t.Helper()
	tok, err := commonAuth.GenerateToken(u.ID, u.Email, u.Email, u.Name, u.IsSuperAdmin(), u.GetRoles(), testModulesJWTSecret, time.Hour)
	if err != nil {
		t.Fatalf("generate token failed: %v", err)
	}
	return tok
}

func doModReq(r *gin.Engine, method, path, body, token string) *httptest.ResponseRecorder {
	var req *http.Request
	if body != "" {
		req = httptest.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req = httptest.NewRequest(method, path, nil)
	}
	if token != "" {
		req.Header.Set("Authorization", "Bearer "+token)
	}
	w := httptest.NewRecorder()
	r.ServeHTTP(w, req)
	return w
}

func TestSeedPortalModulesFromConfig_IdempotentAndNeverOverwrites(t *testing.T) {
	db, _, _ := setupModulesTestEnv(t)

	// 首次导入
	if err := database.SeedPortalModulesFromConfig(db, models.AppConfig.Gateways); err != nil {
		t.Fatalf("first seed failed: %v", err)
	}

	var mod models.PortalModule
	if err := db.Where("key = ?", "shield").First(&mod).Error; err != nil {
		t.Fatalf("expected shield seeded: %v", err)
	}
	if mod.Source != models.ModuleSourceConfig || mod.Stage != models.ModuleStagePublished || mod.Title != "基线盾" {
		t.Fatalf("unexpected seeded shield: %+v", mod)
	}

	// 管理员在 DB 中修改记录（Q-2）
	mod.Title = "DB 定制标题"
	mod.Stage = models.ModuleStageDisabled
	mod.URL = "http://10.0.0.99:9999"
	if err := db.Save(&mod).Error; err != nil {
		t.Fatalf("update shield failed: %v", err)
	}

	// 再次执行种子导入，绝不可覆盖 DB 已有值
	if err := database.SeedPortalModulesFromConfig(db, models.AppConfig.Gateways); err != nil {
		t.Fatalf("second seed failed: %v", err)
	}

	var reloaded models.PortalModule
	if err := db.Where("key = ?", "shield").First(&reloaded).Error; err != nil {
		t.Fatalf("reload shield failed: %v", err)
	}
	if reloaded.Title != "DB 定制标题" || reloaded.Stage != models.ModuleStageDisabled || reloaded.URL != "http://10.0.0.99:9999" {
		t.Fatalf("Q-2 violated! config seed overwrote DB record: %+v", reloaded)
	}
}

func TestGetModules_VisibilityMatrixAndURLRedaction(t *testing.T) {
	db, r, _ := setupModulesTestEnv(t)

	// 构造部门树：parent (1) -> child (2) -> other (3)
	parent := models.Department{Name: "研发中心", Level: 1}
	db.Create(&parent)
	parent.IDPath = "/" + strconv.Itoa(int(parent.ID)) + "/"
	db.Save(&parent)

	child := models.Department{Name: "效能组", ParentID: &parent.ID, Level: 2}
	db.Create(&child)
	child.IDPath = parent.IDPath + strconv.Itoa(int(child.ID)) + "/"
	db.Save(&child)

	otherDept := models.Department{Name: "财务部", Level: 1}
	db.Create(&otherDept)
	otherDept.IDPath = "/" + strconv.Itoa(int(otherDept.ID)) + "/"
	db.Save(&otherDept)

	owner := makeTestUser(t, db, "owner@test.com", "owner", []string{}, &otherDept.ID, otherDept.IDPath)
	wlUser := makeTestUser(t, db, "wl@test.com", "wl", []string{}, &otherDept.ID, otherDept.IDPath)
	deptUser := makeTestUser(t, db, "dept@test.com", "dept", []string{}, &child.ID, child.IDPath)
	plainUser := makeTestUser(t, db, "plain@test.com", "plain", []string{}, &otherDept.ID, otherDept.IDPath)
	benchAdmin := makeTestUser(t, db, "badmin@test.com", "badmin", []string{commonAuth.RoleBenchAdmin}, nil, "")
	superAdmin := makeTestUser(t, db, "sadmin@test.com", "sadmin", []string{commonAuth.RoleSuperAdmin}, nil, "")

	wlUserJSON, _ := json.Marshal([]uint{wlUser.ID})
	wlDeptJSON, _ := json.Marshal([]uint{parent.ID})

	records := []models.PortalModule{
		{Key: "pub", URL: "http://10.9.9.1:8080", Title: "公开", Stage: models.ModuleStagePublished, Visibility: models.ModuleVisibilityPublic, SortOrder: 10},
		{Key: "gate", URL: "http://10.9.9.2:8088", Title: "超管", Stage: models.ModuleStagePublished, Visibility: models.ModuleVisibilityPublic, SuperAdminOnly: true, SortOrder: 20},
		{Key: "beta_u", URL: "http://10.9.9.3:8090", Title: "灰度用户", Stage: models.ModuleStageBeta, Visibility: models.ModuleVisibilityWhitelist, AllowedUserIDs: datatypes.JSON(wlUserJSON), OwnerID: &owner.ID, SortOrder: 30},
		{Key: "beta_d", URL: "http://10.9.9.4:8091", Title: "灰度部门", Stage: models.ModuleStageBeta, Visibility: models.ModuleVisibilityWhitelist, AllowedDeptIDs: datatypes.JSON(wlDeptJSON), SortOrder: 40},
		{Key: "draft_o", URL: "http://10.9.9.5:8092", Title: "Owner草稿", Stage: models.ModuleStageDraft, Visibility: models.ModuleVisibilityOwnerOnly, OwnerID: &owner.ID, SortOrder: 50},
		{Key: "off", URL: "http://10.9.9.6:8093", Title: "已停用", Stage: models.ModuleStageDisabled, Visibility: models.ModuleVisibilityPublic, SortOrder: 60},
	}
	for i := range records {
		if err := db.Create(&records[i]).Error; err != nil {
			t.Fatalf("seed record %s failed: %v", records[i].Key, err)
		}
	}

	extractKeys := func(t *testing.T, tok string) []string {
		t.Helper()
		w := doModReq(r, http.MethodGet, "/api/modules", "", tok)
		if w.Code != http.StatusOK {
			t.Fatalf("GET /api/modules failed: %d %s", w.Code, w.Body.String())
		}
		raw := w.Body.String()
		if strings.Contains(raw, "10.9.9.") || strings.Contains(raw, `"url"`) {
			t.Fatalf("SECURITY VIOLATION: /api/modules leaked upstream url: %s", raw)
		}
		var resp struct {
			Modules []models.ModuleMeta `json:"modules"`
		}
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("unmarshal response failed: %v", err)
		}
		keys := make([]string, 0, len(resp.Modules))
		for _, m := range resp.Modules {
			keys = append(keys, m.Key)
		}
		return keys
	}

	assertKeys := func(label string, got, want []string) {
		t.Helper()
		if strings.Join(got, ",") != strings.Join(want, ",") {
			t.Errorf("%s: got %v, want %v", label, got, want)
		}
	}

	assertKeys("anonymous", extractKeys(t, ""), []string{"pub"})
	assertKeys("invalid_token", extractKeys(t, "bad.jwt.token"), []string{"pub"})
	assertKeys("plain_user", extractKeys(t, makeTestToken(t, plainUser)), []string{"pub"})
	assertKeys("wl_user", extractKeys(t, makeTestToken(t, wlUser)), []string{"pub", "beta_u"})
	assertKeys("dept_subtree_user", extractKeys(t, makeTestToken(t, deptUser)), []string{"pub", "beta_d"})
	assertKeys("draft_owner", extractKeys(t, makeTestToken(t, owner)), []string{"pub", "beta_u", "draft_o"})
	assertKeys("bench_admin", extractKeys(t, makeTestToken(t, benchAdmin)), []string{"pub", "beta_u", "beta_d"})
	assertKeys("super_admin", extractKeys(t, makeTestToken(t, superAdmin)), []string{"pub", "gate", "beta_u", "beta_d"})
}

func TestAdminModules_Q1_Q2_Q4_AndLifecycle(t *testing.T) {
	db, r, gw := setupModulesTestEnv(t)
	_ = database.SeedPortalModulesFromConfig(db, models.AppConfig.Gateways)

	devUser := makeTestUser(t, db, "dev@test.com", "dev", []string{}, nil, "")
	adminUser := makeTestUser(t, db, "admin@test.com", "admin", []string{commonAuth.RoleBenchAdmin}, nil, "")
	devTok := makeTestToken(t, devUser)
	adminTok := makeTestToken(t, adminUser)

	// Q-1: 默认 allow_dev_draft_proxy=false 时，普通开发者创建服务端草稿被拒绝
	w := doModReq(r, http.MethodPost, "/api/admin/modules", `{"key":"mydev","url":"http://10.0.0.5:8090","title":"MyDev"}`, devTok)
	if w.Code != http.StatusForbidden {
		t.Fatalf("Q-1 expected 403 for dev draft when disabled, got %d %s", w.Code, w.Body.String())
	}

	// 开启 allow_dev_draft_proxy=true 后允许普通开发者创建草稿（非管理员禁止 loopback）
	models.AppConfig.GatewaySecurity.AllowDevDraftProxy = true
	w = doModReq(r, http.MethodPost, "/api/admin/modules", `{"key":"mydev","url":"http://127.0.0.1:8090","title":"MyDev"}`, devTok)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected non-admin loopback blocked with 400, got %d %s", w.Code, w.Body.String())
	}

	// 合法内网地址创建草稿成功，且强制为 draft + owner_only
	w = doModReq(r, http.MethodPost, "/api/admin/modules", `{"key":"mydev","url":"http://10.0.0.5:8090","title":"MyDev","stage":"published","visibility":"public"}`, devTok)
	if w.Code != http.StatusCreated {
		t.Fatalf("expected dev draft created, got %d %s", w.Code, w.Body.String())
	}
	var created adminModuleDTO
	_ = json.Unmarshal(w.Body.Bytes(), &created)
	if created.Stage != models.ModuleStageDraft || created.Visibility != models.ModuleVisibilityOwnerOnly {
		t.Fatalf("expected non-admin forced draft/owner_only, got %+v", created)
	}
	if gw.ActiveCount() != 2 {
		t.Fatalf("expected gateway hot-reloaded to 2 active modules (shield + mydev), got %d", gw.ActiveCount())
	}

	// 普通开发者不能越权直接编辑为 published
	w = doModReq(r, http.MethodPatch, "/api/admin/modules/"+strconv.Itoa(int(created.ID)), `{"stage":"published"}`, devTok)
	if w.Code != http.StatusForbidden {
		t.Fatalf("expected privilege escalation blocked with 403, got %d", w.Code)
	}

	// Q-4: 严禁创建与已存在模块（如 shield）同名的草稿
	w = doModReq(r, http.MethodPost, "/api/admin/modules", `{"key":"shield","url":"http://10.0.0.6:8080","title":"Dup"}`, adminTok)
	if w.Code != http.StatusConflict {
		t.Fatalf("Q-4 expected 409 Conflict for duplicate key, got %d %s", w.Code, w.Body.String())
	}

	// 管理员流转 mydev -> published，然后停用 -> disabled
	w = doModReq(r, http.MethodPatch, "/api/admin/modules/"+strconv.Itoa(int(created.ID))+"/stage", `{"stage":"published"}`, adminTok)
	if w.Code != http.StatusOK {
		t.Fatalf("expected admin publish OK, got %d %s", w.Code, w.Body.String())
	}
	w = doModReq(r, http.MethodPatch, "/api/admin/modules/"+strconv.Itoa(int(created.ID))+"/stage", `{"stage":"disabled"}`, adminTok)
	if w.Code != http.StatusOK {
		t.Fatalf("expected admin disable OK, got %d %s", w.Code, w.Body.String())
	}
	if gw.ActiveCount() != 1 {
		t.Fatalf("expected disabled module removed from gateway snapshot (only shield remains), got %d", gw.ActiveCount())
	}

	// Q-2: 修改基线模块 shield 后执行 restore-baseline
	var shield models.PortalModule
	db.Where("key = ?", "shield").First(&shield)
	w = doModReq(r, http.MethodPatch, "/api/admin/modules/"+strconv.Itoa(int(shield.ID)), `{"title":"临时修改","order":999}`, adminTok)
	if w.Code != http.StatusOK {
		t.Fatalf("update shield failed: %d %s", w.Code, w.Body.String())
	}
	w = doModReq(r, http.MethodPost, "/api/admin/modules/"+strconv.Itoa(int(shield.ID))+"/restore-baseline", "", adminTok)
	if w.Code != http.StatusOK {
		t.Fatalf("restore-baseline failed: %d %s", w.Code, w.Body.String())
	}
	var restored adminModuleDTO
	_ = json.Unmarshal(w.Body.Bytes(), &restored)
	if restored.Title != "基线盾" || restored.SortOrder != 10 {
		t.Fatalf("expected shield restored to baseline, got %+v", restored)
	}
}

func TestProbeModule_SuccessAndSSRFReject(t *testing.T) {
	db, r, _ := setupModulesTestEnv(t)
	adminUser := makeTestUser(t, db, "padmin@test.com", "padmin", []string{commonAuth.RoleBenchAdmin}, nil, "")
	adminTok := makeTestToken(t, adminUser)

	mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		w.Header().Set("Access-Control-Allow-Origin", "*")
		switch req.URL.Path {
		case "/api/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok","version":"v1.2.3"}`))
		case "/api/version":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"full_version":"v1.2.3-abc"}`))
		case "/monitor/assets/remoteEntry.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(`export function init(){}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockUp.Close()

	mod := models.PortalModule{
		Key:        "monitor",
		URL:        mockUp.URL,
		Title:      "监控",
		Stage:      models.ModuleStageDraft,
		Visibility: models.ModuleVisibilityOwnerOnly,
	}
	db.Create(&mod)

	// 1. 成功探测并回写 DB
	body := `{"id":` + strconv.Itoa(int(mod.ID)) + `,"key":"monitor","url":"` + mockUp.URL + `","save_result":true}`
	w := doModReq(r, http.MethodPost, "/api/admin/modules/probe", body, adminTok)
	if w.Code != http.StatusOK {
		t.Fatalf("expected probe 200, got %d %s", w.Code, w.Body.String())
	}
	var report probeResponse
	_ = json.Unmarshal(w.Body.Bytes(), &report)
	if !report.OK || !report.Health.OK || !report.Version.OK || !report.RemoteEntry.OK {
		t.Fatalf("expected all probe checks OK, got %+v", report)
	}
	if report.RemoteEntry.CORSOrigin != "*" {
		t.Fatalf("expected CORS header *, got %q", report.RemoteEntry.CORSOrigin)
	}

	var refreshed models.PortalModule
	db.First(&refreshed, mod.ID)
	if refreshed.LastHealthStatus != "healthy" || refreshed.LastHealthVersion != "v1.2.3-abc" || refreshed.LastCheckedAt == nil {
		t.Fatalf("expected probe result saved to DB, got %+v", refreshed)
	}

	// 2. 失败探测（上游返回 500 与非 JS Content-Type）
	badUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/api/health":
			w.WriteHeader(http.StatusInternalServerError)
		case "/monitor/assets/remoteEntry.js":
			w.Header().Set("Content-Type", "text/html")
			_, _ = w.Write([]byte(`<html>not js</html>`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer badUp.Close()

	badBody := `{"id":` + strconv.Itoa(int(mod.ID)) + `,"key":"monitor","url":"` + badUp.URL + `","save_result":true}`
	w = doModReq(r, http.MethodPost, "/api/admin/modules/probe", badBody, adminTok)
	if w.Code != http.StatusOK {
		t.Fatalf("expected probe 200 with unhealthy report, got %d %s", w.Code, w.Body.String())
	}
	var badReport probeResponse
	_ = json.Unmarshal(w.Body.Bytes(), &badReport)
	if badReport.OK || badReport.Health.OK || badReport.RemoteEntry.OK {
		t.Fatalf("expected bad upstream probe to report failure, got %+v", badReport)
	}

	var refreshedBad models.PortalModule
	db.First(&refreshedBad, mod.ID)
	if refreshedBad.LastHealthStatus != "unhealthy" {
		t.Fatalf("expected unhealthy status saved to DB, got %+v", refreshedBad)
	}

	// 3. SSRF 元数据地址被拦截
	w = doModReq(r, http.MethodPost, "/api/admin/modules/probe", `{"key":"evil","url":"http://169.254.169.254"}`, adminTok)
	if w.Code != http.StatusBadRequest {
		t.Fatalf("expected metadata probe rejected with 400, got %d %s", w.Code, w.Body.String())
	}
}

func TestProbeModule_LongVersionAndTruncation(t *testing.T) {
	db, r, _ := setupModulesTestEnv(t)
	adminUser := makeTestUser(t, db, "lvadmin@test.com", "lvadmin", []string{commonAuth.RoleBenchAdmin}, nil, "")
	adminTok := makeTestToken(t, adminUser)

	// 1. 防止字段列宽回归（SQLite 不强制 varchar(N) 约束，直接校验 GORM schema metadata）
	stmt := &gorm.Statement{DB: db}
	if err := stmt.Parse(&models.PortalModule{}); err != nil {
		t.Fatalf("failed to parse PortalModule schema: %v", err)
	}
	field := stmt.Schema.LookUpField("LastHealthVersion")
	if field == nil {
		t.Fatalf("LastHealthVersion field not found in schema")
	}
	if field.Size != models.MaxLastHealthVersionLen {
		t.Fatalf("expected LastHealthVersion size %d, got %d", models.MaxLastHealthVersionLen, field.Size)
	}

	var currentVersion string
	mockUp := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, req *http.Request) {
		switch req.URL.Path {
		case "/api/health":
			w.Header().Set("Content-Type", "application/json")
			_, _ = w.Write([]byte(`{"status":"ok"}`))
		case "/api/version":
			w.Header().Set("Content-Type", "application/json")
			body, _ := json.Marshal(map[string]string{"full_version": currentVersion})
			_, _ = w.Write(body)
		case "/shield/assets/remoteEntry.js":
			w.Header().Set("Content-Type", "application/javascript")
			_, _ = w.Write([]byte(`export function init(){}`))
		default:
			w.WriteHeader(http.StatusNotFound)
		}
	}))
	defer mockUp.Close()

	mod := models.PortalModule{
		Key:        "shield",
		URL:        mockUp.URL,
		Title:      "代码质量",
		Stage:      models.ModuleStagePublished,
		Visibility: models.ModuleVisibilityPublic,
	}
	db.Create(&mod)

	// 2. 真实 76 字符 -dirty 版本串完整落库
	currentVersion = "v2.0.0-72-gdf38ccb-dirty (commit: df38ccb-dirty, built: 2026-12-31 09:26:00)"
	body := `{"id":` + strconv.Itoa(int(mod.ID)) + `,"key":"shield","url":"` + mockUp.URL + `","save_result":true}`
	w := doModReq(r, http.MethodPost, "/api/admin/modules/probe", body, adminTok)
	if w.Code != http.StatusOK {
		t.Fatalf("expected probe 200, got %d %s", w.Code, w.Body.String())
	}
	var report probeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &report); err != nil {
		t.Fatalf("failed to decode probe response: %v", err)
	}
	if !report.OK || report.SaveError != "" {
		t.Fatalf("expected ok probe with empty save_error, got %+v", report)
	}
	var refreshed models.PortalModule
	db.First(&refreshed, mod.ID)
	if refreshed.LastHealthStatus != "healthy" || refreshed.LastHealthVersion != currentVersion {
		t.Fatalf("expected full version persisted, got status=%q version=%q", refreshed.LastHealthStatus, refreshed.LastHealthVersion)
	}

	// 3. 超过 255 字符（含多字节 UTF-8 字符）时按 rune 安全截断
	currentVersion = strings.Repeat("版", models.MaxLastHealthVersionLen+20)
	w = doModReq(r, http.MethodPost, "/api/admin/modules/probe", body, adminTok)
	if w.Code != http.StatusOK {
		t.Fatalf("expected probe 200 for oversized version, got %d %s", w.Code, w.Body.String())
	}
	var overReport probeResponse
	if err := json.Unmarshal(w.Body.Bytes(), &overReport); err != nil {
		t.Fatalf("failed to decode oversized probe response: %v", err)
	}
	if !overReport.OK || overReport.SaveError != "" {
		t.Fatalf("expected ok probe with empty save_error for oversized version, got %+v", overReport)
	}
	var refreshedOver models.PortalModule
	db.First(&refreshedOver, mod.ID)
	if gotRunes := utf8.RuneCountInString(refreshedOver.LastHealthVersion); gotRunes != models.MaxLastHealthVersionLen {
		t.Fatalf("expected truncated version rune len %d, got %d", models.MaxLastHealthVersionLen, gotRunes)
	}
	if !utf8.ValidString(refreshedOver.LastHealthVersion) {
		t.Fatalf("expected truncated version to remain valid UTF-8")
	}
}
