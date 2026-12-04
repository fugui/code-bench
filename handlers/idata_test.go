package handlers

import (
	"context"
	"encoding/json"
	"errors"
	"net/http"
	"net/http/httptest"
	"testing"
	"time"

	"code-bench/models"
)

func TestIdataPersonInfo_DepartmentHelpers(t *testing.T) {
	info := IdataPersonInfo{
		L1Name: "公司",
		L2Name: "装备业务一部",
		L3Name: "软件工程部",
		L4Name: "软件系统组",
	}
	if got := info.DirectDepartmentName(); got != "软件系统组" {
		t.Fatalf("expected direct department '软件系统组', got %q", got)
	}
	if got := info.DepartmentPath(); got != "公司/装备业务一部/软件工程部/软件系统组" {
		t.Fatalf("unexpected department path: %q", got)
	}

	empty := IdataPersonInfo{}
	if empty.DirectDepartmentName() != "" || empty.DepartmentPath() != "" || len(empty.DepartmentChain()) != 0 {
		t.Fatalf("expected empty department helpers for zero struct")
	}

	// 验证 L1~L14 动态反序列化与 org_manager_number 解析
	rawJSON := []byte(`{
		"uid": "f00025639",
		"uuid": "uuid-abc",
		"dept_code": "D10",
		"org_manager_number": "00001683",
		"l1_dept_code": "D1", "l1_name": "新凯来",
		"l2_dept_code": "D2", "l2_name": "装备业务一部",
		"l9_dept_code": "D9", "l9_name": "前沿预研部",
		"l10_name": "十级微组"
	}`)
	var parsed IdataPersonInfo
	if err := json.Unmarshal(rawJSON, &parsed); err != nil {
		t.Fatalf("Unmarshal IdataPersonInfo failed: %v", err)
	}
	if parsed.OrgManagerNumber != "00001683" || parsed.UUID != "uuid-abc" {
		t.Fatalf("unexpected manager/uuid: %+v", parsed)
	}
	chain := parsed.DepartmentChain()
	if len(chain) != 4 {
		t.Fatalf("expected 4 chain nodes, got %d: %+v", len(chain), chain)
	}
	if chain[2].Level != 9 || chain[2].DeptCode != "D9" || chain[2].Name != "前沿预研部" {
		t.Fatalf("unexpected L9 node: %+v", chain[2])
	}
	// L10 无 l10_dept_code 时应回填直属 dept_code "D10"
	if chain[3].Level != 10 || chain[3].DeptCode != "D10" || chain[3].Name != "十级微组" {
		t.Fatalf("unexpected L10 node with fallback dept_code: %+v", chain[3])
	}
	if got := parsed.DirectDepartmentName(); got != "十级微组" {
		t.Fatalf("expected direct dept '十级微组', got %q", got)
	}
	if got := parsed.DepartmentPath(); got != "新凯来/装备业务一部/前沿预研部/十级微组" {
		t.Fatalf("unexpected full path: %q", got)
	}
}

