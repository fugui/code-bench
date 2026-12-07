package handlers

import (
	"context"
	"encoding/json"
	"fmt"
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

func doArchRequestWithUser(r *gin.Engine, method, path, body string, userID *uint) *httptest.ResponseRecorder {
	w := httptest.NewRecorder()
	var req *http.Request
	if body != "" {
		req, _ = http.NewRequest(method, path, strings.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
	} else {
		req, _ = http.NewRequest(method, path, nil)
	}
	if userID != nil {
		req.Header.Set("X-Test-User-ID", strconv.FormatUint(uint64(*userID), 10))
	}
	r.ServeHTTP(w, req)
	return w
}

func doArchRequest(r *gin.Engine, method, path, body string) *httptest.ResponseRecorder {
	return doArchRequestWithUser(r, method, path, body, nil)
}

func newArchTestRouter() *gin.Engine {
	gin.SetMode(gin.TestMode)
	r := gin.New()
	r.Use(func(c *gin.Context) {
		if raw := strings.TrimSpace(c.GetHeader("X-Test-User-ID")); raw != "" {
			if uid, err := strconv.ParseUint(raw, 10, 64); err == nil && uid > 0 {
				c.Set("userID", uint(uid))
			}
		}
		c.Next()
	})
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

func TestArchElementMetadataValidation(t *testing.T) {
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
	metaRepo := models.Repository{
		Name:     "meta-repo",
		URL:      "ssh://git@example.com/meta/meta-repo.git",
		IsActive: true,
	}
	db.Create(&metaRepo)

	// 1. subdirectory 自动清洗 ./ 与 / 前缀；复合后缀 SCH,LCH 与 fd_code 通过
	payload := map[string]interface{}{
		"identifier":   "MOD_SINGLE",
		"name_cn":      "单路径模块",
		"name_en":      "Single Path Mod",
		"type":         "module",
		"parent_id":    grp.ID,
		"repo_id":      metaRepo.ID,
		"subdirectory": " ./services/auth/ ",
		"artifacts":    "libauth:SCH,LCH; auth_cli:DHH; ",
		"fd_code":      "fd0102",
	}
	b, _ := json.Marshal(payload)
	w := doArchRequest(r, "POST", "/api/arch-elements", string(b))
	if w.Code != http.StatusCreated {
		t.Fatalf("create single-path module failed: %d %s", w.Code, w.Body.String())
	}
	var modSingle models.ArchitectureElement
	_ = json.Unmarshal(w.Body.Bytes(), &modSingle)
	if modSingle.Subdirectory != "services/auth" {
		t.Fatalf("expected cleaned subdirectory 'services/auth', got %q", modSingle.Subdirectory)
	}
	if modSingle.Artifacts != "libauth:SCH,LCH;auth_cli:DHH" {
		t.Fatalf("expected normalized artifacts 'libauth:SCH,LCH;auth_cli:DHH', got %q", modSingle.Artifacts)
	}
	if modSingle.FDCode != "FD0102" {
		t.Fatalf("expected uppercased fd_code 'FD0102', got %q", modSingle.FDCode)
	}

	// 2. 拦截非法入参：.. 路径跳转、重复后缀 SCH,SCH、非法后缀、非法 fd_code、未关联代码仓设置子目录
	badCases := []struct {
		name string
		body string
	}{
		{"traversal", `{"identifier":"M1","name_cn":"A","name_en":"A","type":"module","parent_id":` + strconv.Itoa(int(grp.ID)) + `,"repo_id":` + strconv.Itoa(int(metaRepo.ID)) + `,"subdirectory":"../secret"}`},
		{"subdir_without_repo", `{"identifier":"M_NO_REPO","name_cn":"A","name_en":"A","type":"module","parent_id":` + strconv.Itoa(int(grp.ID)) + `,"subdirectory":"services/auth"}`},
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

	// 3. PATCH 校验：未关联代码仓元素设置 subdirectory 返回 400；同时传 repo_id: null 与非空 subdirectory 返回 400
	wNoRepoNode := doArchRequest(r, "POST", "/api/arch-elements", `{"identifier":"M_UNBOUND","name_cn":"无仓模块","name_en":"Unbound","type":"module","parent_id":`+strconv.Itoa(int(grp.ID))+`}`)
	if wNoRepoNode.Code != http.StatusCreated {
		t.Fatalf("create unbound module failed: %d %s", wNoRepoNode.Code, wNoRepoNode.Body.String())
	}
	var unboundMod models.ArchitectureElement
	_ = json.Unmarshal(wNoRepoNode.Body.Bytes(), &unboundMod)

	wPatchUnbound := doArchRequest(r, "PATCH", "/api/arch-elements/"+strconv.Itoa(int(unboundMod.ID)), `{"subdirectory":"src/a"}`)
	if wPatchUnbound.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 setting subdirectory on unbound element, got %d (%s)", wPatchUnbound.Code, wPatchUnbound.Body.String())
	}

	wPatchClearWithSubdir := doArchRequest(r, "PATCH", "/api/arch-elements/"+strconv.Itoa(int(modSingle.ID)), `{"repo_id":null,"subdirectory":"src/a"}`)
	if wPatchClearWithSubdir.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 clearing repo_id with non-empty subdirectory, got %d (%s)", wPatchClearWithSubdir.Code, wPatchClearWithSubdir.Body.String())
	}
}

func TestOptionalUintUnmarshalJSON(t *testing.T) {
	type payload struct {
		RepoID optionalUint `json:"repo_id"`
	}

	var omitted payload
	if err := json.Unmarshal([]byte(`{}`), &omitted); err != nil {
		t.Fatalf("unmarshal omitted failed: %v", err)
	}
	if omitted.RepoID.Set || omitted.RepoID.Value != nil {
		t.Fatalf("expected Set=false, Value=nil for omitted field, got Set=%v Value=%v", omitted.RepoID.Set, omitted.RepoID.Value)
	}

	var explicitNull payload
	if err := json.Unmarshal([]byte(`{"repo_id": null}`), &explicitNull); err != nil {
		t.Fatalf("unmarshal explicit null failed: %v", err)
	}
	if !explicitNull.RepoID.Set || explicitNull.RepoID.Value != nil {
		t.Fatalf("expected Set=true, Value=nil for explicit null, got Set=%v Value=%v", explicitNull.RepoID.Set, explicitNull.RepoID.Value)
	}

	var positive payload
	if err := json.Unmarshal([]byte(`{"repo_id": 42}`), &positive); err != nil {
		t.Fatalf("unmarshal positive uint failed: %v", err)
	}
	if !positive.RepoID.Set || positive.RepoID.Value == nil || *positive.RepoID.Value != 42 {
		t.Fatalf("expected Set=true, Value=42, got Set=%v Value=%v", positive.RepoID.Set, positive.RepoID.Value)
	}

	for _, raw := range []string{`{"repo_id": "abc"}`, `{"repo_id": -1}`} {
		var invalid payload
		if err := json.Unmarshal([]byte(raw), &invalid); err == nil {
			t.Fatalf("expected error for invalid input %s, got nil", raw)
		}
	}
}

func TestUpdateArchElementClearNullableRelations(t *testing.T) {
	db := setupArchTestDB(t)
	if db == nil {
		return
	}
	r := newArchTestRouter()

	owner := models.User{
		EmployeeID: "E9001",
		Username:   "arch_owner",
		Email:      "arch_owner@example.com",
		Name:       "架构负责人",
		IsActive:   true,
	}
	if err := db.Create(&owner).Error; err != nil {
		t.Fatalf("create owner failed: %v", err)
	}

	repo := models.Repository{
		Name:     "sandbox-payment-wechat",
		URL:      "ssh://git@example.com/pay/sandbox-payment-wechat.git",
		OwnerID:  owner.ID,
		IsActive: true,
	}
	if err := db.Create(&repo).Error; err != nil {
		t.Fatalf("create repo failed: %v", err)
	}

	prod := models.ArchitectureElement{
		Identifier: "PROD_CLEAR",
		NameCn:     "产品A",
		NameEn:     "Product A",
		Type:       models.ArchTypeProduct,
	}
	if err := db.Create(&prod).Error; err != nil {
		t.Fatalf("create product failed: %v", err)
	}

	sub := models.ArchitectureElement{
		Identifier:   "MC",
		NameCn:       "机器控制",
		NameEn:       "Machine Controller",
		Type:         models.ArchTypeSubsystem,
		ParentID:     &prod.ID,
		OwnerID:      &owner.ID,
		RepoID:       &repo.ID,
		Subdirectory: "services/mc",
	}
	if err := db.Create(&sub).Error; err != nil {
		t.Fatalf("create subsystem failed: %v", err)
	}
	subPath := "/api/arch-elements/" + strconv.Itoa(int(sub.ID))

	// 1. 仅更新 name_cn（省略 repo_id/owner_id/parent_id），原关联必须保持不变
	wPartial := doArchRequest(r, "PATCH", subPath, `{"name_cn":"机器控制-更新"}`)
	if wPartial.Code != http.StatusOK {
		t.Fatalf("partial update failed: %d %s", wPartial.Code, wPartial.Body.String())
	}
	var partialResp models.ArchitectureElement
	if err := json.Unmarshal(wPartial.Body.Bytes(), &partialResp); err != nil {
		t.Fatalf("unmarshal partial response failed: %v", err)
	}
	if partialResp.RepoID == nil || *partialResp.RepoID != repo.ID {
		t.Fatalf("expected repo_id preserved as %d, got %v", repo.ID, partialResp.RepoID)
	}
	if partialResp.OwnerID == nil || *partialResp.OwnerID != owner.ID {
		t.Fatalf("expected owner_id preserved as %d, got %v", owner.ID, partialResp.OwnerID)
	}
	if partialResp.ParentID == nil || *partialResp.ParentID != prod.ID {
		t.Fatalf("expected parent_id preserved as %d, got %v", prod.ID, partialResp.ParentID)
	}

	// 2. 显式传 repo_id: null，必须清空数据库 repo_id 并返回 repo_id=null 与 repo=null，且不影响 owner_id
	wClearRepo := doArchRequest(r, "PATCH", subPath, `{"repo_id": null}`)
	if wClearRepo.Code != http.StatusOK {
		t.Fatalf("clear repo_id failed: %d %s", wClearRepo.Code, wClearRepo.Body.String())
	}
	var clearRepoResp models.ArchitectureElement
	if err := json.Unmarshal(wClearRepo.Body.Bytes(), &clearRepoResp); err != nil {
		t.Fatalf("unmarshal clear repo response failed: %v", err)
	}
	if clearRepoResp.RepoID != nil || clearRepoResp.Repo != nil || clearRepoResp.Subdirectory != "" {
		t.Fatalf("expected repo_id, repo and subdirectory cleared in response, got repo_id=%v repo=%v subdirectory=%q", clearRepoResp.RepoID, clearRepoResp.Repo, clearRepoResp.Subdirectory)
	}
	if clearRepoResp.OwnerID == nil || *clearRepoResp.OwnerID != owner.ID {
		t.Fatalf("expected owner_id untouched as %d, got %v", owner.ID, clearRepoResp.OwnerID)
	}
	var dbAfterClearRepo models.ArchitectureElement
	if err := db.First(&dbAfterClearRepo, sub.ID).Error; err != nil {
		t.Fatalf("reload after clear repo failed: %v", err)
	}
	if dbAfterClearRepo.RepoID != nil || dbAfterClearRepo.Subdirectory != "" {
		t.Fatalf("expected DB repo_id NULL and subdirectory empty, got repo_id=%v subdirectory=%q", dbAfterClearRepo.RepoID, dbAfterClearRepo.Subdirectory)
	}

	// 3. 显式传 owner_id: null，必须清空数据库 owner_id 并返回 owner_id=null 与 owner=null
	wClearOwner := doArchRequest(r, "PATCH", subPath, `{"owner_id": null}`)
	if wClearOwner.Code != http.StatusOK {
		t.Fatalf("clear owner_id failed: %d %s", wClearOwner.Code, wClearOwner.Body.String())
	}
	var clearOwnerResp models.ArchitectureElement
	if err := json.Unmarshal(wClearOwner.Body.Bytes(), &clearOwnerResp); err != nil {
		t.Fatalf("unmarshal clear owner response failed: %v", err)
	}
	if clearOwnerResp.OwnerID != nil || clearOwnerResp.Owner != nil {
		t.Fatalf("expected owner_id and owner cleared in response, got owner_id=%v owner=%v", clearOwnerResp.OwnerID, clearOwnerResp.Owner)
	}
	var dbAfterClearOwner models.ArchitectureElement
	if err := db.First(&dbAfterClearOwner, sub.ID).Error; err != nil {
		t.Fatalf("reload after clear owner failed: %v", err)
	}
	if dbAfterClearOwner.OwnerID != nil {
		t.Fatalf("expected DB owner_id NULL, got %v", *dbAfterClearOwner.OwnerID)
	}

	// 4. 重新绑定存在的 repo_id 成功，绑定不存在的 repo_id 返回 400
	wRebindRepo := doArchRequest(r, "PATCH", subPath, `{"repo_id": `+strconv.Itoa(int(repo.ID))+`}`)
	if wRebindRepo.Code != http.StatusOK {
		t.Fatalf("rebind repo_id failed: %d %s", wRebindRepo.Code, wRebindRepo.Body.String())
	}
	var rebindResp models.ArchitectureElement
	if err := json.Unmarshal(wRebindRepo.Body.Bytes(), &rebindResp); err != nil {
		t.Fatalf("unmarshal rebind response failed: %v", err)
	}
	if rebindResp.RepoID == nil || *rebindResp.RepoID != repo.ID || rebindResp.Repo == nil || rebindResp.Repo.ID != repo.ID {
		t.Fatalf("expected rebind repo_id=%d and repo loaded, got repo_id=%v repo=%v", repo.ID, rebindResp.RepoID, rebindResp.Repo)
	}

	wBadRepo := doArchRequest(r, "PATCH", subPath, `{"repo_id": 999999}`)
	if wBadRepo.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-existent repo_id, got %d %s", wBadRepo.Code, wBadRepo.Body.String())
	}

	// 5. 无子节点的子系统可清空 parent_id 并转为顶层产品
	wPromote := doArchRequest(r, "PATCH", subPath, `{"type":"product","parent_id":null}`)
	if wPromote.Code != http.StatusOK {
		t.Fatalf("promote subsystem to product failed: %d %s", wPromote.Code, wPromote.Body.String())
	}
	var promoteResp models.ArchitectureElement
	if err := json.Unmarshal(wPromote.Body.Bytes(), &promoteResp); err != nil {
		t.Fatalf("unmarshal promote response failed: %v", err)
	}
	if promoteResp.Type != models.ArchTypeProduct || promoteResp.ParentID != nil {
		t.Fatalf("expected promoted product with parent_id=nil, got type=%q parent_id=%v", promoteResp.Type, promoteResp.ParentID)
	}
	var dbAfterPromote models.ArchitectureElement
	if err := db.First(&dbAfterPromote, sub.ID).Error; err != nil {
		t.Fatalf("reload after promote failed: %v", err)
	}
	if dbAfterPromote.Type != models.ArchTypeProduct || dbAfterPromote.ParentID != nil {
		t.Fatalf("expected DB type=product and parent_id=NULL, got type=%q parent_id=%v", dbAfterPromote.Type, dbAfterPromote.ParentID)
	}
}

func TestArchRelatedDevelopersAndAuditMetadata(t *testing.T) {
	db := setupArchTestDB(t)
	if db == nil {
		return
	}
	r := newArchTestRouter()

	creator := models.User{EmployeeID: "E1001", Username: "creator_u", Email: "creator@example.com", Name: "张三", IsActive: true}
	updater := models.User{EmployeeID: "E1002", Username: "updater_u", Email: "updater@example.com", Name: "李四", IsActive: true}
	dev1 := models.User{EmployeeID: "E2001", Username: "dev_one", Email: "dev1@example.com", Name: "王五", IsActive: true}
	dev2 := models.User{EmployeeID: "E2002", Username: "dev_two", Email: "dev2@example.com", Name: "赵六", IsActive: true}
	for _, u := range []*models.User{&creator, &updater, &dev1, &dev2} {
		if err := db.Create(u).Error; err != nil {
			t.Fatalf("create user failed: %v", err)
		}
	}

	prod := models.ArchitectureElement{Identifier: "PROD_DEV", NameCn: "产品D", NameEn: "Prod D", Type: models.ArchTypeProduct}
	db.Create(&prod)
	sub := models.ArchitectureElement{Identifier: "SUB_DEV", NameCn: "子系统D", NameEn: "Sub D", Type: models.ArchTypeSubsystem, ParentID: &prod.ID}
	db.Create(&sub)

	// 1. 创建节点（携带伪造 created_by=9999 以及重复/空白相关开发人员）
	createPayload := map[string]interface{}{
		"identifier":         "MOD_DEV",
		"name_cn":            "开发模块",
		"name_en":            "Dev Module",
		"type":               "module",
		"parent_id":          sub.ID,
		"created_by":         9999,
		"related_developers": []string{strconv.Itoa(int(dev1.ID)), " ", "E2002", strconv.Itoa(int(dev1.ID))},
	}
	createBody, _ := json.Marshal(createPayload)
	wCreate := doArchRequestWithUser(r, "POST", "/api/arch-elements", string(createBody), &creator.ID)
	if wCreate.Code != http.StatusCreated {
		t.Fatalf("create arch element failed: %d %s", wCreate.Code, wCreate.Body.String())
	}
	var created models.ArchitectureElement
	if err := json.Unmarshal(wCreate.Body.Bytes(), &created); err != nil {
		t.Fatalf("unmarshal created failed: %v", err)
	}
	if created.CreatedBy == nil || *created.CreatedBy != creator.ID {
		t.Fatalf("expected created_by=%d (ignoring forged value), got %v", creator.ID, created.CreatedBy)
	}
	if created.UpdatedBy == nil || *created.UpdatedBy != creator.ID {
		t.Fatalf("expected updated_by=%d on create, got %v", creator.ID, created.UpdatedBy)
	}
	if created.Creator == nil || created.Creator.Name != "张三" {
		t.Fatalf("expected creator preloaded, got %+v", created.Creator)
	}
	if created.Updater == nil || created.Updater.Name != "张三" {
		t.Fatalf("expected updater preloaded, got %+v", created.Updater)
	}
	if created.CreatedAt.IsZero() || created.UpdatedAt.IsZero() {
		t.Fatalf("expected non-zero created_at and updated_at")
	}
	if len(created.RelatedDeveloperUsers) != 2 || created.RelatedDeveloperUsers[0].ID != dev1.ID || created.RelatedDeveloperUsers[1].ID != dev2.ID {
		t.Fatalf("expected ordered deduplicated related_developer_users [dev1, dev2], got %+v", created.RelatedDeveloperUsers)
	}

	// 2. 列表接口同样返回 creator / updater / related_developer_users
	wList := doArchRequest(r, "GET", "/api/arch-elements", "")
	if wList.Code != http.StatusOK {
		t.Fatalf("list failed: %d %s", wList.Code, wList.Body.String())
	}
	var listed []models.ArchitectureElement
	if err := json.Unmarshal(wList.Body.Bytes(), &listed); err != nil {
		t.Fatalf("unmarshal list failed: %v", err)
	}
	var listedMod *models.ArchitectureElement
	for i := range listed {
		if listed[i].ID == created.ID {
			listedMod = &listed[i]
			break
		}
	}
	if listedMod == nil || listedMod.Creator == nil || len(listedMod.RelatedDeveloperUsers) != 2 {
		t.Fatalf("expected listed element to include creator and 2 related_developer_users, got %+v", listedMod)
	}

	// 3. 非法格式（非数组）与超限（>50人）返回 400
	wBadFormat := doArchRequestWithUser(r, "POST", "/api/arch-elements",
		fmt.Sprintf(`{"identifier":"MOD_BAD","name_cn":"坏模块","name_en":"Bad","type":"module","parent_id":%d,"related_developers":"not-an-array"}`, sub.ID),
		&creator.ID,
	)
	if wBadFormat.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for non-array related_developers, got %d %s", wBadFormat.Code, wBadFormat.Body.String())
	}
	tooMany := make([]string, 51)
	for i := range tooMany {
		tooMany[i] = fmt.Sprintf("U%03d", i+1)
	}
	tooManyRaw, _ := json.Marshal(map[string]interface{}{
		"identifier":         "MOD_LIMIT",
		"name_cn":            "超限模块",
		"name_en":            "Limit",
		"type":               "module",
		"parent_id":          sub.ID,
		"related_developers": tooMany,
	})
	wTooMany := doArchRequestWithUser(r, "POST", "/api/arch-elements", string(tooManyRaw), &creator.ID)
	if wTooMany.Code != http.StatusBadRequest {
		t.Fatalf("expected 400 for >50 related_developers, got %d %s", wTooMany.Code, wTooMany.Body.String())
	}

	// 4. 另一用户更新节点，并清空 related_developers -> 保留 created_by，更新 updated_by 与 updated_at
	time.Sleep(15 * time.Millisecond)
	patchPath := "/api/arch-elements/" + strconv.Itoa(int(created.ID))
	wUpdate := doArchRequestWithUser(r, "PATCH", patchPath, `{"name_cn":"开发模块V2","related_developers":[]}`, &updater.ID)
	if wUpdate.Code != http.StatusOK {
		t.Fatalf("update failed: %d %s", wUpdate.Code, wUpdate.Body.String())
	}
	var updated models.ArchitectureElement
	if err := json.Unmarshal(wUpdate.Body.Bytes(), &updated); err != nil {
		t.Fatalf("unmarshal update failed: %v", err)
	}
	if updated.CreatedBy == nil || *updated.CreatedBy != creator.ID {
		t.Fatalf("expected created_by unchanged (%d), got %v", creator.ID, updated.CreatedBy)
	}
	if updated.UpdatedBy == nil || *updated.UpdatedBy != updater.ID {
		t.Fatalf("expected updated_by=%d, got %v", updater.ID, updated.UpdatedBy)
	}
	if updated.Updater == nil || updated.Updater.Name != "李四" {
		t.Fatalf("expected updater preloaded as 李四, got %+v", updated.Updater)
	}
	if updated.UpdatedAt.Before(created.UpdatedAt) {
		t.Fatalf("expected updated_at >= created.UpdatedAt")
	}
	if len(updated.RelatedDeveloperUsers) != 0 {
		t.Fatalf("expected related_developer_users cleared, got %+v", updated.RelatedDeveloperUsers)
	}
}

