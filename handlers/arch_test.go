package handlers

import (
	"bytes"
	"context"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"strconv"
	"strings"
	"testing"
	"time"

	"code-bench/database"
	"code-bench/models"
	commonAudit "code-common/backend/audit"
	"code-common/backend/testdb"

	"github.com/gin-gonic/gin"
	"gorm.io/gorm"
)

func setupArchTestDB(t *testing.T) *gorm.DB {
	t.Helper()
	db := testdb.SetupIsolatedDB(t, "code_bench_arch",
		&models.User{},
		&models.Department{},
		&models.Repository{},
		&models.ArchitectureElement{},
		&models.SysAuditLog{},
	)
	if db == nil {
		return nil
	}
	database.DB = db
	_ = commonAudit.Close(context.Background())
	commonAudit.Init(db, commonAudit.InitOptions{FlushPeriod: 50 * time.Millisecond})
	t.Cleanup(func() {
		_ = commonAudit.Close(context.Background())
	})
	return db
}

func doArchRequest(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	var req *http.Request
	if body != "" {
		req, _ = http.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req, _ = http.NewRequest(method, path, nil)
	}
	r.ServeHTTP(w, req)
	return w
}

func newArchTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(commonAudit.Middleware("bench"))
	r.GET("/api/arch-elements", GetArchElements)
	r.POST("/api/arch-elements", CreateArchElement)
	r.PATCH("/api/arch-elements/:id", UpdateArchElement)
	r.DELETE("/api/arch-elements/:id", DeleteArchElement)
	return r
}

func TestEnsureDefaultProductAndMigrate(t *testing.T) {
	db := setupArchTestDB(t)
	if db == nil {
		return
	}

	// 1. 预置无父节点的存量子系统与无 subsystem_id 的存量代码仓
	sub1 := models.ArchitectureElement{
		Identifier: "AUTH",
		NameCn:     "认证子系统",
		NameEn:     "Auth Subsystem",
		Type:       models.ArchTypeSubsystem,
	}
	sub2 := models.ArchitectureElement{
		Identifier: "ORDER",
		NameCn:     "订单子系统",
		NameEn:     "Order Subsystem",
		Type:       models.ArchTypeSubsystem,
	}
	db.Create(&sub1)
	db.Create(&sub2)

	repo1 := models.Repository{
		Name:         "auth-repo",
		URL:          "ssh://git@example.com/auth/auth-repo.git",
		ServiceGroup: "auth", // 大小写不敏感匹配
		IsActive:     true,
	}
	db.Create(&repo1)

	// 2. 执行自动收拢与回填
	if err := database.EnsureDefaultProductAndMigrate(db); err != nil {
		t.Fatalf("EnsureDefaultProductAndMigrate failed: %v", err)
	}

	var prodA models.ArchitectureElement
	if err := db.Where("type = ? AND identifier = ?", models.ArchTypeProduct, models.DefaultProductIdentifier).First(&prodA).Error; err != nil {
		t.Fatalf("expected default product PRODUCT_A created, got err: %v", err)
	}

	var reloadedSub1, reloadedSub2 models.ArchitectureElement
	db.First(&reloadedSub1, sub1.ID)
	db.First(&reloadedSub2, sub2.ID)
	if reloadedSub1.ParentID == nil || *reloadedSub1.ParentID != prodA.ID {
		t.Fatalf("expected sub1 parent_id=%d, got %v", prodA.ID, reloadedSub1.ParentID)
	}
	if reloadedSub2.ParentID == nil || *reloadedSub2.ParentID != prodA.ID {
		t.Fatalf("expected sub2 parent_id=%d, got %v", prodA.ID, reloadedSub2.ParentID)
	}

	var reloadedRepo1 models.Repository
	db.First(&reloadedRepo1, repo1.ID)
	if reloadedRepo1.SubsystemID == nil || *reloadedRepo1.SubsystemID != sub1.ID {
		t.Fatalf("expected repo1 subsystem_id=%d, got %v", sub1.ID, reloadedRepo1.SubsystemID)
	}

	// 3. 将 PRODUCT_A 改名为 RENAMED_PROD 后再次运行，必须保持幂等，不生成多余 PRODUCT_A
	db.Model(&prodA).Updates(map[string]interface{}{
		"identifier": "RENAMED_PROD",
		"name_cn":    "改名后的核心产品",
	})
	if err := database.EnsureDefaultProductAndMigrate(db); err != nil {
		t.Fatalf("second EnsureDefaultProductAndMigrate failed: %v", err)
	}
	var prodCount int64
	db.Model(&models.ArchitectureElement{}).Where("type = ?", models.ArchTypeProduct).Count(&prodCount)
	if prodCount != 1 {
		t.Fatalf("expected exactly 1 product after rename + re-migrate, got %d", prodCount)
	}
}