func TestExtractEmployeeNumberAndResolveIdentity(t *testing.T) {
	if got := extractEmployeeNumber("fugui 00025639"); got != "00025639" {
		t.Errorf("expected '00025639', got %q", got)
	}
	if got := extractEmployeeNumber(" 00001562 "); got != "00001562" {
		t.Errorf("expected '00001562', got %q", got)
	}
	if got := extractEmployeeNumber("fugui abc"); got != "" {
		t.Errorf("expected empty for non-numeric suffix, got %q", got)
	}

	field, val := resolveOrgAuthIdentity("unique_id", "fugui 00025639", "u-123", "a@b.com")
	if field != "uuid" || val != "u-123" {
		t.Errorf("expected uuid=u-123, got %s=%s", field, val)
	}

	field, val = resolveOrgAuthIdentity("unique_id", "fugui 00025639", "", "a@b.com")
	if field != "employee_number" || val != "00025639" {
		t.Errorf("expected fallback employee_number=00025639, got %s=%s", field, val)
	}

	field, val = resolveOrgAuthIdentity("employee_id", "fugui 00025639", "u-123", "a@b.com")
	if field != "employee_number" || val != "00025639" {
		t.Errorf("expected employee_number=00025639, got %s=%s", field, val)
	}

	field, val = resolveOrgAuthIdentity("email", "fugui 00025639", "u-123", "a@b.com")
	if field != "person_mail" || val != "a@b.com" {
		t.Errorf("expected person_mail=a@b.com, got %s=%s", field, val)
	}

	// Star / w3 账号格式兼容校验
	if got := extractEmployeeNumber("f00025639"); got != "00025639" {
		t.Errorf("expected '00025639' for w3 account, got %q", got)
	}
	if got := extractEmployeeNumber("X00017108"); got != "00017108" {
		t.Errorf("expected '00017108' for uppercase w3 account, got %q", got)
	}
	if got := extractEmployeeNumber("a123"); got != "" {
		t.Errorf("expected empty for short alpha-numeric 'a123', got %q", got)
	}
	if got := extractW3Account("f00025639"); got != "f00025639" {
		t.Errorf("expected 'f00025639' from extractW3Account, got %q", got)
	}
	field, val = resolveOrgAuthIdentity("unique_id", "f00025639", "", "f00025639@sunlit-cn.com")
	if field != "employee_number" || val != "00025639" {
		t.Errorf("expected employee_number=00025639 for Star account fallback, got %s=%s", field, val)
	}
}

func TestIdataClient_QueryPerson(t *testing.T) {
	var capturedHeaders http.Header
	var capturedReq IdataRequest

	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		capturedHeaders = r.Header.Clone()
		if err := json.NewDecoder(r.Body).Decode(&capturedReq); err != nil {
			t.Fatalf("failed to decode request body: %v", err)
		}
		w.Header().Set("Trace-Id", "trace-xyz")
		w.Header().Set("Content-Type", "application/json")
		_, _ = w.Write([]byte(`{
			"status": 200,
			"message": "success",
			"data": {
				"result": [{
					"uid": "f00025639",
					"employee_number": "00025639",
					"full_name": "张三",
					"person_mail": "zhangsan@example.com",
					"system_person_type": "EMP",
					"system_person_type2": "Employee",
					"l1_name": "公司",
					"l2_name": "软件工程部"
				}]
			}
		}`))
	}))
	defer srv.Close()

	client := NewIdataClient(models.OrgAuthConfig{
		Enabled:          true,
		BaseURL:          srv.URL,
		PersonInfoPath:   "/idata/hr/v2/projects/{projectId}/getBatchPersonInfo",
		ProjectID:        "proj-1",
		TenantID:         "tenant-1",
		AppKey:           "app-secret",
		Lang:             "zh_CN",
		SystemPersonType: "1",
		ConnectTimeout:   2 * time.Second,
		ReadTimeout:      2 * time.Second,
	})

	res, err := client.QueryPerson(context.Background(), "uuid", "uuid-001")
	if err != nil {
		t.Fatalf("QueryPerson failed: %v", err)
	}
	if res.TraceID != "trace-xyz" || len(res.Records) != 1 {
		t.Fatalf("unexpected query result: %+v", res)
	}
	if capturedHeaders.Get("X-HW-ID") != "proj-1" ||
		capturedHeaders.Get("X-HW-APPKEY") != "app-secret" ||
		capturedHeaders.Get("tenant_id") != "tenant-1" ||
		capturedHeaders.Get("lang") != "zh_CN" {
		t.Fatalf("unexpected request headers: %+v", capturedHeaders)
	}
	if capturedReq.UUID != "uuid-001" || capturedReq.PageSize != "20" || capturedReq.CurPage != "1" {
		t.Fatalf("unexpected request body: %+v", capturedReq)
	}
}

