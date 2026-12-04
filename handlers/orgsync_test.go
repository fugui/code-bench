package handlers

import (
	"bytes"
	"encoding/json"
	"net/http"
	"net/http/httptest"
	"reflect"
	"sync/atomic"
	"testing"
	"time"

	commonAuth "code-common/backend/auth"

	"code-bench/models"

	"github.com/gin-gonic/gin"
)

func uintPtr(v uint) *uint { return &v }

func TestShouldResolveDepartmentLeader_P0V2(t *testing.T) {
	// 1. resolveLeader=false -> 不解析
	if shouldResolveDepartmentLeader("00001683", models.Department{}, false) {
		t.Fatalf("expected false when resolveLeader=false")
	}
	// 2. P0-V2: org_manager_number 为空串/空白时不触发解析，保持原 leader_id 不清空
	if shouldResolveDepartmentLeader("", models.Department{LeaderID: uintPtr(10), ManagerEmpNo: "00001683"}, true) {
		t.Fatalf("expected false when org_manager_number is empty")
	}
	if shouldResolveDepartmentLeader("   ", models.Department{LeaderID: uintPtr(10)}, true) {
		t.Fatalf("expected false when org_manager_number is whitespace")
	}
	// 3. LeaderID 为空且工号非空 -> 触发解析
	if !shouldResolveDepartmentLeader("00001683", models.Department{ManagerEmpNo: "00001683"}, true) {
		t.Fatalf("expected true when LeaderID is nil")
	}
	// 4. 工号变更 -> 触发换主管重解
	if !shouldResolveDepartmentLeader("00009999", models.Department{LeaderID: uintPtr(10), ManagerEmpNo: "00001683"}, true) {
		t.Fatalf("expected true when ManagerEmpNo changed")
	}
	// 5. 工号未变且已有 LeaderID -> 幂等跳过
	if shouldResolveDepartmentLeader("00001683", models.Department{LeaderID: uintPtr(10), ManagerEmpNo: "00001683"}, true) {
		t.Fatalf("expected false when leader already matches")
	}
}

func TestNormalizeEmployeeNoCandidates(t *testing.T) {
	got := normalizeEmployeeNoCandidates("00001683")
	want := []string{"00001683", "1683"}
	if !reflect.DeepEqual(got, want) {
		t.Fatalf("got %v, want %v", got, want)
	}

	got2 := normalizeEmployeeNoCandidates("1683")
	want2 := []string{"1683", "00001683"}
	if !reflect.DeepEqual(got2, want2) {
		t.Fatalf("got %v, want %v", got2, want2)
	}
}

func TestSyncDepartmentWithWait(t *testing.T) {
	completed := syncDepartmentWithWait(200*time.Millisecond, func() {
		time.Sleep(10 * time.Millisecond)
	})
	if !completed {
		t.Fatalf("expected fast sync to complete within wait timeout")
	}

	bgDone := make(chan struct{})
	completedSlow := syncDepartmentWithWait(20*time.Millisecond, func() {
		time.Sleep(80 * time.Millisecond)
		close(bgDone)
	})
	if completedSlow {
		t.Fatalf("expected slow sync to time out and continue in background")
	}
	select {
	case <-bgDone:
	case <-time.After(500 * time.Millisecond):
		t.Fatalf("expected background goroutine to still finish")
	}

	// panic recover 验证：不可崩溃主进程
	panickedDone := syncDepartmentWithWait(200*time.Millisecond, func() {
		panic("boom")
	})
	if !panickedDone {
		t.Fatalf("expected panicked goroutine to recover and close done channel")
	}
}