func TestEnsureDefaultProductAndMigrate_BackfillsSubdirectoryFromLegacyBuildDir(t *testing.T) {
	db := setupArchTestDB(t)
	if db == nil {
		return
	}

	if err := db.Exec(`ALTER TABLE architecture_elements ADD COLUMN build_dir varchar(255) DEFAULT ''`).Error; err != nil {
		t.Fatalf("add legacy build_dir column failed: %v", err)
	}

	prod := models.ArchitectureElement{Identifier: "PROD_MIG", NameCn: "迁移产品", NameEn: "Mig Prod", Type: models.ArchTypeProduct}
	db.Create(&prod)
	sub := models.ArchitectureElement{Identifier: "SUB_MIG", NameCn: "迁移子系统", NameEn: "Mig Sub", Type: models.ArchTypeSubsystem, ParentID: &prod.ID}
	db.Create(&sub)

	mSingle := models.ArchitectureElement{Identifier: "M_SINGLE", NameCn: "单路径", NameEn: "Single", Type: models.ArchTypeModule, ParentID: &sub.ID}
	mMulti := models.ArchitectureElement{Identifier: "M_MULTI", NameCn: "多路径", NameEn: "Multi", Type: models.ArchTypeModule, ParentID: &sub.ID}
	mExisting := models.ArchitectureElement{Identifier: "M_EXIST", NameCn: "已有路径", NameEn: "Exist", Type: models.ArchTypeModule, ParentID: &sub.ID, Subdirectory: "custom/dir"}
	db.Create(&mSingle)
	db.Create(&mMulti)
	db.Create(&mExisting)

	db.Exec(`UPDATE architecture_elements SET build_dir = ? WHERE id = ?`, "services/legacy", mSingle.ID)
	db.Exec(`UPDATE architecture_elements SET build_dir = ? WHERE id = ?`, "dir_a;dir_b", mMulti.ID)
	db.Exec(`UPDATE architecture_elements SET build_dir = ? WHERE id = ?`, "services/other", mExisting.ID)

	if err := database.EnsureDefaultProductAndMigrate(db); err != nil {
		t.Fatalf("EnsureDefaultProductAndMigrate failed: %v", err)
	}

	var rSingle, rMulti, rExisting models.ArchitectureElement
	db.First(&rSingle, mSingle.ID)
	db.First(&rMulti, mMulti.ID)
	db.First(&rExisting, mExisting.ID)

	if rSingle.Subdirectory != "services/legacy" {
		t.Fatalf("expected single legacy build_dir backfilled to subdirectory, got %q", rSingle.Subdirectory)
	}
	if rMulti.Subdirectory != "" {
		t.Fatalf("expected multi-path legacy build_dir NOT backfilled, got %q", rMulti.Subdirectory)
	}
	if rExisting.Subdirectory != "custom/dir" {
		t.Fatalf("expected existing subdirectory preserved, got %q", rExisting.Subdirectory)
	}
}