func TestIdataClient_QueryPersonErrors(t *testing.T) {
	// 1. 缺少 AppKey
	clientNoKey := NewIdataClient(models.OrgAuthConfig{BaseURL: "http://127.0.0.1:1"})
	if _, err := clientNoKey.QueryPerson(context.Background(), "uuid", "u1"); err == nil {
		t.Fatalf("expected error when app_key missing")
	}

	// 2. 业务 status 非 200 返回 IdataError
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		w.Header().Set("X-Trace-Id", "trace-err-1")
		_, _ = w.Write([]byte(`{"status": 500, "message": "upstream failure"}`))
	}))
	defer srv.Close()

	client := NewIdataClient(models.OrgAuthConfig{
		BaseURL: srv.URL,
		AppKey:  "k",
	})
	_, err := client.QueryPerson(context.Background(), "uuid", "u1")
	var idataErr *IdataError
	if !errors.As(err, &idataErr) {
		t.Fatalf("expected *IdataError, got %T: %v", err, err)
	}
	if idataErr.TraceID != "trace-err-1" || idataErr.Status == nil || *idataErr.Status != 500 {
		t.Fatalf("unexpected IdataError: %+v", idataErr)
	}
}

func TestSyncDepartmentFromOrgAuth(t *testing.T) {
	db := setupTestDB(t)
	if db == nil {
		return
	}

	personType := "EMP"
	personType2 := "Employee"
	srv := httptest.NewServer(http.HandlerFunc(func(w http.ResponseWriter, r *http.Request) {
		_, _ = w.Write([]byte(`{
			"status": 200,
			"message": "ok",
			"data": {
				"result": [{
					"full_name": "测试用户",
					"person_mail": "sync-user@example.com",
					"system_person_type": "` + personType + `",
					"system_person_type2": "` + personType2 + `",
					"l1_name": "公司",
					"l2_name": "软件工程部",
					"l3_name": "软件系统组"
				}]
			}
		}`))
	}))
	defer srv.Close()

	origOrgAuth := models.AppConfig.Auth.OrgAuth
	defer func() {
		models.AppConfig.Auth.OrgAuth = origOrgAuth
	}()

	uid := "unique-001"
	user := models.User{
		Email:    "sync-user@example.com",
		Name:     "测试用户",
		UniqueID: &uid,
		IsActive: true,
	}
	if err := db.Create(&user).Error; err != nil {
		t.Fatalf("failed to create user: %v", err)
	}

	// 1. 人员类型不在白名单内时跳过同步
	personType = "OUT"
	models.AppConfig.Auth.OrgAuth = models.OrgAuthConfig{
		Enabled:           true,
		BaseURL:           srv.URL,
		AppKey:            "test-key",
		UIDSource:         "unique_id",
		FormalTypeValues:  []string{"EMP"},
		FormalType2Values: []string{"Employee"},
	}
	syncDepartmentFromOrgAuth(user.ID, "", uid, user.Email)

	var reloaded models.User
	if err := db.First(&reloaded, user.ID).Error; err != nil {
		t.Fatalf("failed to reload user: %v", err)
	}
	if reloaded.DepartmentID != nil {
		t.Fatalf("expected department_id nil when person type filtered, got %v", *reloaded.DepartmentID)
	}

	// 2. SyncOnLogin = false 时跳过同步
	personType = "EMP"
	falseVal := false
	models.AppConfig.Auth.OrgAuth.SyncOnLogin = &falseVal
	syncDepartmentFromOrgAuth(user.ID, "", uid, user.Email)
	if err := db.First(&reloaded, user.ID).Error; err != nil {
		t.Fatalf("failed to reload user: %v", err)
	}
	if reloaded.DepartmentID != nil {
		t.Fatalf("expected department_id nil when sync_on_login=false, got %v", *reloaded.DepartmentID)
	}

	// 3. 正常同步：自动创建直属部门并更新用户 department_id
	models.AppConfig.Auth.OrgAuth.SyncOnLogin = nil
	syncDepartmentFromOrgAuth(user.ID, "", uid, user.Email)

	if err := db.Preload("Department").First(&reloaded, user.ID).Error; err != nil {
		t.Fatalf("failed to reload user: %v", err)
	}
	if reloaded.Department == nil || reloaded.Department.Name != "软件系统组" {
		t.Fatalf("expected synced department '软件系统组', got %+v", reloaded.Department)
	}
}