func TestGetAuthConfig_SuppressesDeptAPIURLWhenOrgAuthEnabled(t *testing.T) {
	origOAuth := models.AppConfig.Auth.OAuth2
	origOrgAuth := models.AppConfig.Auth.OrgAuth
	defer func() {
		models.AppConfig.Auth.OAuth2 = origOAuth
		models.AppConfig.Auth.OrgAuth = origOrgAuth
	}()

	gin.SetMode(gin.TestMode)
	models.AppConfig.Auth.OAuth2.Enabled = true
	models.AppConfig.Auth.OAuth2.DeptAPIURL = "http://legacy.internal/dept"

	// 1. org_auth 未启用时保留兼容返回
	models.AppConfig.Auth.OrgAuth.Enabled = false
	r1 := gin.New()
	r1.GET("/api/auth/config", GetAuthConfig)
	w1 := httptest.NewRecorder()
	req1, _ := http.NewRequest(http.MethodGet, "/api/auth/config", nil)
	r1.ServeHTTP(w1, req1)
	var resp1 map[string]interface{}
	_ = json.Unmarshal(w1.Body.Bytes(), &resp1)
	if resp1["dept_api_url"] != "http://legacy.internal/dept" {
		t.Fatalf("expected legacy dept_api_url when org_auth disabled, got %v", resp1["dept_api_url"])
	}

	// 2. org_auth 启用时强制清空 dept_api_url
	models.AppConfig.Auth.OrgAuth.Enabled = true
	w2 := httptest.NewRecorder()
	req2, _ := http.NewRequest(http.MethodGet, "/api/auth/config", nil)
	r1.ServeHTTP(w2, req2)
	var resp2 map[string]interface{}
	_ = json.Unmarshal(w2.Body.Bytes(), &resp2)
	if resp2["dept_api_url"] != "" {
		t.Fatalf("expected empty dept_api_url when org_auth enabled, got %v", resp2["dept_api_url"])
	}
}

func TestOrgSync_MultiLevelTreeAndLeaderAndCascade_IsolatedPG(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	deptName := "软件系统组"
	mgrNo := "00001683"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		var body IdataRequest
		_ = json.NewDecoder(r.Body).Decode(&body)
		if body.EmployeeNumber == "00001683" {
			_, _ = w.Write([]byte(`{"status":200,"message":"ok","data":{"result":[{"uuid":"mgr-uuid-1","employee_number":"00001683","person_mail":"mgr@example.com"}]}}`))
			return
		}
		_, _ = w.Write([]byte(`{
			"status": 200, "message": "ok",
			"data": {"result": [{
				"uuid": "emp-uuid-1",
				"employee_number": "00025639",
				"full_name": "测试员工",
				"person_mail": "emp@example.com",
				"system_person_type": "EMP",
				"system_person_type2": "Employee",
				"org_manager_number": "` + mgrNo + `",
				"l1_dept_code": "L1C", "l1_name": "新凯来",
				"l2_dept_code": "L2C", "l2_name": "装备业务一部",
				"l3_dept_code": "L3C", "l3_name": "软件工程部",
				"l4_dept_code": "L4C", "l4_name": "` + deptName + `"
			}]}
		}`))
	}))
	defer srv.Close()

	mgrUUID := "mgr-uuid-1"
	mgr := models.User{Email: "mgr@example.com", Name: "张主管", UniqueID: &mgrUUID, EmployeeID: "mgr 00001683", IsActive: true}
	if err := db.Create(&mgr).Error; err != nil {
		t.Fatalf("create mgr: %v", err)
	}

	empUUID := "emp-uuid-1"
	emp := models.User{Email: "emp@example.com", Name: "李员工", UniqueID: &empUUID, EmployeeID: "emp 00025639", IsActive: true}
	if err := db.Create(&emp).Error; err != nil {
		t.Fatalf("create emp: %v", err)
	}

	cfg := models.OrgAuthConfig{
		Enabled:           true,
		BaseURL:           srv.URL,
		AppKey:            "k",
		UIDSource:         "unique_id",
		FormalTypeValues:  []string{"EMP"},
		FormalType2Values: []string{"Employee"},
	}

	res, err := syncUserDepartmentWithConfig(db, cfg, emp.ID, emp.EmployeeID, empUUID, emp.Email, true)
	if err != nil {
		t.Fatalf("syncUserDepartmentWithConfig failed: %v", err)
	}
	if !res.Synced || res.NewDeptPath != "新凯来/装备业务一部/软件工程部/软件系统组" {
		t.Fatalf("unexpected sync result: %+v", res)
	}
	if !res.LeaderUpdated || res.LeaderID == nil || *res.LeaderID != mgr.ID {
		t.Fatalf("expected leader %d updated, got %+v", mgr.ID, res)
	}

	var reloadedEmp models.User
	_ = db.Preload("Department").First(&reloadedEmp, emp.ID).Error
	if reloadedEmp.DeptPath != "新凯来/装备业务一部/软件工程部/软件系统组" || reloadedEmp.IDPath == "" {
		t.Fatalf("expected user id_path & dept_path updated, got id_path=%q dept_path=%q", reloadedEmp.IDPath, reloadedEmp.DeptPath)
	}
	if reloadedEmp.Department == nil || reloadedEmp.Department.Level != 4 || reloadedEmp.Department.ExtSource != "idata" {
		t.Fatalf("unexpected leaf department: %+v", reloadedEmp.Department)
	}

	// P0-V2: org_manager_number 为空时不清空已有 leader_id；且改名时级联更新
	mgrNo = ""
	deptName = "软件系统一组"
	res2, err := syncUserDepartmentWithConfig(db, cfg, emp.ID, emp.EmployeeID, empUUID, emp.Email, true)
	if err != nil {
		t.Fatalf("second sync failed: %v", err)
	}
	if res2.NewDeptPath != "新凯来/装备业务一部/软件工程部/软件系统一组" {
		t.Fatalf("expected renamed path, got %q", res2.NewDeptPath)
	}
	var leafAfter models.Department
	_ = db.First(&leafAfter, *res2.DepartmentID).Error
	if leafAfter.LeaderID == nil || *leafAfter.LeaderID != mgr.ID {
		t.Fatalf("P0-V2 violated: expected leader_id preserved as %d when org_manager_number is empty, got %v", mgr.ID, leafAfter.LeaderID)
	}
}