func TestArchElementFourTierValidationAndUniqueness(t *testing.T) {
	db := setupArchTestDB(t)
	if db == nil {
		return
	}
	r := newArchTestRouter()

	// 1. 创建两个顶层产品
	wProdA := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"prod_a","name_cn":"产品A","name_en":"Product A","type":"product"}`)
	if wProdA.Code != http.StatusCreated {
		t.Fatalf("create prodA failed: %d %s", wProdA.Code, wProdA.Body.String())
	}
	var prodA models.ArchitectureElement
	_ = json.Unmarshal(wProdA.Body.Bytes(), &prodA)

	wProdB := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"PROD_B","name_cn":"产品B","name_en":"Product B","type":"product"}`)
	if wProdB.Code != http.StatusCreated {
		t.Fatalf("create prodB failed: %d %s", wProdB.Code, wProdB.Body.String())
	}
	var prodB models.ArchitectureElement
	_ = json.Unmarshal(wProdB.Body.Bytes(), &prodB)

	// 非法：创建无父级的 subsystem 必须拦截
	wBadSub := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"NO_PARENT","name_cn":"无父子系统","name_en":"Orphan Sub","type":"subsystem"}`)
	if wBadSub.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for subsystem without parent, got %d", wBadSub.Code)
	}

	// 非法：product 设置 parent_id 必须拦截
	wBadProd := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"SUB_PROD","name_cn":"嵌套产品","name_en":"Sub Prod","type":"product","parent_id":`+strconv.Itoa(int(prodA.ID))+`}`)
	if wBadProd.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for product with parent, got %d", wBadProd.Code)
	}

	// 2. 在 prodA 和 prodB 下分别创建同名子系统 AUTH（跨产品允许重名）
	wSubA := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"AUTH","name_cn":"认证中心","name_en":"Auth","type":"subsystem","parent_id":`+strconv.Itoa(int(prodA.ID))+`}`)
	if wSubA.Code != http.StatusCreated {
		t.Fatalf("create subA failed: %d %s", wSubA.Code, wSubA.Body.String())
	}
	var subA models.ArchitectureElement
	_ = json.Unmarshal(wSubA.Body.Bytes(), &subA)

	wSubB := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"AUTH","name_cn":"认证中心","name_en":"Auth","type":"subsystem","parent_id":`+strconv.Itoa(int(prodB.ID))+`}`)
	if wSubB.Code != http.StatusCreated {
		t.Fatalf("create cross-product duplicate subB should succeed, got %d %s", wSubB.Code, wSubB.Body.String())
	}
	var subB models.ArchitectureElement
	_ = json.Unmarshal(wSubB.Body.Bytes(), &subB)

	// 同一产品下重名子系统必须拦截
	wDupSubA := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"auth","name_cn":"重复认证","name_en":"Dup Auth","type":"subsystem","parent_id":`+strconv.Itoa(int(prodA.ID))+`}`)
	if wDupSubA.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for duplicate subsystem in same product, got %d", wDupSubA.Code)
	}

	// 3. 创建功能组与功能模块，验证跨产品重名模块允许、同产品重名模块拦截、module 禁建子节点
	wGrpA := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"CORE","name_cn":"核心组","name_en":"Core Group","type":"group","parent_id":`+strconv.Itoa(int(subA.ID))+`}`)
	if wGrpA.Code != http.StatusCreated {
		t.Fatalf("create grpA failed: %d %s", wGrpA.Code, wGrpA.Body.String())
	}
	var grpA models.ArchitectureElement
	_ = json.Unmarshal(wGrpA.Body.Bytes(), &grpA)

	wGrpB := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"CORE","name_cn":"核心组B","name_en":"Core Group B","type":"group","parent_id":`+strconv.Itoa(int(subB.ID))+`}`)
	if wGrpB.Code != http.StatusCreated {
		t.Fatalf("create grpB failed: %d %s", wGrpB.Code, wGrpB.Body.String())
	}
	var grpB models.ArchitectureElement
	_ = json.Unmarshal(wGrpB.Body.Bytes(), &grpB)

	// 非法：在 product 下直接创建 group
	wBadGrp := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"BAD_GRP","name_cn":"越级组","name_en":"Bad Grp","type":"group","parent_id":`+strconv.Itoa(int(prodA.ID))+`}`)
	if wBadGrp.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for group directly under product, got %d", wBadGrp.Code)
	}

	wModA := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"MOD_TOKEN","name_cn":"令牌模块","name_en":"Token Mod","type":"module","parent_id":`+strconv.Itoa(int(grpA.ID))+`}`)
	if wModA.Code != http.StatusCreated {
		t.Fatalf("create modA failed: %d %s", wModA.Code, wModA.Body.String())
	}
	var modA models.ArchitectureElement
	_ = json.Unmarshal(wModA.Body.Bytes(), &modA)

	// 同产品内不同组下也不允许重名 module
	wGrpA2 := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"EXT","name_cn":"扩展组","name_en":"Ext Group","type":"group","parent_id":`+strconv.Itoa(int(subA.ID))+`}`)
	var grpA2 models.ArchitectureElement
	_ = json.Unmarshal(wGrpA2.Body.Bytes(), &grpA2)

	wDupModSameProd := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"MOD_TOKEN","name_cn":"重复令牌","name_en":"Dup Token","type":"module","parent_id":`+strconv.Itoa(int(grpA2.ID))+`}`)
	if wDupModSameProd.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for duplicate module under same product, got %d", wDupModSameProd.Code)
	}

	// 跨产品允许同名 module
	wModB := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"MOD_TOKEN","name_cn":"产品B令牌","name_en":"Token Mod B","type":"module","parent_id":`+strconv.Itoa(int(grpB.ID))+`}`)
	if wModB.Code != http.StatusCreated {
		t.Fatalf("expected 201 for same module identifier under different product, got %d %s", wModB.Code, wModB.Body.String())
	}

	// module 不可建子节点
	wChildUnderMod := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"SUB_MOD","name_cn":"非法子模块","name_en":"Sub Mod","type":"module","parent_id":`+strconv.Itoa(int(modA.ID))+`}`)
	if wChildUnderMod.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for child under module, got %d", wChildUnderMod.Code)
	}

	// 有子节点的 group 不可改型为 module
	wMutateGrpToMod := doArchRequest(r, "PATCH", "/api/arch-elements/"+strconv.Itoa(int(grpA.ID)), `{"type":"module"}`)
	if wMutateGrpToMod.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 when converting non-empty group to module, got %d", wMutateGrpToMod.Code)
	}

	// 4. 修改子系统 Identifier 时自动同步关联代码仓 service_group，且有关联仓库时禁止删除子系统
	linkedRepo := models.Repository{
		Name:         "auth-core-svc",
		URL:          "ssh://git@example.com/pa/auth-core-svc.git",
		SubsystemID:  &subA.ID,
		ServiceGroup: subA.Identifier,
		IsActive:     true,
	}
	db.Create(&linkedRepo)

	wRenameSub := doArchRequest(r, "PATCH", "/api/arch-elements/"+strconv.Itoa(int(subA.ID)), `{"identifier":"AUTH_V2"}`)
	if wRenameSub.Code != http.StatusOK {
		t.Fatalf("rename subA failed: %d %s", wRenameSub.Code, wRenameSub.Body.String())
	}
	var refreshedRepo models.Repository
	db.First(&refreshedRepo, linkedRepo.ID)
	if refreshedRepo.ServiceGroup != "AUTH_V2" {
		t.Fatalf("expected repository service_group synced to AUTH_V2, got %q", refreshedRepo.ServiceGroup)
	}

	// 排空异步审计队列并验证审计日志已落库（至少含 create 与 update）
	_ = commonAudit.Close(context.Background())
	var auditCount int64
	db.Model(&models.SysAuditLog{}).Where("module = ?", "arch").Count(&auditCount)
	if auditCount == 0 {
		t.Fatalf("expected arch audit logs recorded, got 0")
	}

	// 删除存在子节点的节点与存在关联代码仓的子系统均应拦截
	wDelNonEmpty := doArchRequest(r, "DELETE", "/api/arch-elements/"+strconv.Itoa(int(subA.ID)), "")
	if wDelNonEmpty.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting subsystem with children, got %d", wDelNonEmpty.Code)
	}

	// 验证仅剩仓库关联（无子节点）的 subB 也禁止删除
	linkedRepoB := models.Repository{
		Name:         "auth-b-svc",
		URL:          "ssh://git@example.com/pb/auth-b-svc.git",
		SubsystemID:  &subB.ID,
		ServiceGroup: subB.Identifier,
		IsActive:     true,
	}
	db.Create(&linkedRepoB)
	// 先删除 subB 下的 modB 与 grpB
	var modB models.ArchitectureElement
	_ = json.Unmarshal(wModB.Body.Bytes(), &modB)
	if w := doArchRequest(r, "DELETE", "/api/arch-elements/"+strconv.Itoa(int(modB.ID)), ""); w.Code != http.StatusOK {
		t.Fatalf("delete modB failed: %d %s", w.Code, w.Body.String())
	}
	if w := doArchRequest(r, "DELETE", "/api/arch-elements/"+strconv.Itoa(int(grpB.ID)), ""); w.Code != http.StatusOK {
		t.Fatalf("delete grpB failed: %d %s", w.Code, w.Body.String())
	}
	wDelSubWithRepo := doArchRequest(r, "DELETE", "/api/arch-elements/"+strconv.Itoa(int(subB.ID)), "")
	if wDelSubWithRepo.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 deleting subsystem with linked repo, got %d", wDelSubWithRepo.Code)
	}
}

func TestArchElementMetadataValidationAndSubdirBackfill(t *testing.T) {
	db := setupArchTestDB(t)
	if db == nil {
		return
	}
	r := newArchTestRouter()

	prod := models.ArchitectureElement{Identifier: "PROD_META", NameCn: "元产品", NameEn: "Meta Prod", Type: models.ArchTypeProduct}
	db.Create(&prod)
	sub := models.ArchitectureElement{Identifier: "SUB_META", NameCn: "元子系统", NameEn: "Meta Sub", Type: models.ArchTypeSubsystem, ParentID: &prod.ID}
	db.Create(&sub)
	grp := models.ArchitectureElement{Identifier: "GRP_META", NameCn: "元功能组", NameEn: "Meta Grp", Type: models.ArchTypeGroup, ParentID: &sub.ID}
	db.Create(&grp)

	// 1. 单路径 build_dir 自动清洗前缀并回填 subdirectory；复合后缀 SCH,LCH 与 fd_code 通过
	payload := map[string]interface{}{
		"identifier": "MOD_SINGLE",
		"name_cn":    "单路径模块",
		"name_en":    "Single Path Mod",
		"type":       "module",
		"parent_id":  grp.ID,
		"build_dir":  " ./services/auth/ ",
		"artifacts":  "libauth:SCH,LCH; auth_cli:DHH; ",
		"fd_code":    "fd0102",
	}
	b, _ := json.Marshal(payload)
	w := doArchRequest(r, "POST", "/api/arch-elements", string(b))
	if w.Code != http.StatusCreated {
		t.Fatalf("create single-path module failed: %d %s", w.Code, w.Body.String())
	}
	var modSingle models.ArchitectureElement
	_ = json.Unmarshal(w.Body.Bytes(), &modSingle)
	if modSingle.BuildDir != "services/auth" {
		t.Fatalf("expected cleaned build_dir 'services/auth', got %q", modSingle.BuildDir)
	}
	if modSingle.Subdirectory != "services/auth" {
		t.Fatalf("expected auto-backfilled subdirectory 'services/auth', got %q", modSingle.Subdirectory)
	}
	if modSingle.Artifacts != "libauth:SCH,LCH;auth_cli:DHH" {
		t.Fatalf("expected normalized artifacts 'libauth:SCH,LCH;auth_cli:DHH', got %q", modSingle.Artifacts)
	}
	if modSingle.FDCode != "FD0102" {
		t.Fatalf("expected uppercased fd_code 'FD0102', got %q", modSingle.FDCode)
	}

	// 2. 分号多路径 build_dir 不回填 subdirectory
	payloadMulti := bytes.NewBufferString(`{"identifier":"MOD_MULTI","name_cn":"多路径模块","name_en":"Multi Path Mod","type":"module","parent_id":` + strconv.Itoa(int(grp.ID)) + `,"build_dir":"./dir_a; /dir_b/sub"}`)
	reqMulti, _ := http.NewRequest("POST", "/api/arch-elements", payloadMulti)
	reqMulti.Header.Set("Content-Type", "application/json")
	wMulti := httptest.NewRecorder()
	r.ServeHTTP(wMulti, reqMulti)
	if wMulti.Code != http.StatusCreated {
		t.Fatalf("create multi-path module failed: %d %s", wMulti.Code, wMulti.Body.String())
	}
	var modMulti models.ArchitectureElement
	_ = json.Unmarshal(wMulti.Body.Bytes(), &modMulti)
	if modMulti.BuildDir != "dir_a;dir_b/sub" {
		t.Fatalf("expected cleaned multi build_dir 'dir_a;dir_b/sub', got %q", modMulti.BuildDir)
	}
	if modMulti.Subdirectory != "" {
		t.Fatalf("expected empty subdirectory for multi-path build_dir, got %q", modMulti.Subdirectory)
	}

	// 3. 拦截非法入参：.. 路径跳转、重复后缀 SCH,SCH、非法后缀、非法 fd_code
	badCases := []struct {
		name string
		body string
	}{
		{"traversal", `{"identifier":"M1","name_cn":"A","name_en":"A","type":"module","parent_id":` + strconv.Itoa(int(grp.ID)) + `,"build_dir":"../secret"}`},
		{"dup_arch", `{"identifier":"M2","name_cn":"A","name_en":"A","type":"module","parent_id":` + strconv.Itoa(int(grp.ID)) + `,"artifacts":"app:SCH,SCH"}`},
		{"bad_arch", `{"identifier":"M3","name_cn":"A","name_en":"A","type":"module","parent_id":` + strconv.Itoa(int(grp.ID)) + `,"artifacts":"app:ARM64"}`},
		{"bad_fd", `{"identifier":"M4","name_cn":"A","name_en":"A","type":"module","parent_id":` + strconv.Itoa(int(grp.ID)) + `,"fd_code":"FD12"}`},
	}
	for _, tc := range badCases {
		wBad := doArchRequest(r, "POST", "/api/arch-elements", tc.body)
		if wBad.Code != http.StatusBadRequest {
			t.Fatalf("case %s: expected 400, got %d (%s)", tc.name, wBad.Code, wBad.Body.String())
		}
	}
}