func TestOrgSync_CollapseChildrenTruncatesAndPreservesLeader_IsolatedPG(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"status": 200, "message": "ok",
			"data": {"result": [{
				"uuid": "emp-collapse-uuid",
				"employee_number": "00030001",
				"full_name": "职能员工",
				"person_mail": "fn@example.com",
				"system_person_type": "EMP",
				"system_person_type2": "Employee",
				"org_manager_number": "00009999",
				"l1_dept_code": "C_L1", "l1_name": "新凯来",
				"l2_dept_code": "C_L2", "l2_name": "职能支持部",
				"l3_dept_code": "C_L3", "l3_name": "行政科",
				"l4_dept_code": "C_L4", "l4_name": "前台组"
			}]}
		}`))
	}))
	defer srv.Close()

	l2Mgr := models.User{Email: "l2mgr@example.com", Name: "L2总监", EmployeeID: "00008888", IsActive: true}
	l4Mgr := models.User{Email: "l4mgr@example.com", Name: "L4组长", EmployeeID: "00009999", IsActive: true}
	_ = db.Create(&l2Mgr).Error
	_ = db.Create(&l4Mgr).Error

	empUUID := "emp-collapse-uuid"
	emp := models.User{Email: "fn@example.com", Name: "职能员工", UniqueID: &empUUID, EmployeeID: "00030001", IsActive: true}
	_ = db.Create(&emp).Error

	l1 := models.Department{Name: "新凯来", DeptCode: "C_L1", Level: 1, ExtSource: "idata", DeptPath: "新凯来"}
	_ = db.Create(&l1).Error
	_ = db.Model(&l1).Update("id_path", "/1/").Error
	l2 := models.Department{
		Name:             "职能支持部",
		DeptCode:         "C_L2",
		ParentID:         &l1.ID,
		Level:            2,
		ExtSource:        "idata",
		CollapseChildren: true,
		LeaderID:         &l2Mgr.ID,
		ManagerEmpNo:     "00008888",
		DeptPath:         "新凯来/职能支持部",
	}
	_ = db.Create(&l2).Error
	_ = db.Model(&l2).Update("id_path", "/1/2/").Error

	cfg := models.OrgAuthConfig{
		Enabled:           true,
		BaseURL:           srv.URL,
		AppKey:            "k",
		UIDSource:         "unique_id",
		FormalTypeValues:  []string{"EMP"},
		FormalType2Values: []string{"Employee"},
	}

	// 1. L2 开启归并下级：同步应截断在 L2，不创建 L3/L4，且不覆盖 L2 原负责人
	res, err := syncUserDepartmentWithConfig(db, cfg, emp.ID, emp.EmployeeID, empUUID, emp.Email, true)
	if err != nil {
		t.Fatalf("sync with collapse failed: %v", err)
	}
	if !res.Synced || !res.Truncated || res.DepartmentID == nil || *res.DepartmentID != l2.ID {
		t.Fatalf("expected truncated sync at L2 (%d), got %+v", l2.ID, res)
	}

	var childCount int64
	db.Model(&models.Department{}).Where("dept_code IN ?", []string{"C_L3", "C_L4"}).Count(&childCount)
	if childCount != 0 {
		t.Fatalf("expected L3/L4 not created when L2 collapsed, got %d", childCount)
	}

	var reloadedL2 models.Department
	_ = db.First(&reloadedL2, l2.ID).Error
	if reloadedL2.LeaderID == nil || *reloadedL2.LeaderID != l2Mgr.ID {
		t.Fatalf("expected L2 leader %d preserved when truncated, got %v", l2Mgr.ID, reloadedL2.LeaderID)
	}

	var reloadedEmp models.User
	_ = db.First(&reloadedEmp, emp.ID).Error
	if reloadedEmp.DepartmentID == nil || *reloadedEmp.DepartmentID != l2.ID || reloadedEmp.DeptPath != "新凯来/职能支持部" {
		t.Fatalf("expected emp attached to L2, got %+v", reloadedEmp)
	}

	// 2. 取消归并后再次同步，应自动恢复 L3/L4 并更新 L4 负责人
	_ = db.Model(&models.Department{}).Where("id = ?", l2.ID).Update("collapse_children", false).Error
	res2, err := syncUserDepartmentWithConfig(db, cfg, emp.ID, emp.EmployeeID, empUUID, emp.Email, true)
	if err != nil {
		t.Fatalf("sync after uncollapse failed: %v", err)
	}
	if !res2.Synced || res2.Truncated || res2.NewDeptPath != "新凯来/职能支持部/行政科/前台组" {
		t.Fatalf("expected full L4 path after uncollapse, got %+v", res2)
	}
	if !res2.LeaderUpdated || res2.LeaderID == nil || *res2.LeaderID != l4Mgr.ID {
		t.Fatalf("expected L4 leader %d resolved after uncollapse, got %+v", l4Mgr.ID, res2)
	}
}

func TestBatchSyncUserDepartments(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	origOrgAuth := models.AppConfig.Auth.OrgAuth
	defer func() {
		models.AppConfig.Auth.OrgAuth = origOrgAuth
	}()

	var queryCount int32
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		atomic.AddInt32(&queryCount, 1)
		var body IdataRequest
		_ = json.NewDecoder(r.Body).Decode(&body)

		// 模拟单人失败
		if body.EmployeeNumber == "00099999" {
			w.WriteHeader(http.StatusInternalServerError)
			_, _ = w.Write([]byte(`{"status":500,"message":"upstream error"}`))
			return
		}
		// 模拟 email 查询返回 0 条，触发 employee_number / uid 回落命中
		if body.PersonMail == "fallback@sunlit-cn.com" {
			_, _ = w.Write([]byte(`{"status":200,"message":"ok","data":{"result":[]}}`))
			return
		}
		if body.EmployeeNumber == "00025639" {
			_, _ = w.Write([]byte(`{"status":200,"message":"ok","data":{"result":[]}}`))
			return
		}
		if body.UID == "x00025639" {
			_, _ = w.Write([]byte(`{
				"status": 200, "message": "ok",
				"data": {"result": [{
					"uid": "x00025639",
					"employee_number": "00025639",
					"full_name": "回落用户",
					"system_person_type": "EMP",
					"system_person_type2": "Employee",
					"l1_dept_code": "D1", "l1_name": "新凯来",
					"l2_dept_code": "D2", "l2_name": "基础软件部"
				}]}
			}`))
			return
		}
		if body.EmployeeNumber == "00017108" || body.EmployeeNumber == "00018888" {
			_, _ = w.Write([]byte(`{
				"status": 200, "message": "ok",
				"data": {"result": [{
					"employee_number": "` + body.EmployeeNumber + `",
					"full_name": "Star用户",
					"system_person_type": "EMP",
					"system_person_type2": "Employee",
					"l1_dept_code": "D1", "l1_name": "新凯来",
					"l2_dept_code": "D3", "l2_name": "研发工具部"
				}]}
			}`))
			return
		}
		_, _ = w.Write([]byte(`{"status":200,"message":"ok","data":{"result":[]}}`))
	}))
	defer srv.Close()

	existingDept := models.Department{Name: "既有部门", DeptCode: "D_OLD", Level: 1, DeptPath: "既有部门"}
	if err := db.Create(&existingDept).Error; err != nil {
		t.Fatalf("create existingDept: %v", err)
	}

	now := time.Now()
	freshTime := now.Add(-2 * time.Hour)
	staleTime := now.Add(-30 * time.Hour)

	uStarNoDept := models.User{Email: "f00017108@sunlit-cn.com", Name: "Star无部门", EmployeeID: "f00017108", IsActive: true}
	uFresh := models.User{Email: "fresh@example.com", Name: "近期已同步", EmployeeID: "00016666", DepartmentID: &existingDept.ID, DeptPath: "既有部门", DeptSyncedAt: &freshTime, IsActive: true}
	uStale := models.User{Email: "stale@example.com", Name: "过期需重刷", EmployeeID: "00018888", DepartmentID: &existingDept.ID, DeptPath: "既有部门", DeptSyncedAt: &staleTime, IsActive: true}
	uErr := models.User{Email: "err@example.com", Name: "错误用户", EmployeeID: "00099999", IsActive: true}
	uFallback := models.User{Email: "fallback@sunlit-cn.com", Name: "回落命中", EmployeeID: "x00025639", IsActive: true}
	for _, u := range []*models.User{&uStarNoDept, &uFresh, &uStale, &uErr, &uFallback} {
		if err := db.Create(u).Error; err != nil {
			t.Fatalf("create user %s: %v", u.Name, err)
		}
	}

	jwtSecret := "test-batch-orgsync-secret"
	r := gin.New()
	api := r.Group("/api")
	api.Use(commonAuth.AuthMiddleware(commonAuth.AuthConfig{
		JWTSecretGetter: func() string { return jwtSecret },
	}))
	{
		syncUsers := api.Group("/users")
		syncUsers.Use(commonAuth.RequireAdmin(commonAuth.RoleBenchAdmin, commonAuth.RolePipelineAdmin))
		{
			syncUsers.POST("/sync-departments", BatchSyncUserDepartments)
		}
	}

	pipelineToken := makeTestJWT(t, jwtSecret, 101, []string{commonAuth.RolePipelineAdmin})
	memberToken := makeTestJWT(t, jwtSecret, 102, []string{"user"})

	// 1. 普通成员禁止调用 (403)
	{
		body, _ := json.Marshal(BatchOrgSyncRequest{UserIDs: []uint{uStarNoDept.ID}})
		w := httptest.NewRecorder()
		req, _ := http.NewRequest(http.MethodPost, "/api/users/sync-departments", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+memberToken)
		r.ServeHTTP(w, req)
		if w.Code != http.StatusForbidden {
			t.Fatalf("expected 403 for non-admin, got %d: %s", w.Code, w.Body.String())
		}
	}

	// 2. org_auth.enabled=false 时返回 HTTP 200 且 enabled=false（优雅降级）
	models.AppConfig.Auth.OrgAuth = models.OrgAuthConfig{Enabled: false}
	{
		body, _ := json.Marshal(BatchOrgSyncRequest{UserIDs: []uint{uStarNoDept.ID, uFresh.ID}})
		w := httptest.NewRecorder()
		req, _ := http.NewRequest(http.MethodPost, "/api/users/sync-departments", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+pipelineToken)
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200 when org_auth disabled, got %d: %s", w.Code, w.Body.String())
		}
		var resp BatchOrgSyncResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode response failed: %v", err)
		}
		if resp.Enabled || resp.Total != 2 || resp.Skipped != 2 {
			t.Fatalf("unexpected disabled response: %+v", resp)
		}
	}

	// 3. 启用 org_auth 执行方案 A 批量同步
	atomic.StoreInt32(&queryCount, 0)
	models.AppConfig.Auth.OrgAuth = models.OrgAuthConfig{
		Enabled:           true,
		BaseURL:           srv.URL,
		AppKey:            "k",
		UIDSource:         "unique_id",
		FormalTypeValues:  []string{"EMP"},
		FormalType2Values: []string{"Employee"},
	}
	{
		body, _ := json.Marshal(BatchOrgSyncRequest{
			UserIDs:         []uint{uStarNoDept.ID, uFresh.ID, uStale.ID, uErr.ID, uStarNoDept.ID, 999999},
			StaleAfterHours: 24,
		})
		w := httptest.NewRecorder()
		req, _ := http.NewRequest(http.MethodPost, "/api/users/sync-departments", bytes.NewReader(body))
		req.Header.Set("Content-Type", "application/json")
		req.Header.Set("Authorization", "Bearer "+pipelineToken)
		r.ServeHTTP(w, req)
		if w.Code != http.StatusOK {
			t.Fatalf("expected 200 for pipeline_admin batch sync, got %d: %s", w.Code, w.Body.String())
		}
		var resp BatchOrgSyncResponse
		if err := json.Unmarshal(w.Body.Bytes(), &resp); err != nil {
			t.Fatalf("decode batch response failed: %v", err)
		}
		if !resp.Enabled || resp.Total != 5 || resp.Synced != 2 || resp.Skipped != 2 || resp.Failed != 1 {
			t.Fatalf("unexpected batch stats: %+v", resp)
		}
		if resp.Results[1].SkippedReason != "fresh_department" {
			t.Fatalf("expected fresh_department skip for uFresh, got %+v", resp.Results[1])
		}
		if resp.Results[4].SkippedReason != "user_not_found" {
			t.Fatalf("expected user_not_found skip for missing user, got %+v", resp.Results[4])
		}

		var reloadedStar models.User
		_ = db.Preload("Department").First(&reloadedStar, uStarNoDept.ID).Error
		if reloadedStar.DeptPath != "新凯来/研发工具部" || reloadedStar.DepartmentID == nil {
			t.Fatalf("expected uStarNoDept synced to '新凯来/研发工具部', got %+v", reloadedStar)
		}
		var reloadedStale models.User
		_ = db.First(&reloadedStale, uStale.ID).Error
		if reloadedStale.DeptPath != "新凯来/研发工具部" {
			t.Fatalf("expected uStale refreshed to '新凯来/研发工具部', got %+v", reloadedStale)
		}
		var reloadedFresh models.User
		_ = db.First(&reloadedFresh, uFresh.ID).Error
		if reloadedFresh.DeptPath != "既有部门" {
			t.Fatalf("expected uFresh unchanged, got %+v", reloadedFresh)
		}
	}

	// 4. email 模式返回 0 记录时，自动回落 employee_number -> uid 命中
	models.AppConfig.Auth.OrgAuth.UIDSource = "email"
	resFallback := batchSyncUserDepartmentsWithConfig(t.Context(), db, models.AppConfig.Auth.OrgAuth, BatchOrgSyncRequest{
		UserIDs: []uint{uFallback.ID},
		Force:   true,
	})
	if resFallback.Synced != 1 || resFallback.Failed != 0 {
		t.Fatalf("expected fallback sync success, got %+v", resFallback)
	}
	var reloadedFallback models.User
	_ = db.First(&reloadedFallback, uFallback.ID).Error
	if reloadedFallback.DeptPath != "新凯来/基础软件部" {
		t.Fatalf("expected uFallback synced to '新凯来/基础软件部', got %q", reloadedFallback.DeptPath)
	}
}
